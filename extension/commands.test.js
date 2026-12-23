import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { dispatch } from './commands.js';

const NO_RECEIVER = 'Could not establish connection. Receiving end does not exist.';
const UNKNOWN_OUTCOME = 'Browser action outcome unknown; check before retrying';

function emitter() {
  const listeners = new Set();
  return {
    addListener(fn) {
      listeners.add(fn);
    },
    removeListener(fn) {
      listeners.delete(fn);
    },
    emit(...args) {
      for (const fn of [...listeners]) {
        fn(...args);
      }
    },
    size() {
      return listeners.size;
    },
  };
}

function clone(value) {
  return value === undefined ? undefined : JSON.parse(JSON.stringify(value));
}

function makeChrome({ tabs = [], windows = [{ id: 1, type: 'normal', focused: true }] } = {}) {
  const state = {
    windows: windows.map((win) => ({ ...win })),
    tabs: tabs.map((tab) => ({ status: 'complete', title: '', active: false, ...tab })),
    sent: [],
    captures: [],
    injections: [],
    onSendMessage: null,
    onInject: null,
    captureResult: 'data:image/png;base64,iVBORw0KGgo=',
  };
  const onUpdated = emitter();
  const onRemoved = emitter();

  const findTab = (id) => state.tabs.find((tab) => tab.id === id);
  const findWindow = (id) => state.windows.find((win) => win.id === id);
  const activate = (tab) => {
    for (const other of state.tabs) {
      if (other.windowId === tab.windowId) {
        other.active = false;
      }
    }
    tab.active = true;
  };

  const chrome = {
    windows: {
      getLastFocused: async (info = {}) => {
        const types = info.windowTypes || ['normal', 'popup'];
        const win = state.windows.find((item) => item.focused && types.includes(item.type));
        if (!win) {
          throw new Error('No focused window');
        }
        return clone(win);
      },
      getAll: async (info = {}) => {
        const types = info.windowTypes || ['normal', 'popup'];
        return clone(state.windows.filter((win) => types.includes(win.type)));
      },
      get: async (id) => {
        const win = findWindow(id);
        if (!win) {
          throw new Error('No such window');
        }
        return clone(win);
      },
      update: async (id, props) => {
        const win = findWindow(id);
        if (!win) {
          throw new Error('No such window');
        }
        if (props.focused) {
          for (const other of state.windows) {
            other.focused = false;
          }
          win.focused = true;
        }
        return clone(win);
      },
    },
    tabs: {
      query: async (query = {}) => clone(state.tabs.filter((tab) => {
        if (query.windowId !== undefined && tab.windowId !== query.windowId) {
          return false;
        }
        if (query.active !== undefined && tab.active !== query.active) {
          return false;
        }
        return true;
      })),
      get: async (id) => {
        const tab = findTab(id);
        if (!tab) {
          throw new Error('No such tab');
        }
        return clone(tab);
      },
      create: async (props) => {
        const tab = {
          id: Math.max(0, ...state.tabs.map((item) => item.id)) + 1,
          windowId: props.windowId,
          url: props.url || 'about:blank',
          title: '',
          active: false,
          status: 'complete',
        };
        state.tabs.push(tab);
        if (props.active) {
          activate(tab);
        }
        return clone(tab);
      },
      update: async (id, props) => {
        const tab = findTab(id);
        if (!tab) {
          throw new Error('No such tab');
        }
        if (props.url !== undefined) {
          tab.url = props.url;
          tab.status = 'loading';
        }
        if (props.active) {
          activate(tab);
        }
        return clone(tab);
      },
      remove: async (id) => {
        const index = state.tabs.findIndex((tab) => tab.id === id);
        if (index === -1) {
          throw new Error('No such tab');
        }
        state.tabs.splice(index, 1);
      },
      sendMessage: (tabID, message, options) => {
        const entry = { tabID, message: clone(message), options: clone(options) };
        state.sent.push(entry);
        if (!state.onSendMessage) {
          return Promise.resolve({ result: { text: 'ok' } });
        }
        return state.onSendMessage(entry, state);
      },
      captureVisibleTab: async (windowId, options) => {
        state.captures.push({ windowId, options: clone(options) });
        return state.captureResult;
      },
      onUpdated,
      onRemoved,
    },
    scripting: {
      executeScript: async (options) => {
        const entry = clone(options);
        state.injections.push(entry);
        if (state.onInject) {
          return state.onInject(entry, state);
        }
        return [];
      },
    },
    state,
    emitUpdated(tabID, changeInfo, tab) {
      onUpdated.emit(tabID, changeInfo, tab);
    },
    emitRemoved(tabID) {
      onRemoved.emit(tabID, { windowId: 1, isWindowClosing: false });
    },
  };
  return chrome;
}

function tab(id, url, extra = {}) {
  return {
    id,
    windowId: 1,
    url,
    title: `tab ${id}`,
    active: true,
    status: 'complete',
    ...extra,
  };
}

function context(connection = {}, signal, extra = {}) {
  return {
    id: 'command-1',
    deadlineMs: Date.now() + 5000,
    signal,
    connection,
    ...extra,
  };
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((resolvePromise, rejectPromise) => {
    resolve = resolvePromise;
    reject = rejectPromise;
  });
  return { promise, resolve, reject };
}

async function tick() {
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
}

function observe(promise) {
  let state = 'pending';
  promise.then(() => {
    state = 'resolved';
  }, () => {
    state = 'rejected';
  });
  return () => state;
}

async function snapshot(chrome, connection = {}, url = 'https://example.test/') {
  chrome.state.onSendMessage = () => Promise.resolve({
    result: {
      text: 'tree',
      snapshot_id: 'snap-1',
      url,
    },
  });
  return dispatch(chrome, 'snapshot', {}, context(connection));
}

test('manifest uses fixed identity, capture permission, and ordered http(s) content scripts', async () => {
  const manifest = JSON.parse(await readFile(new URL('./manifest.json', import.meta.url), 'utf8'));
  assert.equal(manifest.background.service_worker, 'worker.js');
  assert.equal(manifest.background.type, 'module');
  assert.equal(manifest.key.length > 100, true);
  const digest = createHash('sha256').update(Buffer.from(manifest.key, 'base64')).digest();
  const extensionID = [...digest.subarray(0, 16).toString('hex')]
    .map((digit) => String.fromCharCode(97 + parseInt(digit, 16)))
    .join('');
  assert.equal(extensionID, 'ffjknmdagadmjdipnkiijkgplmoianch');
  assert.deepEqual(manifest.host_permissions, ['<all_urls>']);
  assert.deepEqual([...manifest.permissions].sort(), ['nativeMessaging', 'scripting', 'tabs']);
  assert.deepEqual(manifest.content_scripts[0].js, ['snapshot.js', 'content.js']);
  assert.deepEqual(manifest.content_scripts[0].matches, ['http://*/*', 'https://*/*']);
  assert.equal(manifest.content_scripts[0].all_frames, false);
});

test('tabs returns a bounded model-readable inventory in text', async () => {
  const chrome = makeChrome({
    tabs: [
      tab(10, 'https://one.test/', { title: 'One', active: true }),
      tab(11, 'https://two.test/', { title: 'Two', active: false }),
    ],
  });
  const result = await dispatch(chrome, 'tabs', {}, context());
  assert.equal(Array.isArray(result.tabs), true);
  assert.match(result.text, /tab 10/);
  assert.match(result.text, /One/);
  assert.match(result.text, /https:\/\/one\.test\//);
  assert.match(result.text, /active/);
  assert.match(result.text, /tab 11/);
  assert.match(result.text, /https:\/\/two\.test\//);
});

test('tabs inventory truncates long lists with a marker', async () => {
  const tabs = [];
  for (let index = 0; index < 80; index += 1) {
    tabs.push(tab(100 + index, `https://example.test/${index}`, {
      title: `inventory ${index}`,
      active: index === 0,
    }));
  }
  const chrome = makeChrome({ tabs });
  const result = await dispatch(chrome, 'tabs', {}, context());
  assert.equal(result.tabs.length <= 50, true);
  assert.equal(result.text.length <= 12000, true);
  assert.match(result.text, /truncated/);
});

test('unknown methods and unexpected arguments are rejected', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  await assert.rejects(dispatch(chrome, 'eval', {}, context()), /Unknown browser command/);
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 's',
    ref: '@e1',
    key: 'Enter',
  }, context()), /Unknown argument/);
});

test('activate, close, and navigate reject non-http(s) source tabs with no effect', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'chrome://newtab/', { active: false })] });
  let dispatches = 0;
  const onDispatch = { markEffectDispatched: () => { dispatches += 1; } };
  let mutations = 0;
  const originalWindowUpdate = chrome.windows.update;
  const originalTabUpdate = chrome.tabs.update;
  const originalTabRemove = chrome.tabs.remove;
  chrome.windows.update = (...args) => { mutations += 1; return originalWindowUpdate(...args); };
  chrome.tabs.update = (...args) => { mutations += 1; return originalTabUpdate(...args); };
  chrome.tabs.remove = (...args) => { mutations += 1; return originalTabRemove(...args); };

  await assert.rejects(dispatch(chrome, 'activate', { tab_id: 10 }, context({}, undefined, onDispatch)), /Browser-internal/);
  await assert.rejects(dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://example.test/',
  }, context({}, undefined, onDispatch)), /Browser-internal/);
  await assert.rejects(dispatch(chrome, 'close', { tab_id: 10 }, context({}, undefined, onDispatch)), /Browser-internal/);
  assert.equal(mutations, 0);
  assert.equal(dispatches, 0);
  assert.equal(chrome.state.tabs.length, 1);
  assert.equal(chrome.state.tabs[0].url, 'chrome://newtab/');
  assert.equal(chrome.state.tabs[0].active, false);
});

test('activate, close, and navigate work on normal http(s) tabs', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/', { active: false })] });
  const activated = await dispatch(chrome, 'activate', { tab_id: 10 }, context());
  assert.equal(activated.tab_id, 10);
  assert.equal(chrome.state.tabs[0].active, true);

  const navigated = await dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, context());
  assert.equal(navigated.url, 'https://next.test/');
  assert.equal(chrome.state.tabs[0].url, 'https://next.test/');

  chrome.state.tabs[0].status = 'complete';
  const closed = await dispatch(chrome, 'close', { tab_id: 10 }, context());
  assert.equal(closed.tab_id, 10);
  assert.equal(chrome.state.tabs.length, 0);
});

test('open and navigate reject non-http(s) destination URLs', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  await assert.rejects(dispatch(chrome, 'open', { url: 'chrome://settings' }, context()), /http\(s\)/);
  await assert.rejects(dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'file:///etc/passwd',
  }, context()), /http\(s\)/);
});

test('open creates an active tab in the last focused normal window', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const result = await dispatch(chrome, 'open', { url: 'https://new.test/' }, context());
  assert.equal(result.window_id, 1);
  assert.equal(result.url, 'https://new.test/');
  const created = chrome.state.tabs.find((item) => item.id === result.tab_id);
  assert.equal(created.active, true);
});

test('snapshot forwards exact top-frame message and returns exact binding header and fields', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  const result = await snapshot(chrome, connection);
  assert.equal(result.snapshot_id, 'snap-1');
  assert.equal(result.tab_id, 10);
  assert.equal(result.url, 'https://example.test/');
  assert.equal(result.text.startsWith('Snapshot snap-1 in tab 10 at https://example.test/\n'), true);
  const sent = chrome.state.sent[0];
  assert.equal(sent.tabID, 10);
  assert.equal(sent.options.frameId, 0);
  assert.equal(sent.message.type, 'fazai');
  assert.equal(sent.message.method, 'snapshot');
  assert.deepEqual(sent.message.args, {});
  assert.equal(typeof sent.message.deadline_ms, 'number');
  assert.equal('connection' in sent.message, false);
});

test('snapshot rejects a mismatched content URL and does not commit the binding', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await assert.rejects(snapshot(chrome, connection, 'https://other.test/'), /URL/);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked' } });
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection)), /stale|unknown/);
});

test('snapshot rejects when the active tab changes before the read completes', async () => {
  const chrome = makeChrome({
    tabs: [
      tab(10, 'https://example.test/', { active: true }),
      tab(11, 'https://other.test/', { active: false }),
    ],
  });
  chrome.state.onSendMessage = () => {
    chrome.state.tabs[0].active = false;
    chrome.state.tabs[1].active = true;
    return Promise.resolve({
      result: {
        text: 'tree',
        snapshot_id: 'snap-1',
        url: 'https://example.test/',
      },
    });
  };
  await assert.rejects(dispatch(chrome, 'snapshot', {}, context()), /Active tab changed/);
});

test('ref actions use a committed snapshot and forward exact args', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked' } });
  const result = await dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection));
  assert.equal(result.text, 'clicked');
  const sent = chrome.state.sent.at(-1);
  assert.equal(sent.message.method, 'click');
  assert.deepEqual(sent.message.args, { snapshot_id: 'snap-1', ref: '@e1' });
});

test('empty fill text and select value are valid exact arguments', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'done' } });
  await dispatch(chrome, 'fill', {
    snapshot_id: 'snap-1',
    ref: '@e1',
    text: '',
  }, context(connection));
  await dispatch(chrome, 'select', {
    snapshot_id: 'snap-1',
    ref: '@e2',
    value: '',
  }, context(connection));
  assert.deepEqual(chrome.state.sent.at(-2).message.args.text, '');
  assert.deepEqual(chrome.state.sent.at(-1).message.args.value, '');
});

test('snapshots are scoped to the native connection object', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const firstConnection = {};
  await snapshot(chrome, firstConnection);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked' } });
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context({})), /stale|unknown/);
});

test('a newer snapshot supersedes the prior snapshot for that tab', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  chrome.state.onSendMessage = () => Promise.resolve({
    result: {
      text: 'new tree',
      snapshot_id: 'snap-2',
      url: 'https://example.test/',
    },
  });
  await dispatch(chrome, 'snapshot', {}, context(connection));
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked' } });
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection)), /newer|stale|unknown/);
});

test('ref action rejects after active tab or URL changes', async () => {
  const chrome = makeChrome({
    tabs: [
      tab(10, 'https://example.test/', { active: true }),
      tab(11, 'https://other.test/', { active: false }),
    ],
  });
  const connection = {};
  await snapshot(chrome, connection);
  chrome.state.tabs[0].active = false;
  chrome.state.tabs[1].active = true;
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked' } });
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection)), /stale|active/i);

  chrome.state.tabs[0].active = true;
  chrome.state.tabs[1].active = false;
  chrome.state.tabs[0].url = 'https://changed.test/';
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection)), /stale|URL/);
});

test('content cancellation awaits terminal settlement and reports an unknown outcome', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  const contentReply = deferred();
  let dispatches = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    return contentReply.promise;
  };
  const controller = new AbortController();
  const operation = dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection, controller.signal, {
    markEffectDispatched: () => { dispatches += 1; },
  }));
  const state = observe(operation);
  await tick();
  assert.equal(dispatches, 1);
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  const cancel = chrome.state.sent.find((entry) => entry.message.type === 'fazai-cancel');
  assert.equal(cancel.tabID, 10);
  assert.equal(cancel.options.frameId, 0);
  assert.equal(cancel.message.id, chrome.state.sent[0].message.id);
  contentReply.resolve({ result: { text: 'effect finished' } });
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
  assert.equal(dispatches, 1);
});

test('cancelled content effect with an error or failed reply reports an unknown outcome', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  const contentReply = deferred();
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    return contentReply.promise;
  };
  const controller = new AbortController();
  const operation = dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection, controller.signal));
  await tick();
  controller.abort();
  contentReply.resolve({ error: 'Canceled' });
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });

  const failed = deferred();
  let sends = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    sends += 1;
    return failed.promise;
  };
  const secondController = new AbortController();
  const second = dispatch(chrome, 'fill', {
    snapshot_id: 'snap-1',
    ref: '@e1',
    text: 'hello',
  }, {
    ...context(connection, secondController.signal),
    id: 'command-fill',
  });
  await tick();
  secondController.abort();
  failed.reject(new Error('The message port closed before a response was received.'));
  await assert.rejects(second, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
  assert.equal(sends, 1);
});

test('tab mutation awaits terminal settlement and reports unknown after cancellation', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://start.test/')] });
  let applyMutation;
  chrome.tabs.update = () => new Promise((resolve) => {
    applyMutation = () => {
      chrome.state.tabs[0].url = 'https://example.test/';
      resolve(clone(chrome.state.tabs[0]));
    };
  });
  const controller = new AbortController();
  let dispatches = 0;
  const operation = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://example.test/',
  }, context({}, controller.signal, {
    markEffectDispatched: () => { dispatches += 1; },
  }));
  const state = observe(operation);
  await tick();
  assert.equal(typeof applyMutation, 'function');
  assert.equal(dispatches, 1);
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  applyMutation();
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
  assert.equal(chrome.state.tabs[0].url, 'https://example.test/');
  assert.equal(dispatches, 1);
});

test('screenshot validates active tab before and after and returns png data', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const result = await dispatch(chrome, 'screenshot', {}, context());
  assert.equal(result.mimeType, 'image/png');
  assert.equal(result.data, 'iVBORw0KGgo=');
  assert.equal(result.tab_id, 10);
  assert.deepEqual(chrome.state.captures[0], { windowId: 1, options: { format: 'png' } });
});

test('screenshot rejects active tab changes and restricted pages', async () => {
  const chrome = makeChrome({
    tabs: [
      tab(10, 'https://example.test/', { active: true }),
      tab(11, 'https://other.test/', { active: false }),
    ],
  });
  chrome.tabs.captureVisibleTab = async () => {
    chrome.state.tabs[0].active = false;
    chrome.state.tabs[1].active = true;
    return 'data:image/png;base64,iVBORw0KGgo=';
  };
  await assert.rejects(dispatch(chrome, 'screenshot', {}, context()), /changed during screenshot/);

  const restricted = makeChrome({ tabs: [tab(10, 'chrome://newtab/')] });
  await assert.rejects(dispatch(restricted, 'screenshot', {}, context()), /Browser-internal/);
});

test('screenshot rejects invalid MIME and oversize data', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  chrome.state.captureResult = 'data:text/html;base64,PGh0bWw+';
  await assert.rejects(dispatch(chrome, 'screenshot', {}, context()), /invalid/);
  chrome.state.captureResult = `data:image/png;base64,${'A'.repeat(Math.ceil((5 * 1024 * 1024 + 1) / 3) * 4)}`;
  await assert.rejects(dispatch(chrome, 'screenshot', {}, context()), /too large/);
});

test('wait follows URL updates only when actual tab status is complete', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://start.test/', { active: false, status: 'loading' })],
  });
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://done.test/',
    timeout_ms: 1000,
  }, context());
  await tick();
  chrome.emitUpdated(10, { url: 'https://done.test/', status: 'loading' }, {
    ...chrome.state.tabs[0],
    url: 'https://done.test/',
    status: 'loading',
  });
  await tick();
  assert.equal(chrome.tabs.onUpdated.size(), 1);
  chrome.state.tabs[0].url = 'https://done.test/';
  chrome.state.tabs[0].status = 'complete';
  chrome.emitUpdated(10, { status: 'complete' }, clone(chrome.state.tabs[0]));
  const result = await operation;
  assert.equal(result.url, 'https://done.test/');
  assert.equal(chrome.tabs.onUpdated.size(), 0);
});

test('wait does not treat missing status as complete', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false, status: undefined })],
  });
  await assert.rejects(dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://example.test/',
    timeout_ms: 20,
  }, context()), /Timed out/);
});

test('selector wait forwards to content and rejects a page URL change afterwards', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false })],
  });
  chrome.state.onSendMessage = () => {
    chrome.state.tabs[0].url = 'https://changed.test/';
    return Promise.resolve({ result: { text: 'visible', url: 'https://example.test/' } });
  };
  await assert.rejects(dispatch(chrome, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 1000,
  }, context()), /URL changed/);
  const sent = chrome.state.sent[0];
  assert.equal(sent.message.method, 'wait');
  assert.equal(sent.message.args.selector, '#ready');
  assert.equal(sent.options.frameId, 0);
});

test('selector wait cancellation reaches the original tab and listeners are removed', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false, status: 'loading' })],
  });
  const controller = new AbortController();
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://example.test/',
    timeout_ms: 1000,
  }, context({}, controller.signal));
  await tick();
  assert.equal(chrome.tabs.onUpdated.size(), 1);
  controller.abort();
  await assert.rejects(operation, /Cancelled/);
  assert.equal(chrome.tabs.onUpdated.size(), 0);
});

test('wait rejects when the target tab is removed and cleans listeners', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false, status: 'loading' })],
  });
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://example.test/',
    timeout_ms: 1000,
  }, context());
  await tick();
  assert.equal(chrome.tabs.onRemoved.size(), 1);
  chrome.emitRemoved(10);
  await assert.rejects(operation, /closed|removed/);
  assert.equal(chrome.tabs.onUpdated.size(), 0);
  assert.equal(chrome.tabs.onRemoved.size(), 0);
});

test('text without a ref reads the active tab and text with a ref requires its pair', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  chrome.state.onSendMessage = () => Promise.resolve({
    result: { text: 'rendered text', url: 'https://example.test/' },
  });
  const result = await dispatch(chrome, 'text', {}, context());
  assert.equal(result.text, 'rendered text');
  assert.equal(chrome.state.sent[0].message.method, 'text');
  await assert.rejects(dispatch(chrome, 'text', { ref: '@e1' }, context()), /together/);
});

test('DOM forwarding rejects restricted pages before sending a message', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'chrome://newtab/')] });
  await assert.rejects(dispatch(chrome, 'text', {}, context()), /Browser-internal/);
  assert.equal(chrome.state.sent.length, 0);
});

test('strict argument validation rejects malformed requests', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  await assert.rejects(dispatch(chrome, 'tabs', { extra: true }, context()), /Unknown argument/);
  await assert.rejects(dispatch(chrome, 'activate', { tab_id: -1 }, context()), /Tab id/);
  await assert.rejects(dispatch(chrome, 'wait', { tab_id: 10 }, context()), /selector or url/);
  await assert.rejects(dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://example.test/',
    timeout_ms: 30001,
  }, context()), /timeout_ms/);
  await assert.rejects(dispatch(chrome, 'scroll', {
    snapshot_id: 's',
    ref: '@e1',
    direction: 'diagonal',
    pixels: 10,
  }, context()), /direction/);
  await assert.rejects(dispatch(chrome, 'press', {
    snapshot_id: 's',
    ref: '@e1',
    key: '',
  }, context()), /key is invalid/);
  await assert.rejects(dispatch(chrome, 'text', { snapshot_id: 's' }, context()), /together/);
  await assert.rejects(dispatch(chrome, 'open', {}, context()), /http/);
  await assert.rejects(dispatch(chrome, 'tabs', {}, {
    ...context(),
    signal: { addEventListener() {} },
  }), /signal is invalid/);
});

test('content replies drop unexpected fields and reject oversized text', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  chrome.state.onSendMessage = () => Promise.resolve({
    result: {
      text: 'tree',
      snapshot_id: 'snap-1',
      url: 'https://example.test/',
      extra: 'x'.repeat(100),
    },
  });
  const snap = await dispatch(chrome, 'snapshot', {}, context(connection));
  assert.equal('extra' in snap, false);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'clicked', extra: 'y' } });
  const clicked = await dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection));
  assert.deepEqual(clicked, { text: 'clicked' });
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'x'.repeat(32001) } });
  await assert.rejects(dispatch(chrome, 'text', {}, context(connection)), /text is invalid/);
});

test('content request IDs are namespaced per connection and cancel repeats the forwarded id', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const first = {};
  await snapshot(chrome, first);
  const snapshotMessage = chrome.state.sent.at(-1).message;
  assert.notEqual(snapshotMessage.id, 'command-1');
  assert.equal(snapshotMessage.id.endsWith('command-1'), true);
  assert.equal(snapshotMessage.id.length <= 128, true);
  const prefixA = snapshotMessage.id.slice(0, snapshotMessage.id.length - 'command-1'.length);
  assert.equal(prefixA.length >= 8, true);

  const reply = deferred();
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    return reply.promise;
  };
  const controller = new AbortController();
  const operation = dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, {
    ...context(first, controller.signal),
    id: 'command-2',
  });
  await tick();
  const forwarded = chrome.state.sent.at(-1);
  assert.equal(forwarded.message.id, `${prefixA}command-2`);
  controller.abort();
  await tick();
  const cancel = chrome.state.sent.find((entry) => entry.message.type === 'fazai-cancel');
  assert.equal(cancel.tabID, 10);
  assert.equal(cancel.message.id, forwarded.message.id);
  reply.resolve({ result: { text: 'clicked' } });
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
  assert.equal(
    chrome.state.sent.filter((entry) => entry.message.type === 'fazai-cancel').length,
    1,
  );

  const second = {};
  await snapshot(chrome, second);
  const other = chrome.state.sent.at(-1).message;
  const prefixB = other.id.slice(0, other.id.length - 'command-1'.length);
  assert.notEqual(prefixB, prefixA);
});

test('content request IDs over the 128 character bound are rejected before sending', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const longID = 'x'.repeat(128);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'rendered' } });
  await assert.rejects(dispatch(chrome, 'text', {}, {
    ...context({}),
    id: longID,
  }), /id/i);
  assert.equal(chrome.state.sent.length, 0);
  const shot = await dispatch(chrome, 'screenshot', {}, {
    ...context({}),
    id: longID,
  });
  assert.equal(shot.mimeType, 'image/png');
});

test('wait requires actual complete status rather than a changeInfo hint', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://start.test/', { active: false, status: 'loading' })],
  });
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://done.test/',
    timeout_ms: 1000,
  }, context());
  const state = observe(operation);
  await tick();
  chrome.emitUpdated(10, { url: 'https://done.test/', status: 'complete' }, {
    id: 10,
    windowId: 1,
    url: 'https://done.test/',
  });
  await tick();
  assert.equal(state(), 'pending');
  assert.equal(chrome.tabs.onUpdated.size(), 1);
  chrome.state.tabs[0].url = 'https://done.test/';
  chrome.state.tabs[0].status = 'complete';
  chrome.emitUpdated(10, { status: 'complete' }, clone(chrome.state.tabs[0]));
  const result = await operation;
  assert.equal(result.url, 'https://done.test/');
  assert.equal(chrome.tabs.onUpdated.size(), 0);
});

test('selector wait never cancels before the clock reaches the timeout', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const contentReply = deferred();
  const realNow = Date.now;
  let lag = 0;
  let deadline = 0;
  let canceledAt = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      canceledAt = Date.now();
      contentReply.resolve({ result: { text: 'visible' } });
      return Promise.resolve(undefined);
    }
    deadline = entry.message.deadline_ms;
    // From here the clock runs behind the timer, which therefore fires early.
    setTimeout(() => {
      lag = 20;
    }, 10);
    return contentReply.promise;
  };
  Date.now = () => realNow() - lag;
  try {
    await assert.rejects(dispatch(chrome, 'wait', {
      tab_id: 10,
      selector: '#ready',
      timeout_ms: 60,
    }, context()), /Timed out/);
    assert.ok(canceledAt >= deadline, `canceled ${deadline - canceledAt} ms early`);
  } finally {
    Date.now = realNow;
    contentReply.resolve(undefined);
  }
});

test('selector wait timeout cancels at the wait timeout and awaits the terminal reply', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  const contentReply = deferred();
  let cancelSeen;
  const sawCancel = new Promise((resolve) => {
    cancelSeen = resolve;
  });
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      cancelSeen(entry);
      return Promise.resolve(undefined);
    }
    return contentReply.promise;
  };
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 60,
  }, { ...context(connection), deadlineMs: Date.now() + 5000 });
  try {
    const state = observe(operation);
    let fallbackTimer;
    const fallback = new Promise((resolve) => {
      fallbackTimer = setTimeout(() => resolve(null), 1000);
    });
    const cancel = await Promise.race([sawCancel, fallback]);
    clearTimeout(fallbackTimer);
    assert.ok(cancel, 'expected a cancel at the wait timeout');
    assert.equal(cancel.tabID, 10);
    assert.equal(state(), 'pending');
    const sent = chrome.state.sent.find((entry) => entry.message.type === 'fazai');
    assert.equal(sent.message.args.timeout_ms > 0, true);
    contentReply.resolve({ result: { text: 'visible' } });
    await assert.rejects(operation, /Timed out/);
    assert.equal(
      chrome.state.sent.filter((entry) => entry.message.type === 'fazai-cancel').length,
      1,
    );
  } finally {
    contentReply.resolve({ result: { text: 'visible' } });
    await operation.catch(() => {});
  }
});

test('cancelled tab mutation awaits rejection and reports an unknown outcome', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let rejectMutation;
  chrome.tabs.update = () => new Promise((resolve, reject) => {
    rejectMutation = reject;
  });
  const controller = new AbortController();
  const operation = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, context({}, controller.signal));
  const state = observe(operation);
  await tick();
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  rejectMutation(new Error('boomed'));
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
});

test('cancellation after window focus prevents tab activation and reports an unknown outcome', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/', { active: false })] });
  let finishFocus;
  chrome.windows.update = () => new Promise((resolve) => {
    finishFocus = resolve;
  });
  let tabUpdates = 0;
  chrome.tabs.update = async () => {
    tabUpdates += 1;
  };
  const controller = new AbortController();
  let dispatches = 0;
  const operation = dispatch(chrome, 'activate', { tab_id: 10 }, context({}, controller.signal, {
    markEffectDispatched: () => { dispatches += 1; },
  }));
  const state = observe(operation);
  await tick();
  assert.equal(dispatches, 1);
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  finishFocus(clone(chrome.state.windows[0]));
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
  assert.equal(tabUpdates, 0);
  assert.equal(dispatches, 1);
});

test('text rejects content result URLs that do not match the captured tab', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  chrome.state.onSendMessage = () => Promise.resolve({
    result: { text: 'rendered', url: 'https://other.test/' },
  });
  await assert.rejects(dispatch(chrome, 'text', {}, context({})), /URL/);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'rendered' } });
  await assert.rejects(dispatch(chrome, 'text', {}, context({})), /URL/);
});

test('selector wait rejects content result URLs that do not match the captured tab', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  chrome.state.onSendMessage = () => Promise.resolve({
    result: { text: 'visible', url: 'https://other.test/' },
  });
  await assert.rejects(dispatch(chrome, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 1000,
  }, context({})), /URL/);
  chrome.state.onSendMessage = () => Promise.resolve({ result: { text: 'visible' } });
  await assert.rejects(dispatch(chrome, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 1000,
  }, context({})), /URL/);
});

test('wait normalizes user URLs and allows a URL wait from a loading chrome://newtab tab', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'chrome://newtab/', { active: false, status: 'loading' })],
  });
  const operation = dispatch(chrome, 'wait', {
    tab_id: 10,
    url: 'https://done.test',
    timeout_ms: 1000,
  }, context({}));
  const state = observe(operation);
  await tick();
  assert.equal(state(), 'pending');
  chrome.state.tabs[0].url = 'https://done.test/';
  chrome.state.tabs[0].status = 'complete';
  chrome.emitUpdated(10, { status: 'complete' }, clone(chrome.state.tabs[0]));
  const result = await operation;
  assert.equal(result.url, 'https://done.test/');

  const withSelector = makeChrome({
    tabs: [tab(10, 'chrome://newtab/', { active: false, status: 'loading' })],
  });
  withSelector.state.onSendMessage = () => Promise.resolve({
    result: { text: 'visible', url: 'https://done.test/' },
  });
  const selectorOperation = dispatch(withSelector, 'wait', {
    tab_id: 10,
    url: 'https://done.test',
    selector: '#ready',
    timeout_ms: 1000,
  }, context({}));
  await tick();
  withSelector.state.tabs[0].url = 'https://done.test/';
  withSelector.state.tabs[0].status = 'complete';
  withSelector.emitUpdated(10, { status: 'complete' }, clone(withSelector.state.tabs[0]));
  const selectorResult = await selectorOperation;
  assert.equal(selectorResult.url, 'https://done.test/');
  assert.equal(withSelector.state.sent[0].message.method, 'wait');
  assert.equal(withSelector.state.sent[0].message.args.selector, '#ready');

  const restricted = makeChrome({
    tabs: [tab(10, 'chrome://newtab/', { active: false, status: 'complete' })],
  });
  await assert.rejects(dispatch(restricted, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 1000,
  }, context({})), /Browser-internal/);
  assert.equal(restricted.state.sent.length, 0);
});

test('wait cleans up listeners when control cancels before event wait attaches handlers', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false, status: 'loading' })],
  });
  const controller = new AbortController();
  const originalAdd = chrome.tabs.onUpdated.addListener.bind(chrome.tabs.onUpdated);
  chrome.tabs.onUpdated.addListener = (fn) => {
    originalAdd(fn);
    controller.abort();
  };
  const unhandled = [];
  const onUnhandled = (reason) => {
    unhandled.push(reason);
  };
  process.on('unhandledRejection', onUnhandled);
  try {
    await assert.rejects(dispatch(chrome, 'wait', {
      tab_id: 10,
      url: 'https://example.test/',
      timeout_ms: 1000,
    }, context({}, controller.signal)), /Cancelled/);
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(unhandled.length, 0);
    assert.equal(chrome.tabs.onUpdated.size(), 0);
    assert.equal(chrome.tabs.onRemoved.size(), 0);
  } finally {
    process.off('unhandledRejection', onUnhandled);
  }
});

test('tabs inventory quotes titles safely and removes query, fragment, and credentials from URLs', async () => {
  const title = 'quote "and" backslash \\ tab';
  const url = 'https://user:secret@example.test/?q="quoted"&x=\\#frag';
  const chrome = makeChrome({
    tabs: [tab(10, url, { title, active: true })],
  });
  const result = await dispatch(chrome, 'tabs', {}, context({}));
  assert.equal(result.text.includes(`title=${JSON.stringify(title)}`), true);
  assert.equal(result.tabs[0].url, 'https://example.test/');
  assert.equal(result.text.includes('url="https://example.test/"'), true);
  assert.equal(result.text.includes('secret'), false);
  assert.equal(result.text.includes('quoted'), false);
  assert.equal(result.text.includes('frag'), false);
});

test('tabs inventory includes only valid normal window http(s) tabs and bounds the count', async () => {
  const tabs = [
    tab(10, 'https://user:secret@example.test/path?token=abc#frag', {
      title: 'Example page',
      active: true,
    }),
    tab(11, 'chrome://settings/', { active: false }),
    tab(12, 'file:///etc/passwd', { active: false }),
    tab(13, 'http://plain.test/a?q=1#hash', { active: false }),
    tab(14, 'https://popup.test/', { windowId: 2, active: true }),
    tab(15, 'not a url', { active: false }),
    { id: 16, url: 'https://invalid-id.test/', active: false },
    tab(17, 'https://example.test/b?x=1', { windowId: 1, active: false }),
  ];
  for (let index = 0; index < 60; index += 1) {
    tabs.push(tab(100 + index, `https://bulk.test/${index}?token=${index}#part`, { active: false }));
  }
  const chrome = makeChrome({
    tabs,
    windows: [
      { id: 1, type: 'normal', focused: true },
      { id: 2, type: 'popup', focused: false },
    ],
  });
  const result = await dispatch(chrome, 'tabs', {}, context({}));
  assert.equal(result.total, 63);
  assert.equal(result.tabs.length, 50);
  assert.deepEqual(
    result.tabs.slice(0, 3).map((item) => [item.tab_id, item.url]),
    [
      [10, 'https://example.test/path'],
      [13, 'http://plain.test/a'],
      [17, 'https://example.test/b'],
    ],
  );
  assert.equal(result.tabs[0].title, 'Example page');
  assert.equal(result.text.startsWith('63 tabs\n'), true);
  assert.equal(result.text.includes('tab 11 '), false);
  assert.equal(result.text.includes('tab 12 '), false);
  assert.equal(result.text.includes('tab 14 '), false);
  assert.equal(result.text.includes('tab 15 '), false);
  assert.equal(result.text.includes('tab 16 '), false);
  assert.equal(result.text.includes('secret'), false);
  assert.equal(result.text.includes('token'), false);
  assert.equal(result.text.includes('#frag'), false);
  assert.match(result.text, /truncated$/);
});

test('explicit tab operations revalidate URL and identity before dispatching effects', async () => {
  for (const operation of ['activate', 'close', 'navigate']) {
    const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
    const originalGet = chrome.tabs.get.bind(chrome.tabs);
    let gets = 0;
    chrome.tabs.get = async (id) => {
      gets += 1;
      const current = await originalGet(id);
      if (gets >= 2) {
        current.url = 'https://changed.test/';
      }
      return current;
    };
    let mutations = 0;
    let dispatches = 0;
    chrome.windows.update = async () => { mutations += 1; return clone(chrome.state.windows[0]); };
    chrome.tabs.update = async () => { mutations += 1; return clone(chrome.state.tabs[0]); };
    chrome.tabs.remove = async () => { mutations += 1; };
    const args = operation === 'navigate'
      ? { tab_id: 10, url: 'https://next.test/' }
      : { tab_id: 10 };
    await assert.rejects(dispatch(chrome, operation, args, context({}, undefined, {
      markEffectDispatched: () => { dispatches += 1; },
    })), /URL changed/);
    assert.equal(mutations, 0, operation);
    assert.equal(dispatches, 0, operation);
  }

  const moved = makeChrome({
    tabs: [tab(10, 'https://example.test/')],
    windows: [
      { id: 1, type: 'normal', focused: true },
      { id: 2, type: 'normal', focused: false },
    ],
  });
  const originalMovedGet = moved.tabs.get.bind(moved.tabs);
  let movedGets = 0;
  moved.tabs.get = async (id) => {
    movedGets += 1;
    const current = await originalMovedGet(id);
    if (movedGets >= 2) {
      current.windowId = 2;
    }
    return current;
  };
  let movedMutations = 0;
  let movedDispatches = 0;
  moved.tabs.remove = async () => { movedMutations += 1; };
  await assert.rejects(dispatch(moved, 'close', { tab_id: 10 }, context({}, undefined, {
    markEffectDispatched: () => { movedDispatches += 1; },
  })), /moved/);
  assert.equal(movedMutations, 0);
  assert.equal(movedDispatches, 0);
});

test('effect dispatch callback runs once immediately before each validated mutation', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/', { active: false })] });
  const events = [];
  const originalWindowUpdate = chrome.windows.update.bind(chrome.windows);
  const originalTabUpdate = chrome.tabs.update.bind(chrome.tabs);
  chrome.windows.update = async (...args) => {
    events.push('focus');
    return originalWindowUpdate(...args);
  };
  chrome.tabs.update = async (...args) => {
    events.push('activate');
    return originalTabUpdate(...args);
  };
  let dispatches = 0;
  const result = await dispatch(chrome, 'activate', { tab_id: 10 }, context({}, undefined, {
    markEffectDispatched: () => {
      dispatches += 1;
      events.push('dispatch');
    },
  }));
  assert.equal(result.tab_id, 10);
  assert.equal(dispatches, 1);
  assert.deepEqual(events, ['dispatch', 'focus', 'activate']);
});

test('pre-dispatch cancellation keeps Cancelled and never marks or invokes an effect', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const originalGet = chrome.tabs.get.bind(chrome.tabs);
  let release;
  let delayFirst = true;
  chrome.tabs.get = async (id) => {
    if (delayFirst) {
      delayFirst = false;
      await new Promise((resolve) => { release = resolve; });
    }
    return originalGet(id);
  };
  let updates = 0;
  let dispatches = 0;
  chrome.tabs.update = async () => { updates += 1; };
  const controller = new AbortController();
  const operation = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, context({}, controller.signal, {
    markEffectDispatched: () => { dispatches += 1; },
  }));
  const state = observe(operation);
  await tick();
  assert.equal(typeof release, 'function');
  controller.abort();
  release();
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, 'Cancelled');
    return true;
  });
  assert.equal(state(), 'rejected');
  assert.equal(updates, 0);
  assert.equal(dispatches, 0);
});

test('cancelled open and close effects await settlement and report unknown on failure', async () => {
  for (const operation of ['open', 'close']) {
    const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
    let rejectMutation;
    chrome.tabs.create = () => new Promise((resolve, reject) => { rejectMutation = reject; });
    chrome.tabs.remove = () => new Promise((resolve, reject) => { rejectMutation = reject; });
    const controller = new AbortController();
    let dispatches = 0;
    const args = operation === 'open' ? { url: 'https://new.test/' } : { tab_id: 10 };
    const pending = dispatch(chrome, operation, args, context({}, controller.signal, {
      markEffectDispatched: () => { dispatches += 1; },
    }));
    const state = observe(pending);
    await tick();
    assert.equal(typeof rejectMutation, 'function', operation);
    assert.equal(dispatches, 1, operation);
    controller.abort();
    await tick();
    assert.equal(state(), 'pending', operation);
    rejectMutation(new Error('failed'));
    await assert.rejects(pending, (error) => {
      assert.equal(error.message, UNKNOWN_OUTCOME);
      return true;
    });
  }
});

test('post-dispatch deadline reports unknown, never validated success or Deadline exceeded', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let resolveUpdate;
  chrome.tabs.update = () => new Promise((resolve) => { resolveUpdate = resolve; });
  const pending = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, {
    id: 'deadline-success',
    connection: {},
    deadlineMs: Date.now() + 40,
    markEffectDispatched: () => {},
  });
  const settled = observe(pending);
  await tick();
  assert.equal(typeof resolveUpdate, 'function');
  await new Promise((resolve) => setTimeout(resolve, 60));
  assert.equal(settled(), 'pending');
  resolveUpdate(clone(chrome.state.tabs[0]));
  await assert.rejects(pending, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });

  const failing = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let rejectUpdate;
  failing.tabs.update = () => new Promise((resolve, reject) => { rejectUpdate = reject; });
  const failed = dispatch(failing, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, {
    id: 'deadline-failure',
    connection: {},
    deadlineMs: Date.now() + 40,
    markEffectDispatched: () => {},
  });
  await tick();
  assert.equal(typeof rejectUpdate, 'function');
  await new Promise((resolve) => setTimeout(resolve, 60));
  rejectUpdate(new Error('failed'));
  await assert.rejects(failed, (error) => {
    assert.equal(error.message, UNKNOWN_OUTCOME);
    return true;
  });
});

test('snapshot injects top-frame isolated content scripts once on exact no-receiver and retries once', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let sends = 0;
  let dispatches = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    sends += 1;
    if (sends === 1) {
      return Promise.reject(new Error(NO_RECEIVER));
    }
    return Promise.resolve({
      result: { text: 'tree', snapshot_id: 'snap-1', url: 'https://example.test/' },
    });
  };
  const connection = {};
  const result = await dispatch(chrome, 'snapshot', {}, context(connection, undefined, {
    markEffectDispatched: () => { dispatches += 1; },
  }));
  assert.equal(result.snapshot_id, 'snap-1');
  assert.equal(result.text.startsWith('Snapshot snap-1 in tab 10 at https://example.test/\n'), true);
  assert.equal(sends, 2);
  assert.equal(dispatches, 0);
  assert.equal(chrome.state.injections.length, 1);
  assert.deepEqual(chrome.state.injections[0], {
    target: { tabId: 10, frameIds: [0] },
    files: ['snapshot.js', 'content.js'],
    world: 'ISOLATED',
  });
  const forwarded = chrome.state.sent.filter((entry) => entry.message.type === 'fazai');
  assert.equal(forwarded.length, 2);
  assert.equal(forwarded[0].message.id, forwarded[1].message.id);
  assert.equal(forwarded[0].options.frameId, 0);
  assert.equal(forwarded[1].options.frameId, 0);
});

test('text injects once on exact no-receiver and retries once', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let sends = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    sends += 1;
    if (sends === 1) {
      return Promise.reject(new Error(NO_RECEIVER));
    }
    return Promise.resolve({ result: { text: 'rendered', url: 'https://example.test/' } });
  };
  const result = await dispatch(chrome, 'text', {}, context({}));
  assert.equal(result.text, 'rendered');
  assert.equal(sends, 2);
  assert.equal(chrome.state.injections.length, 1);
  assert.deepEqual(chrome.state.injections[0], {
    target: { tabId: 10, frameIds: [0] },
    files: ['snapshot.js', 'content.js'],
    world: 'ISOLATED',
  });
});

test('selector wait probe injects once on exact no-receiver and retries once', async () => {
  const chrome = makeChrome({
    tabs: [tab(10, 'https://example.test/', { active: false })],
  });
  let sends = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    sends += 1;
    if (sends === 1) {
      return Promise.reject(new Error(NO_RECEIVER));
    }
    return Promise.resolve({ result: { text: 'visible', url: 'https://example.test/' } });
  };
  const result = await dispatch(chrome, 'wait', {
    tab_id: 10,
    selector: '#ready',
    timeout_ms: 1000,
  }, context({}));
  assert.match(result.text, /selector is visible/);
  assert.equal(sends, 2);
  assert.equal(chrome.state.injections.length, 1);
  assert.deepEqual(chrome.state.injections[0], {
    target: { tabId: 10, frameIds: [0] },
    files: ['snapshot.js', 'content.js'],
    world: 'ISOLATED',
  });
});

test('read-only retry is attempted once and injection failure does not retry', async () => {
  const repeated = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let repeatedSends = 0;
  repeated.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    repeatedSends += 1;
    return Promise.reject(new Error(NO_RECEIVER));
  };
  await assert.rejects(dispatch(repeated, 'snapshot', {}, context({})), /fresh snapshot/);
  assert.equal(repeatedSends, 2);
  assert.equal(repeated.state.injections.length, 1);

  const failedInject = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let failedSends = 0;
  failedInject.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    failedSends += 1;
    return Promise.reject(new Error(NO_RECEIVER));
  };
  failedInject.state.onInject = () => {
    throw new Error('Cannot access contents of url');
  };
  await assert.rejects(
    dispatch(failedInject, 'snapshot', {}, context({})),
    /injection failed/i,
  );
  assert.equal(failedSends, 1);
  assert.equal(failedInject.state.injections.length, 1);
});

test('other send errors, restricted tabs, and cancellation never inject or retry', async () => {
  for (const message of [
    'The message port closed before a response was received.',
    'Could not establish connection.',
    `${NO_RECEIVER} `,
  ]) {
    const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
    let sends = 0;
    chrome.state.onSendMessage = (entry) => {
      if (entry.message.type === 'fazai-cancel') {
        return Promise.resolve(undefined);
      }
      sends += 1;
      return Promise.reject(new Error(message));
    };
    await assert.rejects(dispatch(chrome, 'text', {}, context({})), /Content message failed/);
    assert.equal(sends, 1);
    assert.equal(chrome.state.injections.length, 0);
  }

  const restricted = makeChrome({ tabs: [tab(10, 'chrome://newtab/')] });
  await assert.rejects(dispatch(restricted, 'snapshot', {}, context({})), /Browser-internal/);
  assert.equal(restricted.state.sent.length, 0);
  assert.equal(restricted.state.injections.length, 0);

  const cancelled = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const reply = deferred();
  let cancelledSends = 0;
  cancelled.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    cancelledSends += 1;
    return reply.promise;
  };
  const controller = new AbortController();
  const operation = dispatch(cancelled, 'snapshot', {}, context({}, controller.signal));
  await tick();
  controller.abort();
  await tick();
  reply.reject(new Error(NO_RECEIVER));
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, 'Cancelled');
    return true;
  });
  assert.equal(cancelledSends, 1);
  assert.equal(cancelled.state.injections.length, 0);

  const duringInject = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let resolveInject;
  duringInject.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    return Promise.reject(new Error(NO_RECEIVER));
  };
  duringInject.state.onInject = () => new Promise((resolve) => { resolveInject = resolve; });
  const injectController = new AbortController();
  const injecting = dispatch(duringInject, 'snapshot', {}, context({}, injectController.signal));
  const injectingState = observe(injecting);
  await tick();
  assert.equal(duringInject.state.injections.length, 1);
  assert.equal(typeof resolveInject, 'function');
  injectController.abort();
  resolveInject([]);
  await assert.rejects(injecting, (error) => {
    assert.equal(error.message, 'Cancelled');
    return true;
  });
  assert.equal(injectingState(), 'rejected');
  assert.equal(
    duringInject.state.sent.filter((entry) => entry.message.type === 'fazai').length,
    1,
  );
});

test('injection revalidates tab identity, URL, and active state before and after executeScript', async () => {
  const before = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let beforeSends = 0;
  before.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    beforeSends += 1;
    before.state.tabs[0].url = 'https://changed.test/';
    return Promise.reject(new Error(NO_RECEIVER));
  };
  await assert.rejects(
    dispatch(before, 'snapshot', {}, context({})),
    /URL changed|Active tab/,
  );
  assert.equal(beforeSends, 1);
  assert.equal(before.state.injections.length, 0);

  const afterUrl = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let afterUrlSends = 0;
  afterUrl.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    afterUrlSends += 1;
    return Promise.reject(new Error(NO_RECEIVER));
  };
  afterUrl.state.onInject = () => {
    afterUrl.state.tabs[0].url = 'https://changed.test/';
    return Promise.resolve([]);
  };
  await assert.rejects(
    dispatch(afterUrl, 'text', {}, context({})),
    /URL changed|Active tab/,
  );
  assert.equal(afterUrlSends, 1);
  assert.equal(afterUrl.state.injections.length, 1);

  const afterActive = makeChrome({
    tabs: [
      tab(10, 'https://example.test/', { active: true }),
      tab(11, 'https://other.test/', { active: false }),
    ],
  });
  let afterActiveSends = 0;
  afterActive.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    afterActiveSends += 1;
    return Promise.reject(new Error(NO_RECEIVER));
  };
  afterActive.state.onInject = () => {
    afterActive.state.tabs[0].active = false;
    afterActive.state.tabs[1].active = true;
    return Promise.resolve([]);
  };
  await assert.rejects(
    dispatch(afterActive, 'text', {}, context({})),
    /Active tab changed/,
  );
  assert.equal(afterActiveSends, 1);
  assert.equal(afterActive.state.injections.length, 1);
});

test('effect commands never inject or retry after no-receiver or other send errors', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  const effects = [
    ['click', { snapshot_id: 'snap-1', ref: '@e1' }],
    ['fill', { snapshot_id: 'snap-1', ref: '@e1', text: 'value' }],
    ['select', { snapshot_id: 'snap-1', ref: '@e1', value: 'choice' }],
    ['press', { snapshot_id: 'snap-1', ref: '@e1', key: 'Enter' }],
    ['scroll', { snapshot_id: 'snap-1', ref: '@e1', direction: 'down', pixels: 20 }],
  ];
  for (const [method, args] of effects) {
    let sends = 0;
    let dispatches = 0;
    chrome.state.onSendMessage = (entry) => {
      if (entry.message.type === 'fazai-cancel') {
        return Promise.resolve(undefined);
      }
      sends += 1;
      return Promise.reject(new Error(NO_RECEIVER));
    };
    const forwardedBefore = chrome.state.sent.filter((entry) => entry.message.type === 'fazai').length;
    await assert.rejects(dispatch(chrome, method, args, {
      ...context(connection, undefined, {
        markEffectDispatched: () => { dispatches += 1; },
      }),
      id: `effect-${method}`,
    }), /fresh snapshot/);
    assert.equal(sends, 1, method);
    assert.equal(
      chrome.state.sent.filter((entry) => entry.message.type === 'fazai').length - forwardedBefore,
      1,
      method,
    );
    assert.equal(dispatches, 1, method);
    assert.equal(chrome.state.injections.length, 0, method);
  }

  let otherSends = 0;
  let otherDispatches = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    otherSends += 1;
    return Promise.reject(new Error('The message port closed before a response was received.'));
  };
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, {
    ...context(connection, undefined, {
      markEffectDispatched: () => { otherDispatches += 1; },
    }),
    id: 'effect-other-error',
  }), /Content message failed/);
  assert.equal(otherSends, 1);
  assert.equal(otherDispatches, 1);
  assert.equal(chrome.state.injections.length, 0);
});

test('read-only cancellation retains the original message even on a non-no-receiver send error', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const reply = deferred();
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    return reply.promise;
  };
  const controller = new AbortController();
  const operation = dispatch(chrome, 'text', {}, context({}, controller.signal));
  const state = observe(operation);
  await tick();
  controller.abort();
  reply.reject(new Error('The message port closed before a response was received.'));
  await assert.rejects(operation, (error) => {
    assert.equal(error.message, 'Cancelled');
    return true;
  });
  assert.equal(state(), 'rejected');
  assert.equal(chrome.state.injections.length, 0);
});

test('effect mark callback returning false refuses dispatch while undefined permits it', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  let mutations = 0;
  chrome.windows.update = async () => { mutations += 1; };
  chrome.tabs.update = async () => { mutations += 1; };
  chrome.tabs.remove = async () => { mutations += 1; };
  chrome.tabs.create = async () => { mutations += 1; };
  await assert.rejects(dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, context({}, undefined, { markEffectDispatched: () => false })), /stale/);
  assert.equal(mutations, 0);

  const contentChrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(contentChrome, connection);
  const sentBefore = contentChrome.state.sent.length;
  await assert.rejects(dispatch(contentChrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, {
    ...context(connection, undefined, { markEffectDispatched: () => false }),
    id: 'stale-content-mark',
  }), /stale/);
  assert.equal(contentChrome.state.sent.length, sentBefore);
  assert.equal(contentChrome.state.injections.length, 0);

  const undefinedMark = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const navigated = await dispatch(undefinedMark, 'navigate', {
    tab_id: 10,
    url: 'https://next.test/',
  }, context({}, undefined, { markEffectDispatched: undefined }));
  assert.equal(navigated.url, 'https://next.test/');
  assert.equal(undefinedMark.state.tabs[0].url, 'https://next.test/');
});

test('tab operations reject a mismatched tab id before any effect', async () => {
  for (const operation of ['activate', 'close', 'navigate']) {
    const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
    const originalGet = chrome.tabs.get.bind(chrome.tabs);
    chrome.tabs.get = async () => ({ ...(await originalGet(10)), id: 11 });
    let mutations = 0;
    let dispatches = 0;
    chrome.windows.update = async () => { mutations += 1; };
    chrome.tabs.update = async () => { mutations += 1; };
    chrome.tabs.remove = async () => { mutations += 1; };
    const args = operation === 'navigate'
      ? { tab_id: 10, url: 'https://next.test/' }
      : { tab_id: 10 };
    await assert.rejects(dispatch(chrome, operation, args, context({}, undefined, {
      markEffectDispatched: () => { dispatches += 1; },
    })), /unavailable/);
    assert.equal(mutations, 0, operation);
    assert.equal(dispatches, 0, operation);
  }
});

test('no-receiver effect returns fresh snapshot without injection; the next snapshot injects', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'https://example.test/')] });
  const connection = {};
  await snapshot(chrome, connection);
  let sends = 0;
  chrome.state.onSendMessage = (entry) => {
    if (entry.message.type === 'fazai-cancel') {
      return Promise.resolve(undefined);
    }
    sends += 1;
    if (sends <= 2) {
      return Promise.reject(new Error(NO_RECEIVER));
    }
    return Promise.resolve({
      result: { text: 'fresh tree', snapshot_id: 'snap-2', url: 'https://example.test/' },
    });
  };
  await assert.rejects(dispatch(chrome, 'click', {
    snapshot_id: 'snap-1',
    ref: '@e1',
  }, context(connection)), /fresh snapshot/);
  assert.equal(sends, 1);
  assert.equal(chrome.state.injections.length, 0);

  const fresh = await dispatch(chrome, 'snapshot', {}, context(connection));
  assert.equal(fresh.snapshot_id, 'snap-2');
  assert.equal(sends, 3);
  assert.equal(chrome.state.injections.length, 1);
  assert.deepEqual(chrome.state.injections[0], {
    target: { tabId: 10, frameIds: [0] },
    files: ['snapshot.js', 'content.js'],
    world: 'ISOLATED',
  });
});

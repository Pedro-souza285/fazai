import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { dispatch } from './commands.js';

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
    onSendMessage: null,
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

function context(connection = {}, signal) {
  return {
    id: 'command-1',
    deadlineMs: Date.now() + 5000,
    signal,
    connection,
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

test('activate, close, and navigate are browser-level operations on chrome://newtab', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'chrome://newtab/', { active: false })] });
  const activated = await dispatch(chrome, 'activate', { tab_id: 10 }, context());
  assert.equal(activated.tab_id, 10);
  assert.equal(chrome.state.tabs[0].active, true);

  const navigated = await dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://example.test/',
  }, context());
  assert.equal(navigated.url, 'https://example.test/');
  assert.equal(chrome.state.tabs[0].url, 'https://example.test/');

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

test('content cancellation uses original tab id, awaits terminal reply, then reports cancellation', async () => {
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
  const state = observe(operation);
  await tick();
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  const cancel = chrome.state.sent.find((entry) => entry.message.type === 'fazai-cancel');
  assert.equal(cancel.tabID, 10);
  assert.equal(cancel.options.frameId, 0);
  assert.equal(cancel.message.id, chrome.state.sent[0].message.id);
  contentReply.resolve({ result: { text: 'effect finished' } });
  await assert.rejects(operation, /Cancelled/);
});

test('tab mutation does not settle before the Chrome API mutation settles', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'chrome://newtab/')] });
  let applyMutation;
  chrome.tabs.update = () => new Promise((resolve) => {
    applyMutation = () => {
      chrome.state.tabs[0].url = 'https://example.test/';
      resolve(clone(chrome.state.tabs[0]));
    };
  });
  const controller = new AbortController();
  const operation = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://example.test/',
  }, context({}, controller.signal));
  const state = observe(operation);
  await tick();
  assert.equal(typeof applyMutation, 'function');
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  applyMutation();
  await assert.rejects(operation, /Cancelled/);
  assert.equal(chrome.state.tabs[0].url, 'https://example.test/');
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
  await assert.rejects(operation, /Cancelled/);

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

test('cancelled tab mutation reports cancellation only after the mutation rejects', async () => {
  const chrome = makeChrome({ tabs: [tab(10, 'chrome://newtab/')] });
  let rejectMutation;
  chrome.tabs.update = () => new Promise((resolve, reject) => {
    rejectMutation = reject;
  });
  const controller = new AbortController();
  const operation = dispatch(chrome, 'navigate', {
    tab_id: 10,
    url: 'https://example.test/',
  }, context({}, controller.signal));
  const state = observe(operation);
  await tick();
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  rejectMutation(new Error('boomed'));
  await assert.rejects(operation, /Cancelled/);
});

test('cancellation after window focus prevents tab activation', async () => {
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
  const operation = dispatch(chrome, 'activate', { tab_id: 10 }, context({}, controller.signal));
  const state = observe(operation);
  await tick();
  controller.abort();
  await tick();
  assert.equal(state(), 'pending');
  finishFocus(clone(chrome.state.windows[0]));
  await assert.rejects(operation, /Cancelled/);
  assert.equal(tabUpdates, 0);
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

test('tabs inventory quotes titles and URLs safely', async () => {
  const title = 'quote "and" backslash \\ tab';
  const url = 'https://example.test/?q="quoted"&x=\\';
  const chrome = makeChrome({
    tabs: [tab(10, url, { title, active: true })],
  });
  const result = await dispatch(chrome, 'tabs', {}, context({}));
  assert.equal(result.text.includes(`title=${JSON.stringify(title)}`), true);
  assert.equal(result.text.includes(`url=${JSON.stringify(url)}`), true);
});

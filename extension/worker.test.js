import assert from 'node:assert/strict';
import test from 'node:test';

import { createNativeTransport, HOST_NAME, METHODS, PROTOCOL_VERSION } from './worker-transport.js';

class FakeEvent {
  constructor() {
    this.listeners = new Set();
  }

  addListener(listener) {
    this.listeners.add(listener);
  }

  removeListener(listener) {
    this.listeners.delete(listener);
  }

  emit(...args) {
    for (const listener of [...this.listeners]) listener(...args);
  }
}

class FakePort {
  constructor() {
    this.onMessage = new FakeEvent();
    this.onDisconnect = new FakeEvent();
    this.posted = [];
    this.disconnects = 0;
    this.failPosts = false;
  }

  postMessage(message) {
    if (this.failPosts) throw new Error('post failed');
    this.posted.push(JSON.parse(JSON.stringify(message)));
  }

  disconnect() {
    this.disconnects += 1;
    this.onDisconnect.emit();
  }
}

class FakeChrome {
  constructor() {
    this.ports = [];
    this.hostNames = [];
    this.portHook = null;
    this.runtime = {
      id: 'test-extension',
      connectNative: (hostName) => {
        this.hostNames.push(hostName);
        const port = new FakePort();
        this.ports.push(port);
        this.portHook?.(port);
        return port;
      },
    };
  }
}

class Scheduler {
  constructor(start = 1_000_000) {
    this.current = start;
    this.nextId = 1;
    this.timers = new Map();
  }

  setTimeout(callback, delay) {
    const id = this.nextId;
    this.nextId += 1;
    this.timers.set(id, { callback, at: this.current + Math.max(0, delay) });
    return id;
  }

  clearTimeout(id) {
    this.timers.delete(id);
  }

  advance(milliseconds) {
    const end = this.current + milliseconds;
    for (;;) {
      let next = null;
      for (const [id, timer] of this.timers) {
        if (timer.at > end) continue;
        if (!next || timer.at < next.timer.at || (timer.at === next.timer.at && id < next.id)) {
          next = { id, timer };
        }
      }
      if (!next) break;
      this.timers.delete(next.id);
      this.current = next.timer.at;
      next.timer.callback();
    }
    this.current = end;
  }

  jumpWithoutTimers(milliseconds) {
    this.current += milliseconds;
  }
}

function installBrowserTimers(t, scheduler) {
  const previous = {
    setTimeout: globalThis.setTimeout,
    clearTimeout: globalThis.clearTimeout,
  };
  globalThis.setTimeout = function setTimeout(callback, delay) {
    if (this !== globalThis) throw new TypeError('Illegal invocation');
    return scheduler.setTimeout(callback, delay);
  };
  globalThis.clearTimeout = function clearTimeout(id) {
    if (this !== globalThis) throw new TypeError('Illegal invocation');
    return scheduler.clearTimeout(id);
  };
  t.after(() => {
    globalThis.setTimeout = previous.setTimeout;
    globalThis.clearTimeout = previous.clearTimeout;
  });
}

function makeRuntimeChrome() {
  const chrome = new FakeChrome();
  chrome.runtime.onStartup = new FakeEvent();
  chrome.runtime.onInstalled = new FakeEvent();
  return chrome;
}

function installGlobalChrome(t, chrome) {
  const hadChrome = Object.hasOwn(globalThis, 'chrome');
  const previous = globalThis.chrome;
  globalThis.chrome = chrome;
  t.after(() => {
    if (hadChrome) globalThis.chrome = previous;
    else delete globalThis.chrome;
  });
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

async function flush() {
  await new Promise((resolve) => setImmediate(resolve));
}

function makeHarness(options = {}) {
  const scheduler = new Scheduler();
  const chrome = new FakeChrome();
  const dispatch = options.dispatch ?? (async () => ({ text: 'ok' }));
  const transport = createNativeTransport({
    chrome,
    dispatch,
    now: () => scheduler.current,
    setTimeout: (callback, delay) => scheduler.setTimeout(callback, delay),
    clearTimeout: (id) => scheduler.clearTimeout(id),
    initialReconnectDelayMs: 100,
    maxReconnectDelayMs: 400,
    readyTimeoutMs: 300,
    ...options.transport,
  });
  return { scheduler, chrome, transport };
}

function readyLatestPort(transport, chrome) {
  const port = chrome.ports.at(-1);
  assert.ok(port);
  assert.deepEqual(port.posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(transport.ready, false);
  port.onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(transport.ready, true);
  return port;
}

function handshake(transport, chrome) {
  transport.start();
  return readyLatestPort(transport, chrome);
}

function callMessage(scheduler, id, method = 'snapshot', args = {}, deadlineOffset = 1_000) {
  return {
    type: 'call',
    id,
    method,
    args,
    deadline_ms: scheduler.current + deadlineOffset,
  };
}

function replies(port) {
  return port.posted.filter((message) => message.type === 'reply');
}

test('connects once, sends hello, and waits for ready', (t) => {
  const { chrome, transport } = makeHarness();
  t.after(() => transport.stop());

  transport.start();
  transport.start();
  assert.equal(chrome.ports.length, 1);
  assert.deepEqual(chrome.hostNames, [HOST_NAME]);

  const port = chrome.ports[0];
  assert.deepEqual(port.posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(transport.ready, false);

  port.onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(transport.ready, true);
  transport.start();
  assert.equal(chrome.ports.length, 1);
});

test('rejects a bad handshake and reconnects with capped exponential backoff', (t) => {
  const { chrome, scheduler, transport } = makeHarness();
  t.after(() => transport.stop());

  transport.start();
  chrome.ports[0].onMessage.emit({ type: 'ready', version: 2 });
  assert.equal(chrome.ports[0].disconnects, 1);
  assert.equal(transport.ready, false);

  scheduler.advance(99);
  assert.equal(chrome.ports.length, 1);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 2);

  chrome.ports[1].onDisconnect.emit();
  scheduler.advance(199);
  assert.equal(chrome.ports.length, 2);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 3);

  chrome.ports[2].onDisconnect.emit();
  scheduler.advance(399);
  assert.equal(chrome.ports.length, 3);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 4);

  chrome.ports[3].onDisconnect.emit();
  scheduler.advance(399);
  assert.equal(chrome.ports.length, 4);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 5);
});

test('ready timeout closes the port and retries once', (t) => {
  const { chrome, scheduler, transport } = makeHarness();
  t.after(() => transport.stop());

  transport.start();
  assert.equal(chrome.ports.length, 1);
  scheduler.advance(300);
  assert.equal(chrome.ports[0].disconnects, 1);
  assert.equal(chrome.ports.length, 1);
  scheduler.advance(100);
  assert.equal(chrome.ports.length, 2);
  assert.deepEqual(chrome.ports[1].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
});

test('partial listener registration is cleaned up before retry', (t) => {
  const { chrome, transport } = makeHarness();
  t.after(() => transport.stop());
  chrome.portHook = (port) => {
    port.onDisconnect.addListener = () => {
      throw new Error('registration failed');
    };
  };

  transport.start();
  const port = chrome.ports[0];
  assert.equal(port.disconnects, 1);
  assert.equal(port.onMessage.listeners.size, 0);
  assert.equal(port.onDisconnect.listeners.size, 0);
  assert.equal(transport.connection, null);
});

test('valid call reaches dispatch with ID, deadline, args, chrome, and signal', async (t) => {
  const calls = [];
  const dispatch = (chromeApi, method, args, context) => {
    calls.push({ chromeApi, method, args, context });
    return Promise.resolve({ text: 'done', value: 3 });
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  const message = callMessage(scheduler, 'call-1', 'snapshot', { deep: true });
  port.onMessage.emit(message);

  assert.equal(calls.length, 1);
  assert.equal(calls[0].chromeApi, chrome);
  assert.equal(calls[0].method, 'snapshot');
  assert.deepEqual(calls[0].args, { deep: true });
  assert.equal(calls[0].context.id, 'call-1');
  assert.equal(calls[0].context.deadlineMs, message.deadline_ms);
  assert.equal(calls[0].context.signal.aborted, false);

  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'call-1', result: { text: 'done', value: 3 } },
  ]);
  assert.equal(transport.pendingCount, 0);
  assert.equal(scheduler.timers.size, 0);
});

test('every method in the fixed allowlist is accepted', async (t) => {
  const seen = [];
  const dispatch = async (chromeApi, method) => {
    seen.push(method);
    return { text: method };
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  for (const method of METHODS) {
    port.onMessage.emit(callMessage(scheduler, `method-${method}`, method));
    await flush();
  }

  assert.deepEqual(seen, METHODS);
  assert.equal(replies(port).length, METHODS.length);
});

test('invalid calls are rejected before dispatch without dropping the connection', (t) => {
  const dispatch = async () => ({ text: 'must not run' });
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);
  const base = replies(port).length;

  const invalid = [
    { ...callMessage(scheduler, 'bad-method', 'exec'), error: 'Unknown browser method' },
    { ...callMessage(scheduler, 'bad-args', 'snapshot', []), error: 'Browser call arguments must be an object' },
    { ...callMessage(scheduler, 'bad-deadline', 'snapshot', {}, -1_000), error: 'Browser call deadline expired' },
    { ...callMessage(scheduler, 'far-deadline', 'snapshot', {}, 30_001), error: 'Browser call deadline is too far in the future' },
    { ...callMessage(scheduler, 'bad-envelope'), extra: true, error: 'Invalid browser call envelope' },
  ];

  for (const { error, ...message } of invalid) {
    port.onMessage.emit(message);
    const reply = replies(port).at(-1);
    assert.equal(reply.id, message.id);
    assert.equal(reply.error, error);
  }
  assert.equal(replies(port).length, base + invalid.length);
  assert.equal(transport.ready, true);
  assert.equal(port.disconnects, 0);
});

test('numeric, empty, non-printable, and overlong IDs are fatal protocol violations', (t) => {
  const badIds = [7, '', 'bad\nid', 'bad\tid', 'não-ascii', 'x'.repeat(65)];
  for (const badId of badIds) {
    const dispatch = async () => ({ text: 'must not run' });
    const { chrome, scheduler, transport } = makeHarness({ dispatch });
    t.after(() => transport.stop());
    const port = handshake(transport, chrome);

    port.onMessage.emit(callMessage(scheduler, badId));
    assert.equal(port.disconnects, 1, `ID ${JSON.stringify(badId)} must close the port`);
    assert.equal(replies(port).length, 0);
    assert.equal(transport.ready, false);
  }
});

test('cancel aborts immediately, sends no early reply, and converts late success to one error', async (t) => {
  const operation = deferred();
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'cancel-me'));
  assert.equal(signal.aborted, false);
  port.onMessage.emit({ type: 'cancel', id: 'cancel-me' });

  assert.equal(signal.aborted, true);
  assert.equal(replies(port).length, 0);
  assert.equal(transport.pendingCount, 1);

  operation.resolve({ text: 'late success' });
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'cancel-me', error: 'Browser request was canceled' },
  ]);
  assert.equal(transport.pendingCount, 0);
});

test('cancel terminal error wins over a later dispatch failure', async (t) => {
  const operation = deferred();
  const dispatch = () => operation.promise;
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'cancel-failure'));
  port.onMessage.emit({ type: 'cancel', id: 'cancel-failure' });
  assert.equal(replies(port).length, 0);

  operation.reject(new Error('internal failure'));
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'cancel-failure', error: 'Browser request was canceled' },
  ]);
});

test('cancel after a dispatched effect reports unknown outcome instead of late success', async (t) => {
  const operation = deferred();
  const effects = [];
  const markResults = [];
  let markEffectDispatched;
  const dispatch = (chromeApi, method, args, context) => {
    markEffectDispatched = context.markEffectDispatched;
    if (typeof markEffectDispatched === 'function') markResults.push(markEffectDispatched());
    effects.push(method);
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'cancel-effect', 'click', { snapshot_id: 'snap', ref: '@e1' }));
  assert.equal(typeof markEffectDispatched, 'function');
  assert.deepEqual(markResults, [true]);
  assert.deepEqual(effects, ['click']);
  port.onMessage.emit({ type: 'cancel', id: 'cancel-effect' });

  assert.equal(replies(port).length, 0);
  assert.equal(transport.pendingCount, 1);

  operation.resolve({ text: 'clicked' });
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'cancel-effect', error: 'Browser action outcome unknown; check before retrying' },
  ]);
  assert.equal(transport.pendingCount, 0);
});

test('deadline after a dispatched effect reports unknown outcome instead of the effect failure', async (t) => {
  const operation = deferred();
  const effects = [];
  const markResults = [];
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    if (typeof context.markEffectDispatched === 'function') markResults.push(context.markEffectDispatched());
    effects.push(method);
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'deadline-effect', 'fill', { snapshot_id: 'snap', ref: '@e1', text: 'x' }, 100));
  assert.deepEqual(markResults, [true]);
  scheduler.advance(100);
  assert.equal(signal.aborted, true);
  assert.deepEqual(effects, ['fill']);
  assert.equal(replies(port).length, 0);

  operation.reject(new Error('effect acknowledgment failed'));
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'deadline-effect', error: 'Browser action outcome unknown; check before retrying' },
  ]);
  assert.equal(transport.pendingCount, 0);
  assert.equal(scheduler.timers.size, 0);
});

test('effect marked after cancellation still reports unknown outcome', async (t) => {
  const operation = deferred();
  let markEffectDispatched;
  const dispatch = (chromeApi, method, args, context) => {
    markEffectDispatched = context.markEffectDispatched;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'cancel-before-effect', 'open', { url: 'https://example.test/' }));
  assert.equal(typeof markEffectDispatched, 'function');
  port.onMessage.emit({ type: 'cancel', id: 'cancel-before-effect' });
  assert.equal(markEffectDispatched(), true);

  operation.resolve({ text: 'opened' });
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'cancel-before-effect', error: 'Browser action outcome unknown; check before retrying' },
  ]);
});

test('stale effect callbacks cannot mark the current request', async (t) => {
  const first = deferred();
  const second = deferred();
  const markers = new Map();
  const dispatch = (chromeApi, method, args, context) => {
    markers.set(context.id, context.markEffectDispatched);
    return context.id === 'stale-first' ? first.promise : second.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'stale-first'));
  first.resolve({ text: 'first' });
  await flush();

  port.onMessage.emit(callMessage(scheduler, 'stale-second'));
  port.onMessage.emit({ type: 'cancel', id: 'stale-second' });
  const staleMarker = markers.get('stale-first');
  assert.equal(typeof staleMarker, 'function');
  assert.equal(staleMarker(), false);

  second.resolve({ text: 'second' });
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'stale-first', result: { text: 'first' } },
    { type: 'reply', id: 'stale-second', error: 'Browser request was canceled' },
  ]);
});

test('unknown and late cancels are ignored without disconnecting', async (t) => {
  const { chrome, scheduler, transport } = makeHarness();
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit({ type: 'cancel', id: 'unknown' });
  assert.equal(port.disconnects, 0);
  assert.equal(replies(port).length, 0);

  port.onMessage.emit(callMessage(scheduler, 'finished'));
  await flush();
  port.onMessage.emit({ type: 'cancel', id: 'finished' });
  await flush();

  assert.equal(port.disconnects, 0);
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'finished', result: { text: 'ok' } },
  ]);
});

test('deadline aborts without an early reply and late success becomes one error', async (t) => {
  const operation = deferred();
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'deadline', 'snapshot', {}, 100));
  scheduler.advance(99);
  assert.equal(signal.aborted, false);
  scheduler.advance(1);

  assert.equal(signal.aborted, true);
  assert.equal(replies(port).length, 0);
  assert.equal(transport.pendingCount, 1);

  operation.resolve({ text: 'late success' });
  await flush();
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'deadline', error: 'Browser request deadline expired' },
  ]);
  assert.equal(transport.pendingCount, 0);
  assert.equal(scheduler.timers.size, 0);
});

test('disconnect aborts pending work, suppresses late replies, removes listeners, and reconnects', async (t) => {
  const operation = deferred();
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  let lastErrorReads = 0;
  Object.defineProperty(chrome.runtime, 'lastError', {
    configurable: true,
    get() {
      lastErrorReads += 1;
      return undefined;
    },
  });
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'dropped'));
  port.onDisconnect.emit();
  assert.equal(lastErrorReads, 1);
  assert.equal(signal.aborted, true);
  assert.equal(transport.pendingCount, 0);
  assert.equal(port.onMessage.listeners.size, 0);
  assert.equal(port.onDisconnect.listeners.size, 0);

  operation.resolve({ text: 'late success' });
  await flush();
  assert.equal(replies(port).length, 0);

  scheduler.advance(100);
  assert.equal(chrome.ports.length, 2);
  const replacement = chrome.ports[1];
  assert.deepEqual(replacement.posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(transport.ready, false);
  replacement.onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(transport.ready, true);
});

test('stop aborts pending work and prevents reconnects or late replies', async (t) => {
  const operation = deferred();
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'stopped'));
  transport.stop();
  assert.equal(signal.aborted, true);
  assert.equal(port.disconnects, 1);

  scheduler.advance(1_000);
  assert.equal(chrome.ports.length, 1);
  operation.resolve({ text: 'late success' });
  await flush();
  assert.equal(replies(port).length, 0);
});

test('one in-flight dispatch is enforced and canceled work remains in flight until settlement', async (t) => {
  const first = deferred();
  const dispatched = [];
  const dispatch = (chromeApi, method, args, context) => {
    dispatched.push(context.id);
    if (context.id === 'first') return first.promise;
    return Promise.resolve({ text: context.id });
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'first'));
  port.onMessage.emit(callMessage(scheduler, 'second'));
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'second', error: 'Another browser request is already in flight' },
  ]);
  assert.deepEqual(dispatched, ['first']);

  port.onMessage.emit({ type: 'cancel', id: 'first' });
  port.onMessage.emit(callMessage(scheduler, 'third'));
  assert.equal(replies(port).at(-1).error, 'Another browser request is already in flight');
  assert.deepEqual(dispatched, ['first']);
  assert.equal(transport.pendingCount, 1);

  first.resolve({ text: 'first late success' });
  await flush();
  assert.equal(replies(port).at(-1).error, 'Browser request was canceled');

  port.onMessage.emit(callMessage(scheduler, 'fourth'));
  await flush();
  assert.deepEqual(dispatched, ['first', 'fourth']);
  assert.deepEqual(replies(port).at(-1), { type: 'reply', id: 'fourth', result: { text: 'fourth' } });
});

test('duplicate live IDs are a protocol failure and abort the original effect', async (t) => {
  const operation = deferred();
  let signal;
  const dispatch = (chromeApi, method, args, context) => {
    signal = context.signal;
    return operation.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'duplicate'));
  port.onMessage.emit(callMessage(scheduler, 'duplicate'));
  assert.equal(port.disconnects, 1);
  assert.equal(signal.aborted, true);

  operation.resolve({ text: 'late success' });
  await flush();
  assert.equal(replies(port).length, 0);
});

test('completed IDs cannot be replayed on the same connection', async (t) => {
  const dispatched = [];
  const dispatch = async (chromeApi, method, args, context) => {
    dispatched.push(context.id);
    return { text: 'done' };
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'replay-me'));
  await flush();
  port.onMessage.emit(callMessage(scheduler, 'replay-me'));

  assert.deepEqual(dispatched, ['replay-me']);
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'replay-me', result: { text: 'done' } },
    { type: 'reply', id: 'replay-me', error: 'Browser request ID was already used' },
  ]);
  assert.equal(port.disconnects, 0);
});

test('wall-clock deadline recheck converts late success and failure when the timer has not run', async (t) => {
  const success = deferred();
  const failure = deferred();
  const dispatch = (chromeApi, method, args, context) => {
    return context.id === 'timer-late-success' ? success.promise : failure.promise;
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'timer-late-success', 'snapshot', {}, 100));
  scheduler.jumpWithoutTimers(101);
  success.resolve({ text: 'too late' });
  await flush();

  port.onMessage.emit(callMessage(scheduler, 'timer-late-failure', 'snapshot', {}, 100));
  scheduler.jumpWithoutTimers(101);
  failure.reject(new Error('command failure'));
  await flush();

  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'timer-late-success', error: 'Browser request deadline expired' },
    { type: 'reply', id: 'timer-late-failure', error: 'Browser request deadline expired' },
  ]);
});

test('dispatch connection identity changes across native reconnect', async (t) => {
  const connections = [];
  const dispatch = async (chromeApi, method, args, context) => {
    connections.push(context.connection);
    return { text: 'done' };
  };
  const { chrome, scheduler, transport } = makeHarness({ dispatch });
  t.after(() => transport.stop());
  const firstPort = handshake(transport, chrome);

  firstPort.onMessage.emit(callMessage(scheduler, 'first-connection'));
  await flush();
  firstPort.onDisconnect.emit();
  scheduler.advance(100);
  const secondPort = readyLatestPort(transport, chrome);

  secondPort.onMessage.emit(callMessage(scheduler, 'second-connection'));
  await flush();

  assert.equal(connections.length, 2);
  assert.equal(typeof connections[0], 'object');
  assert.equal(typeof connections[1], 'object');
  assert.notEqual(connections[0], connections[1]);
});

test('invalid or oversized results become bounded error replies', async (t) => {
  const circular = { text: 'circular' };
  circular.self = circular;
  const dispatch = async (chromeApi, method, args, context) => {
    if (context.id === 'missing-text') return { value: 1 };
    if (context.id === 'circular') return circular;
    return { text: 'x'.repeat(500) };
  };
  const { chrome, scheduler, transport } = makeHarness({
    dispatch,
    transport: { maxReplyBytes: 200 },
  });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'missing-text'));
  await flush();
  assert.equal(replies(port).at(-1).error, 'Browser command result must contain text');

  port.onMessage.emit(callMessage(scheduler, 'circular'));
  await flush();
  assert.equal(replies(port).at(-1).error, 'Browser command result is not JSON serializable');

  port.onMessage.emit(callMessage(scheduler, 'oversized'));
  await flush();
  assert.equal(replies(port).at(-1).error, 'Browser command result is too large');
  for (const reply of replies(port)) {
    assert.ok(JSON.stringify(reply).length <= 200);
  }
});

test('oversized call envelopes are rejected before dispatch', (t) => {
  let dispatched = false;
  const dispatch = async () => {
    dispatched = true;
    return { text: 'must not run' };
  };
  const { chrome, scheduler, transport } = makeHarness({
    dispatch,
    transport: { maxCallBytes: 160 },
  });
  t.after(() => transport.stop());
  const port = handshake(transport, chrome);

  port.onMessage.emit(callMessage(scheduler, 'too-large', 'snapshot', { text: 'x'.repeat(200) }));
  assert.equal(dispatched, false);
  assert.deepEqual(replies(port), [
    { type: 'reply', id: 'too-large', error: 'Browser call is too large' },
  ]);
});

test('default timers bind native setTimeout and clearTimeout to globalThis', (t) => {
  const scheduler = new Scheduler();
  installBrowserTimers(t, scheduler);
  const chrome = new FakeChrome();
  const transport = createNativeTransport({
    chrome,
    dispatch: async () => ({ text: 'ok' }),
    now: () => scheduler.current,
    initialReconnectDelayMs: 100,
    readyTimeoutMs: 300,
  });
  t.after(() => transport.stop());

  transport.start();
  assert.equal(chrome.ports.length, 1);
  assert.deepEqual(chrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  chrome.ports[0].onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(transport.ready, true);
  assert.equal(scheduler.timers.size, 0);
  scheduler.advance(300);
  assert.equal(chrome.ports[0].disconnects, 0);

  chrome.ports[0].onDisconnect.emit();
  assert.equal(transport.ready, false);
  assert.equal(scheduler.timers.size, 1);
  scheduler.advance(99);
  assert.equal(chrome.ports.length, 1);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 2);
  assert.deepEqual(chrome.ports[1].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  transport.stop();
  assert.equal(chrome.ports[1].disconnects, 1);
  assert.equal(scheduler.timers.size, 0);
});

test('worker module registers lifecycle listeners synchronously and connects once', async (t) => {
  const scheduler = new Scheduler();
  installBrowserTimers(t, scheduler);
  const chrome = makeRuntimeChrome();
  installGlobalChrome(t, chrome);

  const workerModule = await import('./worker.js?case=top-level-lifecycle');

  assert.equal(chrome.runtime.onStartup.listeners.size, 1);
  assert.equal(chrome.runtime.onInstalled.listeners.size, 1);
  assert.equal(chrome.ports.length, 1);
  assert.deepEqual(chrome.hostNames, [HOST_NAME]);
  assert.deepEqual(chrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  const worker = workerModule.startWorker(chrome);
  t.after(() => worker.stop());
  assert.equal(chrome.ports.length, 1);
  assert.deepEqual(chrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);

  chrome.runtime.onInstalled.emit({ reason: 'install' });
  chrome.runtime.onStartup.emit();
  assert.equal(workerModule.startWorker(chrome), worker);
  assert.equal(chrome.ports.length, 1);
  assert.deepEqual(chrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  const port = chrome.ports[0];
  port.onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(worker.ready, true);
  assert.equal(scheduler.timers.size, 0);

  port.onDisconnect.emit();
  assert.equal(worker.ready, false);
  assert.equal(scheduler.timers.size, 1);
  scheduler.advance(249);
  assert.equal(chrome.ports.length, 1);
  scheduler.advance(1);
  assert.equal(chrome.ports.length, 2);
  assert.deepEqual(chrome.ports[1].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  chrome.ports[1].onMessage.emit({ type: 'ready', version: PROTOCOL_VERSION });
  assert.equal(worker.ready, true);
  assert.equal(scheduler.timers.size, 0);
});

test('fresh worker evaluation registers listeners and startup events wake one connection', async (t) => {
  const scheduler = new Scheduler();
  installBrowserTimers(t, scheduler);
  const firstChrome = makeRuntimeChrome();
  installGlobalChrome(t, firstChrome);

  const firstModule = await import('./worker.js?case=restart-first');
  assert.equal(firstChrome.runtime.onStartup.listeners.size, 1);
  assert.equal(firstChrome.runtime.onInstalled.listeners.size, 1);
  assert.equal(firstChrome.ports.length, 1);
  assert.deepEqual(firstChrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  const firstWorker = firstModule.startWorker(firstChrome);
  t.after(() => firstWorker.stop());
  assert.equal(firstChrome.ports.length, 1);
  firstWorker.stop();
  assert.equal(scheduler.timers.size, 0);

  const secondChrome = makeRuntimeChrome();
  globalThis.chrome = secondChrome;
  const secondModule = await import('./worker.js?case=restart-second');
  assert.equal(secondChrome.runtime.onStartup.listeners.size, 1);
  assert.equal(secondChrome.runtime.onInstalled.listeners.size, 1);
  assert.equal(secondChrome.ports.length, 1);
  assert.deepEqual(secondChrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  const secondWorker = secondModule.startWorker(secondChrome);
  t.after(() => secondWorker.stop());

  assert.notEqual(secondWorker, firstWorker);
  assert.equal(secondChrome.ports.length, 1);
  assert.deepEqual(secondChrome.ports[0].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);

  secondWorker.stop();
  assert.equal(secondChrome.ports[0].disconnects, 1);
  assert.equal(secondChrome.ports.length, 1);

  secondChrome.runtime.onStartup.emit();
  assert.equal(secondChrome.ports.length, 2);
  assert.deepEqual(secondChrome.ports[1].posted, [{ type: 'hello', version: PROTOCOL_VERSION }]);
  assert.equal(scheduler.timers.size, 1);

  secondChrome.runtime.onInstalled.emit({ reason: 'update' });
  assert.equal(secondChrome.ports.length, 2);
  assert.equal(scheduler.timers.size, 1);
});

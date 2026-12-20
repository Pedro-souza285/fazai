export const HOST_NAME = 'com.fazai.browser';
export const PROTOCOL_VERSION = 1;

export const METHODS = Object.freeze([
  'tabs',
  'activate',
  'open',
  'close',
  'navigate',
  'snapshot',
  'click',
  'fill',
  'select',
  'press',
  'scroll',
  'text',
  'screenshot',
  'wait',
]);

const METHOD_SET = new Set(METHODS);
const UNKNOWN_EFFECT_ERROR = 'Browser action outcome unknown; check before retrying';
const CALL_KEYS = Object.freeze(['type', 'id', 'method', 'args', 'deadline_ms']);
const CANCEL_KEYS = Object.freeze(['type', 'id']);
const READY_KEYS = Object.freeze(['type', 'version']);
const textEncoder = new TextEncoder();

function isObject(value) {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function hasExactKeys(value, keys) {
  if (!isObject(value)) return false;
  const actual = Object.keys(value);
  return actual.length === keys.length && keys.every((key) => Object.hasOwn(value, key));
}

function serializeJson(value) {
  let encoded;
  try {
    encoded = JSON.stringify(value);
  } catch {
    return null;
  }
  if (typeof encoded !== 'string') return null;
  return { bytes: textEncoder.encode(encoded).length };
}

function validId(id) {
  return typeof id === 'string' && /^[\x20-\x7e]{1,64}$/.test(id);
}

function errorText(error, fallback = 'Browser command failed') {
  const raw = typeof error === 'string' ? error : error instanceof Error ? error.message : fallback;
  const clean = raw.replace(/[\u0000-\u001f\u007f]/g, ' ').trim();
  const bounded = clean.length > 240 ? `${clean.slice(0, 239)}…` : clean;
  return bounded || fallback;
}

function validateReady(message) {
  return hasExactKeys(message, READY_KEYS) && message.type === 'ready' && message.version === PROTOCOL_VERSION;
}

function validateCall(message, nowMs, maxCallBytes, maxCommandDurationMs) {
  if (!hasExactKeys(message, CALL_KEYS)) return { error: 'Invalid browser call envelope' };
  if (!validId(message.id)) return { fatal: true };
  if (!METHOD_SET.has(message.method)) return { error: 'Unknown browser method' };
  if (!isObject(message.args)) return { error: 'Browser call arguments must be an object' };
  if (!Number.isSafeInteger(message.deadline_ms) || message.deadline_ms <= 0) {
    return { error: 'Browser call deadline is invalid' };
  }

  const serialized = serializeJson(message);
  if (serialized === null || serialized.bytes > maxCallBytes) return { error: 'Browser call is too large' };

  const remaining = message.deadline_ms - nowMs;
  if (remaining <= 0) return { error: 'Browser call deadline expired' };
  if (remaining > maxCommandDurationMs) return { error: 'Browser call deadline is too far in the future' };

  return {
    call: {
      id: message.id,
      method: message.method,
      args: message.args,
      deadlineMs: message.deadline_ms,
      remainingMs: remaining,
    },
  };
}

function validateCancel(message) {
  if (!hasExactKeys(message, CANCEL_KEYS)) return { fatal: true };
  if (!validId(message.id)) return { fatal: true };
  return { id: message.id };
}

function validateResult(result) {
  if (!isObject(result)) throw new Error('Browser command result must be an object');
  if (typeof result.text !== 'string') throw new Error('Browser command result must contain text');
  return result;
}

export class NativeTransport {
  constructor({
    chrome: chromeApi,
    dispatch,
    hostName = HOST_NAME,
    now = () => Date.now(),
    setTimeout: setTimeoutFn = globalThis.setTimeout.bind(globalThis),
    clearTimeout: clearTimeoutFn = globalThis.clearTimeout.bind(globalThis),
    initialReconnectDelayMs = 250,
    maxReconnectDelayMs = 5_000,
    readyTimeoutMs = 4_000,
    maxCallBytes = 1024 * 1024,
    maxReplyBytes = 8 * 1024 * 1024 - 4096,
    maxCommandDurationMs = 30_000,
    maxRememberedIds = 1024,
  }) {
    if (typeof chromeApi?.runtime?.connectNative !== 'function') {
      throw new TypeError('chrome.runtime.connectNative is required');
    }
    if (typeof dispatch !== 'function') throw new TypeError('dispatch is required');

    this.chrome = chromeApi;
    this.dispatch = dispatch;
    this.hostName = hostName;
    this.now = now;
    this.setTimeoutFn = setTimeoutFn;
    this.clearTimeoutFn = clearTimeoutFn;
    this.initialReconnectDelayMs = initialReconnectDelayMs;
    this.maxReconnectDelayMs = maxReconnectDelayMs;
    this.readyTimeoutMs = readyTimeoutMs;
    this.maxCallBytes = maxCallBytes;
    this.maxReplyBytes = maxReplyBytes;
    this.maxCommandDurationMs = maxCommandDurationMs;
    this.maxRememberedIds = maxRememberedIds;

    this.running = false;
    this.connection = null;
    this.pending = new Map();
    this.reconnectTimer = null;
    this.nextReconnectDelayMs = initialReconnectDelayMs;
  }

  start() {
    if (this.running) return;
    this.running = true;
    this.nextReconnectDelayMs = this.initialReconnectDelayMs;
    this.connect();
  }

  stop() {
    this.running = false;
    if (this.reconnectTimer !== null) {
      this.clearTimeoutFn(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.connection) {
      this.dropConnection(this.connection, {
        closePort: true,
        reason: 'Browser worker stopped',
        reconnect: false,
      });
    }
  }

  get ready() {
    return this.connection?.ready === true;
  }

  get pendingCount() {
    return this.pending.size;
  }

  connect() {
    if (!this.running || this.connection || this.reconnectTimer !== null) return;

    let port;
    try {
      port = this.chrome.runtime.connectNative(this.hostName);
    } catch {
      this.scheduleReconnect();
      return;
    }
    if (!port?.onMessage || !port?.onDisconnect || typeof port.postMessage !== 'function') {
      this.scheduleReconnect();
      return;
    }

    const connection = {
      port,
      ready: false,
      readyTimer: null,
      messageListener: null,
      disconnectListener: null,
      seenIds: new Set(),
      seenIdQueue: [],
    };
    connection.messageListener = (message) => this.onMessage(connection, message);
    connection.disconnectListener = () => {
      void this.chrome.runtime.lastError;
      this.dropConnection(connection, {
        closePort: false,
        reason: 'Browser native host disconnected',
        reconnect: true,
      });
    };
    this.connection = connection;

    try {
      port.onMessage.addListener(connection.messageListener);
      port.onDisconnect.addListener(connection.disconnectListener);
    } catch {
      this.dropConnection(connection, {
        closePort: true,
        reason: 'Browser native listener registration failed',
        reconnect: true,
      });
      return;
    }

    connection.readyTimer = this.setTimeoutFn(() => {
      this.protocolFailure(connection);
    }, this.readyTimeoutMs);

    if (!this.postMessage(connection, { type: 'hello', version: PROTOCOL_VERSION })) {
      this.protocolFailure(connection);
    }
  }

  scheduleReconnect() {
    if (!this.running || this.connection || this.reconnectTimer !== null) return;
    const delay = this.nextReconnectDelayMs;
    this.nextReconnectDelayMs = Math.min(this.maxReconnectDelayMs, Math.max(this.initialReconnectDelayMs, delay * 2));
    this.reconnectTimer = this.setTimeoutFn(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }

  dropConnection(connection, { closePort, reason, reconnect }) {
    if (connection !== this.connection) return;
    this.connection = null;

    if (connection.readyTimer !== null) {
      this.clearTimeoutFn(connection.readyTimer);
      connection.readyTimer = null;
    }
    try {
      connection.port.onMessage.removeListener?.(connection.messageListener);
      connection.port.onDisconnect.removeListener?.(connection.disconnectListener);
    } catch {
    }
    if (closePort && typeof connection.port.disconnect === 'function') {
      try {
        connection.port.disconnect();
      } catch {
      }
    }

    this.terminatePending(reason);
    if (reconnect) this.scheduleReconnect();
  }

  protocolFailure(connection) {
    this.dropConnection(connection, {
      closePort: true,
      reason: 'Browser native protocol failure',
      reconnect: true,
    });
  }

  terminatePending(reason) {
    for (const pending of [...this.pending.values()]) {
      if (pending.settled) continue;
      pending.settled = true;
      if (pending.timer !== null) this.clearTimeoutFn(pending.timer);
      this.pending.delete(pending.id);
      try {
        pending.controller.abort(new Error(reason));
      } catch {
      }
    }
  }

  onMessage(connection, message) {
    if (connection !== this.connection) return;

    if (!connection.ready) {
      if (validateReady(message)) {
        connection.ready = true;
        if (connection.readyTimer !== null) {
          this.clearTimeoutFn(connection.readyTimer);
          connection.readyTimer = null;
        }
        this.nextReconnectDelayMs = this.initialReconnectDelayMs;
      } else {
        this.protocolFailure(connection);
      }
      return;
    }

    if (!isObject(message) || typeof message.type !== 'string') {
      this.protocolFailure(connection);
      return;
    }

    if (message.type === 'call') {
      this.onCall(connection, message);
    } else if (message.type === 'cancel') {
      this.onCancel(connection, message);
    } else {
      this.protocolFailure(connection);
    }
  }

  onCall(connection, message) {
    const validated = validateCall(message, this.now(), this.maxCallBytes, this.maxCommandDurationMs);
    if (validated.fatal) {
      this.protocolFailure(connection);
      return;
    }
    if (validated.error) {
      if (validId(message.id)) this.rejectCall(connection, message.id, validated.error);
      else this.protocolFailure(connection);
      return;
    }

    const call = validated.call;
    if (this.pending.has(call.id)) {
      this.protocolFailure(connection);
      return;
    }
    if (connection.seenIds.has(call.id)) {
      this.rejectCall(connection, call.id, 'Browser request ID was already used');
      return;
    }
    if (this.pending.size > 0) {
      this.rejectCall(connection, call.id, 'Another browser request is already in flight');
      return;
    }

    const controller = new AbortController();
    const pending = {
      id: call.id,
      connection,
      controller,
      deadlineMs: call.deadlineMs,
      timer: null,
      settled: false,
      terminalError: null,
      effectDispatched: false,
    };
    pending.timer = this.setTimeoutFn(() => this.deadlineExceeded(pending), call.remainingMs);
    this.pending.set(call.id, pending);

    if (this.now() >= call.deadlineMs) {
      this.finishError(connection, pending, new Error('Browser request deadline expired'));
      return;
    }

    let outcome;
    try {
      outcome = this.dispatch(this.chrome, call.method, call.args, {
        id: call.id,
        deadlineMs: call.deadlineMs,
        signal: controller.signal,
        connection,
        markEffectDispatched: () => {
          if (!this.isCurrent(pending) || pending.settled) return false;
          pending.effectDispatched = true;
          return true;
        },
      });
    } catch (error) {
      this.finishError(connection, pending, error);
      return;
    }

    Promise.resolve(outcome).then(
      (result) => this.finishSuccess(connection, pending, result),
      (error) => this.finishError(connection, pending, error),
    );
  }

  onCancel(connection, message) {
    const cancel = validateCancel(message);
    if (cancel.fatal) {
      this.protocolFailure(connection);
      return;
    }

    const pending = this.pending.get(cancel.id);
    if (!pending || pending.connection !== connection || pending.settled) return;
    this.abortPending(pending, 'Browser request was canceled');
  }

  deadlineExceeded(pending) {
    if (!this.isCurrent(pending) || pending.settled) return;
    this.abortPending(pending, 'Browser request deadline expired');
  }

  abortPending(pending, message) {
    if (!this.isCurrent(pending) || pending.settled || pending.terminalError !== null) return;
    pending.terminalError = message;
    try {
      pending.controller.abort(new Error(message));
    } catch {
    }
  }

  recheckDeadline(pending) {
    if (pending.terminalError === null && this.now() >= pending.deadlineMs) {
      this.abortPending(pending, 'Browser request deadline expired');
    }
  }

  finishSuccess(connection, pending, result) {
    if (!this.isCurrent(pending) || pending.settled) return;
    this.recheckDeadline(pending);
    if (pending.terminalError !== null) {
      this.finishTerminalError(connection, pending);
      return;
    }

    let validated;
    try {
      validated = validateResult(result);
    } catch (error) {
      this.finishError(connection, pending, error);
      return;
    }
    if (!this.settlePending(pending)) return;
    this.sendReply(connection, { type: 'reply', id: pending.id, result: validated });
  }

  finishError(connection, pending, error) {
    if (!this.isCurrent(pending) || pending.settled) return;
    this.recheckDeadline(pending);
    if (pending.terminalError !== null) {
      this.finishTerminalError(connection, pending);
      return;
    }
    if (!this.settlePending(pending)) return;
    this.sendReply(connection, { type: 'reply', id: pending.id, error: errorText(error) });
  }

  finishTerminalError(connection, pending) {
    const message = pending.effectDispatched ? UNKNOWN_EFFECT_ERROR : pending.terminalError;
    if (!this.settlePending(pending)) return;
    this.sendReply(connection, { type: 'reply', id: pending.id, error: message });
  }

  isCurrent(pending) {
    return this.connection === pending.connection && this.pending.get(pending.id) === pending;
  }

  settlePending(pending) {
    if (pending.settled || this.pending.get(pending.id) !== pending) return false;
    pending.settled = true;
    if (pending.timer !== null) this.clearTimeoutFn(pending.timer);
    this.pending.delete(pending.id);
    return true;
  }

  rememberId(connection, id) {
    if (!validId(id) || connection.seenIds.has(id)) return;
    connection.seenIds.add(id);
    connection.seenIdQueue.push(id);
    if (connection.seenIdQueue.length > this.maxRememberedIds) {
      connection.seenIds.delete(connection.seenIdQueue.shift());
    }
  }

  rejectCall(connection, id, message) {
    this.sendReply(connection, { type: 'reply', id, error: message });
  }

  sendReply(connection, reply) {
    let outgoing = reply;
    const serialized = serializeJson(reply);
    if (serialized === null) {
      outgoing = { type: 'reply', id: reply.id, error: 'Browser command result is not JSON serializable' };
    } else if (serialized.bytes > this.maxReplyBytes) {
      outgoing = { type: 'reply', id: reply.id, error: 'Browser command result is too large' };
    }
    this.rememberId(connection, reply.id);
    if (!this.postMessage(connection, outgoing)) this.protocolFailure(connection);
  }

  postMessage(connection, message) {
    if (connection !== this.connection) return false;
    try {
      connection.port.postMessage(message);
      return true;
    } catch {
      return false;
    }
  }
}

export function createNativeTransport(options) {
  return new NativeTransport(options);
}

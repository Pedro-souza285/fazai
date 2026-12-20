const METHODS = new Set([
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

const CONTENT_METHODS = new Set(['snapshot', 'click', 'fill', 'select', 'press', 'scroll', 'text']);
const EFFECT_CONTENT_METHODS = new Set(['click', 'fill', 'select', 'press', 'scroll']);
const READ_ONLY_CONTENT_METHODS = new Set(['snapshot', 'text', 'wait']);
const INJECTED_CONTENT_FILES = Object.freeze(['snapshot.js', 'content.js']);
const NO_RECEIVER_MESSAGE = 'Could not establish connection. Receiving end does not exist.';
const UNKNOWN_EFFECT_MESSAGE = 'Browser action outcome unknown';
const MAX_SNAPSHOTS_PER_CONNECTION = 32;
const MAX_TEXT_CHARS = 32000;
const MAX_ERROR_CHARS = 240;
const MAX_URL_CHARS = 4096;
const MAX_SCREENSHOT_BYTES = 5 * 1024 * 1024;
const DEFAULT_DEADLINE_MS = 30000;
const MAX_WAIT_MS = 30000;
const MAX_INVENTORY_TABS = 50;
const MAX_INVENTORY_CHARS = 10000;
const MAX_CONTENT_REQUEST_ID = 128;

const connectionStates = new WeakMap();

class ControlError extends Error {
  constructor(message) {
    super(message);
    this.name = 'ControlError';
  }
}

export async function dispatch(chrome, method, args, context) {
  if (!chrome || typeof chrome !== 'object') {
    throw new Error('Chrome API object is required');
  }
  if (typeof method !== 'string' || !METHODS.has(method)) {
    throw new Error('Unknown browser command');
  }
  args = args === undefined ? {} : args;
  assertObject(args, 'arguments');
  const control = makeControl(context);

  switch (method) {
    case 'tabs':
      assertKeys(args, []);
      return listTabs(chrome, control);
    case 'activate':
      assertKeys(args, ['tab_id']);
      return activateTab(chrome, requiredTabID(args.tab_id), control);
    case 'open':
      assertKeys(args, ['url']);
      return openTab(chrome, requiredHTTPURL(args.url, 'url'), control);
    case 'close':
      assertKeys(args, ['tab_id']);
      return closeTab(chrome, requiredTabID(args.tab_id), control);
    case 'navigate':
      assertKeys(args, ['tab_id', 'url']);
      return navigateTab(chrome, requiredTabID(args.tab_id), requiredHTTPURL(args.url, 'url'), control);
    case 'screenshot':
      assertKeys(args, []);
      return screenshotTab(chrome, control);
    case 'wait':
      assertKeys(args, ['tab_id', 'selector', 'url', 'timeout_ms']);
      return waitForCommand(chrome, args, control);
    default:
      return contentCommand(chrome, method, args, control);
  }
}

function makeControl(context) {
  assertObject(context, 'dispatch context');
  if (typeof context.id !== 'string' || context.id.length === 0 || context.id.length > 128) {
    throw new Error('Command id is invalid');
  }
  if (!isWeakMapKey(context.connection)) {
    throw new Error('Native connection context is required');
  }
  const deadlineMs = context.deadlineMs === undefined
    ? Date.now() + DEFAULT_DEADLINE_MS
    : context.deadlineMs;
  if (!Number.isFinite(deadlineMs) || deadlineMs <= 0) {
    throw new Error('Command deadline is invalid');
  }
  const signal = context.signal;
  if (signal !== undefined && (
    signal === null
    || typeof signal.addEventListener !== 'function'
    || typeof signal.removeEventListener !== 'function'
  )) {
    throw new Error('Command signal is invalid');
  }
  const markEffectDispatched = context.markEffectDispatched;
  if (markEffectDispatched !== undefined && typeof markEffectDispatched !== 'function') {
    throw new Error('Command effect callback is invalid');
  }
  const control = {
    id: context.id,
    connection: context.connection,
    deadlineMs,
    signal,
    timeoutAt: Number.POSITIVE_INFINITY,
    effectDispatched: false,
    markEffectDispatched,
    injectionAttempted: false,
  };
  checkControl(control);
  return control;
}

function isWeakMapKey(value) {
  return value !== null && (typeof value === 'object' || typeof value === 'function');
}

function controlWithTimeout(control, timeoutMs) {
  return {
    ...control,
    timeoutAt: Math.min(control.timeoutAt, Date.now() + timeoutMs),
  };
}

function controlErrorFor(reason) {
  if (reason === 'cancelled') {
    return new ControlError('Cancelled');
  }
  if (reason === 'timeout') {
    return new ControlError('Timed out');
  }
  return new ControlError('Deadline exceeded');
}

function stopReason(control) {
  if (control.signal && control.signal.aborted) {
    return 'cancelled';
  }
  const now = Date.now();
  if (now >= control.timeoutAt) {
    return 'timeout';
  }
  if (now >= control.deadlineMs) {
    return 'deadline';
  }
  return null;
}

function checkControl(control) {
  const reason = stopReason(control);
  if (reason) {
    throw controlErrorFor(reason);
  }
}

function unknownEffectError() {
  return new ControlError(UNKNOWN_EFFECT_MESSAGE);
}

function markEffectDispatched(control) {
  if (control.effectDispatched) {
    return;
  }
  if (control.markEffectDispatched) {
    control.markEffectDispatched();
  }
  control.effectDispatched = true;
}

function remainingMs(control) {
  return Math.max(0, Math.min(control.deadlineMs, control.timeoutAt) - Date.now());
}

async function chromeCall(control, description, thunk, effect = false) {
  if (effect) {
    if (control.effectDispatched && stopReason(control)) {
      throw unknownEffectError();
    }
    checkControl(control);
    markEffectDispatched(control);
  } else {
    checkControl(control);
  }
  let value;
  try {
    value = await thunk();
  } catch (error) {
    if (effect) {
      if (stopReason(control)) {
        throw unknownEffectError();
      }
      throw new Error(`${description} failed: ${conciseError(error)}`);
    }
    const reason = stopReason(control);
    if (reason) {
      throw controlErrorFor(reason);
    }
    throw new Error(`${description} failed: ${conciseError(error)}`);
  }
  if (effect) {
    return value;
  }
  checkControl(control);
  return value;
}

async function awaitAfterEffect(promise, control) {
  try {
    return await promise;
  } catch (error) {
    if (control.effectDispatched && (error instanceof ControlError || stopReason(control))) {
      throw unknownEffectError();
    }
    throw error;
  }
}

function raceControl(promise, control) {
  return new Promise((resolve, reject) => {
    let settled = false;
    let timer;
    let abortAttached = false;
    const cleanup = () => {
      if (timer !== undefined) {
        clearTimeout(timer);
      }
      if (abortAttached) {
        control.signal.removeEventListener('abort', onAbort);
      }
    };
    const finish = (complete, value) => {
      if (settled) {
        return;
      }
      settled = true;
      cleanup();
      complete(value);
    };
    const fail = (reason) => finish(reject, controlErrorFor(reason));
    const onAbort = () => fail('cancelled');
    Promise.resolve(promise).then(
      (value) => finish(resolve, value),
      (error) => finish(reject, error),
    );
    const reason = stopReason(control);
    if (reason) {
      fail(reason);
      return;
    }
    if (control.signal) {
      control.signal.addEventListener('abort', onAbort, { once: true });
      abortAttached = true;
    }
    const endAt = Math.min(control.deadlineMs, control.timeoutAt);
    const delay = Math.max(0, Math.min(endAt - Date.now(), 2147483647));
    timer = setTimeout(() => {
      fail(control.timeoutAt <= control.deadlineMs ? 'timeout' : 'deadline');
    }, delay);
    if (timer && typeof timer === 'object' && typeof timer.unref === 'function') {
      timer.unref();
    }
  });
}

function conciseError(error) {
  let text = error instanceof Error ? error.message : String(error);
  text = text.replace(/[\u0000-\u001f\u007f]+/g, ' ').replace(/\s+/g, ' ').trim();
  if (text.length > MAX_ERROR_CHARS) {
    text = `${text.slice(0, MAX_ERROR_CHARS - 1)}…`;
  }
  return text || 'unknown error';
}

function assertObject(value, name) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error(`Command ${name} must be an object`);
  }
}

function assertKeys(args, allowed) {
  const allowedKeys = new Set(allowed);
  for (const key of Object.keys(args)) {
    if (!allowedKeys.has(key)) {
      throw new Error(`Unknown argument ${JSON.stringify(key)}`);
    }
  }
}

function requiredTabID(value) {
  if (!Number.isSafeInteger(value) || value < 0) {
    throw new Error('Tab id must be a non-negative integer');
  }
  return value;
}

function requiredHTTPURL(value, name) {
  if (typeof value !== 'string' || value.length === 0 || value.length > MAX_URL_CHARS || value !== value.trim()) {
    throw new Error(`${name} must be an http(s) URL`);
  }
  let parsed;
  try {
    parsed = new URL(value);
  } catch {
    throw new Error(`${name} must be an http(s) URL`);
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    throw new Error(`${name} must be an http(s) URL`);
  }
  return parsed.href;
}

function isHTTPTarget(url) {
  if (typeof url !== 'string' || url.length > MAX_URL_CHARS) {
    return false;
  }
  try {
    const parsed = new URL(url);
    return parsed.protocol === 'http:' || parsed.protocol === 'https:';
  } catch {
    return false;
  }
}

function sanitizedListedURL(url) {
  if (typeof url !== 'string' || url.length > MAX_URL_CHARS) {
    return null;
  }
  let parsed;
  try {
    parsed = new URL(url);
  } catch {
    return null;
  }
  if ((parsed.protocol !== 'http:' && parsed.protocol !== 'https:') || !parsed.host) {
    return null;
  }
  parsed.username = '';
  parsed.password = '';
  parsed.search = '';
  parsed.hash = '';
  return parsed.href;
}

function stringArg(value, name, maxChars, allowEmpty = false) {
  if (typeof value !== 'string' || value.length > maxChars || (!allowEmpty && value.length === 0)) {
    throw new Error(`${name} is invalid`);
  }
  return value;
}

function validTab(tab) {
  return tab && Number.isSafeInteger(tab.id) && tab.id >= 0 && Number.isSafeInteger(tab.windowId) && tab.windowId >= 0;
}

function requireHTTPPage(tab) {
  if (!isHTTPTarget(tab.url)) {
    throw new Error('Browser-internal pages are not supported');
  }
}

async function resolveLastNormalWindow(chrome, control) {
  const win = await chromeCall(
    control,
    'Chrome window lookup',
    () => chrome.windows.getLastFocused({ windowTypes: ['normal'] }),
  );
  if (!win || !Number.isSafeInteger(win.id) || win.id < 0 || win.type !== 'normal') {
    throw new Error('No normal browser window is available');
  }
  return win;
}

async function resolveActiveTab(chrome, control) {
  const win = await resolveLastNormalWindow(chrome, control);
  const tabs = await chromeCall(
    control,
    'Chrome tab lookup',
    () => chrome.tabs.query({ windowId: win.id, active: true }),
  );
  const tab = Array.isArray(tabs) ? tabs.find(validTab) : undefined;
  if (!tab || tab.windowId !== win.id) {
    throw new Error('No active tab is available in the normal window');
  }
  return tab;
}

async function resolveTab(chrome, tabID, control) {
  const tab = await chromeCall(control, 'Chrome tab lookup', () => chrome.tabs.get(tabID));
  if (!validTab(tab)) {
    throw new Error('Target tab is unavailable');
  }
  const win = await chromeCall(control, 'Chrome window lookup', () => chrome.windows.get(tab.windowId));
  if (!win || win.type !== 'normal' || win.id !== tab.windowId) {
    throw new Error('Target tab is not in a normal window');
  }
  return tab;
}

async function requireActiveTarget(chrome, expected, control) {
  const current = await resolveActiveTab(chrome, control);
  if (current.id !== expected.id || current.windowId !== expected.windowId) {
    throw new Error('Active tab changed before the command');
  }
  if (current.url !== expected.url) {
    throw new Error('Active tab URL changed before the command');
  }
  return current;
}

async function requireSameTab(chrome, expected, control) {
  const current = await resolveTab(chrome, expected.id, control);
  if (current.windowId !== expected.windowId) {
    throw new Error('Target tab moved before the command');
  }
  if (current.url !== expected.url) {
    throw new Error('Target tab URL changed before the command');
  }
  return current;
}

function cleanListText(value, maxChars) {
  if (typeof value !== 'string') {
    return '';
  }
  const cleaned = value.replace(/[\u0000-\u001f\u007f]+/g, ' ').replace(/\s+/g, ' ').trim();
  return cleaned.length > maxChars ? `${cleaned.slice(0, maxChars - 1)}…` : cleaned;
}

async function listTabs(chrome, control) {
  const windows = await chromeCall(
    control,
    'Chrome window lookup',
    () => chrome.windows.getAll({ windowTypes: ['normal'] }),
  );
  const normalWindowIDs = new Set((Array.isArray(windows) ? windows : [])
    .filter((win) => win && win.type === 'normal' && Number.isSafeInteger(win.id) && win.id >= 0)
    .map((win) => win.id));
  const tabs = await chromeCall(control, 'Chrome tab list', () => chrome.tabs.query({}));
  const shown = [];
  const lines = [''];
  let total = 0;
  for (const tab of Array.isArray(tabs) ? tabs : []) {
    if (!validTab(tab) || !normalWindowIDs.has(tab.windowId)) {
      continue;
    }
    const url = sanitizedListedURL(tab.url);
    if (url === null) {
      continue;
    }
    total += 1;
    if (shown.length >= MAX_INVENTORY_TABS) {
      continue;
    }
    const item = {
      tab_id: tab.id,
      window_id: tab.windowId,
      title: cleanListText(tab.title, 300),
      url: cleanListText(url, 1000),
      active: tab.active === true,
    };
    shown.push(item);
    lines.push(`tab ${item.tab_id} window ${item.window_id} active=${item.active} title=${JSON.stringify(item.title)} url=${JSON.stringify(item.url)}`);
  }
  lines[0] = `${total} ${total === 1 ? 'tab' : 'tabs'}`;
  let text = lines.join('\n');
  let truncated = total > shown.length;
  if (text.length > MAX_INVENTORY_CHARS) {
    text = text.slice(0, MAX_INVENTORY_CHARS - 12).replace(/\n[^\n]*$/, '');
    truncated = true;
  }
  if (truncated) {
    text += '\n… truncated';
  }
  return {
    text,
    tabs: shown,
    total,
  };
}

async function activateTab(chrome, tabID, control) {
  const tab = await resolveTab(chrome, tabID, control);
  requireHTTPPage(tab);
  await requireSameTab(chrome, tab, control);
  await chromeCall(
    control,
    'Chrome window activation',
    () => chrome.windows.update(tab.windowId, { focused: true }),
    true,
  );
  if (stopReason(control)) {
    throw unknownEffectError();
  }
  await awaitAfterEffect(requireSameTab(chrome, tab, control), control);
  if (stopReason(control)) {
    throw unknownEffectError();
  }
  const updated = await chromeCall(
    control,
    'Chrome tab activation',
    () => chrome.tabs.update(tabID, { active: true }),
    true,
  );
  if (stopReason(control)) {
    if (validTab(updated) && updated.id === tabID && updated.windowId === tab.windowId && updated.active === true) {
      return { text: `Activated tab ${tabID}`, tab_id: tabID, window_id: tab.windowId };
    }
    throw unknownEffectError();
  }
  let current;
  try {
    current = await resolveTab(chrome, tabID, control);
  } catch (error) {
    if (control.effectDispatched && (error instanceof ControlError || stopReason(control))) {
      throw unknownEffectError();
    }
    throw error;
  }
  if (!current.active) {
    if (control.effectDispatched && stopReason(control)) {
      throw unknownEffectError();
    }
    throw new Error('Target tab did not become active');
  }
  return { text: `Activated tab ${tabID}`, tab_id: tabID, window_id: tab.windowId };
}

async function openTab(chrome, url, control) {
  const win = await resolveLastNormalWindow(chrome, control);
  const tab = await chromeCall(
    control,
    'Chrome tab open',
    () => chrome.tabs.create({ windowId: win.id, url, active: true }),
    true,
  );
  if (!validTab(tab)) {
    if (stopReason(control)) {
      throw unknownEffectError();
    }
    throw new Error('Chrome did not return the opened tab');
  }
  return {
    text: `Opened tab ${tab.id}`,
    tab_id: tab.id,
    window_id: tab.windowId,
    url,
  };
}

async function closeTab(chrome, tabID, control) {
  const tab = await resolveTab(chrome, tabID, control);
  requireHTTPPage(tab);
  await requireSameTab(chrome, tab, control);
  await chromeCall(control, 'Chrome tab close', () => chrome.tabs.remove(tabID), true);
  return { text: `Closed tab ${tabID}`, tab_id: tabID };
}

async function navigateTab(chrome, tabID, url, control) {
  const tab = await resolveTab(chrome, tabID, control);
  requireHTTPPage(tab);
  await requireSameTab(chrome, tab, control);
  await chromeCall(control, 'Chrome tab navigation', () => chrome.tabs.update(tabID, { url }), true);
  return { text: `Navigated tab ${tabID}`, tab_id: tabID, url };
}

function randomContentPrefix() {
  const bytes = new Uint8Array(8);
  globalThis.crypto.getRandomValues(bytes);
  let hex = '';
  for (const byte of bytes) {
    hex += byte.toString(16).padStart(2, '0');
  }
  return `fz${hex}`;
}

function connectionState(connection) {
  let state = connectionStates.get(connection);
  if (!state) {
    state = {
      prefix: randomContentPrefix(),
      snapshots: new Map(),
      latestByTab: new Map(),
    };
    connectionStates.set(connection, state);
  }
  return state;
}

function contentRequestID(connection, nativeID) {
  const requestID = `${connectionState(connection).prefix}${nativeID}`;
  if (requestID.length > MAX_CONTENT_REQUEST_ID) {
    throw new Error('Command id is too long for content commands');
  }
  return requestID;
}

function rememberSnapshot(connection, snapshotID, tab) {
  const state = connectionState(connection);
  const priorID = state.latestByTab.get(tab.id);
  if (priorID && priorID !== snapshotID) {
    state.snapshots.delete(priorID);
  }
  state.snapshots.set(snapshotID, {
    tabId: tab.id,
    windowId: tab.windowId,
    url: tab.url,
  });
  state.latestByTab.set(tab.id, snapshotID);
  while (state.snapshots.size > MAX_SNAPSHOTS_PER_CONNECTION) {
    const oldest = state.snapshots.keys().next().value;
    state.snapshots.delete(oldest);
    for (const [tabID, latestID] of state.latestByTab) {
      if (latestID === oldest) {
        state.latestByTab.delete(tabID);
        break;
      }
    }
  }
}

function requireSnapshotBinding(connection, snapshotID, tab) {
  const state = connectionState(connection);
  const binding = state.snapshots.get(snapshotID);
  if (!binding) {
    throw new Error('Snapshot is stale or unknown');
  }
  if (binding.tabId !== tab.id || binding.windowId !== tab.windowId || binding.url !== tab.url) {
    throw new Error('Snapshot is stale for the active tab or URL');
  }
  if (state.latestByTab.get(tab.id) !== snapshotID) {
    throw new Error('A newer snapshot is required');
  }
}

function validateRef(value) {
  if (typeof value !== 'string' || !/^@e[1-9][0-9]*$/.test(value) || value.length > 32) {
    throw new Error('ref is invalid');
  }
  return value;
}

function validateSnapshotID(value) {
  if (typeof value !== 'string' || value.length === 0 || value.length > 128 || /[\u0000-\u001f\u007f]/.test(value)) {
    throw new Error('snapshot_id is invalid');
  }
  return value;
}

async function contentCommand(chrome, method, args, control) {
  if (!CONTENT_METHODS.has(method)) {
    throw new Error('Unknown browser command');
  }
  const normalized = validateContentArgs(method, args);
  const tab = await resolveActiveTab(chrome, control);
  requireHTTPPage(tab);
  if (normalized.snapshot_id) {
    requireSnapshotBinding(control.connection, normalized.snapshot_id, tab);
  }
  return forwardContent(chrome, tab, method, normalized, control, true);
}

function validateContentArgs(method, args) {
  switch (method) {
    case 'snapshot':
      assertKeys(args, []);
      return {};
    case 'click':
      assertKeys(args, ['snapshot_id', 'ref']);
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
      };
    case 'press':
      assertKeys(args, ['snapshot_id', 'ref', 'key']);
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
        key: stringArg(args.key, 'key', 64),
      };
    case 'fill':
      assertKeys(args, ['snapshot_id', 'ref', 'text']);
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
        text: stringArg(args.text, 'text', 10000, true),
      };
    case 'select':
      assertKeys(args, ['snapshot_id', 'ref', 'value']);
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
        value: stringArg(args.value, 'value', 1000, true),
      };
    case 'scroll':
      assertKeys(args, ['snapshot_id', 'ref', 'direction', 'pixels']);
      if (!['up', 'down', 'left', 'right'].includes(args.direction)) {
        throw new Error('direction is invalid');
      }
      if (!Number.isSafeInteger(args.pixels) || args.pixels < 1 || args.pixels > 10000) {
        throw new Error('pixels is invalid');
      }
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
        direction: args.direction,
        pixels: args.pixels,
      };
    case 'text':
      assertKeys(args, ['snapshot_id', 'ref']);
      if (args.snapshot_id === undefined && args.ref === undefined) {
        return {};
      }
      if (args.snapshot_id === undefined || args.ref === undefined) {
        throw new Error('snapshot_id and ref must be provided together');
      }
      return {
        snapshot_id: validateSnapshotID(args.snapshot_id),
        ref: validateRef(args.ref),
      };
    default:
      throw new Error('Unknown browser command');
  }
}

function isNoReceiverError(error) {
  if (error instanceof Error) {
    return error.message === NO_RECEIVER_MESSAGE;
  }
  if (typeof error === 'string') {
    return error === NO_RECEIVER_MESSAGE;
  }
  return Boolean(error) && typeof error === 'object' && error.message === NO_RECEIVER_MESSAGE;
}

function contentMessageFailure(error, requestFreshSnapshot) {
  const suffix = requestFreshSnapshot ? '; request a fresh snapshot' : '';
  return new Error(`Content message failed: ${conciseError(error)}${suffix}`);
}

async function revalidateContentTarget(chrome, tab, requireActive, control) {
  if (requireActive) {
    await requireActiveTarget(chrome, tab, control);
  } else {
    await requireSameTab(chrome, tab, control);
  }
}

async function injectContentScripts(chrome, tab, requireActive, control) {
  await revalidateContentTarget(chrome, tab, requireActive, control);
  checkControl(control);
  if (!chrome.scripting || typeof chrome.scripting.executeScript !== 'function') {
    throw new Error('Chrome content script injection is unavailable; request a fresh snapshot');
  }
  control.injectionAttempted = true;
  try {
    await chromeCall(
      control,
      'Chrome content script injection',
      () => chrome.scripting.executeScript({
        target: { tabId: tab.id, frameIds: [0] },
        files: [...INJECTED_CONTENT_FILES],
      }),
    );
  } catch (error) {
    if (error instanceof ControlError) {
      throw error;
    }
    throw new Error(`${conciseError(error)}; request a fresh snapshot`);
  }
  checkControl(control);
  await revalidateContentTarget(chrome, tab, requireActive, control);
  checkControl(control);
}

async function attemptContentSend(chrome, tab, message, control, requestID) {
  let sendPromise;
  try {
    sendPromise = chrome.tabs.sendMessage(tab.id, message, { frameId: 0 });
  } catch (error) {
    return { ok: false, error };
  }
  try {
    const response = await awaitTerminalContentReply(chrome, tab.id, sendPromise, control, requestID);
    return { ok: true, response };
  } catch (error) {
    return { ok: false, error };
  }
}

async function forwardContent(chrome, tab, method, args, control, requireActive) {
  const requestID = contentRequestID(control.connection, control.id);
  await revalidateContentTarget(chrome, tab, requireActive, control);
  const message = {
    type: 'fazai',
    id: requestID,
    method,
    args,
    deadline_ms: Math.min(control.deadlineMs, control.timeoutAt),
  };
  checkControl(control);
  const isEffect = EFFECT_CONTENT_METHODS.has(method);
  let outcome;
  if (isEffect) {
    markEffectDispatched(control);
    outcome = await attemptContentSend(chrome, tab, message, control, requestID);
  } else {
    let attempts = 0;
    for (;;) {
      if (attempts > 0) {
        checkControl(control);
      }
      outcome = await attemptContentSend(chrome, tab, message, control, requestID);
      attempts += 1;
      if (outcome.ok) {
        break;
      }
      if (isNoReceiverError(outcome.error)
          && READ_ONLY_CONTENT_METHODS.has(method)
          && !control.injectionAttempted) {
        const reason = stopReason(control);
        if (reason) {
          throw controlErrorFor(reason);
        }
        await injectContentScripts(chrome, tab, requireActive, control);
        continue;
      }
      break;
    }
  }
  if (isEffect) {
    if (!outcome.ok) {
      if (stopReason(control)) {
        throw unknownEffectError();
      }
      throw contentMessageFailure(outcome.error, isNoReceiverError(outcome.error));
    }
    let result;
    try {
      result = validateContentReply(outcome.response, method);
    } catch (error) {
      if (stopReason(control)) {
        throw unknownEffectError();
      }
      throw error;
    }
    return result;
  }
  if (!outcome.ok) {
    const reason = stopReason(control);
    if (reason && isNoReceiverError(outcome.error)) {
      throw controlErrorFor(reason);
    }
    throw contentMessageFailure(outcome.error, isNoReceiverError(outcome.error));
  }
  checkControl(control);
  const result = validateContentReply(outcome.response, method);
  if (method === 'snapshot') {
    if (result.url !== tab.url) {
      throw new Error('Snapshot URL does not match the active tab');
    }
    await requireActiveTarget(chrome, tab, control);
    const header = `Snapshot ${result.snapshot_id} in tab ${tab.id} at ${tab.url}`;
    result.text = `${header}\n${result.text}`;
    result.tab_id = tab.id;
    rememberSnapshot(control.connection, result.snapshot_id, tab);
  } else if (method === 'text') {
    if (result.url !== tab.url) {
      throw new Error('Text URL does not match the active tab');
    }
    await requireActiveTarget(chrome, tab, control);
  } else if (method === 'wait') {
    if (result.url !== tab.url) {
      throw new Error('Wait URL changed during the command');
    }
  }
  return result;
}

function sendContentCancel(chrome, tabID, id) {
  try {
    const cancel = chrome.tabs.sendMessage(tabID, { type: 'fazai-cancel', id }, { frameId: 0 });
    if (cancel && typeof cancel.catch === 'function') {
      cancel.catch(() => {});
    }
  } catch {
  }
}

function awaitTerminalContentReply(chrome, tabID, sendPromise, control, requestID) {
  return new Promise((resolve, reject) => {
    let cancelSent = false;
    const requestCancel = () => {
      if (!cancelSent) {
        cancelSent = true;
        sendContentCancel(chrome, tabID, requestID);
      }
    };
    const cleanup = () => {
      clearTimeout(deadlineTimer);
      if (control.signal) {
        control.signal.removeEventListener('abort', requestCancel);
      }
    };
    if (control.signal) {
      if (control.signal.aborted) {
        requestCancel();
      } else {
        control.signal.addEventListener('abort', requestCancel, { once: true });
      }
    }
    const endAt = Math.min(control.deadlineMs, control.timeoutAt);
    const deadlineTimer = setTimeout(
      requestCancel,
      Math.max(0, Math.min(endAt - Date.now(), 2147483647)),
    );
    if (deadlineTimer && typeof deadlineTimer === 'object' && typeof deadlineTimer.unref === 'function') {
      deadlineTimer.unref();
    }
    Promise.resolve(sendPromise).then(
      (response) => {
        cleanup();
        resolve(response);
      },
      (error) => {
        cleanup();
        reject(error);
      },
    );
  });
}

function validateContentReply(response, method) {
  assertObject(response, 'content reply');
  const hasError = typeof response.error === 'string' && response.error.length > 0;
  if (hasError && response.result !== undefined) {
    throw new Error('Content reply is malformed');
  }
  if (hasError) {
    throw new Error(`Content ${method} failed: ${conciseError(response.error)}`);
  }
  if (response.error !== undefined) {
    throw new Error('Content reply is malformed');
  }
  assertObject(response.result, 'content result');
  const text = response.result.text;
  if (typeof text !== 'string' || text.length > MAX_TEXT_CHARS) {
    throw new Error('Content result text is invalid');
  }
  if (method === 'snapshot') {
    const snapshotID = validateSnapshotID(response.result.snapshot_id);
    const url = response.result.url;
    if (typeof url !== 'string' || url.length > MAX_URL_CHARS) {
      throw new Error('Snapshot result URL is invalid');
    }
    return { text, snapshot_id: snapshotID, url };
  }
  if (method === 'text' || method === 'wait') {
    const url = response.result.url;
    if (typeof url !== 'string' || url.length === 0 || url.length > MAX_URL_CHARS) {
      throw new Error(`${method === 'text' ? 'Text' : 'Wait'} result URL is invalid`);
    }
    return { text, url };
  }
  return { text };
}

function parseScreenshotDataURL(dataURL) {
  if (typeof dataURL !== 'string' || dataURL.length > 8 * 1024 * 1024) {
    throw new Error('Screenshot data is invalid');
  }
  const match = /^data:(image\/(?:png|jpeg));base64,([A-Za-z0-9+/]*={0,2})$/.exec(dataURL);
  if (!match || match[2].length === 0 || match[2].length % 4 !== 0) {
    throw new Error('Screenshot data is invalid');
  }
  const padding = match[2].endsWith('==') ? 2 : match[2].endsWith('=') ? 1 : 0;
  const bytes = (match[2].length / 4) * 3 - padding;
  if (bytes <= 0 || bytes > MAX_SCREENSHOT_BYTES) {
    throw new Error('Screenshot is too large');
  }
  return { data: match[2], mimeType: match[1] };
}

async function screenshotTab(chrome, control) {
  const before = await resolveActiveTab(chrome, control);
  requireHTTPPage(before);
  await requireActiveTarget(chrome, before, control);
  const dataURL = await chromeCall(
    control,
    'Chrome screenshot',
    () => chrome.tabs.captureVisibleTab(before.windowId, { format: 'png' }),
  );
  const after = await resolveActiveTab(chrome, control);
  if (after.id !== before.id || after.windowId !== before.windowId || after.url !== before.url) {
    throw new Error('Active tab changed during screenshot');
  }
  const image = parseScreenshotDataURL(dataURL);
  return {
    text: `Captured screenshot of tab ${before.id}`,
    tab_id: before.id,
    url: before.url,
    data: image.data,
    mimeType: image.mimeType,
  };
}

function waitArguments(args) {
  const tabID = requiredTabID(args.tab_id);
  const selector = args.selector === undefined ? undefined : stringArg(args.selector, 'selector', 512);
  const url = args.url === undefined ? undefined : requiredHTTPURL(args.url, 'url');
  if (!selector && !url) {
    throw new Error('wait requires selector or url');
  }
  const timeoutMS = args.timeout_ms === undefined ? MAX_WAIT_MS : args.timeout_ms;
  if (!Number.isSafeInteger(timeoutMS) || timeoutMS < 1 || timeoutMS > MAX_WAIT_MS) {
    throw new Error('timeout_ms must be between 1 and 30000');
  }
  return { tabID, selector, url, timeoutMS };
}

async function waitForCommand(chrome, args, control) {
  const { tabID, selector, url, timeoutMS } = waitArguments(args);
  const waitControl = controlWithTimeout(control, timeoutMS);
  await waitForTabState(chrome, tabID, url, waitControl);
  const tab = await resolveTab(chrome, tabID, waitControl);
  if (tab.status !== 'complete') {
    throw new Error('Target tab navigation is not complete');
  }
  if (url && tab.url !== url) {
    throw new Error('Target tab URL did not match');
  }
  requireHTTPPage(tab);
  const urlBeforeSelector = tab.url;
  if (selector) {
    await forwardContent(chrome, tab, 'wait', {
      selector,
      timeout_ms: Math.max(1, Math.ceil(remainingMs(waitControl))),
    }, waitControl, false);
  }
  const finalTab = await resolveTab(chrome, tabID, waitControl);
  if (finalTab.status !== 'complete') {
    throw new Error('Target tab navigation is not complete');
  }
  requireHTTPPage(finalTab);
  if (selector && finalTab.url !== urlBeforeSelector) {
    throw new Error('Target tab URL changed after waiting');
  }
  if (url && finalTab.url !== url) {
    throw new Error('Target tab URL changed after waiting');
  }
  const parts = [];
  if (url) {
    parts.push('URL matched');
  }
  if (selector) {
    parts.push('selector is visible');
  }
  return {
    text: `Wait complete in tab ${tabID}: ${parts.join(', ')}`,
    tab_id: tabID,
    url: finalTab.url,
  };
}

function tabIsReady(tab, expectedURL) {
  if (!tab || tab.status !== 'complete') {
    return false;
  }
  return !expectedURL || tab.url === expectedURL;
}

async function waitForTabState(chrome, tabID, expectedURL, control) {
  const updatedEvents = chrome.tabs.onUpdated;
  const removedEvents = chrome.tabs.onRemoved;
  let updatedListener;
  let removedListener;
  const waitPromise = new Promise((resolve, reject) => {
    let finished = false;
    const finish = (tab) => {
      if (!finished) {
        finished = true;
        resolve(tab);
      }
    };
    const fail = (error) => {
      if (!finished) {
        finished = true;
        reject(error);
      }
    };
    updatedListener = (updatedTabID, changeInfo, updatedTab) => {
      if (updatedTabID === tabID && tabIsReady(updatedTab, expectedURL)) {
        finish(updatedTab);
      }
    };
    removedListener = (removedTabID) => {
      if (removedTabID === tabID) {
        fail(new Error('Target tab was closed'));
      }
    };
    updatedEvents.addListener(updatedListener);
    removedEvents.addListener(removedListener);
    resolveTab(chrome, tabID, control).then((tab) => {
      if (tabIsReady(tab, expectedURL)) {
        finish(tab);
      }
    }, fail);
  });
  try {
    return await raceControl(waitPromise, control);
  } finally {
    if (updatedListener) {
      updatedEvents.removeListener(updatedListener);
    }
    if (removedListener) {
      removedEvents.removeListener(removedListener);
    }
  }
}

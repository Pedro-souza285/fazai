import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import vm from "node:vm";

import "./snapshot.js";
import "./content.js";

const { visibleText } = globalThis.fazaiSnapshot;
const { createContentHandler } = globalThis.fazaiContent;

class FakeEvent {
  constructor(type, init = {}) {
    this.type = type;
    this.bubbles = init.bubbles === true;
    this.cancelable = init.cancelable === true;
    this.defaultPrevented = false;
    this.target = null;
    this.currentTarget = null;
    this.propagationStopped = false;
  }

  preventDefault() {
    if (this.cancelable) this.defaultPrevented = true;
  }

  stopPropagation() {
    this.propagationStopped = true;
  }
}

class FakeInputEvent extends FakeEvent {
  constructor(type, init = {}) {
    super(type, init);
    this.inputType = init.inputType;
    this.data = init.data;
  }
}

class FakeKeyboardEvent extends FakeEvent {
  constructor(type, init = {}) {
    super(type, init);
    this.key = init.key;
    this.code = init.code;
  }
}

class FakeHTMLInputElement {}
Object.defineProperty(FakeHTMLInputElement.prototype, "value", {
  configurable: true,
  get() { return this._value !== undefined ? this._value : ""; },
  set(value) {
    if (this.localName === "input" && this.type === "number" && value !== "" && !Number.isFinite(Number(value))) {
      this._value = "";
      return;
    }
    this._value = String(value);
  },
});

class FakeHTMLTextAreaElement {}
Object.defineProperty(FakeHTMLTextAreaElement.prototype, "value", {
  configurable: true,
  get() { return this._value !== undefined ? this._value : ""; },
  set(value) { this._value = String(value); },
});

class FakeHTMLSelectElement {}
Object.defineProperty(FakeHTMLSelectElement.prototype, "value", {
  configurable: true,
  get() { return this._value !== undefined ? this._value : ""; },
  set(value) { this._value = String(value); },
});

class FakeNode {
  constructor(nodeType, document) {
    this.nodeType = nodeType;
    this.ownerDocument = document || null;
    this.childNodes = [];
    this.parentNode = null;
    this._listeners = new Map();
  }

  appendChild(child) {
    if (child.parentNode) child.parentNode.removeChild(child);
    this.childNodes.push(child);
    child.parentNode = this;
    child.setOwnerDocument(this.nodeType === 9 ? this : this.ownerDocument);
    return child;
  }

  removeChild(child) {
    const index = this.childNodes.indexOf(child);
    if (index === -1) throw new Error("child not found");
    this.childNodes.splice(index, 1);
    child.parentNode = null;
    return child;
  }

  remove() {
    if (this.parentNode) this.parentNode.removeChild(this);
  }

  setOwnerDocument(document) {
    this.ownerDocument = this.nodeType === 9 ? null : document;
    for (const child of this.childNodes) child.setOwnerDocument(document);
  }

  contains(node) {
    for (let current = node; current; current = current.parentNode) {
      if (current === this) return true;
    }
    return false;
  }

  get isConnected() {
    for (let current = this; current; current = current.parentNode) {
      if (current.nodeType === 9) return true;
    }
    return false;
  }

  get parentElement() {
    return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null;
  }

  addEventListener(type, listener) {
    if (!this._listeners.has(type)) this._listeners.set(type, []);
    this._listeners.get(type).push(listener);
  }

  removeEventListener(type, listener) {
    const listeners = this._listeners.get(type);
    if (!listeners) return;
    const index = listeners.indexOf(listener);
    if (index !== -1) listeners.splice(index, 1);
  }

  dispatchEvent(event) {
    event.target = this;
    let node = this;
    while (node) {
      event.currentTarget = node;
      const listeners = node._listeners ? [...(node._listeners.get(event.type) || [])] : [];
      for (const listener of listeners) listener.call(node, event);
      if (!event.bubbles || event.propagationStopped) break;
      node = node.parentNode;
    }
    return event.defaultPrevented !== true;
  }

  get textContent() {
    if (this.nodeType === 3) return this.nodeValue;
    return this.childNodes.map((child) => child.textContent).join("");
  }
}

class FakeText extends FakeNode {
  constructor(text, document) {
    super(3, document);
    this.nodeValue = String(text);
    this.data = this.nodeValue;
    this.ownerDocument = document;
  }
}

class FakeElement extends FakeNode {
  constructor(tag, document) {
    super(1, document);
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.attributes = new Map();
    this.style = {};
    this.shadowRoot = null;
    this.onclick = null;
    this._value = undefined;
    this._checked = false;
    this._focusCalls = 0;
    this._focusOptions = null;
    this._clickCount = 0;
    this._scrollCalls = [];
    this._requestSubmitCalls = [];
    this._submitCalls = 0;
    this.rect = { width: 100, height: 20, top: 0, left: 0, right: 100, bottom: 20 };
    this.scrollHeight = 0;
    this.clientHeight = 0;
    this.scrollWidth = 0;
    this.clientWidth = 0;
    this.scrollLeft = 0;
    this.scrollTop = 0;
  }

  getAttribute(name) {
    return this.attributes.has(name) ? this.attributes.get(name) : null;
  }

  setAttribute(name, value) {
    this.attributes.set(name, String(value));
  }

  removeAttribute(name) {
    this.attributes.delete(name);
  }

  hasAttribute(name) {
    return this.attributes.has(name);
  }

  get hidden() {
    return this.hasAttribute("hidden");
  }

  set hidden(value) {
    if (value) this.setAttribute("hidden", "");
    else this.removeAttribute("hidden");
  }

  get disabled() {
    return this.hasAttribute("disabled");
  }

  set disabled(value) {
    if (value) this.setAttribute("disabled", "");
    else this.removeAttribute("disabled");
  }

  get readOnly() {
    return this.hasAttribute("readonly");
  }

  set readOnly(value) {
    if (value) this.setAttribute("readonly", "");
    else this.removeAttribute("readonly");
  }

  get checked() {
    return this._checked;
  }

  set checked(value) {
    this._checked = Boolean(value);
  }

  get isContentEditable() {
    const value = this.getAttribute("contenteditable");
    return value !== null && value.toLowerCase() !== "false";
  }

  get tabIndex() {
    const value = this.getAttribute("tabindex");
    return value === null ? -1 : Number(value);
  }

  get type() {
    if (this.localName === "input") return (this.getAttribute("type") || "text").toLowerCase();
    if (this.localName === "button") return (this.getAttribute("type") || "submit").toLowerCase();
    return (this.getAttribute("type") || "").toLowerCase();
  }

  get value() {
    if (this._value !== undefined) return this._value;
    if (this.localName === "option") {
      const value = this.getAttribute("value");
      return value !== null ? value : this.textContent.trim();
    }
    return this.getAttribute("value") || "";
  }

  set value(value) {
    this._value = String(value);
  }

  get label() {
    if (this.localName !== "option") return undefined;
    const label = this.getAttribute("label");
    return label !== null ? label : this.textContent;
  }

  get href() {
    if (!["a", "area"].includes(this.localName)) return undefined;
    const value = this.getAttribute("href");
    return value === null ? "" : new URL(value, this.ownerDocument.baseURI).href;
  }

  get labels() {
    if (!["input", "select", "textarea"].includes(this.localName)) return [];
    const labels = [];
    const id = this.getAttribute("id");
    if (id && this.ownerDocument) {
      for (const candidate of allElements(this.ownerDocument)) {
        if (candidate.localName === "label" && candidate.getAttribute("for") === id) labels.push(candidate);
      }
    }
    for (let parent = this.parentNode; parent; parent = parent.parentNode) {
      if (parent.nodeType === 1 && parent.localName === "label" && !labels.includes(parent)) {
        labels.push(parent);
      }
    }
    return labels;
  }

  get form() {
    for (let node = this.parentElement; node; node = node.parentElement) {
      if (node.localName === "form") return node;
    }
    return null;
  }

  get elements() {
    if (this.localName !== "form") return [];
    const tags = new Set(["button", "fieldset", "input", "object", "output", "select", "textarea"]);
    return allElements(this).filter((item) => item !== this && tags.has(item.localName));
  }

  get options() {
    if (this.localName !== "select") return [];
    return allElements(this).filter((item) => item.localName === "option");
  }

  set textContent(value) {
    this.childNodes = [];
    if (value !== "") {
      const text = new FakeText(value, this.ownerDocument);
      this.appendChild(text);
    }
  }

  get textContent() {
    return this.childNodes.map((child) => child.textContent).join("");
  }

  getBoundingClientRect() {
    return this.rect;
  }

  focus(options) {
    this._focusCalls += 1;
    this._focusOptions = options;
    if (this.ownerDocument) this.ownerDocument.activeElement = this;
    const EventCtor = this.ownerDocument && this.ownerDocument.defaultView
      ? this.ownerDocument.defaultView.Event
      : null;
    if (typeof EventCtor === "function") {
      this.dispatchEvent(new EventCtor("focus", { bubbles: false, cancelable: false }));
    }
  }

  click() {
    this._clickCount += 1;
    if (this.localName === "input") {
      if (this.type === "checkbox") this.checked = !this.checked;
      else if (this.type === "radio") this.checked = true;
    }
    const EventCtor = this.ownerDocument.defaultView.Event;
    let allowed = true;
    if (typeof EventCtor === "function") {
      allowed = this.dispatchEvent(new EventCtor("click", { bubbles: true, cancelable: true })) !== false;
    }
    const form = this.form;
    const isSubmitter = (this.localName === "button" && this.type === "submit") ||
      (this.localName === "input" && ["submit", "image"].includes(this.type));
    if (allowed && form && isSubmitter && typeof form.requestSubmit === "function") {
      form.requestSubmit(this);
    }
  }

  scrollBy(options) {
    this._scrollCalls.push(options);
  }

  requestSubmit(submitter) {
    this._requestSubmitCalls.push(submitter);
    const EventCtor = this.ownerDocument.defaultView.Event;
    if (typeof EventCtor === "function") {
      this.dispatchEvent(new EventCtor("submit", { bubbles: true, cancelable: true }));
    }
  }

  submit() {
    this._submitCalls += 1;
  }
}

class FakeDocument extends FakeNode {
  constructor() {
    super(9, null);
    this.defaultView = null;
    this.activeElement = null;
    this.body = null;
    this.documentElement = null;
    this.URL = "https://fixture.test/page";
    this.title = "";
    this.createEventCalls = 0;
  }

  get baseURI() {
    const base = allElements(this).find((item) => item.localName === "base" && item.getAttribute("href"));
    return base ? new URL(base.getAttribute("href"), "https://fixture.test/").href : "https://fixture.test/";
  }

  createElement(tag) {
    return new FakeElement(tag, this);
  }

  createTextNode(text) {
    return new FakeText(text, this);
  }

  getElementById(id) {
    return allElements(this).find((item) => item.getAttribute("id") === id) || null;
  }

  querySelectorAll(selector) {
    return allElements(this).filter((item) => matchesSelector(item, selector));
  }

  createEvent() {
    this.createEventCalls += 1;
    const event = new FakeEvent("uninitialized", { bubbles: true, cancelable: false });
    event.initEvent = (type, bubbles, cancelable) => {
      event.type = type;
      event.bubbles = bubbles === true;
      event.cancelable = cancelable === true;
    };
    return event;
  }
}

class FakeWindow {
  constructor(document) {
    this.document = document;
    this.Event = FakeEvent;
    this.InputEvent = FakeInputEvent;
    this.KeyboardEvent = FakeKeyboardEvent;
    this.HTMLInputElement = FakeHTMLInputElement;
    this.HTMLTextAreaElement = FakeHTMLTextAreaElement;
    this.HTMLSelectElement = FakeHTMLSelectElement;
    this.computedStyles = new Map();
    this.scrollCalls = [];
  }

  getComputedStyle(element) {
    return this.computedStyles.get(element) || element.style;
  }

  scrollBy(options) {
    this.scrollCalls.push(options);
  }
}

class FakeMutationObserver {
  constructor(callback) {
    this.callback = callback;
    this.disconnected = false;
    this.observed = null;
    this.disconnectCalls = 0;
  }

  observe(target, options) {
    this.observed = { target, options };
  }

  disconnect() {
    this.disconnected = true;
    this.disconnectCalls += 1;
  }
}

function allElements(root) {
  const result = [];
  const stack = [root];
  while (stack.length > 0) {
    const node = stack.pop();
    if (node.nodeType === 1) result.push(node);
    for (let index = node.childNodes.length - 1; index >= 0; index -= 1) {
      stack.push(node.childNodes[index]);
    }
  }
  return result;
}

function matchesSelector(element, selector) {
  return selector.split(",").some((part) => matchesSimple(element, part.trim()));
}

function matchesSimple(element, selector) {
  if (!selector) return false;
  const match = /^([a-z0-9-]*)(#[A-Za-z0-9_-]+)?((?:\.[A-Za-z0-9_-]+)*)(?:\[([A-Za-z0-9_:-]+)(?:=["']?([^"'\]]*)["']?)?\])?$/u.exec(selector);
  if (!match) throw new Error("unsupported selector in test fake");
  const [, tag, id, classes, attribute, attributeValue] = match;
  if (tag && element.localName !== tag.toLowerCase()) return false;
  if (id && element.getAttribute("id") !== id.slice(1)) return false;
  if (classes) {
    const tokens = String(element.getAttribute("class") || "").split(/\s+/u);
    for (const cls of classes.split(".").filter(Boolean)) {
      if (!tokens.includes(cls)) return false;
    }
  }
  if (attribute) {
    if (!element.hasAttribute(attribute)) return false;
    if (attributeValue !== undefined && element.getAttribute(attribute) !== attributeValue) return false;
  }
  return true;
}

function createFixture() {
  const document = new FakeDocument();
  const window = new FakeWindow(document);
  document.defaultView = window;
  const html = document.createElement("html");
  const body = document.createElement("body");
  document.appendChild(html);
  html.appendChild(body);
  document.body = body;
  document.documentElement = html;
  return { document, window, html, body };
}

function element(document, tag, attributes = {}, text = undefined) {
  const result = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) result.setAttribute(name, value);
  if (text !== undefined) result.appendChild(document.createTextNode(text));
  return result;
}

function makeTimers() {
  let nextId = 1;
  const timeouts = new Map();
  const intervals = new Map();
  return {
    timeouts,
    intervals,
    setTimeout(callback, delay) {
      const id = nextId++;
      timeouts.set(id, { callback, delay });
      return id;
    },
    clearTimeout(id) {
      timeouts.delete(id);
    },
    setInterval(callback, delay) {
      const id = nextId++;
      intervals.set(id, { callback, delay });
      return id;
    },
    clearInterval(id) {
      intervals.delete(id);
    },
    tickIntervals() {
      for (const timer of [...intervals.values()]) timer.callback();
    },
    fireTimeouts() {
      for (const [id, timer] of [...timeouts.entries()]) {
        if (!timeouts.has(id)) continue;
        timeouts.delete(id);
        timer.callback();
      }
    },
  };
}

function makeHandler(fixture, options = {}) {
  const clock = { now: options.now === undefined ? 1000 : options.now };
  const timers = makeTimers();
  const observerInstances = [];
  const MutationObserverClass = options.noObserver
    ? undefined
    : class TestMutationObserver extends FakeMutationObserver {
      constructor(callback) {
        super(callback);
        observerInstances.push(this);
      }
    };
  const env = {
    document: fixture.document,
    window: fixture.window,
    snapshotApi: globalThis.fazaiSnapshot,
    now: () => clock.now,
    setTimeout: (callback, delay) => timers.setTimeout(callback, delay),
    clearTimeout: (id) => timers.clearTimeout(id),
    setInterval: (callback, delay) => timers.setInterval(callback, delay),
    clearInterval: (id) => timers.clearInterval(id),
    MutationObserver: MutationObserverClass,
  };
  if (options.env) Object.assign(env, options.env);
  return { handler: createContentHandler(env), clock, timers, observers: observerInstances };
}

function command(id, method, args, deadlineMS = 31000) {
  return { type: "fazai", id, method, args, deadline_ms: deadlineMS };
}

function callHandler(handler, message) {
  const state = { responded: false, response: undefined };
  handler.onMessage(message, {}, (response) => {
    state.responded = true;
    state.response = response;
  });
  return state;
}

function callSync(handler, message) {
  const state = callHandler(handler, message);
  assert.equal(state.responded, true, `expected synchronous response for ${message.method}`);
  return state.response;
}

function firstRef(text) {
  const match = /@e[1-9]\d*/u.exec(text);
  assert.ok(match, "snapshot text should contain a ref");
  return match[0];
}

function cancelEnvelope(id) {
  return { type: "fazai-cancel", id };
}

test("snapshot preserves full bounded text, bounds title and rejects guessed refs", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  document.title = `  ${"T".repeat(500)}  `;
  const longLabel = "Very long action label ".repeat(6);
  for (let index = 0; index < 120; index += 1) {
    body.appendChild(element(document, "button", { "aria-label": `${longLabel} ${index}` }));
  }
  const { handler } = makeHandler(fixture);

  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  assert.ok(snapshot.result.text.length > 8000);
  assert.ok(snapshot.result.text.length <= 12000);
  assert.ok(snapshot.result.text.includes("output limit reached"));
  assert.ok(snapshot.result.title.length <= 200);
  assert.ok(snapshot.result.title.endsWith("…"));

  const guessed = callSync(handler, command("guess", "click", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: "@e120",
  }));
  assert.match(guessed.error, /unknown element ref/u);
  assert.ok(guessed.error.length <= 200);
});

test("snapshot resolve errors reach the model bounded and specific", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const button = element(document, "button", {}, "Save");
  body.appendChild(button);
  const { handler } = makeHandler(fixture);

  const first = callSync(handler, command("snap-1", "snapshot", {}));
  const second = callSync(handler, command("snap-2", "snapshot", {}));
  const ref = firstRef(second.result.text);

  const stale = callSync(handler, command("stale", "click", {
    snapshot_id: first.result.snapshot_id,
    ref,
  }));
  assert.match(stale.error, /stale snapshot id/u);

  button.remove();
  const detached = callSync(handler, command("detached", "click", {
    snapshot_id: second.result.snapshot_id,
    ref,
  }));
  assert.match(detached.error, /element is detached/u);
});

test("duplicate active id does not delete the original wait and cancel cleans up", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const hidden = element(document, "div", { id: "never", hidden: "" }, "later");
  body.appendChild(hidden);
  const { handler, timers, observers } = makeHandler(fixture);

  const waitState = callHandler(handler, command("w1", "wait", { selector: "#never", timeout_ms: 5000 }));
  assert.equal(waitState.responded, false);
  assert.equal(observers.length, 1);
  assert.equal(timers.intervals.size, 1);
  assert.equal(timers.timeouts.size, 1);

  const duplicate = callSync(handler, command("w1", "snapshot", {}));
  assert.match(duplicate.error, /duplicate command id/u);

  const second = callSync(handler, command("w2", "snapshot", {}));
  assert.match(second.error, /another command is active/u);

  assert.equal(observers[0].disconnected, false);
  assert.equal(timers.timeouts.size, 1);
  assert.equal(timers.intervals.size, 1);
  assert.equal(waitState.responded, false);

  handler.onMessage(cancelEnvelope("w1"), {}, () => {});
  assert.equal(waitState.responded, true);
  assert.match(waitState.response.error, /Canceled/u);
  assert.equal(observers[0].disconnected, true);
  assert.equal(timers.timeouts.size, 0);
  assert.equal(timers.intervals.size, 0);

  const after = callSync(handler, command("after", "snapshot", {}));
  assert.ok(after.result.text.includes("snapshot "));
});

test("envelopes and argument keys are exact, nulls and half refs are rejected", () => {
  const fixture = createFixture();
  const { document, body, window } = fixture;
  const button = element(document, "button", {}, "Run");
  const input = element(document, "input", { "aria-label": "Name" });
  const select = element(document, "select", { "aria-label": "Choice" });
  const placeholder = element(document, "option", { value: "" }, "Empty");
  const one = element(document, "option", { value: "one" }, "One");
  select.appendChild(placeholder);
  select.appendChild(one);
  body.appendChild(button);
  body.appendChild(input);
  body.appendChild(select);
  const { handler, timers, observers } = makeHandler(fixture);

  const extraEnvelope = { ...command("env-extra", "snapshot", {}), extra: true };
  assert.match(callSync(handler, extraEnvelope).error, /invalid command envelope/u);

  const missingDeadline = { type: "fazai", id: "missing-deadline", method: "snapshot", args: {} };
  assert.match(callSync(handler, missingDeadline).error, /invalid command envelope/u);

  assert.match(callSync(handler, command("null-args", "snapshot", null)).error, /invalid arguments/u);
  assert.match(callSync(handler, command("array-args", "snapshot", [])).error, /invalid arguments/u);

  const activeWait = callHandler(handler, command("w-extra", "wait", { selector: "#never", timeout_ms: 5000 }));
  handler.onMessage({ type: "fazai-cancel", id: "w-extra", extra: true }, {}, () => {});
  assert.equal(activeWait.responded, false);
  handler.onMessage(cancelEnvelope("w-extra"), {}, () => {});
  assert.equal(activeWait.responded, true);
  assert.match(activeWait.response.error, /Canceled/u);
  assert.equal(observers[0].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);

  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const snapshotID = snapshot.result.snapshot_id;
  const ref = firstRef(snapshot.result.text);
  assert.match(callSync(handler, command("snap-extra", "snapshot", { extra: 1 })).error, /unexpected argument/u);
  assert.match(callSync(handler, command("click-missing", "click", { snapshot_id: snapshotID })).error, /missing argument ref/u);
  assert.match(callSync(handler, command("click-null", "click", { snapshot_id: snapshotID, ref: null })).error, /invalid element ref/u);

  assert.match(callSync(handler, command("text-half", "text", { snapshot_id: snapshotID })).error, /required together/u);
  assert.match(callSync(handler, command("text-half-ref", "text", { ref })).error, /required together/u);
  assert.match(callSync(handler, command("text-null", "text", { snapshot_id: null, ref: null })).error, /invalid snapshot_id/u);

  assert.match(callSync(handler, command("fill-null", "fill", { snapshot_id: snapshotID, ref, text: null })).error, /invalid fill text/u);
  assert.match(callSync(handler, command("select-null", "select", { snapshot_id: snapshotID, ref, value: null })).error, /invalid select value/u);
  assert.match(callSync(handler, command("fill-extra", "fill", { snapshot_id: snapshotID, ref, text: "x", extra: 1 })).error, /unexpected argument/u);

  for (const pixels of [1.5, 0, 10001, "10", null]) {
    const response = callSync(handler, command(`scroll-${String(pixels)}`, "scroll", {
      snapshot_id: snapshotID,
      ref,
      direction: "down",
      pixels,
    }));
    assert.match(response.error, /invalid scroll pixels/u);
  }
  assert.match(callSync(handler, command("scroll-missing", "scroll", {
    snapshot_id: snapshotID, ref, direction: "down",
  })).error, /missing argument pixels/u);
  assert.match(callSync(handler, command("scroll-direction", "scroll", {
    snapshot_id: snapshotID, ref, direction: "sideways", pixels: 10,
  })).error, /invalid scroll direction/u);

  for (const timeout of [100.5, 0, 30001, null]) {
    const response = callSync(handler, command(`wait-${String(timeout)}`, "wait", {
      selector: "#never",
      timeout_ms: timeout,
    }));
    assert.match(response.error, /invalid timeout_ms/u);
  }
  assert.match(callSync(handler, command("wait-null-selector", "wait", { selector: null })).error, /invalid selector/u);
  assert.match(callSync(handler, command("wait-empty-selector", "wait", { selector: "   " })).error, /invalid selector/u);
  assert.match(callSync(handler, command("wait-extra", "wait", { selector: "#never", extra: 1 })).error, /unexpected argument/u);

  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);
  assert.equal(window.scrollCalls.length, 0);
});

test("fill and select use native setters and events, focus once, allow empty values and revalidate", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const input = element(document, "input", { id: "name", "aria-label": "Name", value: "old" });
  const select = element(document, "select", { "aria-label": "Color" });
  const emptyOption = element(document, "option", { value: "" }, "Choose");
  const redOption = element(document, "option", { value: "red" }, "Red");
  const blueOption = element(document, "option", { value: "blue" }, "Blue");
  select.appendChild(emptyOption);
  select.appendChild(redOption);
  select.appendChild(blueOption);
  body.appendChild(input);
  body.appendChild(select);
  const order = [];
  input.addEventListener("focus", (event) => order.push(`input-focus:${event.type}`));
  input.addEventListener("input", (event) => {
    order.push("input-input");
    input.inputEvent = event;
    input.valueDuringInput = input.value;
  });
  input.addEventListener("change", () => order.push("input-change"));
  select.addEventListener("focus", () => order.push("select-focus"));
  select.addEventListener("input", () => {
    order.push("select-input");
    select.valueDuringInput = select.value;
  });
  select.addEventListener("change", () => order.push("select-change"));

  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const snapshotID = snapshot.result.snapshot_id;
  const refs = Array.from(snapshot.result.text.matchAll(/@e\d+/g), (match) => match[0]);
  assert.equal(refs.length, 2);

  const fill = callSync(handler, command("fill", "fill", {
    snapshot_id: snapshotID, ref: refs[0], text: "Ada 🚀",
  }));
  assert.equal(fill.result.snapshot_id, snapshotID);
  assert.equal(input.value, "Ada 🚀");
  assert.equal(input.valueDuringInput, "Ada 🚀");
  assert.equal(input.inputEvent.inputType, "insertText");
  assert.equal(input.inputEvent.data, "Ada 🚀");
  assert.equal(input._focusCalls, 1);
  assert.deepEqual(input._focusOptions, { preventScroll: true });
  assert.deepEqual(order, ["input-focus:focus", "input-input", "input-change"]);

  order.length = 0;
  const fillEmpty = callSync(handler, command("fill-empty", "fill", {
    snapshot_id: snapshotID, ref: refs[0], text: "",
  }));
  assert.ok(fillEmpty.result.text.includes("Filled"));
  assert.equal(input.value, "");
  assert.deepEqual(order, ["input-focus:focus", "input-input", "input-change"]);

  order.length = 0;
  const selectEmpty = callSync(handler, command("select-empty", "select", {
    snapshot_id: snapshotID, ref: refs[1], value: "",
  }));
  assert.ok(selectEmpty.result.text.includes("Selected"));
  assert.equal(select.value, "");
  assert.equal(select.valueDuringInput, "");
  assert.equal(select._focusCalls, 1);
  assert.deepEqual(select._focusOptions, { preventScroll: true });
  assert.deepEqual(order, ["select-focus", "select-input", "select-change"]);

  const selectBlue = callSync(handler, command("select-blue", "select", {
    snapshot_id: snapshotID, ref: refs[1], value: "blue",
  }));
  assert.ok(selectBlue.result.text.includes("Selected"));
  assert.equal(select.value, "blue");
  assert.equal(fixture.document.createEventCalls, 0);
});

test("fill rejects values sanitized by the native setter before success or events", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const input = element(document, "input", { type: "number", "aria-label": "Amount" });
  body.appendChild(input);
  let inputs = 0;
  let changes = 0;
  input.addEventListener("input", () => { inputs += 1; });
  input.addEventListener("change", () => { changes += 1; });
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const snapshotID = snapshot.result.snapshot_id;
  const ref = firstRef(snapshot.result.text);

  const invalid = callSync(handler, command("fill-invalid", "fill", {
    snapshot_id: snapshotID, ref, text: "not-a-number",
  }));
  assert.equal(invalid.result, undefined);
  assert.match(invalid.error, /did not accept/u);
  assert.equal(input.value, "");
  assert.equal(inputs, 0);
  assert.equal(changes, 0);

  const valid = callSync(handler, command("fill-valid", "fill", {
    snapshot_id: snapshotID, ref, text: "12",
  }));
  assert.ok(valid.result.text.includes("Filled"));
  assert.equal(input.value, "12");
  assert.equal(inputs, 1);
  assert.equal(changes, 1);
});

test("input/select mutations mid-effect are revalidated before change or default", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const input = element(document, "input", { "aria-label": "Name" });
  const select = element(document, "select", { "aria-label": "Choice" });
  select.appendChild(element(document, "option", { value: "one" }, "One"));
  const button = element(document, "button", {}, "Delete");
  body.appendChild(input);
  body.appendChild(select);
  body.appendChild(button);
  let changeCount = 0;
  input.addEventListener("input", () => input.remove());
  input.addEventListener("change", () => { changeCount += 1; });
  select.addEventListener("input", () => select.remove());
  select.addEventListener("change", () => { changeCount += 1; });
  button.addEventListener("keydown", () => { button.textContent = "Deleted"; });
  body.appendChild(button);

  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const snapshotID = snapshot.result.snapshot_id;
  const refs = Array.from(snapshot.result.text.matchAll(/@e\d+/g), (match) => match[0]);

  const fill = callSync(handler, command("fill", "fill", {
    snapshot_id: snapshotID, ref: refs[0], text: "changed",
  }));
  assert.match(fill.error, /element is detached/u);
  assert.equal(changeCount, 0);

  const selectResult = callSync(handler, command("select", "select", {
    snapshot_id: snapshotID, ref: refs[1], value: "one",
  }));
  assert.match(selectResult.error, /element is detached/u);
  assert.equal(changeCount, 0);

  const press = callSync(handler, command("press", "press", {
    snapshot_id: snapshotID, ref: refs[2], key: "Enter",
  }));
  assert.match(press.error, /changed since snapshot/u);
  assert.equal(button._clickCount, 0);
});

test("focus mutations are revalidated before editing events", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const input = element(document, "input", { "aria-label": "Name" });
  body.appendChild(input);
  let inputEvents = 0;
  input.addEventListener("focus", () => input.setAttribute("aria-label", "Other"));
  input.addEventListener("input", () => { inputEvents += 1; });
  input.addEventListener("change", () => { inputEvents += 1; });
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("fill", "fill", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    text: "x",
  }));
  assert.match(result.error, /changed since snapshot/u);
  assert.equal(inputEvents, 0);
  assert.equal(input.value, "");
});

test("native Enter clicks the enabled default submit button without submit fallback", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const form = element(document, "form", {});
  const input = element(document, "input", { "aria-label": "Query" });
  const button = element(document, "button", { type: "submit" }, "Search");
  form.appendChild(input);
  form.appendChild(button);
  body.appendChild(form);
  const order = [];
  input.addEventListener("keydown", (event) => order.push(`keydown:${event.key}:${event.code}`));
  input.addEventListener("keyup", (event) => order.push(`keyup:${event.key}`));
  button.addEventListener("click", () => order.push("button-click"));
  form.addEventListener("submit", () => order.push("submit"));

  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.ok(result.result.text.includes("Pressed Enter"));
  assert.ok(!result.result.text.includes("fresh snapshot"));
  assert.deepEqual(order, ["keydown:Enter:Enter", "button-click", "submit", "keyup:Enter"]);
  assert.equal(button._clickCount, 1);
  assert.equal(form._requestSubmitCalls.length, 1);
  assert.equal(form._requestSubmitCalls[0], button);
  assert.equal(form._submitCalls, 0);
});

test("disabled default submitter does not submit on native Enter", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const form = element(document, "form", {});
  const input = element(document, "input", { "aria-label": "Query" });
  const button = element(document, "button", { type: "submit" });
  button.disabled = true;
  form.appendChild(input);
  form.appendChild(button);
  body.appendChild(form);
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.ok(result.result.text.includes("Pressed Enter"));
  assert.equal(form._requestSubmitCalls.length, 0);
  assert.equal(form._submitCalls, 0);
  assert.equal(button._clickCount, 0);
});

test("form without submit button uses requestSubmit and missing requestSubmit never falls back to form.submit", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const form = element(document, "form", {});
  const input = element(document, "input", { "aria-label": "Query" });
  form.appendChild(input);
  body.appendChild(form);
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.ok(result.result.text.includes("Pressed Enter"));
  assert.deepEqual(form._requestSubmitCalls, [undefined]);
  assert.equal(form._submitCalls, 0);

  form.requestSubmit = undefined;
  const failed = callSync(handler, command("press-2", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.match(failed.error, /form submission is not supported/u);
  assert.equal(form._submitCalls, 0);
});

test("multi-input form without a submit button does not implicitly submit", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const form = element(document, "form", {});
  const first = element(document, "input", { "aria-label": "First" });
  const second = element(document, "input", { "aria-label": "Second" });
  form.appendChild(first);
  form.appendChild(second);
  body.appendChild(form);
  let keyups = 0;
  first.addEventListener("keyup", () => { keyups += 1; });
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.ok(result.result.text.includes("Pressed Enter"));
  assert.equal(keyups, 1);
  assert.equal(form._requestSubmitCalls.length, 0);
  assert.equal(form._submitCalls, 0);
});

test("native Enter fails instead of submitting when form controls exceed the scan bound", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const form = element(document, "form", {});
  const input = element(document, "input", { "aria-label": "Query" });
  form.appendChild(input);
  body.appendChild(form);
  const controls = Array.from({ length: 1001 }, () => ({
    localName: "input",
    type: "text",
    disabled: false,
    parentElement: null,
    getAttribute: () => null,
    hasAttribute: () => false,
  }));
  Object.defineProperty(form, "elements", { configurable: true, value: controls });
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: "Enter",
  }));
  assert.match(result.error, /too many controls/u);
  assert.equal(form._requestSubmitCalls.length, 0);
  assert.equal(form._submitCalls, 0);
});

test("custom ARIA controls receive key events without synthetic clicks; native controls click once", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const custom = element(document, "div", { role: "button", tabindex: "0", "aria-label": "Custom" });
  let customKeys = 0;
  let customKeyUps = 0;
  let customClicks = 0;
  custom.addEventListener("keydown", () => { customKeys += 1; });
  custom.addEventListener("keyup", () => { customKeyUps += 1; });
  custom.addEventListener("click", () => { customClicks += 1; });
  const native = element(document, "button", {}, "Native");
  const nativeOrder = [];
  native.addEventListener("keydown", () => nativeOrder.push("keydown"));
  native.addEventListener("keyup", () => nativeOrder.push("keyup"));
  native.addEventListener("click", () => nativeOrder.push("click"));
  body.appendChild(custom);
  body.appendChild(native);
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const refs = Array.from(snapshot.result.text.matchAll(/@e\d+/g), (match) => match[0]);

  const customEnter = callSync(handler, command("custom-enter", "press", {
    snapshot_id: snapshot.result.snapshot_id, ref: refs[0], key: "Enter",
  }));
  assert.ok(customEnter.result.text.includes("Pressed Enter"));
  const customSpace = callSync(handler, command("custom-space", "press", {
    snapshot_id: snapshot.result.snapshot_id, ref: refs[0], key: " ",
  }));
  assert.ok(customSpace.result.text.includes("Pressed Space"));
  assert.equal(customKeys, 2);
  assert.equal(customKeyUps, 2);
  assert.equal(customClicks, 0);

  callSync(handler, command("native-enter", "press", {
    snapshot_id: snapshot.result.snapshot_id, ref: refs[1], key: "Enter",
  }));
  assert.deepEqual(nativeOrder, ["keydown", "click", "keyup"]);
  nativeOrder.length = 0;
  callSync(handler, command("native-space", "press", {
    snapshot_id: snapshot.result.snapshot_id, ref: refs[1], key: " ",
  }));
  assert.deepEqual(nativeOrder, ["keydown", "keyup", "click"]);
});

test("Space keyup mutations are revalidated before default", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const button = element(document, "button", {}, "Save");
  button.addEventListener("keyup", () => { button.textContent = "Saved"; });
  body.appendChild(button);
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const result = callSync(handler, command("press", "press", {
    snapshot_id: snapshot.result.snapshot_id,
    ref: firstRef(snapshot.result.text),
    key: " ",
  }));
  assert.match(result.error, /changed since snapshot/u);
  assert.equal(button._clickCount, 0);
});

test("Enter skips keyup and asks for a fresh snapshot when the target changes or detaches after default", () => {
  for (const mode of ["changed", "detached"]) {
    const fixture = createFixture();
    const { document, body } = fixture;
    const button = element(document, "button", {}, "Activate");
    let clicks = 0;
    let keyups = 0;
    button.addEventListener("click", () => {
      clicks += 1;
      if (mode === "changed") button.textContent = "Activated";
      else button.remove();
    });
    button.addEventListener("keyup", () => { keyups += 1; });
    body.appendChild(button);
    const { handler } = makeHandler(fixture);
    const snapshot = callSync(handler, command("snap", "snapshot", {}));
    const result = callSync(handler, command("press", "press", {
      snapshot_id: snapshot.result.snapshot_id,
      ref: firstRef(snapshot.result.text),
      key: "Enter",
    }));
    assert.equal(clicks, 1, mode);
    assert.equal(keyups, 0, mode);
    assert.match(result.result.text, /fresh snapshot/u, mode);
  }
});

test("whole-page text uses 3000-node override and bounded truncation markers", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  for (let index = 0; index < 80; index += 1) {
    body.appendChild(element(document, "p", {}, `item${index}`));
  }
  const labelDefault = visibleText(body, 8000);
  assert.ok(labelDefault.includes("truncated"));
  assert.match(labelDefault, /node limit reached/u);
  const override = visibleText(body, 8000, 3000);
  assert.ok(!override.includes("truncated"));
  assert.ok(override.includes("item79"));

  const { handler } = makeHandler(fixture);
  const page = callSync(handler, command("text-page", "text", {}));
  assert.ok(page.result.text.includes("item79"));
  assert.ok(!page.result.text.includes("truncated"));
  assert.ok(page.result.text.length < 2000);

  const huge = createFixture();
  huge.body.appendChild(element(huge.document, "p", {}, "word ".repeat(3000)));
  const { handler: hugeHandler } = makeHandler(huge);
  const clipped = callSync(hugeHandler, command("text-big", "text", {}));
  assert.ok(clipped.result.text.length <= 8000);
  assert.ok(clipped.result.text.includes("… truncated: text limit reached"));

  const many = createFixture();
  for (let index = 0; index < 1700; index += 1) {
    many.body.appendChild(element(many.document, "span", {}, "x"));
  }
  const { handler: manyHandler } = makeHandler(many);
  const nodeClipped = callSync(manyHandler, command("text-nodes", "text", {}));
  assert.ok(nodeClipped.result.text.length <= 8000);
  assert.ok(nodeClipped.result.text.includes("… truncated: node limit reached"));
});

test("wait checks visibility periodically with observer and cleans up on success, cancel, timeout and deadline", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const ready = element(document, "div", { id: "ready" }, "Now ready");
  ready.style.visibility = "hidden";
  body.appendChild(ready);
  const { handler, clock, timers, observers } = makeHandler(fixture);

  const waitState = callHandler(handler, command("w-visible", "wait", { selector: "#ready", timeout_ms: 5000 }));
  assert.equal(waitState.responded, false);
  assert.equal(observers.length, 1);
  assert.equal(observers[0].observed.options.attributes, true);
  assert.equal(timers.intervals.size, 1);
  assert.ok([...timers.intervals.values()][0].delay >= 150);
  assert.equal(timers.timeouts.size, 1);

  ready.style.visibility = "visible";
  timers.tickIntervals();
  assert.equal(waitState.responded, true);
  assert.match(waitState.response.result.text, /Selector became visible/u);
  assert.equal(waitState.response.result.snapshot_id, "");
  assert.equal(observers[0].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);

  const cancelReady = element(document, "div", { id: "cancel-ready", hidden: "" });
  body.appendChild(cancelReady);
  const cancelState = callHandler(handler, command("w-cancel", "wait", { selector: "#cancel-ready", timeout_ms: 5000 }));
  assert.equal(observers.length, 2);
  assert.equal(timers.intervals.size, 1);
  handler.onMessage(cancelEnvelope("w-cancel"), {}, () => {});
  assert.equal(cancelState.responded, true);
  assert.match(cancelState.response.error, /Canceled/u);
  assert.equal(observers[1].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);

  const timeoutState = callHandler(handler, command("w-timeout", "wait", {
    selector: "#cancel-ready", timeout_ms: 1000,
  }));
  assert.equal(observers.length, 3);
  timers.fireTimeouts();
  assert.equal(timeoutState.responded, true);
  assert.match(timeoutState.response.error, /wait timed out after 1000 ms/u);
  assert.equal(observers[2].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);

  const deadlineState = callHandler(handler, command("w-deadline", "wait", {
    selector: "#cancel-ready", timeout_ms: 30000,
  }, 4000));
  assert.equal(observers.length, 4);
  clock.now = 4000;
  timers.tickIntervals();
  assert.equal(deadlineState.responded, true);
  assert.match(deadlineState.response.error, /Command deadline exceeded/u);
  assert.equal(observers[3].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);

  ready.style.visibility = "visible";
  const immediate = callSync(handler, command("w-immediate", "wait", { selector: "#ready", timeout_ms: 5000 }));
  assert.match(immediate.result.text, /Selector became visible/u);
  assert.equal(observers.length, 4);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);
});

test("wait throttles observer scans", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const hidden = element(document, "div", { id: "later", hidden: "" });
  body.appendChild(hidden);
  const { handler, clock, timers, observers } = makeHandler(fixture);
  let scans = 0;
  const originalQuery = document.querySelectorAll.bind(document);
  document.querySelectorAll = (...args) => {
    scans += 1;
    return originalQuery(...args);
  };

  const waitState = callHandler(handler, command("w-throttle", "wait", { selector: "#later", timeout_ms: 5000 }));
  scans = 0;
  observers[0].callback([]);
  observers[0].callback([]);
  assert.equal(scans, 1);
  clock.now = 1350;
  observers[0].callback([]);
  assert.equal(scans, 2);
  timers.tickIntervals();
  assert.equal(scans, 3);

  hidden.hidden = false;
  timers.tickIntervals();
  assert.equal(waitState.responded, true);
  assert.match(waitState.response.result.text, /Selector became visible/u);
  assert.equal(observers[0].disconnected, true);
  assert.equal(timers.intervals.size, 0);
  assert.equal(timers.timeouts.size, 0);
});

test("wait disconnects an observer whose observe call fails", () => {
  const brokenFixture = createFixture();
  const brokenHidden = element(brokenFixture.document, "div", { id: "broken", hidden: "" });
  brokenFixture.body.appendChild(brokenHidden);
  let brokenInstance = null;
  class BrokenObserver extends FakeMutationObserver {
    constructor(callback) {
      super(callback);
      brokenInstance = this;
    }

    observe() {
      throw new Error("observe failed");
    }
  }
  const broken = makeHandler(brokenFixture, { env: { MutationObserver: BrokenObserver } });
  const brokenWait = callHandler(broken.handler, command("w-broken", "wait", { selector: "#broken", timeout_ms: 5000 }));
  assert.ok(brokenInstance);
  assert.equal(brokenInstance.disconnectCalls, 1);
  assert.equal(broken.timers.intervals.size, 1);
  assert.ok([...broken.timers.intervals.values()][0].delay >= 150);
  brokenHidden.hidden = false;
  broken.timers.tickIntervals();
  assert.equal(brokenWait.responded, true);
  assert.match(brokenWait.response.result.text, /Selector became visible/u);
  assert.equal(broken.timers.intervals.size, 0);
  assert.equal(broken.timers.timeouts.size, 0);
});

test("no fallback retries for focus, value setters, event constructors or scrolling", () => {
  const focusFixture = createFixture();
  const focusButton = element(focusFixture.document, "button", {}, "Run");
  focusFixture.body.appendChild(focusButton);
  const { handler: focusHandler } = makeHandler(focusFixture);
  const focusSnap = callSync(focusHandler, command("snap", "snapshot", {}));
  focusButton.focus = function focus(options) {
    focusButton.focusCalls = (focusButton.focusCalls || 0) + 1;
    focusButton.focusOptions = options;
    throw new Error("focus failed");
  };
  const focusFailed = callSync(focusHandler, command("click", "click", {
    snapshot_id: focusSnap.result.snapshot_id,
    ref: firstRef(focusSnap.result.text),
  }));
  assert.match(focusFailed.error, /focus failed/u);
  assert.ok(focusFailed.error.length <= 200);
  assert.equal(focusButton.focusCalls, 1);
  assert.deepEqual(focusButton.focusOptions, { preventScroll: true });
  assert.equal(focusButton._clickCount, 0);

  const setterFixture = createFixture();
  const setterInput = element(setterFixture.document, "input", { "aria-label": "Name", value: "old" });
  setterFixture.body.appendChild(setterInput);
  const { handler: setterHandler } = makeHandler(setterFixture);
  const setterSnap = callSync(setterHandler, command("snap", "snapshot", {}));
  setterFixture.window.HTMLInputElement = undefined;
  const setterFailed = callSync(setterHandler, command("fill", "fill", {
    snapshot_id: setterSnap.result.snapshot_id,
    ref: firstRef(setterSnap.result.text),
    text: "new",
  }));
  assert.match(setterFailed.error, /native value setter is not available/u);
  assert.equal(setterInput.value, "old");

  const inputEventFixture = createFixture();
  const inputEventInput = element(inputEventFixture.document, "input", { "aria-label": "Name" });
  inputEventFixture.body.appendChild(inputEventInput);
  const { handler: inputEventHandler } = makeHandler(inputEventFixture);
  const inputEventSnap = callSync(inputEventHandler, command("snap", "snapshot", {}));
  inputEventFixture.window.InputEvent = undefined;
  const inputEventFailed = callSync(inputEventHandler, command("fill", "fill", {
    snapshot_id: inputEventSnap.result.snapshot_id,
    ref: firstRef(inputEventSnap.result.text),
    text: "x",
  }));
  assert.match(inputEventFailed.error, /DOM events are not available/u);
  assert.equal(inputEventFixture.document.createEventCalls, 0);

  const eventFixture = createFixture();
  const eventInput = element(eventFixture.document, "input", { "aria-label": "Name" });
  eventFixture.body.appendChild(eventInput);
  const { handler: eventHandler } = makeHandler(eventFixture);
  const eventSnap = callSync(eventHandler, command("snap", "snapshot", {}));
  eventFixture.window.Event = undefined;
  const eventFailed = callSync(eventHandler, command("fill", "fill", {
    snapshot_id: eventSnap.result.snapshot_id,
    ref: firstRef(eventSnap.result.text),
    text: "x",
  }));
  assert.match(eventFailed.error, /DOM events are not available/u);
  assert.equal(eventFixture.document.createEventCalls, 0);

  const keyFixture = createFixture();
  const keyButton = element(keyFixture.document, "button", {}, "Go");
  keyFixture.body.appendChild(keyButton);
  const { handler: keyHandler } = makeHandler(keyFixture);
  const keySnap = callSync(keyHandler, command("snap", "snapshot", {}));
  keyFixture.window.KeyboardEvent = undefined;
  const keyFailed = callSync(keyHandler, command("press", "press", {
    snapshot_id: keySnap.result.snapshot_id,
    ref: firstRef(keySnap.result.text),
    key: "Enter",
  }));
  assert.match(keyFailed.error, /DOM events are not available/u);
  assert.equal(keyButton._clickCount, 0);

  const scrollFixture = createFixture();
  const { document: scrollDocument, body: scrollBody } = scrollFixture;
  const container = element(scrollDocument, "div", { id: "scroller" });
  container.style.overflowY = "auto";
  container.scrollHeight = 1000;
  container.clientHeight = 100;
  const target = element(scrollDocument, "button", {}, "Target");
  container.appendChild(target);
  scrollBody.appendChild(container);
  const { handler: scrollHandler } = makeHandler(scrollFixture);
  const scrollSnap = callSync(scrollHandler, command("snap", "snapshot", {}));
  const scrollRefs = Array.from(scrollSnap.result.text.matchAll(/@e\d+/g), (match) => match[0]);
  const scrollTargetRef = scrollRefs[scrollRefs.length - 1];
  container.scrollBy = function scrollBy(options) {
    container.scrollCalls = (container.scrollCalls || 0) + 1;
    container.lastScrollOptions = options;
    throw new Error("scroll failed");
  };
  const scrollFailed = callSync(scrollHandler, command("scroll-fail", "scroll", {
    snapshot_id: scrollSnap.result.snapshot_id,
    ref: scrollTargetRef,
    direction: "down",
    pixels: 400,
  }));
  assert.match(scrollFailed.error, /scroll failed/u);
  assert.ok(scrollFailed.error.length <= 200);
  assert.equal(container.scrollCalls, 1);
  assert.deepEqual(container.lastScrollOptions, { left: 0, top: 400, behavior: "instant" });
  assert.equal(container.scrollTop, 0);
  assert.equal(container.scrollLeft, 0);

  const okFixture = createFixture();
  const okContainer = element(okFixture.document, "div", {});
  okContainer.style.overflowX = "auto";
  okContainer.scrollWidth = 1000;
  okContainer.clientWidth = 100;
  const okTarget = element(okFixture.document, "button", {}, "Target");
  okContainer.appendChild(okTarget);
  okFixture.body.appendChild(okContainer);
  const { handler: okHandler } = makeHandler(okFixture);
  const okSnap = callSync(okHandler, command("snap", "snapshot", {}));
  const okRefs = Array.from(okSnap.result.text.matchAll(/@e\d+/g), (match) => match[0]);
  const okTargetRef = okRefs[okRefs.length - 1];
  okContainer._scrollCalls = [];
  const scrollOk = callSync(okHandler, command("scroll-ok", "scroll", {
    snapshot_id: okSnap.result.snapshot_id,
    ref: okTargetRef,
    direction: "right",
    pixels: 120,
  }));
  assert.ok(scrollOk.result.text.includes("Scrolled right 120 pixels"));
  assert.equal(okContainer._scrollCalls.length, 1);
  assert.deepEqual(okContainer._scrollCalls[0], { left: 120, top: 0, behavior: "instant" });
});

test("unsupported key semantics reject before dispatching events", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const input = element(document, "input", { "aria-label": "Name" });
  const area = element(document, "textarea", { "aria-label": "Notes" });
  body.appendChild(input);
  body.appendChild(area);
  let keydowns = 0;
  input.addEventListener("keydown", () => { keydowns += 1; });
  area.addEventListener("keydown", () => { keydowns += 1; });
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const refs = Array.from(snapshot.result.text.matchAll(/@e\d+/g), (match) => match[0]);
  for (const [index, key] of [["0", "Tab"], ["0", "ArrowDown"], ["0", " "], ["1", "Enter"]]) {
    const result = callSync(handler, command(`press-${key}`, "press", {
      snapshot_id: snapshot.result.snapshot_id,
      ref: refs[Number(index)],
      key,
    }));
    assert.ok(result.error, `expected error for ${key}`);
  }
  assert.equal(keydowns, 0);
});

test("generic errors use bounded sanitized Error.message and stay generic for non-errors", () => {
  const fixture = createFixture();
  const { document, body } = fixture;
  const button = element(document, "button", {}, "Run");
  body.appendChild(button);
  const { handler } = makeHandler(fixture);
  const snapshot = callSync(handler, command("snap", "snapshot", {}));
  const snapshotID = snapshot.result.snapshot_id;
  const ref = firstRef(snapshot.result.text);

  button.focus = () => { throw new Error(`focus failed\n\u0000${"x".repeat(500)}`); };
  const longError = callSync(handler, command("click-long", "click", { snapshot_id: snapshotID, ref }));
  assert.match(longError.error, /^focus failed/u);
  assert.ok(longError.error.length <= 200);
  assert.ok(!longError.error.includes("\n"));

  button.focus = () => { throw "raw secret string"; };
  const nonError = callSync(handler, command("click-non-error", "click", { snapshot_id: snapshotID, ref }));
  assert.equal(nonError.error, "Content script error");
});

test("content initialization does not swallow setup errors", () => {
  const source = fs.readFileSync(new URL("./content.js", import.meta.url), "utf8");
  const context = {
    chrome: { runtime: { onMessage: { addListener() {} } } },
    document: { nodeType: 9, defaultView: null },
  };
  assert.throws(() => vm.runInNewContext(source, context), /snapshot helper is not available/u);
});

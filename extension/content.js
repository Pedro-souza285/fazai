(() => {
  "use strict";

  const MAX_ID_CHARS = 128;
  const MAX_SNAPSHOT_ID_CHARS = 128;
  const MAX_REF_CHARS = 32;
  const MAX_FILL_CHARS = 10000;
  const MAX_SELECT_VALUE_CHARS = 1000;
  const MAX_SCROLL_PIXELS = 10000;
  const MAX_SCROLL_ANCESTORS = 100;
  const MAX_SELECT_OPTIONS = 500;
  const MAX_TEXT_CHARS = 8000;
  const PAGE_TEXT_MAX_NODES = 3000;
  const MAX_TITLE_CHARS = 200;
  const MAX_ERROR_CHARS = 200;
  const UNKNOWN_EFFECT_ERROR = "Browser action outcome unknown; check before retrying";
  const MAX_LINK_ANCESTORS = 100;
  const MAX_KEY_CHARS = 32;
  const MAX_SELECTOR_CHARS = 512;
  const MAX_WAIT_TIMEOUT_MS = 30000;
  const DEFAULT_WAIT_TIMEOUT_MS = 5000;
  const MAX_DEADLINE_WINDOW_MS = 30000;
  const WAIT_POLL_MS = 200;
  const MAX_WAIT_MATCHES = 512;
  const MAX_CANCELLED_IDS = 128;
  const MAX_FORM_CONTROLS = 1000;

  const METHODS = new Set(["snapshot", "click", "fill", "select", "press", "scroll", "text", "wait"]);
  const TEXT_INPUT_TYPES = new Set([
    "text", "search", "email", "tel", "url", "password", "number",
    "date", "datetime-local", "month", "week", "time",
  ]);
  const EDITING_KEYS = new Set([
    "Backspace", "Delete", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight",
    "Home", "End", "PageUp", "PageDown",
  ]);
  const KEY_DEFINITIONS = new Map(Object.entries({
    enter: { key: "Enter", code: "Enter" },
    space: { key: " ", code: "Space" },
    spacebar: { key: " ", code: "Space" },
    escape: { key: "Escape", code: "Escape" },
    esc: { key: "Escape", code: "Escape" },
    tab: { key: "Tab", code: "Tab" },
    backspace: { key: "Backspace", code: "Backspace" },
    delete: { key: "Delete", code: "Delete" },
    arrowup: { key: "ArrowUp", code: "ArrowUp" },
    arrowdown: { key: "ArrowDown", code: "ArrowDown" },
    arrowleft: { key: "ArrowLeft", code: "ArrowLeft" },
    arrowright: { key: "ArrowRight", code: "ArrowRight" },
    home: { key: "Home", code: "Home" },
    end: { key: "End", code: "End" },
    pageup: { key: "PageUp", code: "PageUp" },
    pagedown: { key: "PageDown", code: "PageDown" },
  }));

  // Supported keys are the fixed control keys above. Printable keys are rejected.
  // Native Enter/Space activation is limited to real HTML controls; custom ARIA
  // controls receive the key events and let the page's own handlers act once.
  const SUPPORTED_KEYS = Object.freeze(Array.from(new Set(Array.from(KEY_DEFINITIONS.values(), (item) => item.key))));
  const ENVELOPE_KEYS = Object.freeze(["type", "id", "method", "args", "deadline_ms"]);
  const CANCEL_KEYS = Object.freeze(["type", "id"]);
  const ARG_KEYS = Object.freeze({
    snapshot: Object.freeze({ required: [], optional: [] }),
    click: Object.freeze({ required: ["snapshot_id", "ref"], optional: [] }),
    fill: Object.freeze({ required: ["snapshot_id", "ref", "text"], optional: [] }),
    select: Object.freeze({ required: ["snapshot_id", "ref", "value"], optional: [] }),
    press: Object.freeze({ required: ["snapshot_id", "ref", "key"], optional: [] }),
    scroll: Object.freeze({ required: ["snapshot_id", "ref", "direction", "pixels"], optional: [] }),
    text: Object.freeze({ required: [], optional: ["snapshot_id", "ref"] }),
    wait: Object.freeze({ required: ["selector"], optional: ["timeout_ms"] }),
  });
  const REF_PATTERN = /^@e[1-9]\d*$/u;

  class ContentError extends Error {}

  function fail(message) {
    throw new ContentError(boundedMessage(message) || "Command failed");
  }

  function hasOwn(object, key) {
    return Object.prototype.hasOwnProperty.call(object, key);
  }

  function isPlainObject(value) {
    return value !== null && typeof value === "object" && !Array.isArray(value);
  }

  function hasExactKeys(value, keys) {
    if (!isPlainObject(value)) return false;
    const actual = Object.keys(value);
    if (actual.length !== keys.length) return false;
    return keys.every((key) => hasOwn(value, key));
  }

  function normalizeSpaces(value) {
    return String(value ?? "").replace(/\s+/gu, " ").trim();
  }

  function boundedMessage(value) {
    const raw = String(value ?? "").slice(0, MAX_ERROR_CHARS * 4).replace(/[\u0000-\u001f\u007f]+/gu, " ");
    return clip(normalizeSpaces(raw), MAX_ERROR_CHARS);
  }

  function clip(value, maxChars) {
    const chars = Array.from(String(value ?? ""));
    if (chars.length <= maxChars) return chars.join("");
    if (maxChars <= 1) return "…".slice(0, Math.max(0, maxChars));
    return `${chars.slice(0, maxChars - 1).join("")}…`;
  }

  function tagName(element) {
    return String(element.localName || element.tagName || "").toLowerCase();
  }

  function inputType(element) {
    if (tagName(element) !== "input") return "";
    return String(element.getAttribute("type") || element.type || "text").toLowerCase();
  }

  function ariaTrue(element, name) {
    return typeof element.getAttribute === "function" && String(element.getAttribute(name) || "").toLowerCase() === "true";
  }

  function isContentEditable(element) {
    if (element.isContentEditable === true) return true;
    if (typeof element.getAttribute !== "function") return false;
    const value = element.getAttribute("contenteditable");
    return value !== null && value.toLowerCase() !== "false";
  }

  function isReadOnly(element) {
    return element.readOnly === true ||
      (typeof element.hasAttribute === "function" && element.hasAttribute("readonly")) ||
      ariaTrue(element, "aria-readonly");
  }

  function isTextEditingTarget(element) {
    const tag = tagName(element);
    return (tag === "input" && TEXT_INPUT_TYPES.has(inputType(element))) || tag === "textarea" || isContentEditable(element);
  }

  function closestForm(element) {
    if (element.form && element.form.nodeType === 1) return element.form;
    for (let node = element.parentElement; node; node = node.parentElement) {
      if (tagName(node) === "form") return node;
    }
    return null;
  }

  function isImplicitSubmitter(element) {
    return tagName(element) === "input" && TEXT_INPUT_TYPES.has(inputType(element)) && closestForm(element) !== null;
  }

  function isNativeButtonLike(element) {
    const tag = tagName(element);
    if (tag === "button") return true;
    return tag === "input" && ["button", "submit", "reset", "image"].includes(inputType(element));
  }

  function isNativeCheckable(element) {
    return tagName(element) === "input" && ["checkbox", "radio"].includes(inputType(element));
  }

  function isLink(element) {
    return ["a", "area"].includes(tagName(element)) && typeof element.hasAttribute === "function" && element.hasAttribute("href");
  }

  function assertSafeLinkTarget(link) {
    if (link.hasAttribute("download")) fail("download links are not supported");
    let href;
    try {
      href = link.href;
    } catch (_) {
      fail("link destination must be http or https");
    }
    if (typeof href !== "string" || href.length === 0) fail("link destination must be http or https");
    let parsed;
    try {
      parsed = new URL(href);
    } catch (_) {
      fail("link destination must be http or https");
    }
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      fail("link destination must be http or https");
    }
  }

  function assertSafeLink(element) {
    let node = element;
    for (let depth = 0; node && depth < MAX_LINK_ANCESTORS; depth += 1) {
      if (node.nodeType === 1 && isLink(node)) assertSafeLinkTarget(node);
      node = node.parentElement;
    }
    // Failing open past the cap could hide an unsafe link ancestor.
    if (node) fail("link ancestry is too deep to verify");
  }

  function validRuntimeId(value) {
    return typeof value === "string" && value.length > 0 && value.trim() === value;
  }

  function resolveRuntimeId(env) {
    let candidate;
    if (hasOwn(env, "runtimeId")) candidate = env.runtimeId;
    else if (typeof globalThis !== "undefined" && globalThis.chrome && globalThis.chrome.runtime) {
      candidate = globalThis.chrome.runtime.id;
    }
    return validRuntimeId(candidate) ? candidate : "";
  }

  function keyActivation(element, key) {
    if (key === "Enter") {
      if (isNativeButtonLike(element) || isLink(element) || tagName(element) === "summary") return "click";
      if (isImplicitSubmitter(element)) return "submit";
      return "none";
    }
    if (key === " ") {
      if (isNativeButtonLike(element) || isNativeCheckable(element) || tagName(element) === "summary") return "click";
    }
    return "none";
  }

  function unsupportedKeyDefault(element, key) {
    if (key === "Tab") return "Tab focus traversal is not supported";
    const tag = tagName(element);
    if (tag === "select" && (key === " " || key === "Enter" || EDITING_KEYS.has(key))) {
      return "select keyboard defaults are not supported";
    }
    if (!isTextEditingTarget(element)) return "";
    if (key === "Enter") {
      if (tag === "textarea" || isContentEditable(element)) return "Enter editing defaults are not supported";
      return "";
    }
    if (key === " ") return "Space text entry is not supported";
    if (EDITING_KEYS.has(key)) return "editing key defaults are not supported";
    return "";
  }

  function normalizeKey(value) {
    if (typeof value !== "string" || value.length === 0 || value.length > MAX_KEY_CHARS) fail("invalid key");
    const lookup = value === " " ? "space" : value.trim().toLowerCase();
    const definition = KEY_DEFINITIONS.get(lookup);
    if (!definition) fail(`unsupported key ${clip(value, 24)}`);
    return { key: definition.key, code: definition.code, label: definition.key === " " ? "Space" : definition.key };
  }

  function createContentHandler(env = {}) {
    const doc = env.document || (typeof document !== "undefined" ? document : null);
    if (!doc || doc.nodeType !== 9) throw new Error("content script requires a document");
    const win = env.window || doc.defaultView || (typeof window !== "undefined" ? window : globalThis);
    const snapshotApi = env.snapshotApi || globalThis.fazaiSnapshot;
    if (!snapshotApi || typeof snapshotApi.createSnapshotState !== "function" ||
        typeof snapshotApi.isVisible !== "function" || typeof snapshotApi.visibleText !== "function") {
      throw new Error("snapshot helper is not available");
    }
    const snapshots = snapshotApi.createSnapshotState();
    const runtimeId = resolveRuntimeId(env);
    const now = typeof env.now === "function" ? env.now : () => Date.now();
    const setTimeoutFn = typeof env.setTimeout === "function" ? env.setTimeout : (callback, delay) => {
      if (win && typeof win.setTimeout === "function") return win.setTimeout(callback, delay);
      return globalThis.setTimeout(callback, delay);
    };
    const clearTimeoutFn = typeof env.clearTimeout === "function" ? env.clearTimeout : (handle) => {
      if (win && typeof win.clearTimeout === "function") return win.clearTimeout(handle);
      globalThis.clearTimeout(handle);
    };
    const setIntervalFn = typeof env.setInterval === "function" ? env.setInterval : (callback, delay) => {
      if (win && typeof win.setInterval === "function") return win.setInterval(callback, delay);
      return globalThis.setInterval(callback, delay);
    };
    const clearIntervalFn = typeof env.clearInterval === "function" ? env.clearInterval : (handle) => {
      if (win && typeof win.clearInterval === "function") return win.clearInterval(handle);
      globalThis.clearInterval(handle);
    };
    const MutationObserverCtor = hasOwn(env, "MutationObserver") ? env.MutationObserver :
      (win && typeof win.MutationObserver === "function" ? win.MutationObserver : globalThis.MutationObserver);

    const active = new Map();
    const cancelled = new Set();

    function currentURL() {
      try {
        if (typeof doc.URL === "string") return doc.URL;
      } catch (_) { /* no URL available */ }
      return "";
    }

    function currentTitle() {
      let raw = "";
      try {
        raw = typeof doc.title === "string" ? doc.title : String(doc.title || "");
      } catch (_) { raw = ""; }
      return clip(normalizeSpaces(raw.slice(0, MAX_TITLE_CHARS * 4)), MAX_TITLE_CHARS);
    }

    function makeResult(text, snapshotID) {
      return {
        text: String(text ?? ""),
        snapshot_id: snapshotID || "",
        url: currentURL(),
        title: currentTitle(),
      };
    }

    function errorText(error) {
      if (error instanceof ContentError) return error.message;
      if (error && typeof error === "object" && typeof error.message === "string") {
        const message = boundedMessage(error.message);
        if (message) return message;
      }
      return "Content script error";
    }

    function assertLive(operation, deadline) {
      if (operation.cancelled) {
        if (operation.effectDispatched) fail(UNKNOWN_EFFECT_ERROR);
        fail("Canceled");
      }
      if (now() >= deadline) {
        if (operation.effectDispatched) fail(UNKNOWN_EFFECT_ERROR);
        fail("Command deadline exceeded");
      }
    }

    function performEffect(operation, deadline, effect) {
      assertLive(operation, deadline);
      operation.effectDispatched = true;
      try {
        return effect();
      } catch (error) {
        if (operation.cancelled || now() >= deadline) fail(UNKNOWN_EFFECT_ERROR);
        throw error;
      }
    }

    function dispatchEffect(element, event, operation, deadline) {
      return performEffect(operation, deadline, () => dispatch(element, event));
    }

    function validateID(id) {
      return typeof id === "string" && id.length > 0 && id.length <= MAX_ID_CHARS;
    }

    function rememberCancelled(id) {
      if (cancelled.has(id)) return;
      cancelled.add(id);
      if (cancelled.size > MAX_CANCELLED_IDS) cancelled.delete(cancelled.values().next().value);
    }

    function handleCancel(id) {
      if (!validateID(id)) return;
      const operation = active.get(id);
      if (operation) {
        operation.cancelled = true;
        if (typeof operation.cancelFn === "function") operation.cancelFn();
        return;
      }
      rememberCancelled(id);
    }

    function validateEnvelope(message) {
      if (!hasExactKeys(message, ENVELOPE_KEYS) || message.type !== "fazai") fail("invalid command envelope");
      if (!validateID(message.id)) fail("invalid command id");
      if (typeof message.method !== "string" || !METHODS.has(message.method)) fail("unsupported method");
      if (!isPlainObject(message.args)) fail("invalid arguments");
      if (!Number.isSafeInteger(message.deadline_ms) || message.deadline_ms <= 0) fail("invalid deadline");
      const remaining = message.deadline_ms - now();
      if (remaining <= 0) fail("Command deadline exceeded");
      if (remaining > MAX_DEADLINE_WINDOW_MS) fail("deadline is too far in the future");
      return { id: message.id, method: message.method, args: message.args, deadline: message.deadline_ms };
    }

    function validateArgKeys(method, args) {
      const schema = ARG_KEYS[method];
      if (!schema) fail("unsupported method");
      const allowed = new Set([...schema.required, ...schema.optional]);
      for (const key of Object.keys(args)) {
        if (!allowed.has(key)) fail(`unexpected argument ${clip(key, 32)}`);
      }
      for (const key of schema.required) {
        if (!hasOwn(args, key)) fail(`missing argument ${key}`);
      }
    }

    function refPair(args, required) {
      const hasSnapshotID = hasOwn(args, "snapshot_id");
      const hasRef = hasOwn(args, "ref");
      if (hasSnapshotID !== hasRef) fail("snapshot_id and ref are required together");
      if (!hasSnapshotID) {
        if (required) fail("snapshot_id and ref are required");
        return null;
      }
      if (typeof args.snapshot_id !== "string" || args.snapshot_id.length === 0 ||
          args.snapshot_id.length > MAX_SNAPSHOT_ID_CHARS) fail("invalid snapshot_id");
      if (typeof args.ref !== "string" || args.ref.length > MAX_REF_CHARS || !REF_PATTERN.test(args.ref)) {
        fail("invalid element ref");
      }
      return { snapshotID: args.snapshot_id, ref: args.ref };
    }

    function resolveRef(pair, operation, deadline) {
      assertLive(operation, deadline);
      try {
        return snapshots.resolve(doc, pair.snapshotID, pair.ref);
      } catch (error) {
        const message = error && typeof error.message === "string" ? error.message : "snapshot target is unavailable";
        fail(boundedMessage(message) || "snapshot target is unavailable");
      }
    }

    function revalidateSame(pair, operation, deadline, expected) {
      const current = resolveRef(pair, operation, deadline);
      if (current !== expected) fail("element changed since snapshot");
      return current;
    }

    function revalidateAfterEffect(pair, operation, deadline, expected) {
      assertLive(operation, deadline);
      let current;
      try {
        current = snapshots.resolve(doc, pair.snapshotID, pair.ref);
      } catch (_) {
        return null;
      }
      return current === expected ? current : null;
    }

    function focusAndRevalidate(element, pair, operation, deadline) {
      if (typeof element.focus !== "function") fail("element cannot be focused");
      performEffect(operation, deadline, () => element.focus({ preventScroll: true }));
      return revalidateSame(pair, operation, deadline, element);
    }

    function requireClickable(element) {
      if (typeof element.click !== "function") fail("element cannot be clicked");
    }

    function opSnapshot(operation, deadline) {
      assertLive(operation, deadline);
      const result = snapshots.snapshot(doc);
      assertLive(operation, deadline);
      return makeResult(result.text, result.snapshot_id);
    }

    function opClick(args, operation, deadline) {
      const pair = refPair(args, true);
      let element = resolveRef(pair, operation, deadline);
      requireClickable(element);
      assertSafeLink(element);
      element = focusAndRevalidate(element, pair, operation, deadline);
      requireClickable(element);
      assertSafeLink(element);
      performEffect(operation, deadline, () => element.click());
      return makeResult(`Clicked ${pair.ref}.`, pair.snapshotID);
    }

    function setNativeValue(element, constructorName, value) {
      const constructor = win && win[constructorName];
      const descriptor = constructor && constructor.prototype
        ? Object.getOwnPropertyDescriptor(constructor.prototype, "value")
        : null;
      if (!descriptor || typeof descriptor.set !== "function") fail("native value setter is not available");
      descriptor.set.call(element, value);
    }

    function createEvent(type, cancelable = false) {
      if (!win || typeof win.Event !== "function") fail("DOM events are not available");
      return new win.Event(type, { bubbles: true, cancelable });
    }

    function createInputEvent(text) {
      if (!win || typeof win.InputEvent !== "function") fail("DOM events are not available");
      return new win.InputEvent("input", {
        bubbles: true, cancelable: false, inputType: "insertText", data: text,
      });
    }

    function createKeyboardEvent(type, keyInfo) {
      if (!win || typeof win.KeyboardEvent !== "function") fail("DOM events are not available");
      return new win.KeyboardEvent(type, {
        key: keyInfo.key, code: keyInfo.code, bubbles: true, cancelable: true,
      });
    }

    function dispatch(element, event) {
      if (!element || typeof element.dispatchEvent !== "function") fail("DOM events are not available");
      return element.dispatchEvent(event) !== false;
    }

    function validateFillTarget(element, pair) {
      if (!isTextEditingTarget(element)) fail(`element ${pair.ref} is not a text field`);
      if (isReadOnly(element)) fail(`element ${pair.ref} is read-only`);
    }

    function opFill(args, operation, deadline) {
      const pair = refPair(args, true);
      if (typeof args.text !== "string" || args.text.length > MAX_FILL_CHARS) fail("invalid fill text");
      let element = resolveRef(pair, operation, deadline);
      validateFillTarget(element, pair);
      element = focusAndRevalidate(element, pair, operation, deadline);
      validateFillTarget(element, pair);

      const tag = tagName(element);
      if (tag === "input" || tag === "textarea") {
        performEffect(operation, deadline, () => {
          setNativeValue(element, tag === "input" ? "HTMLInputElement" : "HTMLTextAreaElement", args.text);
        });
        if (element.value !== args.text) fail("the field did not accept the requested value");
      } else {
        performEffect(operation, deadline, () => { element.textContent = args.text; });
      }
      dispatchEffect(element, createInputEvent(args.text), operation, deadline);
      element = revalidateSame(pair, operation, deadline, element);
      validateFillTarget(element, pair);
      assertLive(operation, deadline);
      dispatchEffect(element, createEvent("change"), operation, deadline);
      return makeResult(`Filled ${pair.ref}.`, pair.snapshotID);
    }

    function optionList(select) {
      const options = select.options;
      if (!options || typeof options.length !== "number") fail("select has no options");
      if (options.length === 0) fail("select has no options");
      if (options.length > MAX_SELECT_OPTIONS) fail("select has too many options");
      return Array.from(options);
    }

    function optionValue(option) {
      const value = option.value;
      return typeof value === "string" ? value : normalizeSpaces(option.textContent);
    }

    function optionLabel(option) {
      const label = option.label;
      return normalizeSpaces(typeof label === "string" && label ? label : option.textContent);
    }

    function optionDisabled(option) {
      if (option.disabled === true) return true;
      const parent = option.parentElement;
      return parent !== null && tagName(parent) === "optgroup" && parent.disabled === true;
    }

    function chooseOption(select, value) {
      const options = optionList(select);
      let matches = options.filter((option) => optionValue(option) === value);
      if (matches.length === 0) {
        const wanted = normalizeSpaces(value);
        matches = options.filter((option) => optionLabel(option) === wanted);
      }
      if (matches.length === 0) fail("select option was not found");
      if (matches.length > 1) fail("select option is ambiguous");
      if (optionDisabled(matches[0])) fail("select option is disabled");
      return matches[0];
    }

    function opSelect(args, operation, deadline) {
      const pair = refPair(args, true);
      if (typeof args.value !== "string" || args.value.length > MAX_SELECT_VALUE_CHARS) fail("invalid select value");
      let element = resolveRef(pair, operation, deadline);
      if (tagName(element) !== "select") fail(`element ${pair.ref} is not a select control`);
      element = focusAndRevalidate(element, pair, operation, deadline);
      if (tagName(element) !== "select") fail(`element ${pair.ref} is not a select control`);
      const option = chooseOption(element, args.value);
      performEffect(operation, deadline, () => {
        setNativeValue(element, "HTMLSelectElement", optionValue(option));
      });
      dispatchEffect(element, createInputEvent(""), operation, deadline);
      element = revalidateSame(pair, operation, deadline, element);
      if (tagName(element) !== "select") fail(`element ${pair.ref} is not a select control`);
      assertLive(operation, deadline);
      dispatchEffect(element, createEvent("change"), operation, deadline);
      return makeResult(`Selected an option on ${pair.ref}.`, pair.snapshotID);
    }

    function isDisabledControl(element) {
      if (element.disabled === true || (typeof element.hasAttribute === "function" && element.hasAttribute("disabled"))) {
        return true;
      }
      if (ariaTrue(element, "aria-disabled")) return true;
      for (let node = element.parentElement; node; node = node.parentElement) {
        if (ariaTrue(node, "aria-disabled")) return true;
        if (tagName(node) === "fieldset" && (node.disabled === true || node.hasAttribute("disabled"))) return true;
      }
      return false;
    }

    function isSubmitButton(element) {
      const tag = tagName(element);
      if (tag === "button") {
        const type = String(element.getAttribute("type") || element.type || "submit").toLowerCase();
        return type === "submit";
      }
      return tag === "input" && ["submit", "image"].includes(inputType(element));
    }

    function formControls(form) {
      const controls = form.elements;
      if (!controls || typeof controls.length !== "number") return [];
      if (controls.length > MAX_FORM_CONTROLS) fail("form has too many controls");
      const result = [];
      for (let index = 0; index < controls.length; index += 1) {
        const control = controls[index];
        if (control) result.push(control);
      }
      return result;
    }

    function defaultSubmitter(controls) {
      for (const control of controls) {
        if (isSubmitButton(control)) return control;
      }
      return null;
    }

    function isBlockingImplicitInput(control) {
      return tagName(control) === "input" && TEXT_INPUT_TYPES.has(inputType(control));
    }

    function submitForm(element, operation, deadline) {
      const form = closestForm(element);
      if (!form) fail("no form can be submitted");
      const controls = formControls(form);
      const submitter = defaultSubmitter(controls);
      if (submitter) {
        if (isDisabledControl(submitter)) return;
        performEffect(operation, deadline, () => submitter.click());
        return;
      }
      let blockingInputs = 0;
      for (const control of controls) {
        if (isBlockingImplicitInput(control)) {
          blockingInputs += 1;
          if (blockingInputs > 1) return;
        }
      }
      if (typeof form.requestSubmit !== "function") fail("form submission is not supported");
      performEffect(operation, deadline, () => form.requestSubmit());
    }

    function performKeyDefault(element, action, operation, deadline) {
      if (action === "click") {
        requireClickable(element);
        assertSafeLink(element);
        performEffect(operation, deadline, () => element.click());
      } else if (action === "submit") {
        submitForm(element, operation, deadline);
      }
    }

    function assertKeySemantics(element, keyInfo) {
      const unsupported = unsupportedKeyDefault(element, keyInfo.key);
      if (unsupported) fail(unsupported);
    }

    function opPress(args, operation, deadline) {
      const pair = refPair(args, true);
      const keyInfo = normalizeKey(args.key);
      let element = resolveRef(pair, operation, deadline);
      assertKeySemantics(element, keyInfo);
      assertSafeLink(element);
      element = focusAndRevalidate(element, pair, operation, deadline);
      assertKeySemantics(element, keyInfo);
      assertSafeLink(element);

      const downEvent = createKeyboardEvent("keydown", keyInfo);
      const downAllowed = dispatchEffect(element, downEvent, operation, deadline);
      element = revalidateSame(pair, operation, deadline, element);
      assertKeySemantics(element, keyInfo);
      assertSafeLink(element);

      if (keyInfo.key === "Enter") {
        if (downAllowed) {
          const action = keyActivation(element, keyInfo.key);
          if (action !== "none") {
            performKeyDefault(element, action, operation, deadline);
            const current = revalidateAfterEffect(pair, operation, deadline, element);
            if (!current) {
              return makeResult(`Pressed ${keyInfo.label} on ${pair.ref}. Take a fresh snapshot.`, pair.snapshotID);
            }
            element = current;
          }
        }
        assertLive(operation, deadline);
        const upEvent = createKeyboardEvent("keyup", keyInfo);
        dispatchEffect(element, upEvent, operation, deadline);
        return makeResult(`Pressed ${keyInfo.label} on ${pair.ref}.`, pair.snapshotID);
      }

      assertLive(operation, deadline);
      const upEvent = createKeyboardEvent("keyup", keyInfo);
      const upAllowed = dispatchEffect(element, upEvent, operation, deadline);
      element = revalidateSame(pair, operation, deadline, element);
      assertKeySemantics(element, keyInfo);
      assertSafeLink(element);
      if (keyInfo.key === " " && downAllowed && upAllowed) {
        const action = keyActivation(element, keyInfo.key);
        if (action !== "none") {
          performKeyDefault(element, action, operation, deadline);
        }
      }
      return makeResult(`Pressed ${keyInfo.label} on ${pair.ref}.`, pair.snapshotID);
    }

    function validateScrollArgs(args) {
      if (!["up", "down", "left", "right"].includes(args.direction)) fail("invalid scroll direction");
      if (!Number.isSafeInteger(args.pixels) || args.pixels < 1 || args.pixels > MAX_SCROLL_PIXELS) {
        fail("invalid scroll pixels");
      }
      return args.pixels;
    }

    function computedStyle(element) {
      if (!win || typeof win.getComputedStyle !== "function") return element.style || {};
      return win.getComputedStyle(element) || {};
    }

    function scrollableOnAxis(element, axis) {
      const style = computedStyle(element);
      const overflow = axis === "y" ? (style.overflowY || style.overflow || "") : (style.overflowX || style.overflow || "");
      if (!/^(auto|scroll|hidden|overlay)$/u.test(String(overflow))) return false;
      if (axis === "y") return (element.scrollHeight || 0) > (element.clientHeight || 0);
      return (element.scrollWidth || 0) > (element.clientWidth || 0);
    }

    function scrollContainer(element, axis) {
      let node = element;
      for (let depth = 0; node && node.nodeType === 1 && depth < MAX_SCROLL_ANCESTORS; depth += 1) {
        if (node === doc.body || node === doc.documentElement) break;
        if (scrollableOnAxis(node, axis)) return node;
        node = node.parentElement;
      }
      return null;
    }

    function scrollByDelta(container, dx, dy) {
      const target = container || win;
      if (!target || typeof target.scrollBy !== "function") fail("scrolling is not supported");
      target.scrollBy({ left: dx, top: dy, behavior: "instant" });
    }

    function opScroll(args, operation, deadline) {
      const pair = refPair(args, true);
      const pixels = validateScrollArgs(args);
      let element = resolveRef(pair, operation, deadline);
      const axis = args.direction === "up" || args.direction === "down" ? "y" : "x";
      const container = scrollContainer(element, axis);
      const dx = args.direction === "right" ? pixels : args.direction === "left" ? -pixels : 0;
      const dy = args.direction === "down" ? pixels : args.direction === "up" ? -pixels : 0;
      element = revalidateSame(pair, operation, deadline, element);
      performEffect(operation, deadline, () => scrollByDelta(container, dx, dy));
      return makeResult(`Scrolled ${args.direction} ${pixels} pixels.`, pair.snapshotID);
    }

    function opText(args, operation, deadline) {
      const pair = refPair(args, false);
      assertLive(operation, deadline);
      if (pair) {
        const element = resolveRef(pair, operation, deadline);
        assertLive(operation, deadline);
        return makeResult(snapshotApi.visibleText(element, MAX_TEXT_CHARS, PAGE_TEXT_MAX_NODES), pair.snapshotID);
      }
      const root = doc.body || doc.documentElement;
      const text = root ? snapshotApi.visibleText(root, MAX_TEXT_CHARS, PAGE_TEXT_MAX_NODES) : "";
      return makeResult(text, "");
    }

    function visibleSelectorMatch(selector) {
      let nodes;
      try {
        nodes = doc.querySelectorAll(selector);
      } catch (_) {
        fail("invalid selector");
      }
      if (!nodes || typeof nodes.length !== "number") fail("selector search is not available");
      const count = Math.min(nodes.length, MAX_WAIT_MATCHES);
      for (let index = 0; index < count; index += 1) {
        const element = nodes[index];
        if (element && element.ownerDocument === doc && snapshotApi.isVisible(element)) return element;
      }
      return null;
    }

    function validateWait(args) {
      if (typeof args.selector !== "string" || args.selector.length > MAX_SELECTOR_CHARS ||
          args.selector.trim() === "") fail("invalid selector");
      let timeoutMS = DEFAULT_WAIT_TIMEOUT_MS;
      if (hasOwn(args, "timeout_ms")) {
        if (!Number.isSafeInteger(args.timeout_ms) || args.timeout_ms < 1 || args.timeout_ms > MAX_WAIT_TIMEOUT_MS) {
          fail("invalid timeout_ms");
        }
        timeoutMS = args.timeout_ms;
      }
      const match = visibleSelectorMatch(args.selector);
      return { selector: args.selector, timeoutMS, immediate: match !== null };
    }

    function startWait(spec, operation, deadline, finish) {
      let settled = false;
      let observer = null;
      let interval = null;
      let timer = null;
      let lastObserverCheck = null;

      function cleanup() {
        if (observer) {
          try { observer.disconnect(); } catch (_) { /* already disconnected */ }
          observer = null;
        }
        if (interval !== null) {
          clearIntervalFn(interval);
          interval = null;
        }
        if (timer !== null) {
          clearTimeoutFn(timer);
          timer = null;
        }
      }

      function settle(response) {
        if (settled) return;
        settled = true;
        operation.cancelFn = null;
        cleanup();
        finish(response);
      }

      function check() {
        if (settled) return;
        try {
          if (operation.cancelled) {
            settle({ error: "Canceled" });
            return;
          }
          if (now() >= deadline) {
            settle({ error: "Command deadline exceeded" });
            return;
          }
          if (visibleSelectorMatch(spec.selector)) settle({ result: makeResult("Selector became visible.", "") });
        } catch (error) {
          settle({ error: errorText(error) });
        }
      }

      function checkFromObserver() {
        if (settled) return;
        const at = now();
        if (lastObserverCheck !== null && at - lastObserverCheck < WAIT_POLL_MS) return;
        lastObserverCheck = at;
        check();
      }

      try {
        if (typeof MutationObserverCtor === "function") {
          try {
            observer = new MutationObserverCtor(checkFromObserver);
            observer.observe(doc.documentElement || doc.body || doc, { childList: true, subtree: true, attributes: true });
          } catch (_) {
            if (observer) {
              try { observer.disconnect(); } catch (_) { /* ignore cleanup failure */ }
              observer = null;
            }
          }
        }
        // CSS visibility can change without DOM mutations (media queries, stylesheet
        // rules, animations), so keep a bounded periodic check even with an observer.
        interval = setIntervalFn(check, WAIT_POLL_MS);
        const remaining = Math.max(0, deadline - now());
        timer = setTimeoutFn(() => {
          if (now() >= deadline) settle({ error: "Command deadline exceeded" });
          else settle({ error: `wait timed out after ${spec.timeoutMS} ms` });
        }, Math.min(remaining, spec.timeoutMS));
        operation.cancelFn = () => settle({ error: "Canceled" });
      } catch (error) {
        if (!settled) {
          settled = true;
          operation.cancelFn = null;
          cleanup();
          finish({ error: errorText(error) });
        }
      }
    }

    function runSync(method, args, operation, deadline) {
      switch (method) {
        case "snapshot": return opSnapshot(operation, deadline);
        case "click": return opClick(args, operation, deadline);
        case "fill": return opFill(args, operation, deadline);
        case "select": return opSelect(args, operation, deadline);
        case "press": return opPress(args, operation, deadline);
        case "scroll": return opScroll(args, operation, deadline);
        case "text": return opText(args, operation, deadline);
        default: fail("unsupported method");
      }
    }

    function isTrustedSender(sender) {
      return runtimeId.length > 0 && isPlainObject(sender) && sender.id === runtimeId && !sender.tab;
    }

    function onMessage(message, sender, sendResponse) {
      if (!isTrustedSender(sender)) return false;
      if (!isPlainObject(message)) return false;
      if (message.type === "fazai-cancel") {
        if (hasExactKeys(message, CANCEL_KEYS) && validateID(message.id)) handleCancel(message.id);
        return false;
      }
      if (message.type !== "fazai") return false;
      if (typeof sendResponse !== "function") return false;

      let command = null;
      let operation = null;
      let answered = false;
      const finish = (response) => {
        if (answered) return;
        answered = true;
        if (operation && command && active.get(command.id) === operation) active.delete(command.id);
        try { sendResponse(response); } catch (_) { /* terminal either way */ }
      };

      try {
        command = validateEnvelope(message);
      } catch (error) {
        finish({ error: errorText(error) });
        return false;
      }

      if (cancelled.has(command.id)) {
        cancelled.delete(command.id);
        finish({ error: "Canceled" });
        return false;
      }
      if (active.size > 0) {
        finish({ error: active.has(command.id) ? "duplicate command id" : "another command is active" });
        return false;
      }

      try {
        validateArgKeys(command.method, command.args);
      } catch (error) {
        finish({ error: errorText(error) });
        return false;
      }

      operation = { cancelled: false, effectDispatched: false, cancelFn: null };
      active.set(command.id, operation);

      if (command.method === "wait") {
        let spec;
        try {
          assertLive(operation, command.deadline);
          spec = validateWait(command.args);
        } catch (error) {
          finish({ error: errorText(error) });
          return false;
        }
        if (spec.immediate) {
          try {
            assertLive(operation, command.deadline);
            finish({ result: makeResult("Selector became visible.", "") });
          } catch (error) {
            finish({ error: errorText(error) });
          }
          return false;
        }
        startWait(spec, operation, command.deadline, finish);
        return true;
      }

      try {
        const result = runSync(command.method, command.args, operation, command.deadline);
        finish({ result });
      } catch (error) {
        finish({ error: errorText(error) });
      }
      return false;
    }

    return Object.freeze({ onMessage, supportedKeys: SUPPORTED_KEYS });
  }

  const api = Object.freeze({ createContentHandler, supportedKeys: SUPPORTED_KEYS });
  try {
    Object.defineProperty(globalThis, "fazaiContent", { value: api, configurable: true });
  } catch (_) {
    globalThis.fazaiContent = api;
  }

  const chromeApi = globalThis.chrome;
  if (chromeApi && chromeApi.runtime && chromeApi.runtime.onMessage &&
      typeof document !== "undefined" && !globalThis.__fazaiContentInstalled) {
    const handler = createContentHandler();
    chromeApi.runtime.onMessage.addListener(handler.onMessage);
    Object.defineProperty(globalThis, "__fazaiContentInstalled", { value: true, configurable: false });
  }
})();

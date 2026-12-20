(() => {
  "use strict";

  const ELEMENT_NODE = 1;
  const TEXT_NODE = 3;
  const DOCUMENT_NODE = 9;
  const MAX_SCAN_NODES = 3000;
  const MAX_INTERACTIVE = 120;
  const MAX_CONTEXT = 80;
  const MAX_OUTPUT_CHARS = 12000;
  const MAX_LABEL_CHARS = 100;
  const MAX_HREF_CHARS = 240;
  const MAX_CONTEXT_CHARS = 160;
  const MAX_TEXT_NODES = 64;
  const MAX_VISIBLE_TEXT_NODES = 3000;
  const MAX_NAME_REFERENCES = 8;
  const MAX_LABEL_ELEMENTS = 4;
  const MAX_LABELLEDBY_CHARS = 256;
  const MAX_ROLE_CHARS = 80;
  const TRUNCATION_RESERVE = 256;
  const ROLE_TOKEN = /^[a-z][a-z0-9-]*$/;

  const INTERACTIVE_ROLES = new Set([
    "button", "checkbox", "combobox", "link", "listbox", "menuitem", "menuitemcheckbox",
    "menuitemradio", "option", "radio", "searchbox", "slider", "spinbutton", "switch", "tab", "textbox", "treeitem",
  ]);
  const CONTEXT_ROLES = new Set([
    "alert", "article", "banner", "complementary", "contentinfo", "dialog", "form",
    "heading", "img", "main", "navigation", "region", "status",
  ]);
  const SKIP_TAGS = new Set([
    "base", "canvas", "embed", "head", "iframe", "link", "meta", "noscript",
    "object", "script", "style", "svg", "template", "title",
  ]);
  const INPUT_ROLES = {
    button: "button", checkbox: "checkbox", image: "button", number: "spinbutton", radio: "radio",
    range: "slider", reset: "button", search: "searchbox", submit: "button",
  };
  const TAG_ROLES = {
    article: "article", aside: "complementary", button: "button", dialog: "dialog", footer: "contentinfo",
    form: "form", header: "banner", img: "img", main: "main", nav: "navigation", section: "region",
    select: "combobox", summary: "button", textarea: "textbox",
  };

  let stateSequence = 0;

  function createSnapshotState() {
    const instanceID = `d${++stateSequence}-${randomID()}`;
    const refsByElement = new WeakMap();
    let nextRef = 1;
    let nextSnapshot = 1;
    let current = null;
    let stateDocument = null;

    function refForElement(element) {
      let ref = refsByElement.get(element);
      if (!ref) {
        ref = `@e${nextRef++}`;
        refsByElement.set(element, ref);
      }
      return ref;
    }

    function snapshot(document) {
      requireDocument(document);
      if (stateDocument && stateDocument !== document) throw new Error("document changed");
      stateDocument = document;
      const snapshotID = `snap-${instanceID}-${nextSnapshot++}`;
      const scan = scanDocument(document, refForElement);
      const rendered = renderSnapshot(snapshotID, scan);
      const elements = new Map();
      for (const entry of rendered.entries) elements.set(entry.ref, entry);
      current = { id: snapshotID, elements };
      return { text: rendered.text, snapshot_id: snapshotID };
    }

    function resolve(document, snapshotID, ref) {
      requireDocument(document);
      if (stateDocument && stateDocument !== document) throw new Error("document changed");
      if (!current || current.id !== snapshotID) throw new Error("stale snapshot id");
      if (typeof ref !== "string" || !/^@e[1-9]\d*$/.test(ref)) throw new Error("invalid element ref");
      const entry = current.elements.get(ref);
      if (!entry) throw new Error("unknown element ref");

      const element = entry.element;
      if (element.ownerDocument !== document || element.isConnected !== true) throw new Error("element is detached");
      if (!isVisible(element)) throw new Error("element is hidden");
      if (isInert(element)) throw new Error("element is inert");
      if (isDisabled(element)) throw new Error("element is disabled");
      const target = targetFingerprint(element, document);
      if (target.role !== entry.role || target.name !== entry.name || target.href !== entry.href ||
        target.download !== entry.download || target.type !== entry.type) {
        throw new Error("element changed since snapshot");
      }
      return element;
    }

    function invalidate() {
      current = null;
    }

    return Object.freeze({ snapshot, resolve, invalidate, isVisible });
  }

  function scanDocument(document, refForElement) {
    const interactive = [];
    const context = [];
    const textContexts = new Map();
    const stats = { scanned: 0, scanTruncated: false, omittedInteractive: 0, omittedContext: 0 };
    const frames = [];
    pushFrame(frames, document, 0, false, false, false, false);

    while (frames.length > 0) {
      if (stats.scanned >= MAX_SCAN_NODES) {
        stats.scanTruncated = true;
        break;
      }
      const frame = frames[frames.length - 1];
      if (frame.index >= frame.nodes.length) {
        frames.pop();
        continue;
      }
      const node = frame.nodes[frame.index++];
      stats.scanned += 1;

      if (node.nodeType === TEXT_NODE) {
        if (!frame.inInteractive && !frame.suppressText) addTextContext(context, textContexts, stats, node, frame.depth);
        continue;
      }
      if (node.nodeType !== ELEMENT_NODE) continue;

      const tag = tagName(node);
      if (SKIP_TAGS.has(tag) || hiddenSelf(node, computedStyle(node))) continue;
      const details = elementDetails(node, tag);
      const inert = frame.inert || node.inert === true || node.hasAttribute("inert");
      const disabled = frame.disabled || node.disabled === true || node.hasAttribute("disabled") || ariaTrue(node, "aria-disabled");
      const visibleBox = (details.interactive || CONTEXT_ROLES.has(details.role)) && hasVisibleBox(node);
      let interactiveEntry = false;

      if (details.interactive && visibleBox) {
        if (interactive.length < MAX_INTERACTIVE) {
          const name = accessibleName(node, document);
          interactive.push({
            element: node, ref: refForElement(node), role: details.role, name, type: inputType(node),
            href: effectiveHref(node), download: isDownloadLink(node), states: elementStates(node, inert, disabled), depth: frame.depth,
          });
          interactiveEntry = true;
        } else {
          stats.omittedInteractive += 1;
        }
      }
      if (!interactiveEntry && !details.interactive && visibleBox) addElementContext(context, stats, node, details.role, frame.depth);

      pushFrame(
        frames, node, frame.depth, frame.inInteractive || details.interactive,
        frame.suppressText || details.interactive || details.role === "heading", inert,
        frame.disabled || (tag === "fieldset" && disabled) || ariaTrue(node, "aria-disabled"),
      );
    }
    return { interactive, context, stats };
  }

  function pushFrame(frames, node, depth, inInteractive, suppressText, inert, disabled) {
    if (node.childNodes && node.childNodes.length > 0) {
      frames.push({ nodes: node.childNodes, index: 0, depth: depth + 1, inInteractive, suppressText, inert, disabled });
    }
  }

  function addTextContext(context, textContexts, stats, node, depth) {
    const parent = node.parentElement;
    if (!parent) return;
    const text = clipText(node.nodeValue, MAX_CONTEXT_CHARS);
    if (!isUsefulText(text)) return;
    let entry = textContexts.get(parent);
    if (!entry) {
      if (context.length >= MAX_CONTEXT) {
        stats.omittedContext += 1;
        return;
      }
      entry = { role: "text", text: "", depth };
      textContexts.set(parent, entry);
      context.push(entry);
    }
    entry.text = clipText(entry.text ? `${entry.text} ${text}` : text, MAX_CONTEXT_CHARS);
  }

  function addElementContext(context, stats, element, role, depth) {
    if (!CONTEXT_ROLES.has(role)) return;
    let text = "";
    if (role === "img") text = element.getAttribute("alt") || "";
    else if (role === "heading" || role === "alert" || role === "status") text = visibleText(element, MAX_CONTEXT_CHARS);
    else text = accessibleName(element, element.ownerDocument);
    if (!isUsefulText(text)) return;
    if (context.length >= MAX_CONTEXT) {
      stats.omittedContext += 1;
      return;
    }
    context.push({ role, text: clipText(text, MAX_CONTEXT_CHARS), depth });
  }

  function renderSnapshot(snapshotID, scan) {
    const lines = [];
    const entries = [];
    const reasons = [];
    let length = 0;
    let outputTruncated = false;
    const bodyLimit = MAX_OUTPUT_CHARS - TRUNCATION_RESERVE;

    function addLine(line, entry) {
      if (outputTruncated) return;
      const addition = line.length + (lines.length > 0 ? 1 : 0);
      if (length + addition > bodyLimit) {
        outputTruncated = true;
        return;
      }
      lines.push(line);
      length += addition;
      if (entry) entries.push(entry);
    }

    addLine(`snapshot ${snapshotID}`);
    addLine("interactive:");
    if (scan.interactive.length === 0) addLine("  (none)");
    for (const entry of scan.interactive) addLine(renderInteractive(entry), entry);
    addLine("context:");
    if (scan.context.length === 0) addLine("  (none)");
    for (const entry of scan.context) addLine(`${indent(entry.depth)}${entry.role} ${JSON.stringify(entry.text)}`);

    if (scan.stats.scanTruncated) reasons.push("scan limit reached");
    if (scan.stats.omittedInteractive > 0) reasons.push(`${scan.stats.omittedInteractive} interactive omitted`);
    if (scan.stats.omittedContext > 0) reasons.push(`${scan.stats.omittedContext} context omitted`);
    if (outputTruncated) reasons.push("output limit reached");
    if (reasons.length > 0) lines.push(`… truncated: ${reasons.join("; ")}`);
    return { text: lines.join("\n"), entries };
  }

  function renderInteractive(entry) {
    const states = entry.states.length > 0 ? ` [${entry.states.join("] [")}]` : "";
    const href = entry.href ? ` href=${JSON.stringify(boundedHref(entry.href))}` : "";
    return `${indent(entry.depth)}${entry.ref} ${entry.role} ${JSON.stringify(entry.name)}${states}${href}`;
  }

  function indent(depth) { return "  ".repeat(Math.min(Math.max(depth, 0), 12)); }

  function visibleText(root, maxChars, maxNodes = MAX_TEXT_NODES) {
    const charLimit = Math.max(1, Math.min(Math.floor(Number(maxChars) || MAX_LABEL_CHARS), MAX_OUTPUT_CHARS));
    const nodeLimit = Math.max(1, Math.min(Math.floor(Number(maxNodes) || MAX_TEXT_NODES), MAX_VISIBLE_TEXT_NODES));
    if (root.nodeType === ELEMENT_NODE && skipTextElement(root)) return "";
    const frames = [];
    pushTextFrame(frames, root);
    const parts = [];
    const reasons = [];
    let used = 0;
    let nodes = 0;
    let textTruncated = false;

    while (frames.length > 0) {
      const frame = frames[frames.length - 1];
      if (frame.index >= frame.nodes.length) {
        frames.pop();
        continue;
      }
      if (nodes >= nodeLimit) {
        reasons.push("node limit reached");
        break;
      }
      const node = frame.nodes[frame.index++];
      nodes += 1;
      if (node.nodeType === TEXT_NODE) {
        const raw = String(node.nodeValue || "");
        const boundedRaw = raw.slice(0, charLimit * 4 + 1);
        if (boundedRaw.length < raw.length) textTruncated = true;
        const normalized = boundedRaw.replace(/\s+/gu, " ").trim();
        if (!normalized) continue;
        const chars = Array.from(normalized);
        if (chars.length > charLimit) textTruncated = true;
        const text = chars.length > charLimit ? chars.slice(0, charLimit).join("") : normalized;
        const addition = Array.from(`${parts.length > 0 ? " " : ""}${text}`);
        const remaining = charLimit - used;
        if (addition.length > remaining) {
          textTruncated = true;
          if (remaining > 0) {
            parts.push(addition.slice(0, remaining).join(""));
            used += remaining;
          }
          break;
        }
        parts.push(addition.join(""));
        used += addition.length;
      } else if (node.nodeType === ELEMENT_NODE && !skipTextElement(node)) {
        pushTextFrame(frames, node);
      }
    }

    if (textTruncated) reasons.unshift("text limit reached");
    const result = parts.join("");
    if (reasons.length === 0) return result;
    const markerChars = Array.from(` … truncated: ${reasons.join("; ")}`);
    const resultChars = Array.from(result);
    if (markerChars.length >= charLimit) return markerChars.slice(0, charLimit).join("");
    if (resultChars.length + markerChars.length <= charLimit) {
      return result + markerChars.join("");
    }
    const keep = Math.max(0, charLimit - markerChars.length);
    return resultChars.slice(0, keep).join("") + markerChars.join("");
  }

  function pushTextFrame(frames, node) {
    if (node.childNodes && node.childNodes.length > 0) frames.push({ nodes: node.childNodes, index: 0 });
  }

  function skipTextElement(element) {
    const tag = tagName(element);
    return SKIP_TAGS.has(tag) || tag === "input" || tag === "textarea" || hiddenSelf(element, computedStyle(element));
  }

  function accessibleName(element, document) {
    const labelledby = (element.getAttribute("aria-labelledby") || "").slice(0, MAX_LABELLEDBY_CHARS).trim();
    if (labelledby) {
      const parts = [];
      for (const id of labelledby.split(/\s+/u).slice(0, MAX_NAME_REFERENCES)) {
        const target = document.getElementById(id);
        const text = target && target !== element ? visibleLabelText(target) : "";
        if (text) parts.push(text);
      }
      if (parts.length > 0) return clipText(parts.join(" "), MAX_LABEL_CHARS);
    }

    const ariaLabel = clipText(element.getAttribute("aria-label") || "", MAX_LABEL_CHARS);
    if (ariaLabel) return ariaLabel;
    const labels = associatedLabelText(element);
    if (labels) return clipText(labels, MAX_LABEL_CHARS);
    const text = isContentEditableElement(element) ? "" : visibleText(element, MAX_LABEL_CHARS);
    if (text) return text;
    for (const attribute of ["placeholder", "alt", "title"]) {
      const value = clipText(element.getAttribute(attribute) || "", MAX_LABEL_CHARS);
      if (value) return value;
    }
    if (tagName(element) === "input" && ["button", "image", "reset", "submit"].includes(inputType(element))) {
      return clipText(element.value, MAX_LABEL_CHARS);
    }
    return "";
  }

  function associatedLabelText(element) {
    const parts = [];
    const seen = new Set();
    function addLabel(label) {
      if (!label || seen.has(label)) return;
      seen.add(label);
      const text = visibleLabelText(label);
      if (text) parts.push(text);
    }

    const labels = element.labels;
    if (labels) {
      for (let index = 0; index < Math.min(labels.length, MAX_LABEL_ELEMENTS); index += 1) addLabel(labels[index]);
    }
    let parent = element.parentElement;
    for (let depth = 0; parent && depth < MAX_LABEL_ELEMENTS; depth += 1) {
      if (tagName(parent) === "label") addLabel(parent);
      parent = parent.parentElement;
    }
    return parts.join(" ");
  }

  function visibleLabelText(element) {
    for (let node = element.parentElement; node; node = node.parentElement) {
      if (hiddenSelf(node, computedStyle(node))) return "";
    }
    return visibleText(element, MAX_LABEL_CHARS);
  }

  function targetFingerprint(element, document) {
    return {
      role: elementDetails(element).role, name: accessibleName(element, document), href: effectiveHref(element),
      download: isDownloadLink(element), type: inputType(element),
    };
  }

  function elementDetails(element, tag = tagName(element)) {
    const rawRole = (element.getAttribute("role") || "").slice(0, MAX_ROLE_CHARS).trim().toLowerCase();
    const token = rawRole.split(/\s+/u)[0] || "";
    const explicit = ROLE_TOKEN.test(token) ? token : "";
    const implicit = implicitRole(element, tag);
    const presentation = explicit === "presentation" || explicit === "none";
    const role = explicit && !presentation ? explicit : implicit;
    const editable = element.isContentEditable === true || isContentEditableAttribute(element);
    const interactive = !(tag === "input" && inputType(element) === "hidden") &&
      (INTERACTIVE_ROLES.has(explicit) || INTERACTIVE_ROLES.has(implicit) || isNativeInteractive(element, tag) ||
        editable || typeof element.onclick === "function" || element.hasAttribute("onclick") || element.tabIndex >= 0);
    return { role: role || (interactive ? "clickable" : tag), interactive };
  }

  function implicitRole(element, tag) {
    if ((tag === "a" || tag === "area") && element.hasAttribute("href")) return "link";
    if (tag === "input") {
      const type = inputType(element);
      const mapped = Object.hasOwn(INPUT_ROLES, type) ? INPUT_ROLES[type] : "";
      return mapped || (type === "hidden" ? "" : "textbox");
    }
    if (/^h[1-6]$/.test(tag)) return "heading";
    return Object.hasOwn(TAG_ROLES, tag) ? TAG_ROLES[tag] : "";
  }

  function isNativeInteractive(element, tag) {
    if (["input", "button", "select", "textarea", "summary"].includes(tag)) return tag !== "input" || inputType(element) !== "hidden";
    return ((tag === "a" || tag === "area") && element.hasAttribute("href")) ||
      ((tag === "audio" || tag === "video") && element.hasAttribute("controls"));
  }

  function elementStates(element, inert, disabled) {
    const states = [];
    if (disabled) states.push("disabled");
    if (inert) states.push("inert");
    if (tagName(element) === "input" && inputType(element) === "password") states.push("password");
    if (isChecked(element)) states.push("checked");
    if (ariaTrue(element, "aria-selected") || element.selected === true) states.push("selected");
    const expanded = element.getAttribute("aria-expanded");
    if (expanded === "true") states.push("expanded");
    else if (expanded === "false") states.push("collapsed");
    if (ariaTrue(element, "aria-pressed")) states.push("pressed");
    if (ariaTrue(element, "aria-required") || element.hasAttribute("required")) states.push("required");
    if (ariaTrue(element, "aria-readonly") || element.hasAttribute("readonly")) states.push("readonly");
    if (ariaTrue(element, "aria-invalid")) states.push("invalid");
    if (isDownloadLink(element)) states.push("download");
    const current = element.getAttribute("aria-current");
    if (current && current !== "false") states.push("current");
    if (element.ownerDocument.activeElement === element) states.push("focused");
    return states;
  }

  function isChecked(element) {
    const type = inputType(element);
    if (tagName(element) === "input" && (type === "checkbox" || type === "radio")) return element.checked === true;
    const checked = element.getAttribute("aria-checked");
    return checked === "true" || checked === "mixed";
  }

  function isVisible(element) {
    if (!element || element.nodeType !== ELEMENT_NODE || element.isConnected !== true) return false;
    for (let node = element; node; node = node.parentElement) {
      if (hiddenSelf(node, computedStyle(node))) return false;
    }
    return hasVisibleBox(element);
  }

  function hasVisibleBox(element) {
    const rect = element.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0;
  }

  function hiddenSelf(element, style) {
    if (element.hidden === true || element.hasAttribute("hidden")) return true;
    if (tagName(element) === "input" && inputType(element) === "hidden") return true;
    if (ariaTrue(element, "aria-hidden")) return true;
    const opacity = String(style.opacity || "").trim();
    return style.display === "none" || style.visibility === "hidden" || style.visibility === "collapse" ||
      (opacity !== "" && Number(opacity) === 0);
  }

  function isInert(element) {
    for (let node = element; node; node = node.parentElement) {
      if (node.inert === true || node.hasAttribute("inert")) return true;
    }
    return false;
  }

  function isDisabled(element) {
    if (element.disabled === true || element.hasAttribute("disabled") || ariaTrue(element, "aria-disabled")) return true;
    for (let node = element.parentElement; node; node = node.parentElement) {
      if (ariaTrue(node, "aria-disabled")) return true;
      if (tagName(node) === "fieldset" && (node.disabled === true || node.hasAttribute("disabled"))) return true;
    }
    return false;
  }

  function isContentEditableAttribute(element) {
    const value = element.getAttribute("contenteditable");
    return value !== null && value.toLowerCase() !== "false";
  }

  function isContentEditableElement(element) {
    return element.isContentEditable === true || isContentEditableAttribute(element);
  }

  function inputType(element) { return tagName(element) === "input" ? (element.getAttribute("type") || element.type || "text").toLowerCase() : ""; }

  function effectiveHref(element) {
    const tag = tagName(element);
    return (tag === "a" || tag === "area") && typeof element.href === "string" ? element.href : "";
  }

  function isDownloadLink(element) {
    const tag = tagName(element);
    return (tag === "a" || tag === "area") && element.hasAttribute("download");
  }

  function boundedHref(input) {
    const chars = [];
    let truncated = false;
    for (const char of String(input)) {
      if (chars.length >= MAX_HREF_CHARS) {
        truncated = true;
        break;
      }
      chars.push(char);
    }
    return `${chars.join("")}${truncated ? "…" : ""}`;
  }

  function computedStyle(element) { return element.ownerDocument.defaultView.getComputedStyle(element); }
  function tagName(element) { return element.localName.toLowerCase(); }
  function ariaTrue(element, name) { return (element.getAttribute(name) || "").toLowerCase() === "true"; }

  function clipText(input, maxChars) {
    const bounded = String(input || "").slice(0, maxChars * 4);
    const normalized = bounded.replace(/\s+/gu, " ").trim();
    const chars = Array.from(normalized);
    return chars.length > maxChars ? `${chars.slice(0, maxChars).join("")}…` : normalized;
  }

  function isUsefulText(text) { return /[\p{L}\p{N}]/u.test(text); }

  function requireDocument(document) {
    if (!document || document.nodeType !== DOCUMENT_NODE) throw new Error("document required");
  }

  function randomID() {
    const bytes = new Uint8Array(6);
    globalThis.crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  }

  globalThis.fazaiSnapshot = Object.freeze({ createSnapshotState, isVisible, visibleText });
})();

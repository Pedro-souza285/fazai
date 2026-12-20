import assert from "node:assert/strict";
import test from "node:test";

import "./snapshot.js";

const { createSnapshotState, isVisible } = globalThis.fazaiSnapshot;

class FakeNode {
  constructor(nodeType) {
    this.nodeType = nodeType;
    this.childNodes = [];
    this.parentNode = null;
    this.ownerDocument = null;
  }

  appendChild(child) {
    if (child.parentNode) {
      child.parentNode.removeChild(child);
    }
    this.childNodes.push(child);
    child.parentNode = this;
    child.setOwnerDocument(this.nodeType === 9 ? this : this.ownerDocument);
    return child;
  }

  removeChild(child) {
    const index = this.childNodes.indexOf(child);
    if (index === -1) {
      throw new Error("child not found");
    }
    this.childNodes.splice(index, 1);
    child.parentNode = null;
    return child;
  }

  remove() {
    if (this.parentNode) {
      this.parentNode.removeChild(this);
    }
  }

  setOwnerDocument(document) {
    this.ownerDocument = this.nodeType === 9 ? null : document;
    for (const child of this.childNodes) {
      child.setOwnerDocument(document);
    }
  }

  contains(node) {
    for (let current = node; current; current = current.parentNode || current.host || null) {
      if (current === this) {
        return true;
      }
    }
    return false;
  }

  get isConnected() {
    for (let current = this; current; current = current.parentNode || null) {
      if (current.nodeType === 9) {
        return true;
      }
    }
    return false;
  }

  get parentElement() {
    return this.parentNode && this.parentNode.nodeType === 1 ? this.parentNode : null;
  }

  get textContent() {
    if (this.nodeType === 3) {
      return this.nodeValue;
    }
    return this.childNodes.map((child) => child.textContent).join("");
  }
}

class FakeText extends FakeNode {
  constructor(text, document) {
    super(3);
    this.nodeValue = String(text);
    this.data = this.nodeValue;
    this.ownerDocument = document;
  }
}

class FakeElement extends FakeNode {
  constructor(tag, document) {
    super(1);
    this.localName = tag.toLowerCase();
    this.tagName = tag.toUpperCase();
    this.ownerDocument = document;
    this.attributes = new Map();
    this.style = {};
    this.shadowRoot = null;
    this._value = undefined;
    this.onclick = null;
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
    if (value) {
      this.setAttribute("hidden", "");
    } else {
      this.removeAttribute("hidden");
    }
  }

  get tabIndex() {
    const value = this.getAttribute("tabindex");
    return value === null ? -1 : Number(value);
  }

  get value() {
    return this._value !== undefined ? this._value : this.getAttribute("value") || "";
  }

  set value(value) {
    this._value = String(value);
  }

  get href() {
    if (!["a", "area"].includes(this.localName)) {
      return undefined;
    }
    const value = this.getAttribute("href");
    return value === null ? "" : new URL(value, this.ownerDocument.baseURI).href;
  }

  get labels() {
    if (!["input", "select", "textarea"].includes(this.localName)) {
      return [];
    }
    const labels = [];
    const id = this.getAttribute("id");
    if (id && this.ownerDocument) {
      for (const candidate of allElements(this.ownerDocument)) {
        if (candidate.localName === "label" && candidate.getAttribute("for") === id) {
          labels.push(candidate);
        }
      }
    }
    for (let parent = this.parentNode; parent; parent = parent.parentNode) {
      if (parent.nodeType === 1 && parent.localName === "label" && !labels.includes(parent)) {
        labels.push(parent);
      }
    }
    return labels;
  }

  getBoundingClientRect() {
    return this.rect || { width: 100, height: 20, top: 0, left: 0, right: 100, bottom: 20 };
  }
}

class FakeDocument extends FakeNode {
  constructor() {
    super(9);
    this.activeElement = null;
    this.defaultView = {
      getComputedStyle(element) {
        return element.style;
      },
    };
  }

  get baseURI() {
    const base = allElements(this).find((element) => element.localName === "base" && element.getAttribute("href"));
    return base ? new URL(base.getAttribute("href"), "https://fixture.test/").href : "https://fixture.test/";
  }

  createElement(tag) {
    return new FakeElement(tag, this);
  }

  createTextNode(text) {
    return new FakeText(text, this);
  }

  getElementById(id) {
    return allElements(this).find((element) => element.getAttribute("id") === id) || null;
  }
}

function allElements(root) {
  const result = [];
  const stack = [root];
  while (stack.length > 0) {
    const node = stack.pop();
    if (node.nodeType === 1) {
      result.push(node);
    }
    for (let index = node.childNodes.length - 1; index >= 0; index -= 1) {
      stack.push(node.childNodes[index]);
    }
  }
  return result;
}

function makeDocument() {
  const document = new FakeDocument();
  const html = document.createElement("html");
  const body = document.createElement("body");
  document.appendChild(html);
  html.appendChild(body);
  return { document, html, body };
}

function element(document, tag, attributes = {}, text = undefined) {
  const result = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) {
    result.setAttribute(name, value);
  }
  if (text !== undefined) {
    result.appendChild(document.createTextNode(text));
  }
  return result;
}

function refsIn(text) {
  return Array.from(text.matchAll(/@e\d+/g), (match) => match[0]);
}

function lineContaining(text, needle) {
  return text.split("\n").find((line) => line.includes(needle)) || "";
}

test("refs are stable across snapshots and snapshot ids are unique", () => {
  const { document, body } = makeDocument();
  const button = element(document, "button", {}, "Sign in");
  body.appendChild(button);
  const state = createSnapshotState();

  const first = state.snapshot(document);
  const second = state.snapshot(document);

  assert.notEqual(first.snapshot_id, second.snapshot_id);
  assert.ok(first.text.includes(first.snapshot_id));
  assert.deepEqual(refsIn(first.text), refsIn(second.text));
  const [ref] = refsIn(second.text);
  assert.equal(state.resolve(document, second.snapshot_id, ref), button);
});

test("interactive entries appear before context with role, label and state", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "h1", {}, "Network settings"));
  const toggle = element(document, "div", {
    role: "switch",
    "aria-checked": "true",
    "aria-expanded": "false",
    tabindex: "0",
  }, "Wi‑Fi");
  body.appendChild(toggle);

  const result = createSnapshotState().snapshot(document);

  assert.ok(result.text.indexOf("interactive:") < result.text.indexOf("context:"));
  assert.match(result.text, /@e1 switch "Wi‑Fi"/);
  assert.ok(result.text.includes("[checked]"));
  assert.ok(result.text.includes("[collapsed]"));
  assert.ok(result.text.includes('heading "Network settings"'));
});

test("regression: anchors and areas show resolved effective hrefs with intact refs", () => {
  const { document, body } = makeDocument();
  const link = element(document, "a", { href: "docs?q=1" }, "Docs");
  const area = element(document, "area", { href: "images/map.png", "aria-label": "Image map" });
  const scriptLink = element(document, "a", { href: "javascript:submitForm()" }, "Run");
  body.appendChild(link);
  body.appendChild(area);
  body.appendChild(scriptLink);
  const state = createSnapshotState();

  const result = state.snapshot(document);

  assert.match(result.text, /@e1 link "Docs" href="https:\/\/fixture\.test\/docs\?q=1"/u);
  assert.match(result.text, /@e2 link "Image map" href="https:\/\/fixture\.test\/images\/map\.png"/u);
  assert.match(result.text, /@e3 link "Run" href="javascript:submitForm\(\)"/u);
  assert.equal(state.resolve(document, result.snapshot_id, "@e1"), link);
  assert.equal(state.resolve(document, result.snapshot_id, "@e2"), area);
  assert.equal(state.resolve(document, result.snapshot_id, "@e3"), scriptLink);
});

test("regression: link href output is JSON escaped and bounded without losing refs", () => {
  const { document, body } = makeDocument();
  const controlHref = "custom:control\nquoted\"end";
  const controlLink = element(document, "a", { href: "https://fixture.test/control" }, "Control");
  Object.defineProperty(controlLink, "href", { value: controlHref });
  const longHref = `https://fixture.test/${"x".repeat(500)}`;
  const longLink = element(document, "a", { href: longHref }, "Long");
  body.appendChild(controlLink);
  body.appendChild(longLink);
  const state = createSnapshotState();

  const result = state.snapshot(document);
  const controlLine = lineContaining(result.text, '"Control"');
  const longLine = lineContaining(result.text, '"Long"');
  const refs = refsIn(result.text);

  assert.ok(controlLine.includes(`href=${JSON.stringify(controlHref)}`));
  assert.ok(!controlLine.includes("\n"));
  assert.ok(longLine.includes('href="https://fixture.test/xxxxxxxx'));
  assert.ok(longLine.includes("…"));
  assert.ok(longLine.length < 320);
  assert.ok(!result.text.includes(longHref));
  assert.equal(refs.length, 2);
  assert.equal(state.resolve(document, result.snapshot_id, refs[0]), controlLink);
  assert.equal(state.resolve(document, result.snapshot_id, refs[1]), longLink);
});

test("regression: download links are labelled and download mutations require a fresh snapshot", () => {
  const { document, body } = makeDocument();
  const link = element(document, "a", { href: "report.pdf", download: "report.pdf" }, "Report");
  body.appendChild(link);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const [ref] = refsIn(result.text);

  assert.ok(lineContaining(result.text, '"Report"').includes("[download]"));
  assert.equal(state.resolve(document, result.snapshot_id, ref), link);
  link.removeAttribute("download");
  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/u);
});

test("regression: contenteditable names use ARIA and labels instead of mutable editing text", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "span", { id: "edit-hint" }, "Hint label"));
  const unlabeled = element(document, "div", { contenteditable: "true" }, "draft text");
  const labelledBy = element(document, "div", {
    contenteditable: "true", role: "textbox", "aria-labelledby": "edit-hint",
  }, "dirty draft");
  const labelled = element(document, "div", {
    contenteditable: "true", role: "textbox", "aria-label": "Note",
  }, "dirty label");
  const titled = element(document, "div", {
    contenteditable: "true", role: "textbox", title: "Title label",
  }, "dirty title");
  const placeholder = element(document, "div", {
    contenteditable: "true", role: "textbox", placeholder: "Write here",
  }, "dirty placeholder");
  for (const node of [unlabeled, labelledBy, labelled, titled, placeholder]) body.appendChild(node);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const lines = result.text.split("\n");

  assert.ok(lines.some((line) => line.includes('@e1 clickable ""')), result.text);
  assert.ok(lines.some((line) => line.includes('@e2 textbox "Hint label"')), result.text);
  assert.ok(lines.some((line) => line.includes('@e3 textbox "Note"')), result.text);
  assert.ok(lines.some((line) => line.includes('@e4 textbox "Title label"')), result.text);
  assert.ok(lines.some((line) => line.includes('@e5 textbox "Write here"')), result.text);
  for (const value of ["draft text", "dirty draft", "dirty label", "dirty title", "dirty placeholder"]) {
    assert.ok(!result.text.includes(value), value);
  }

  for (const child of [...unlabeled.childNodes]) unlabeled.removeChild(child);
  unlabeled.appendChild(document.createTextNode("edited value"));
  assert.equal(state.resolve(document, result.snapshot_id, "@e1"), unlabeled);
  assert.ok(globalThis.fazaiSnapshot.visibleText(unlabeled, 100).includes("edited value"));
});

test("stale snapshot ids and invalidate reject resolution", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "button", {}, "Save"));
  const state = createSnapshotState();
  const first = state.snapshot(document);
  const [ref] = refsIn(first.text);
  const second = state.snapshot(document);

  assert.throws(() => state.resolve(document, first.snapshot_id, ref), /stale snapshot id/);
  state.invalidate();
  assert.throws(() => state.resolve(document, second.snapshot_id, ref), /stale snapshot id/);
});

test("replacement and detached elements reject stale refs without recycling refs", () => {
  const { document, body } = makeDocument();
  const oldButton = element(document, "button", {}, "Old action");
  body.appendChild(oldButton);
  const state = createSnapshotState();
  const first = state.snapshot(document);
  const [oldRef] = refsIn(first.text);

  oldButton.remove();
  assert.throws(() => state.resolve(document, first.snapshot_id, oldRef), /element is detached/);

  const newButton = element(document, "button", {}, "New action");
  body.appendChild(newButton);
  const second = state.snapshot(document);
  const [newRef] = refsIn(second.text);

  assert.notEqual(newRef, oldRef);
  assert.equal(state.resolve(document, second.snapshot_id, newRef), newButton);
  assert.throws(() => state.resolve(document, second.snapshot_id, oldRef), /unknown element ref/);
});

test("disabled, newly hidden and inert elements are rejected at resolution time", () => {
  const { document, body } = makeDocument();
  const button = element(document, "button", {}, "Submit");
  body.appendChild(button);
  const state = createSnapshotState();
  const snap = state.snapshot(document);
  const [ref] = refsIn(snap.text);

  button.disabled = true;
  assert.throws(() => state.resolve(document, snap.snapshot_id, ref), /element is disabled/);

  button.disabled = false;
  button.hidden = true;
  assert.equal(isVisible(button), false);
  assert.throws(() => state.resolve(document, snap.snapshot_id, ref), /element is hidden/);

  button.hidden = false;
  button.setAttribute("inert", "");
  assert.throws(() => state.resolve(document, snap.snapshot_id, ref), /element is inert/);

  button.removeAttribute("inert");
  button.style.display = "none";
  assert.throws(() => state.resolve(document, snap.snapshot_id, ref), /element is hidden/);

  button.style.display = "";
  button.rect = { width: 0, height: 20, top: 0, left: 0, right: 0, bottom: 20 };
  assert.throws(() => state.resolve(document, snap.snapshot_id, ref), /element is hidden/);
});

test("missing malformed and wrong-document refs fail closed", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "button", {}, "Open"));
  const state = createSnapshotState();
  const snap = state.snapshot(document);

  assert.throws(() => state.resolve(document, snap.snapshot_id, "e1"), /invalid element ref/);
  assert.throws(() => state.resolve(document, snap.snapshot_id, "@e99"), /unknown element ref/);

  const other = makeDocument();
  assert.throws(() => state.resolve(other.document, snap.snapshot_id, "@e1"), /document changed/);
  assert.throws(() => state.snapshot(other.document), /document changed/);
});

test("aria-labelledby wins over aria-label, labels and placeholders with Unicode intact", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "span", { id: "email-label" }, "ー 🚀"));
  const input = element(document, "input", {
    id: "email",
    type: "email",
    "aria-labelledby": "email-label",
    "aria-label": "wrong aria label",
    placeholder: "wrong placeholder",
  });
  body.appendChild(input);

  const result = createSnapshotState().snapshot(document);

  assert.match(result.text, /@e1 textbox "ー 🚀"/);
  assert.ok(!result.text.includes("wrong aria label"));
  assert.ok(!result.text.includes("wrong placeholder"));
});

test("wrapping labels are used before placeholder text", () => {
  const { document, body } = makeDocument();
  const label = element(document, "label", {}, "Número de telefone");
  const input = element(document, "input", { placeholder: "wrong placeholder" });
  label.appendChild(input);
  body.appendChild(label);

  const result = createSnapshotState().snapshot(document);

  assert.match(result.text, /@e1 textbox "Número de telefone"/);
  assert.ok(!result.text.includes('"wrong placeholder"'));
});

test("hidden inputs and password values are never exposed", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "input", { type: "hidden", value: "hidden-secret" }));
  body.appendChild(element(document, "input", {
    type: "password",
    "aria-label": "Password",
    value: "password-secret",
  }));
  body.appendChild(element(document, "button", { hidden: "" }, "Invisible action"));

  const result = createSnapshotState().snapshot(document);

  assert.equal(refsIn(result.text).length, 1);
  assert.ok(result.text.includes('@e1 textbox "Password" [password]'));
  assert.ok(!result.text.includes("hidden-secret"));
  assert.ok(!result.text.includes("password-secret"));
  assert.ok(!result.text.includes("Invisible action"));
});

test("regression: hidden descendant text does not leak into accessible names", () => {
  const { document, body } = makeDocument();
  const button = element(document, "button", {}, "Save ");
  button.appendChild(element(document, "span", { hidden: "" }, "hidden-secret"));
  body.appendChild(button);

  const result = createSnapshotState().snapshot(document);

  assert.ok(result.text.includes('"Save"'));
  assert.ok(!result.text.includes("hidden-secret"));
});

test("regression: checkbox state follows the live property", () => {
  const { document, body } = makeDocument();
  const checkbox = element(document, "input", { type: "checkbox", checked: "", "aria-label": "Enabled" });
  checkbox.checked = true;
  body.appendChild(checkbox);
  const state = createSnapshotState();

  assert.ok(state.snapshot(document).text.includes("[checked]"));
  checkbox.checked = false;
  const second = state.snapshot(document);

  assert.ok(!second.text.includes("[checked]"));
});

test("regression: refs omitted by the output cap cannot be guessed", () => {
  const { document, body } = makeDocument();
  const longLabel = "Very long action label ".repeat(8);
  for (let index = 0; index < 120; index += 1) {
    body.appendChild(element(document, "button", {}, `${longLabel} ${index}`));
  }
  const state = createSnapshotState();
  const result = state.snapshot(document);

  assert.ok(result.text.includes("output limit reached"));
  assert.ok(!result.text.includes("@e120 "));
  assert.throws(() => state.resolve(document, result.snapshot_id, "@e120"), /unknown element ref/);
});

test("regression: a reused element with changed label, href or role requires a fresh snapshot", () => {
  const { document, body } = makeDocument();
  const link = element(document, "a", { href: "https://example.test/docs" }, "Docs");
  body.appendChild(link);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const [ref] = refsIn(result.text);

  link.childNodes[0].nodeValue = "Different label";
  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/);

  link.childNodes[0].nodeValue = "Docs";
  link.setAttribute("href", "https://example.test/other");
  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/);

  link.setAttribute("href", "https://example.test/docs");
  link.setAttribute("role", "button");
  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/);
});

test("regression: hidden ancestors suppress aria-labelledby and associated label text", () => {
  const { document, body } = makeDocument();
  const hiddenWrapper = element(document, "div", { hidden: "" });
  hiddenWrapper.appendChild(element(document, "span", { id: "hidden-labelled" }, "secret aria label"));
  hiddenWrapper.appendChild(element(document, "label", { for: "hidden-associated" }, "secret associated label"));
  body.appendChild(hiddenWrapper);
  body.appendChild(element(document, "input", {
    "aria-labelledby": "hidden-labelled",
    "aria-label": "Visible fallback",
  }));
  body.appendChild(element(document, "input", { id: "hidden-associated", placeholder: "Visible placeholder" }));

  const result = createSnapshotState().snapshot(document);

  assert.ok(result.text.includes("Visible fallback"));
  assert.ok(result.text.includes("Visible placeholder"));
  assert.ok(!result.text.includes("secret aria label"));
  assert.ok(!result.text.includes("secret associated label"));
});

test("regression: input type changes invalidate a reused element ref", () => {
  const { document, body } = makeDocument();
  const input = element(document, "input", { type: "text", "aria-label": "Token" });
  body.appendChild(input);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const [ref] = refsIn(result.text);

  input.setAttribute("type", "password");

  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/);
});

test("regression: base URL changes invalidate a reused link ref", () => {
  const { document, body } = makeDocument();
  const base = element(document, "base", { href: "https://one.test/root/" });
  const link = element(document, "a", { href: "docs" }, "Docs");
  body.appendChild(base);
  body.appendChild(link);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const [ref] = refsIn(result.text);

  base.setAttribute("href", "https://two.test/root/");

  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /changed/);
});

test("regression: ancestor aria-disabled disables descendant controls", () => {
  const { document, body } = makeDocument();
  const wrapper = element(document, "div", { "aria-disabled": "true" });
  wrapper.appendChild(element(document, "button", {}, "Delete"));
  body.appendChild(wrapper);
  const state = createSnapshotState();
  const result = state.snapshot(document);
  const [ref] = refsIn(result.text);

  assert.ok(result.text.includes("[disabled]"));
  assert.throws(() => state.resolve(document, result.snapshot_id, ref), /element is disabled/);
});

test("regression: role input is capped and validated and prototype names are not roles", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "input", { type: "constructor", "aria-label": "Constructor input" }));
  body.appendChild(element(document, "div", { role: "button,link", tabindex: "0" }, "Invalid role"));
  body.appendChild(element(document, "div", { role: `button${"x".repeat(200)}`, tabindex: "0" }, "Long role"));

  const result = createSnapshotState().snapshot(document);

  assert.match(result.text, /@e1 textbox "Constructor input"/);
  assert.match(result.text, /@e2 clickable "Invalid role"/);
  assert.ok(!result.text.includes("x".repeat(150)));
});

test("regression: aria-labelledby input is capped before tokenization", () => {
  const { document, body } = makeDocument();
  body.appendChild(element(document, "span", { id: "real-label" }, "real label"));
  body.appendChild(element(document, "input", {
    "aria-labelledby": `${"x".repeat(300)} real-label`,
    "aria-label": "fallback label",
  }));

  const result = createSnapshotState().snapshot(document);

  assert.ok(result.text.includes("fallback label"));
  assert.ok(!result.text.includes('@e1 textbox "real label"'));
});

test("large snapshots are bounded and carry a truncation marker", () => {
  const { document, body } = makeDocument();
  for (let index = 0; index < 150; index += 1) {
    body.appendChild(element(document, "button", {}, `Action ${index}`));
  }

  const result = createSnapshotState().snapshot(document);

  assert.ok(result.text.includes("… truncated:"));
  assert.ok(result.text.includes("interactive omitted"));
  assert.ok(result.text.length <= 12000);
});

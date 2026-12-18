// Unit test for the product click flow in twitch-extension/panel.js: a click
// calls useBits straight away, a double click only calls it once, and a
// synchronous useBits throw doesn't leave the buttons stuck. No dependencies: a tiny fake DOM and a stubbed Twitch.ext, run with
//   node --test scripts/twitch-extension/panel_confirm.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const PANEL_JS = readFileSync(new URL("../../twitch-extension/panel.js", import.meta.url), "utf8");

class El {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.parentNode = null;
    this.className = "";
    this.dataset = {};
    this.attrs = {};
    this.disabled = false;
    this.textContent = "";
    this.listeners = {};
  }
  set innerHTML(v) {
    if (v !== "") throw new Error("fake DOM only supports clearing innerHTML");
    this.children.forEach((c) => (c.parentNode = null));
    this.children = [];
  }
  appendChild(c) { c.parentNode = this; this.children.push(c); return c; }
  removeChild(c) { this.children = this.children.filter((x) => x !== c); c.parentNode = null; return c; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  focus() {}
  click() { if (this.disabled) return; (this.listeners.click || []).forEach((fn) => fn()); }
  all() { return this.children.flatMap((c) => [c, ...c.all()]); }
  // Supports "button.product" and ".class" only.
  querySelectorAll(sel) {
    const [tag, cls] = sel.includes(".") ? sel.split(".") : [sel, null];
    return this.all().filter((e) =>
      (!tag || e.tagName === tag.toUpperCase()) && (!cls || e.className.split(" ").includes(cls)));
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

const flush = () => new Promise((r) => setImmediate(r));

async function loadPanel(products, { throwOnce = false } = {}) {
  const productsEl = new El("div");
  const statusEl = new El("p");
  const calls = [];
  const handlers = {};
  const twitch = {
    onAuthorized(fn) { handlers.auth = fn; },
    bits: {
      getProducts: () => Promise.resolve(products),
      useBits: (sku) => {
        calls.push(sku);
        // Simulate Twitch's useBits throwing synchronously on the first call.
        if (throwOnce) {
          throwOnce = false;
          throw new Error("useBits exploded");
        }
      },
      onTransactionComplete(fn) { handlers.complete = fn; },
      onTransactionCancelled(fn) { handlers.cancelled = fn; },
    },
  };
  const ctx = {
    window: { Twitch: { ext: twitch }, console: { error() {} } },
    document: {
      getElementById: (id) => ({ products: productsEl, status: statusEl })[id],
      createElement: (t) => new El(t),
    },
    fetch: () => Promise.resolve({ ok: true, status: 204 }),
  };
  vm.runInNewContext(PANEL_JS, ctx);
  handlers.auth({ token: "t", channelId: "1" });
  await flush();
  const button = (sku) => productsEl.querySelectorAll("button.product").find((b) => b.dataset.sku === sku);
  return { productsEl, statusEl, calls, handlers, button };
}

const PRODUCTS = [
  { sku: "confetti", displayName: "Confetti", cost: { amount: 100, type: "bits" } },
  { sku: "airhorn", displayName: "Airhorn", cost: { amount: 500, type: "bits" } },
];

const allEnabled = (p) => p.productsEl.querySelectorAll("button.product").every((b) => !b.disabled);
const allDisabled = (p) => p.productsEl.querySelectorAll("button.product").every((b) => b.disabled);

test("a product click calls useBits immediately and disables the buttons", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("airhorn").click();
  assert.deepEqual(p.calls, ["airhorn"]);
  assert.ok(allDisabled(p));
});

test("double click only calls useBits once", async () => {
  const p = await loadPanel(PRODUCTS);
  const b = p.button("confetti");
  b.click();
  b.disabled = false; // simulate a click racing the disable
  b.click();
  const other = p.button("airhorn");
  other.disabled = false; // another product while pending is ignored too
  other.click();
  assert.deepEqual(p.calls, ["confetti"]);
});

test("after a cancelled transaction a click calls useBits again", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("confetti").click();
  p.handlers.cancelled();
  assert.ok(allEnabled(p));
  assert.match(p.statusEl.textContent, /Cancelled/);
  p.button("confetti").click();
  assert.deepEqual(p.calls, ["confetti", "confetti"]);
});

test("useBits throwing resets pending and re-enables buttons", async () => {
  const p = await loadPanel(PRODUCTS, { throwOnce: true });
  p.button("confetti").click();
  assert.deepEqual(p.calls, ["confetti"]);
  assert.ok(allEnabled(p));
  assert.match(p.statusEl.textContent, /Could not start the Bits transaction/);
  p.button("confetti").click(); // not stuck: a later click calls useBits again
  assert.deepEqual(p.calls, ["confetti", "confetti"]);
});

// Unit test for the stream_blackout inline confirm in twitch-extension/panel.js.
// No dependencies: a tiny fake DOM and a stubbed Twitch.ext, run with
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
  { sku: "stream_blackout", displayName: "Stream Blackout", cost: { amount: 1000, type: "bits" } },
];

test("non-blackout SKU calls useBits immediately, no confirm", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("confetti").click();
  assert.deepEqual(p.calls, ["confetti"]);
  assert.equal(p.productsEl.querySelector(".confirm"), null);
});

test("blackout shows inline confirm and does not call useBits yet", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("stream_blackout").click();
  assert.deepEqual(p.calls, []);
  const box = p.productsEl.querySelector(".confirm");
  assert.ok(box, "confirm box rendered");
  const text = box.all().map((e) => e.textContent).join(" ");
  assert.match(text, /Using 1000 Bits/);
  assert.match(text, /10-second countdown/);
  assert.match(text, /ends the stream via OBS/);
  assert.match(text, /can't be cancelled/);
  assert.match(text, /overlay or blackout toggle is off/);
  assert.match(text, /non-refundable/);
  assert.doesNotMatch(text, /\b(buy|spend|purchase|donate|cheering)/i);
  // Product buttons are disabled while the confirm is open.
  assert.ok(p.productsEl.querySelectorAll("button.product").every((b) => b.disabled));
});

test("Cancel dismisses without calling useBits and re-enables products", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("stream_blackout").click();
  p.productsEl.querySelector(".confirm-no").click();
  assert.deepEqual(p.calls, []);
  assert.equal(p.productsEl.querySelector(".confirm"), null);
  assert.ok(p.productsEl.querySelectorAll("button.product").every((b) => !b.disabled));
});

test("Confirm calls useBits(stream_blackout) exactly once, even on double click", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("stream_blackout").click();
  const yes = p.productsEl.querySelector(".confirm-yes");
  yes.click();
  yes.click();
  p.button("stream_blackout").click(); // disabled while pending
  assert.deepEqual(p.calls, ["stream_blackout"]);
  assert.equal(p.productsEl.querySelector(".confirm"), null);
});

test("after a cancelled transaction the blackout confirm can be reopened", async () => {
  const p = await loadPanel(PRODUCTS);
  p.button("stream_blackout").click();
  p.productsEl.querySelector(".confirm-yes").click();
  p.handlers.cancelled();
  p.button("stream_blackout").click();
  assert.ok(p.productsEl.querySelector(".confirm"));
  assert.deepEqual(p.calls, ["stream_blackout"]);
});

test("non-blackout double click only calls useBits once", async () => {
  const p = await loadPanel(PRODUCTS);
  const b = p.button("confetti");
  b.click();
  b.disabled = false; // simulate a click racing the disable
  b.click();
  assert.deepEqual(p.calls, ["confetti"]);
});

const allEnabled = (p) => p.productsEl.querySelectorAll("button.product").every((b) => !b.disabled);

test("useBits throwing on a normal SKU resets pending and re-enables buttons", async () => {
  const p = await loadPanel(PRODUCTS, { throwOnce: true });
  p.button("confetti").click();
  assert.deepEqual(p.calls, ["confetti"]);
  assert.ok(allEnabled(p));
  assert.match(p.statusEl.textContent, /Could not start the Bits transaction/);
  p.button("confetti").click(); // not stuck: a later click calls useBits again
  assert.deepEqual(p.calls, ["confetti", "confetti"]);
});

test("useBits throwing on blackout Confirm resets pending and re-enables buttons", async () => {
  const p = await loadPanel(PRODUCTS, { throwOnce: true });
  p.button("stream_blackout").click();
  p.productsEl.querySelector(".confirm-yes").click();
  assert.deepEqual(p.calls, ["stream_blackout"]);
  assert.equal(p.productsEl.querySelector(".confirm"), null);
  assert.ok(allEnabled(p));
  assert.match(p.statusEl.textContent, /Could not start the Bits transaction/);
  p.button("stream_blackout").click(); // confirm reopens
  p.productsEl.querySelector(".confirm-yes").click();
  assert.deepEqual(p.calls, ["stream_blackout", "stream_blackout"]);
});

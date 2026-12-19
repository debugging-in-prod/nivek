// Unit test for the Bits goal section of twitch-extension/panel.js: it is
// hidden with no goal, shows title / current / target / progress bar / top
// contributors for an active goal, shows the unlocked state, sends the
// identity token and no channel, and refreshes on load, after a Bits receipt
// and on the poll timer (only while visible). No dependencies: a tiny fake
// DOM, a stubbed Twitch.ext and stubbed fetch/timers, run with
//   node --test scripts/twitch-extension/panel_goal.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const PANEL_JS = readFileSync(new URL("../../twitch-extension/panel.js", import.meta.url), "utf8");
const GOAL_URL = "https://peanutbudderbot.com/api/overlay/extension/goal";
const RECEIPT_URL = "https://peanutbudderbot.com/api/overlay/extension";

class El {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.className = "";
    this.dataset = {};
    this.attrs = {};
    this.style = {};
    this.hidden = false;
    this.disabled = false;
    this._text = "";
    this.listeners = {};
  }
  set textContent(v) { this._text = String(v); }
  get textContent() { return this._text + this.children.map((c) => c.textContent).join(""); }
  set innerHTML(v) {
    if (v !== "") throw new Error("fake DOM only supports clearing innerHTML");
    this.children = [];
    this._text = "";
  }
  appendChild(c) { this.children.push(c); return c; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  all() { return this.children.flatMap((c) => [c, ...c.all()]); }
  // Supports ".class" and "tag.class" only.
  querySelectorAll(sel) {
    const [tag, cls] = sel.split(".");
    return this.all().filter((e) =>
      (!tag || e.tagName === tag.toUpperCase()) && (!cls || e.className.split(" ").includes(cls)));
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setImmediate(r));
};

const json = (status, body) => Promise.resolve({ ok: status >= 200 && status < 300, status, json: () => Promise.resolve(body) });

// goalResponses is consumed in order (the last one repeats).
async function loadPanel(goalResponses) {
  const productsEl = new El("div");
  const statusEl = new El("p");
  const goalEl = new El("section");
  goalEl.hidden = true;
  const handlers = {};
  const fetches = [];
  const timeouts = [];
  const intervals = [];
  const doc = {
    hidden: false,
    getElementById: (id) => ({ products: productsEl, status: statusEl, goal: goalEl })[id],
    createElement: (t) => new El(t),
  };
  const queue = [...goalResponses];
  const twitch = {
    onAuthorized(fn) { handlers.auth = fn; },
    bits: {
      getProducts: () => Promise.resolve([]),
      useBits() {},
      onTransactionComplete(fn) { handlers.complete = fn; },
      onTransactionCancelled(fn) { handlers.cancelled = fn; },
    },
  };
  const ctx = {
    window: { Twitch: { ext: twitch }, console: { error() {} } },
    document: doc,
    fetch: (url, opts) => {
      fetches.push({ url, opts });
      if (url === RECEIPT_URL) return Promise.resolve({ ok: true, status: 204 });
      const next = queue.length > 1 ? queue.shift() : queue[0];
      if (next instanceof Error) return Promise.reject(next);
      return json(next.status ?? 200, next.body);
    },
    setTimeout: (fn, ms) => { timeouts.push({ fn, ms }); return timeouts.length; },
    setInterval: (fn, ms) => { intervals.push({ fn, ms }); return intervals.length; },
  };
  vm.runInNewContext(PANEL_JS, ctx);
  handlers.auth({ token: "viewer-token", channelId: "111" });
  await flush();
  const goalFetches = () => fetches.filter((f) => f.url.startsWith(GOAL_URL));
  return { goalEl, statusEl, handlers, fetches, goalFetches, timeouts, intervals, doc };
}

const ACTIVE = {
  goal: { title: "Chaos Mode", target: 5000, current: 1250, status: "active" },
  top: [
    { name: "alice", bits: 1200, anonymous: false },
    { name: "Anonymous", bits: 90, anonymous: true },
    { name: "bob", bits: 40, anonymous: false },
  ],
};

const UNLOCKED = {
  goal: { title: "Chaos Mode", target: 500, current: 650, status: "unlocked", unlocked_at: "2026-12-19T11:55:00Z" },
  top: [],
};

test("no goal: the section stays hidden", async () => {
  const p = await loadPanel([{ body: { goal: null, top: [] } }]);
  assert.equal(p.goalFetches().length, 1);
  assert.equal(p.goalEl.hidden, true);
  assert.equal(p.goalEl.children.length, 0);
});

test("active goal renders title, amounts, bar and top contributors", async () => {
  const p = await loadPanel([{ body: ACTIVE }]);
  assert.equal(p.goalEl.hidden, false);
  assert.equal(p.goalEl.querySelector(".goal-title").textContent, "Chaos Mode");
  assert.equal(p.goalEl.querySelector(".goal-amount").textContent, "1,250 / 5,000 Bits");
  const bar = p.goalEl.querySelector(".goal-bar");
  assert.equal(bar.attrs.role, "progressbar");
  assert.equal(bar.attrs["aria-valuenow"], "25");
  assert.equal(p.goalEl.querySelector(".goal-fill").style.width, "25%");
  assert.equal(p.goalEl.querySelector(".goal-state").textContent, "25% of the goal");
  assert.equal(p.goalEl.querySelector(".goal-top").textContent, "Top: alice 1,200, Anonymous 90, bob 40");
  assert.ok(!p.goalEl.className.includes("unlocked"));
});

test("unlocked goal shows a full bar and the unlocked state", async () => {
  const p = await loadPanel([{ body: UNLOCKED }]);
  assert.equal(p.goalEl.hidden, false);
  assert.ok(p.goalEl.className.split(" ").includes("unlocked"));
  assert.equal(p.goalEl.querySelector(".goal-amount").textContent, "650 / 500 Bits");
  assert.equal(p.goalEl.querySelector(".goal-fill").style.width, "100%");
  assert.equal(p.goalEl.querySelector(".goal-state").textContent, "Goal unlocked!");
  assert.equal(p.goalEl.querySelector(".goal-top"), null);
});

test("progress is clamped to 0-100 and a zero target does not divide by zero", async () => {
  const over = await loadPanel([{ body: { goal: { title: "T", target: 100, current: 250, status: "active" }, top: [] } }]);
  assert.equal(over.goalEl.querySelector(".goal-fill").style.width, "100%");
  const zero = await loadPanel([{ body: { goal: { title: "T", target: 0, current: 5, status: "active" }, top: [] } }]);
  assert.equal(zero.goalEl.querySelector(".goal-fill").style.width, "0%");
});

test("titles and names are text, never HTML", async () => {
  const p = await loadPanel([{ body: {
    goal: { title: "<img src=x onerror=alert(1)>", target: 10, current: 1, status: "active" },
    top: [{ name: "<b>x</b>", bits: 1, anonymous: false }],
  } }]);
  // The fake DOM only supports textContent; any innerHTML write but "" throws.
  assert.equal(p.goalEl.querySelector(".goal-title").textContent, "<img src=x onerror=alert(1)>");
  assert.equal(p.goalEl.querySelector(".goal-top").textContent, "Top: <b>x</b> 1");
});

test("the request carries the identity token and no channel", async () => {
  const p = await loadPanel([{ body: { goal: null, top: [] } }]);
  const [f] = p.goalFetches();
  assert.equal(f.url, GOAL_URL);
  assert.equal(f.opts.method, "GET");
  assert.equal(f.opts.headers.Authorization, "Bearer viewer-token");
  assert.ok(!f.url.includes("111"), "channel must come from the token, not the URL");
});

test("a goal that goes away is hidden again; a failed refresh keeps the last goal", async () => {
  const p = await loadPanel([{ body: ACTIVE }, new Error("network down"), { status: 500, body: {} }, { body: { goal: null, top: [] } }]);
  assert.equal(p.goalEl.hidden, false);
  const poll = p.intervals[0].fn;
  poll(); await flush();
  assert.equal(p.goalEl.hidden, false, "network error keeps the goal shown");
  poll(); await flush();
  assert.equal(p.goalEl.hidden, false, "a 500 keeps the goal shown");
  poll(); await flush();
  assert.equal(p.goalEl.hidden, true, "no goal any more: hidden");
});

test("a failed first load leaves the section hidden", async () => {
  const p = await loadPanel([{ status: 403, body: {} }]);
  assert.equal(p.goalEl.hidden, true);
});

test("polls on an interval, skipping while the panel is hidden", async () => {
  const p = await loadPanel([{ body: ACTIVE }]);
  assert.equal(p.intervals.length, 1);
  assert.equal(p.intervals[0].ms, 30000);
  p.intervals[0].fn(); await flush();
  assert.equal(p.goalFetches().length, 2);
  p.doc.hidden = true;
  p.intervals[0].fn(); await flush();
  assert.equal(p.goalFetches().length, 2, "no request while hidden");
});

test("a token refresh does not start a second poll", async () => {
  const p = await loadPanel([{ body: ACTIVE }]);
  p.handlers.auth({ token: "refreshed", channelId: "111" });
  await flush();
  assert.equal(p.intervals.length, 1);
  assert.equal(p.goalFetches().at(-1).opts.headers.Authorization, "Bearer refreshed");
});

test("refreshes right after an accepted Bits receipt and once more after the cache", async () => {
  const p = await loadPanel([{ body: ACTIVE }]);
  const before = p.goalFetches().length;
  p.handlers.complete({ transactionReceipt: "r" });
  await flush();
  assert.match(p.statusEl.textContent, /Sent!/);
  assert.equal(p.goalFetches().length, before + 1);
  const later = p.timeouts.find((t) => t.ms === 6000);
  assert.ok(later, "a delayed refresh is scheduled");
  later.fn(); await flush();
  assert.equal(p.goalFetches().length, before + 2);
});

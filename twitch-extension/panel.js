/*
 * Twitch Extension panel: a viewer clicks a product, uses Bits, and the signed
 * receipt is posted to the nivek backend (the EBS), which verifies it and feeds
 * the interaction into the overlay relay. See cmd/core-api/endpoints/overlay/
 * extension.go.
 *
 * Trust flow:
 *   - Twitch.ext.onAuthorized gives a per-viewer identity JWT (auth.token) that
 *     names the channel. We send it as a bearer so the backend knows which
 *     broadcaster to deliver to (a Bits receipt carries no channel).
 *   - Twitch.ext.bits.onTransactionComplete gives the signed transactionReceipt
 *     JWT (proof of purchase + product SKU). We post it in the body.
 *
 * Every product click calls useBits straight away.
 *
 * Bits goal: above the products the panel shows the channel's group Bits goal
 * (title, current/target, progress bar, unlocked state, top contributors)
 * from GET /api/overlay/extension/goal, authenticated by the same identity
 * token. The backend takes the channel from that token, never from the
 * request. The section stays hidden when there is no goal (or the request
 * fails before one was ever shown). It refreshes on load, right after a Bits
 * receipt is accepted (and once more after the backend's short cache), and
 * every GOAL_POLL_MS while the panel is visible.
 *
 * Extension copy must follow Twitch's Bits wording rules: say "use Bits",
 * never buy / spend / purchase / donate / cheering.
 *
 * NOTE: the backend host below must be added to the extension's "Allowlist for
 * URL Fetching Domains" in the developer console, or Twitch's CSP blocks fetch.
 */
(function () {
  "use strict";

  var EBS_URL = "https://peanutbudderbot.com/api/overlay/extension";
  var GOAL_URL = EBS_URL + "/goal";
  // How often an open, visible panel re-reads the goal.
  var GOAL_POLL_MS = 30000;
  // The backend caches a channel's goal for 5s; a second read this long after
  // a Bits receipt is sure to include it.
  var GOAL_AFTER_BITS_MS = 6000;

  var twitch = window.Twitch ? window.Twitch.ext : null;
  var authToken = null;
  var channelId = null;
  // True from the moment useBits is called until Twitch reports the
  // transaction complete or cancelled: stops a double click firing twice.
  var pending = false;

  var productsEl = document.getElementById("products");
  var statusEl = document.getElementById("status");
  var goalEl = document.getElementById("goal");
  var goalLoading = false;
  var goalPollStarted = false;

  function setStatus(msg) {
    statusEl.textContent = msg || "";
  }

  if (!twitch) {
    setStatus("Twitch extension helper failed to load.");
    return;
  }

  twitch.onAuthorized(function (auth) {
    authToken = auth.token;
    channelId = auth.channelId;
    loadProducts();
    loadGoal();
    startGoalPoll();
  });

  // Some viewers can't use Bits (not logged in, unsupported client). Reflect it
  // rather than showing dead buttons.
  twitch.bits.onTransactionComplete(function (tx) {
    pending = false;
    sendReceipt(tx);
  });

  twitch.bits.onTransactionCancelled(function () {
    pending = false;
    setStatus("Cancelled.");
    setButtonsDisabled(false);
  });

  function loadProducts() {
    twitch.bits
      .getProducts()
      .then(function (products) {
        renderProducts(products || []);
      })
      .catch(function (err) {
        setStatus("Could not load products.");
        if (window.console) console.error("getProducts failed", err);
      });
  }

  function renderProducts(products) {
    productsEl.innerHTML = "";
    var usable = products.filter(function (p) {
      return p && p.sku;
    });
    if (usable.length === 0) {
      setStatus("No interactions available yet.");
      return;
    }
    usable.forEach(function (p) {
      var btn = document.createElement("button");
      btn.className = "product";
      btn.dataset.sku = p.sku;

      var name = document.createElement("span");
      name.textContent = p.displayName || p.sku;

      var cost = document.createElement("span");
      cost.className = "cost";
      cost.textContent = (p.cost && p.cost.amount ? p.cost.amount : "?") + " Bits";

      btn.appendChild(name);
      btn.appendChild(cost);
      btn.addEventListener("click", function () {
        if (pending) return;
        setStatus("");
        useBits(p.sku);
      });
      productsEl.appendChild(btn);
    });
  }

  function useBits(sku) {
    if (pending) return;
    pending = true;
    setButtonsDisabled(true);
    try {
      twitch.bits.useBits(sku);
    } catch (err) {
      // No complete/cancel callback will follow a synchronous throw, so undo
      // the pending state here or every button stays stuck.
      pending = false;
      setButtonsDisabled(false);
      setStatus("Could not start the Bits transaction. Try again.");
      if (window.console) console.error("useBits failed", err);
    }
  }

  function setButtonsDisabled(disabled) {
    var btns = productsEl.querySelectorAll("button.product");
    for (var i = 0; i < btns.length; i++) btns[i].disabled = disabled;
  }

  function sendReceipt(tx) {
    if (!authToken) {
      setStatus("Not authorized yet, try again.");
      setButtonsDisabled(false);
      return;
    }
    fetch(EBS_URL, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Authorization: "Bearer " + authToken,
      },
      body: JSON.stringify({ receipt: tx.transactionReceipt }),
    })
      .then(function (res) {
        if (res.ok) {
          setStatus("Sent! Watch the stream.");
          // The Bits counted toward the goal before the backend answered.
          loadGoal();
          setTimeout(loadGoal, GOAL_AFTER_BITS_MS);
        } else {
          setStatus("Something went wrong (" + res.status + ").");
        }
      })
      .catch(function (err) {
        setStatus("Network error sending the interaction.");
        if (window.console) console.error("send receipt failed", err);
      })
      .finally(function () {
        setButtonsDisabled(false);
      });
  }

  // ---- Bits goal -----------------------------------------------------------

  function startGoalPoll() {
    if (goalPollStarted || !goalEl) return;
    goalPollStarted = true;
    setInterval(function () {
      if (document.hidden) return;
      loadGoal();
    }, GOAL_POLL_MS);
  }

  function loadGoal() {
    if (!goalEl || !authToken || goalLoading) return;
    goalLoading = true;
    fetch(GOAL_URL, {
      method: "GET",
      headers: { Authorization: "Bearer " + authToken },
    })
      .then(function (res) {
        if (!res.ok) throw new Error("goal request failed (" + res.status + ")");
        return res.json();
      })
      .then(function (body) {
        renderGoal(body && body.goal ? body.goal : null, body && body.top ? body.top : []);
      })
      .catch(function (err) {
        // Keep whatever is shown; a goal never shown stays hidden.
        if (window.console) console.error("load goal failed", err);
      })
      .finally(function () {
        goalLoading = false;
      });
  }

  // formatBits renders a whole number with thousands separators, without
  // relying on the viewer's locale support.
  function formatBits(n) {
    var v = Math.max(0, Math.floor(Number(n) || 0));
    return String(v).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  function goalPercent(current, target) {
    if (!(target > 0)) return 0;
    var pct = Math.floor((current / target) * 100);
    return Math.max(0, Math.min(100, pct));
  }

  function el(tag, className, text) {
    var e = document.createElement(tag);
    if (className) e.className = className;
    if (text !== undefined) e.textContent = text;
    return e;
  }

  function renderGoal(goal, top) {
    goalEl.innerHTML = "";
    if (!goal || !goal.title) {
      goalEl.hidden = true;
      return;
    }
    var unlocked = goal.status === "unlocked";
    var current = Number(goal.current) || 0;
    var target = Number(goal.target) || 0;
    var pct = unlocked ? 100 : goalPercent(current, target);

    goalEl.className = unlocked ? "goal unlocked" : "goal";

    var head = el("div", "goal-head");
    head.appendChild(el("span", "goal-title", goal.title));
    head.appendChild(el("span", "goal-amount", formatBits(current) + " / " + formatBits(target) + " Bits"));
    goalEl.appendChild(head);

    var bar = el("div", "goal-bar");
    bar.setAttribute("role", "progressbar");
    bar.setAttribute("aria-label", "Bits goal progress");
    bar.setAttribute("aria-valuemin", "0");
    bar.setAttribute("aria-valuemax", "100");
    bar.setAttribute("aria-valuenow", String(pct));
    var fill = el("div", "goal-fill");
    fill.style.width = pct + "%";
    bar.appendChild(fill);
    goalEl.appendChild(bar);

    goalEl.appendChild(el("p", "goal-state", unlocked ? "Goal unlocked!" : pct + "% of the goal"));

    var names = [];
    for (var i = 0; i < top.length; i++) {
      var c = top[i];
      if (!c) continue;
      var name = c.anonymous ? "Anonymous" : c.name;
      if (!name) continue;
      names.push(name + " " + formatBits(c.bits));
    }
    if (names.length > 0) {
      goalEl.appendChild(el("p", "goal-top", "Top: " + names.join(", ")));
    }
    goalEl.hidden = false;
  }
})();

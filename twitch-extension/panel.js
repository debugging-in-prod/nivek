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
 * stream_blackout (the premium "end the stream" product) gets an inline
 * Confirm / Cancel step before useBits: it can't be undone once it fires.
 * Every other SKU calls useBits straight away, as before.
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

  // SKU of the premium blackout product (must match the Bits product SKU in
  // the Twitch developer console and the overlay's dispatch).
  var BLACKOUT_SKU = "stream_blackout";
  var BLACKOUT_DEFAULT_BITS = 1000;

  var twitch = window.Twitch ? window.Twitch.ext : null;
  var authToken = null;
  var channelId = null;
  // True from the moment useBits is called until Twitch reports the
  // transaction complete or cancelled: stops a double click firing twice.
  var pending = false;
  var confirmEl = null;

  var productsEl = document.getElementById("products");
  var statusEl = document.getElementById("status");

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
    confirmEl = null;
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
        if (pending || confirmEl) return;
        setStatus("");
        if (p.sku === BLACKOUT_SKU) {
          showBlackoutConfirm(p);
          return;
        }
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

  // Inline confirm for stream_blackout, shown under the product list. Product
  // buttons stay disabled while it is open; Cancel closes it without calling
  // useBits.
  function showBlackoutConfirm(p) {
    var amount = p.cost && p.cost.amount ? p.cost.amount : BLACKOUT_DEFAULT_BITS;
    setButtonsDisabled(true);

    var box = document.createElement("div");
    box.className = "confirm";
    box.setAttribute("role", "alertdialog");
    box.setAttribute("aria-label", "Confirm stream blackout");

    var title = document.createElement("p");
    title.className = "confirm-title";
    title.textContent = "End the stream?";

    var warning = document.createElement("p");
    warning.className = "confirm-text";
    warning.textContent =
      "Using " + amount + " Bits starts a 10-second countdown that ends the " +
      "stream via OBS. It can't be cancelled once it starts. It isn't " +
      "guaranteed to run if the streamer's overlay or blackout toggle is off. " +
      "Bits used are non-refundable.";

    var actions = document.createElement("div");
    actions.className = "confirm-actions";

    var confirmBtn = document.createElement("button");
    confirmBtn.type = "button";
    confirmBtn.className = "confirm-yes";
    confirmBtn.textContent = "Confirm";

    var cancelBtn = document.createElement("button");
    cancelBtn.type = "button";
    cancelBtn.className = "confirm-no";
    cancelBtn.textContent = "Cancel";

    confirmBtn.addEventListener("click", function () {
      if (confirmEl !== box) return; // already handled (double click)
      closeConfirm();
      useBits(p.sku);
    });
    cancelBtn.addEventListener("click", function () {
      if (confirmEl !== box) return;
      closeConfirm();
      setButtonsDisabled(false);
    });

    actions.appendChild(confirmBtn);
    actions.appendChild(cancelBtn);
    box.appendChild(title);
    box.appendChild(warning);
    box.appendChild(actions);
    productsEl.appendChild(box);
    confirmEl = box;
    if (cancelBtn.focus) cancelBtn.focus();
  }

  function closeConfirm() {
    if (confirmEl && confirmEl.parentNode) {
      confirmEl.parentNode.removeChild(confirmEl);
    }
    confirmEl = null;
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
})();

"use strict";
// Shared helpers for the voter and host pages.
const Bake = (() => {
  // el("div", {class: "x", onclick: fn}, child, "text", ...)
  function el(tag, attrs = {}, ...children) {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) {
      if (v == null || v === false) continue;
      if (k.startsWith("on") && typeof v === "function") node.addEventListener(k.slice(2), v);
      else node.setAttribute(k, v === true ? "" : v);
    }
    node.append(...children.filter((c) => c != null));
    return node;
  }

  // Score rules, matching the server's ParseScore: 0 to 5, up to 10 digits
  // after the point, a comma also works as the point.
  const MESSAGES = {
    blank: "Enter a score from 0 to 5.",
    format: "Enter a number, like 4 or 3.75.",
    range: "Enter a number from 0 to 5.",
    precision: "Use at most 10 digits after the decimal point.",
  };
  const MAX_DECIMALS = 10;

  // parseScore returns {value} (canonical form), {blank: true, error}, or {error}.
  function parseScore(raw) {
    if (raw.length > 32) return { error: MESSAGES.format };
    let s = raw.trim();
    if (s === "") return { blank: true, error: MESSAGES.blank };
    s = s.replace(",", ".");
    const m = /^([0-9]*)(?:\.([0-9]*))?$/.exec(s);
    if (!m || (m[1] === "" && !m[2])) return { error: MESSAGES.format };
    const int = m[1].replace(/^0+/, "") || "0";
    const frac = (m[2] || "").replace(/0+$/, "");
    if (frac.length > MAX_DECIMALS) return { error: MESSAGES.precision };
    if (int.length > 1 || int > "5" || (int === "5" && frac)) return { error: MESSAGES.range };
    return { value: frac ? `${int}.${frac}` : int };
  }

  // sum adds canonical decimal strings exactly, using whole numbers of
  // 10^-10, and returns the total with no trailing zeros.
  function sum(values) {
    const scale = 10n ** BigInt(MAX_DECIMALS);
    let total = 0n;
    for (const v of values) {
      const [i, f = ""] = v.split(".");
      total += BigInt(i) * scale + BigInt(f.padEnd(MAX_DECIMALS, "0"));
    }
    const int = total / scale;
    const frac = (total % scale).toString().padStart(MAX_DECIMALS, "0").replace(/0+$/, "");
    return frac ? `${int}.${frac}` : `${int}`;
  }

  // Server error messages are lowercase phrases; show them as sentences.
  function sentence(msg) {
    if (!msg) return "Something went wrong.";
    const s = msg.charAt(0).toUpperCase() + msg.slice(1);
    return /[.!?]$/.test(s) ? s : s + ".";
  }

  // api sends a JSON request. It resolves to {status, data}; status is 0 if
  // the network failed.
  async function api(method, path, body, headers = {}) {
    const opts = { method, headers: { ...headers }, credentials: "same-origin" };
    if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    try {
      const resp = await fetch(path, opts);
      let data = null;
      if ((resp.headers.get("Content-Type") || "").includes("application/json")) data = await resp.json();
      return { status: resp.status, data };
    } catch {
      return { status: 0, data: null };
    }
  }

  // live keeps an event stream open, reconnecting when it drops or goes
  // quiet (the server pings every 15 s). onStatus(true|false) reports
  // whether it's connected; a short blip doesn't report false.
  function live(url, onSnapshot, onStatus) {
    let es = null;
    let watchdog = 0;
    let downTimer = 0;
    let up = true;

    const setUp = (v) => {
      if (v) {
        clearTimeout(downTimer);
        downTimer = 0;
        if (!up) onStatus(true);
        up = true;
      } else if (up && !downTimer) {
        downTimer = setTimeout(() => {
          downTimer = 0;
          up = false;
          onStatus(false);
        }, 1500);
      }
    };
    const kick = () => {
      clearTimeout(watchdog);
      watchdog = setTimeout(reopen, 40000);
    };
    const reopen = () => {
      if (es) es.close();
      setUp(false);
      open();
    };
    function open() {
      es = new EventSource(url);
      es.onmessage = (e) => {
        kick();
        setUp(true);
        onSnapshot(JSON.parse(e.data));
      };
      es.addEventListener("ping", () => {
        kick();
        setUp(true);
      });
      es.onerror = () => {
        setUp(false);
        // The browser retries on its own unless the stream is closed for good.
        if (es.readyState === EventSource.CLOSED) {
          clearTimeout(watchdog);
          watchdog = setTimeout(reopen, 3000);
        }
      };
      kick();
    }
    // Phones suspend background tabs; catch up as soon as the page is seen again.
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible" && (!es || es.readyState === EventSource.CLOSED)) reopen();
    });
    open();
  }

  const reducedMotion = matchMedia("(prefers-reduced-motion: reduce)");

  return { el, parseScore, sum, sentence, api, live, MESSAGES, reducedMotion };
})();

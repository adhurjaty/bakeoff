"use strict";
// The host page: PIN, one main button per phase, live counts, and the
// scoreboard once revealed. Keys: F full screen, T light/dark.
(() => {
  const { el, api, live, sentence } = Bake;
  const $ = (id) => document.getElementById(id);
  const PIN_KEY = "bakeoff-host-pin";
  const THEME_KEY = "bakeoff-host-theme";

  let pin = "";
  let snap = null;
  let busy = false;
  let confirmReveal = 0; // timer while "Click again to reveal" is showing
  let started = false;

  const store = {
    get: (k) => { try { return localStorage.getItem(k) || ""; } catch { return ""; } },
    set: (k, v) => { try { v ? localStorage.setItem(k, v) : localStorage.removeItem(k); } catch {} },
  };
  const hostApi = (method, path, body) => api(method, path, body, { "X-Host-Pin": pin });

  // ---------- PIN ----------

  async function tryPin(candidate) {
    pin = candidate;
    const { status, data } = await hostApi("POST", "/api/host/check");
    if (status === 204) {
      store.set(PIN_KEY, pin);
      start();
      return "";
    }
    pin = "";
    if (status === 401) return "That PIN isn't right.";
    if (status === 0) return "Can't reach the server. Check the connection and try again.";
    return sentence(data && data.error);
  }

  function showPin(msg) {
    $("pinScreen").hidden = false;
    $("sampleBanner").hidden = true;
    $("control").hidden = true;
    $("board").hidden = true;
    $("pinErr").textContent = msg || "";
    $("pinErr").hidden = !msg;
    $("pin").focus();
  }

  $("pinForm").addEventListener("submit", async (e) => {
    e.preventDefault();
    const value = $("pin").value.trim();
    if (!value) return showPin("Enter the host PIN.");
    $("pinBtn").disabled = true;
    const err = await tryPin(value);
    $("pinBtn").disabled = false;
    if (err) showPin(err);
  });

  // ---------- Live state ----------

  function start() {
    $("pinScreen").hidden = true;
    if (started) return;
    started = true;
    live("/api/host/events", (s) => { snap = s; render(); }, (up) => { $("conn").hidden = up; });
  }

  async function refresh() {
    const { status, data } = await hostApi("GET", "/api/host/state");
    if (status === 200) { snap = data; render(); }
    else if (status === 401) { store.set(PIN_KEY, ""); showPin("The PIN has changed. Enter the new one."); }
  }

  const PHASE_NAMES = { not_open: "Not open", open: "Voting open", closed: "Voting closed", revealed: "Results revealed" };

  function render() {
    if (!snap || !$("pinScreen").hidden) return;
    document.title = `${snap.title} · host`;
    $("brand").textContent = snap.title;
    const pill = $("phasePill");
    pill.hidden = false;
    pill.className = `phase-pill ${snap.phase}`;
    pill.textContent = PHASE_NAMES[snap.phase];

    $("sampleBanner").hidden = !snap.sampleContest;
    const revealed = snap.phase === "revealed";
    $("control").hidden = revealed;
    $("board").hidden = !revealed;
    if (revealed) renderBoard();
    else renderControl();
  }

  const plural = (n, one, many) => (n === 1 ? one : many);
  function stat(n, label) {
    return el("div", { class: "stat" }, el("b", {}, String(n)), el("span", {}, label));
  }
  function button(label, cls, onclick, id) {
    return el("button", { type: "button", class: `btn ${cls}`, id, onclick, disabled: busy }, label);
  }

  function renderControl() {
    const st = snap.stats;
    $("joinUrl").textContent = location.host;
    $("join").hidden = snap.phase === "closed";
    $("control").classList.toggle("solo", snap.phase === "closed");
    let line, stats, actions, note;
    switch (snap.phase) {
      case "not_open":
        line = "Voters see “Voting will start soon.”";
        stats = [stat(st.devices, plural(st.devices, "person waiting", "people waiting"))];
        actions = [button("Open voting", "", () => step("open"), "mainBtn")];
        note = "Opening switches every phone to its ballot.";
        break;
      case "open":
        line = "Voting is open.";
        stats = [
          stat(st.submitted, plural(st.submitted, "ballot submitted", "ballots submitted")),
          stat(st.inProgress, "still scoring"),
          stat(st.devices, plural(st.devices, "person connected", "people connected")),
        ];
        actions = [button("Close voting", "berry", () => step("close"), "mainBtn")];
        note = "No scores are shown while voting is open. You can reopen voting after closing it.";
        break;
      case "closed":
        line = "Voting is closed. Voters see “We'll reveal the winner soon.”";
        stats = [
          stat(st.submitted, plural(st.submitted, "ballot will count", "ballots will count")),
          stat(st.inProgress, "unsubmitted, not counted"),
        ];
        actions = [
          button(confirmReveal ? "Click again to reveal" : "Reveal results", confirmReveal ? "gold" : "", onReveal, "mainBtn"),
          button("Reopen voting", "ghost", () => step("reopen"), "reopenBtn"),
        ];
        note = confirmReveal
          ? "Revealing shows the winners on every phone and can't be undone."
          : "Reopen voting if you closed it too early. Revealing can't be undone.";
        break;
    }
    $("phaseLine").textContent = line;
    $("stats").replaceChildren(...stats);
    $("actions").replaceChildren(...actions);
    $("actionNote").textContent = note;
  }

  function onReveal() {
    if (!confirmReveal) {
      confirmReveal = setTimeout(() => { confirmReveal = 0; render(); }, 5000);
      render();
      return;
    }
    clearTimeout(confirmReveal);
    confirmReveal = 0;
    step("reveal");
  }

  async function step(action) {
    if (busy || !snap) return;
    busy = true;
    showActionError("");
    render();
    const { status, data } = await hostApi("POST", "/api/host/step", { action, from: snap.phase });
    busy = false;
    if (status === 200) {
      snap = data;
    } else if (status === 401) {
      store.set(PIN_KEY, "");
      showPin("The PIN has changed. Enter the new one.");
      return;
    } else if (status === 409) {
      showActionError("The contest had already moved on, so nothing changed. This screen is now up to date.");
      await refresh();
      return;
    } else {
      showActionError(status === 0 ? "Can't reach the server. Try again." : sentence(data && data.error));
    }
    render();
  }

  function showActionError(msg) {
    $("actionErr").textContent = msg;
    $("actionErr").hidden = !msg;
  }

  // ---------- Results ----------

  function renderBoard() {
    const rev = snap.revealed;
    const r = rev.results;
    const entry = (id) => rev.entries.find((e) => e.id === id);
    const winners = r.overall.winners.map(entry);
    $("winnerAward").textContent = winners.length > 1 ? "Overall winners · tie" : "Overall winner";
    $("winnerLine").textContent = winners.map((e) => `${e.name} · ${e.team}`).join("  &  ");

    const catWinners = {};
    for (const a of r.categories) catWinners[a.category] = new Set(a.winners);
    $("boardHead").replaceChildren(
      el("tr", {}, el("th", {}, "Rank"), el("th", {}, "Bake"), el("th", {}, "Team"),
        ...snap.categories.map((c) => el("th", {}, c.label)), el("th", {}, "Total")),
    );
    $("boardBody").replaceChildren(
      ...r.scoreboard.map((row, i) => {
        const e = entry(row.entry);
        const rank = r.overall.standings[i].rank;
        return el(
          "tr",
          { class: rank === 1 ? "lead" : null },
          el("td", {}, String(rank)),
          el("td", {}, e.name),
          el("td", {}, e.team),
          ...snap.categories.map((c) =>
            el("td", { class: "num" }, catWinners[c.id].has(row.entry) ? el("span", { class: "cw" }, row.byCategory[c.id]) : row.byCategory[c.id]),
          ),
          el("td", { class: "num" }, row.total),
        );
      }),
    );
    $("boardCount").textContent = `${r.ballots} ballot${r.ballots === 1 ? "" : "s"} counted.`;
  }

  $("csvBtn").addEventListener("click", async () => {
    try {
      const resp = await fetch("/api/host/results.csv", { headers: { "X-Host-Pin": pin } });
      if (!resp.ok) throw new Error(String(resp.status));
      const url = URL.createObjectURL(await resp.blob());
      const a = el("a", { href: url, download: "bakeoff-results.csv" });
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch {
      $("csvBtn").textContent = "Download failed. Try again";
    }
  });

  // ---------- Theme and full screen ----------

  function setTheme(theme) {
    document.documentElement.dataset.theme = theme;
    $("themeBtn").textContent = theme === "dark" ? "Light" : "Dark";
    store.set(THEME_KEY, theme);
  }
  const toggleTheme = () => setTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark");
  const toggleFull = () => {
    if (document.fullscreenElement) document.exitFullscreen();
    else document.documentElement.requestFullscreen?.().catch(() => {});
  };
  $("themeBtn").addEventListener("click", toggleTheme);
  $("fullBtn").addEventListener("click", toggleFull);
  document.addEventListener("keydown", (e) => {
    if (e.target.closest("input") || e.metaKey || e.ctrlKey || e.altKey) return;
    if (e.key === "f" || e.key === "F") toggleFull();
    if (e.key === "t" || e.key === "T") toggleTheme();
  });
  setTheme(store.get(THEME_KEY) || "light"); // light by default: projectors wash out dark themes

  // ---------- Boot ----------

  (async () => {
    const saved = store.get(PIN_KEY);
    if (!saved) return showPin();
    const err = await tryPin(saved);
    if (err) {
      store.set(PIN_KEY, "");
      showPin(err === "That PIN isn't right." ? "The saved PIN no longer works. Enter the new one." : err);
    }
  })();
})();

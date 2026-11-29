"use strict";
// The voter page: welcome, ballot, submitted, closed and results screens,
// following the contest phase from the server's event stream.
(() => {
  const { el, parseScore, sum, sentence, api, live, MESSAGES, reducedMotion } = Bake;
  const $ = (id) => document.getElementById(id);

  let snap = null; // latest snapshot from the server
  let editing = false; // a submitted voter chose "Edit my scores"
  let slideIndex = 0;
  let entriesKey = ""; // which entries the ballot form was built for
  const fields = []; // ballot inputs, in ballot order
  const fieldByKey = new Map(); // "entry/category" -> field

  // ---------- Snapshots ----------

  function applySnapshot(s) {
    const wasPhase = snap && snap.phase;
    snap = s;
    document.title = s.title;
    $("brand").textContent = s.title;
    if (s.phase !== "open") editing = false;
    if (s.phase === "revealed" && wasPhase !== "revealed") slideIndex = 0;
    buildBallot();
    syncFields();
    render();
  }

  async function refresh() {
    const { status, data } = await api("GET", "/api/state");
    if (status === 200) applySnapshot(data);
  }

  // ---------- Screens ----------

  function currentScreen() {
    switch (snap.phase) {
      case "not_open":
        return "welcome";
      case "open":
        return snap.ballot.submitted && !editing ? "submitted" : "ballot";
      case "closed":
        return "closed";
      default:
        return "results";
    }
  }

  function render() {
    $("loading").hidden = true;
    const screen = currentScreen();
    for (const id of ["welcome", "ballot", "submitted", "closed", "results"]) $(id).hidden = id !== screen;
    $("saveState").hidden = screen !== "ballot";
    if (screen === "ballot") renderBallotChrome();
    if (screen === "submitted") renderSubmitted();
    if (screen === "closed") $("notCounted").hidden = snap.ballot.submitted;
    if (screen === "results") renderResults();
  }

  // ---------- Ballot ----------

  function buildBallot() {
    const key = snap.entries.map((e) => e.id).join("|");
    if (key === entriesKey) return;
    entriesKey = key;
    fields.length = 0;
    fieldByKey.clear();
    const cards = snap.entries.map((entry) =>
      el(
        "article",
        { class: "entry" },
        el("img", { class: "photo", src: entry.photoUrl, alt: `Photo of ${entry.name}`, loading: "lazy" }),
        el("h2", {}, entry.name),
        el("div", { class: "cats" }, ...snap.categories.map((cat) => buildField(entry, cat))),
      ),
    );
    $("entries").replaceChildren(...cards);
  }

  function buildField(entry, cat) {
    const id = `score-${entry.id}-${cat.id}`;
    const input = el("input", {
      id,
      type: "text",
      inputmode: "decimal",
      autocomplete: "off",
      enterkeyhint: "next",
      placeholder: "0–5",
      "aria-label": `${cat.label} score for ${entry.name}, 0 to 5`,
    });
    const err = el("p", { class: "err", id: `${id}-err`, hidden: true });
    const f = {
      key: `${entry.id}/${cat.id}`,
      entry: entry.id,
      category: cat.id,
      input,
      err,
      saved: "", // last value the server confirmed
      timer: 0,
      chain: Promise.resolve(),
    };
    fields.push(f);
    fieldByKey.set(f.key, f);

    input.addEventListener("input", () => {
      // Clear an error as soon as the value becomes valid; new errors wait for blur.
      if (!parseScore(input.value).error) showError(f, "");
      clearTimeout(f.timer);
      f.timer = setTimeout(() => save(f), 400);
      updateRemaining();
    });
    input.addEventListener("blur", () => {
      clearTimeout(f.timer);
      const r = parseScore(input.value);
      if (r.error && !r.blank) showError(f, r.error);
      save(f);
    });
    input.addEventListener("keydown", (e) => {
      if (e.key !== "Enter") return;
      e.preventDefault();
      const next = fields[fields.indexOf(f) + 1];
      (next ? next.input : $("submitBtn")).focus();
    });
    return el("div", { class: "cat" }, el("label", { for: id }, cat.label), input, err);
  }

  // isDirty reports whether the box shows something other than the saved value.
  function isDirty(f) {
    const r = parseScore(f.input.value);
    const shown = r.blank ? "" : r.value;
    return shown !== f.saved;
  }

  // syncFields puts the server's scores into the boxes, without touching a
  // box the voter is typing in or has unsaved changes in.
  function syncFields() {
    for (const f of fields) {
      const server = (snap.ballot.scores[f.entry] || {})[f.category] || "";
      const busy = document.activeElement === f.input || isDirty(f) || f.err.textContent;
      f.saved = server;
      if (!busy) f.input.value = server;
    }
    updateRemaining();
  }

  function showError(f, msg) {
    f.err.textContent = msg;
    f.err.hidden = !msg;
    if (msg) {
      f.input.setAttribute("aria-invalid", "true");
      f.input.setAttribute("aria-describedby", f.err.id);
    } else {
      f.input.removeAttribute("aria-invalid");
      f.input.removeAttribute("aria-describedby");
    }
  }

  function setSaveState(text, kind) {
    const node = $("saveState");
    node.textContent = text;
    node.className = `save-state ${kind || ""}`;
  }

  // save sends the box's value if it's valid and differs from what's
  // saved. Saves for one box run one at a time, in order.
  function save(f) {
    f.chain = f.chain.then(() => saveNow(f));
    return f.chain;
  }

  async function saveNow(f) {
    if (snap.phase !== "open") return;
    const r = parseScore(f.input.value);
    if (r.error && !r.blank) return; // shown on blur; never sent
    const value = r.blank ? "" : r.value;
    if (value === f.saved) return;

    setSaveState("Saving…");
    const { status, data } = await api("PUT", "/api/scores", { entry: f.entry, category: f.category, value });
    if (status === 200) {
      f.saved = data.value;
      // Tidy the box (4,50 -> 4.5) once the voter has moved on from it.
      if (document.activeElement !== f.input && !isDirty(f)) f.input.value = data.value;
      snap.ballot.submitted = data.submitted;
      snap.ballot.missing = data.missing;
      const s = (snap.ballot.scores[f.entry] ||= {});
      if (data.value) s[f.category] = data.value;
      else delete s[f.category];
      setSaveState("Saved", "ok");
      renderBallotChrome();
    } else if (status === 422) {
      showError(f, sentence(data && data.error));
      setSaveState("Not saved", "bad");
    } else if (status === 409) {
      setSaveState("Voting has closed", "bad");
      refresh();
    } else {
      setSaveState("Couldn't save. Retrying…", "bad");
      await new Promise((ok) => setTimeout(ok, 2000));
      return saveNow(f);
    }
  }

  function updateRemaining() {
    const left = fields.filter((f) => parseScore(f.input.value).error).length;
    $("remaining").textContent = left
      ? `${left} score${left === 1 ? "" : "s"} left`
      : `All ${fields.length} scores in`;
  }

  function renderBallotChrome() {
    const resubmit = snap.ballot.submitted && editing;
    $("submitBtn").textContent = resubmit ? "Done" : "Submit ballot";
    $("ballotHint").textContent = resubmit
      ? "Your ballot is submitted. Changes save as you type, until voting closes."
      : "Score each bake from 0 to 5. Any decimal works. Every score saves as you type.";
    updateRemaining();
  }

  function focusField(f) {
    f.input.focus({ preventScroll: true });
    f.input.scrollIntoView({ block: "center", behavior: reducedMotion.matches ? "auto" : "smooth" });
  }

  async function submit(e) {
    e.preventDefault();
    // Check every box first, so all problems show at once.
    let first = null;
    for (const f of fields) {
      clearTimeout(f.timer);
      const r = parseScore(f.input.value);
      showError(f, r.error || "");
      if (r.error && !first) first = f;
    }
    if (first) {
      focusField(first);
      return;
    }
    const btn = $("submitBtn");
    btn.disabled = true;
    try {
      await Promise.all(fields.map(save)); // make sure every score is saved
      const { status, data } = await api("POST", "/api/submit", {});
      if (status === 200) {
        editing = false;
        applySnapshot(data);
        window.scrollTo({ top: 0 });
      } else if (status === 422 && data && data.missing) {
        for (const slot of data.missing) {
          const f = fieldByKey.get(`${slot.entry}/${slot.category}`);
          if (f) showError(f, MESSAGES.blank);
        }
        const f = data.missing.length && fieldByKey.get(`${data.missing[0].entry}/${data.missing[0].category}`);
        if (f) focusField(f);
      } else if (status === 409) {
        refresh();
      } else {
        setSaveState("Couldn't submit. Try again.", "bad");
      }
    } finally {
      btn.disabled = false;
    }
  }

  // ---------- Submitted ----------

  function renderSubmitted() {
    $("myTotals").replaceChildren(
      ...snap.entries.map((entry) => {
        const scores = Object.values(snap.ballot.scores[entry.id] || {});
        return el("li", {}, el("span", {}, entry.name), el("span", { class: "num" }, sum(scores)));
      }),
    );
  }

  // ---------- Results ----------

  function slides() {
    const r = snap.revealed.results;
    return [r.overall, ...r.categories];
  }

  function renderResults() {
    const rev = snap.revealed;
    const all = slides();
    slideIndex = Math.max(0, Math.min(slideIndex, all.length - 1));
    const award = all[slideIndex];
    const entry = (id) => rev.entries.find((e) => e.id === id);
    const tie = award.winners.length > 1;
    const unit = award.category ? "points" : "total points";

    $("dots").replaceChildren(...all.map((_, i) => el("i", { class: i === slideIndex ? "on" : null })));
    $("slide").replaceChildren(
      el("p", { class: "award" }, tie ? `${award.title} · tie` : award.title),
      ...award.winners.map((id) => {
        const e = entry(id);
        return el(
          "div",
          { class: "winner" },
          el("img", { class: "photo", src: e.photoUrl, alt: `Photo of ${e.name}` }),
          el("h2", {}, e.name),
          el("p", { class: "team" }, "baked by ", el("b", {}, e.team)),
        );
      }),
      el("p", { class: "big-score" }, award.standings[0].score, " ", el("small", {}, unit)),
      el(
        "ul",
        { class: "rows" },
        ...award.standings
          .filter((s) => s.rank !== 1)
          .map((s) =>
            el("li", {}, el("span", {}, `${s.rank}. ${entry(s.entry).name}`), el("span", { class: "num" }, s.score)),
          ),
      ),
    );
    $("slideCount").textContent = `${slideIndex + 1} of ${all.length}`;
    $("prevBtn").disabled = slideIndex === 0;
    $("nextBtn").disabled = slideIndex === all.length - 1;
    $("ballotCount").textContent = `From ${rev.results.ballots} ballot${rev.results.ballots === 1 ? "" : "s"}`;
  }

  function go(delta) {
    if (!snap || currentScreen() !== "results") return;
    const next = slideIndex + delta;
    if (next < 0 || next >= slides().length) return;
    slideIndex = next;
    renderResults();
  }

  // ---------- Wiring ----------

  $("ballotForm").addEventListener("submit", submit);
  $("editBtn").addEventListener("click", () => {
    editing = true;
    render();
    window.scrollTo({ top: 0 });
  });
  $("prevBtn").addEventListener("click", () => go(-1));
  $("nextBtn").addEventListener("click", () => go(1));
  document.addEventListener("keydown", (e) => {
    if (e.target.closest && e.target.closest("input")) return;
    if (e.key === "ArrowRight") go(1);
    if (e.key === "ArrowLeft") go(-1);
  });
  let touchX = null;
  $("slide").addEventListener("touchstart", (e) => (touchX = e.touches[0].clientX), { passive: true });
  $("slide").addEventListener("touchend", (e) => {
    if (touchX == null) return;
    const dx = e.changedTouches[0].clientX - touchX;
    touchX = null;
    if (Math.abs(dx) > 40) go(dx < 0 ? 1 : -1);
  });

  live("/api/events", applySnapshot, (up) => {
    $("conn").hidden = up;
    if (up) refresh(); // catch up on anything sent while away
  });
})();

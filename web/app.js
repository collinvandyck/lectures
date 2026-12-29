import {
  activity,
  clock,
  count,
  elapsed,
  fraction,
  liveSteps,
  modelName,
  modelsLine,
  ROLES,
  rampColor,
  STEPS,
  sections,
  standing,
} from "./lib.js";

const app = document.getElementById("app");

const TABS = [
  ["brief", "Brief"],
  ["research", "Research"],
  ["outline", "Outline"],
  ["transcript", "Transcript"],
  ["review", "Review"],
];
const WORDS_PER_MINUTE = 135;

// One lecture page's state. Replaced whenever a different lecture is opened.
let view = null;

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v == null) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else if (k === "style") el.style.cssText = v;
    else if (k in el && k !== "list" && k !== "form") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const c of children.flat()) {
    if (c != null && c !== false) el.append(c);
  }
  return el;
}

async function api(method, path, body) {
  const opts = { method, headers: {} };
  if (typeof body === "string") {
    opts.body = body;
    opts.headers["Content-Type"] = "text/plain";
  } else if (body !== undefined) {
    opts.body = JSON.stringify(body);
    opts.headers["Content-Type"] = "application/json";
  }
  const res = await fetch(`/api${path}`, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `The server answered ${res.status}.`);
  return data;
}

// ---- Markdown, rendered to DOM nodes so nothing from a document runs as HTML.

function inline(text) {
  const out = [];
  const re =
    /\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)|\*\*([^*]+)\*\*|\*([^*\s][^*]*)\*|`([^`]+)`|(https?:\/\/[^\s)<>\]]+)/g;
  let last = 0;
  for (const m of text.matchAll(re)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    if (m[1]) out.push(h("a", { href: m[2], target: "_blank", rel: "noopener noreferrer" }, m[1]));
    else if (m[3]) out.push(h("strong", {}, m[3]));
    else if (m[4]) out.push(h("em", {}, m[4]));
    else if (m[5]) out.push(h("code", {}, m[5]));
    else out.push(h("a", { href: m[6], target: "_blank", rel: "noopener noreferrer" }, m[6]));
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function markdown(text) {
  const root = h("div", { class: "doc" });
  let para = [],
    list = null;
  const flush = () => {
    if (para.length) root.append(h("p", {}, inline(para.join(" "))));
    para = [];
  };
  for (const raw of text.split("\n")) {
    const line = raw.trimEnd();
    const heading = line.match(/^(#{1,4})\s+(.*)$/);
    const item = line.match(/^\s*(?:[-*]|\d+[.)])\s+(.*)$/);
    if (heading) {
      flush();
      list = null;
      root.append(h(`h${heading[1].length}`, {}, inline(heading[2])));
    } else if (item) {
      flush();
      if (!list) {
        list = h("ul");
        root.append(list);
      }
      list.append(h("li", {}, inline(item[1])));
    } else if (!line.trim()) {
      flush();
      list = null;
    } else if (list && /^\s+\S/.test(raw)) {
      list.lastChild.append(" ", ...inline(line.trim()));
    } else {
      list = null;
      para.push(line.trim());
    }
  }
  flush();
  return root;
}

// ---- Routing

function route() {
  const parts = location.hash.replace(/^#\/?/, "").split("/").filter(Boolean);
  if (parts[0] === "l" && parts[1]) openLecture(parts[1], parts[2]);
  else openLibrary();
}
window.addEventListener("hashchange", route);

function closeLecture() {
  if (view?.events) view.events.close();
  clearInterval(view?.timer);
  view = null;
  clearInterval(libraryTimer);
  libraryTimer = null;
}

// ---- Progress track

// Where each step's result can be read.
const STEP_TAB = {
  brief: "brief",
  research: "research",
  outline: "outline",
  draft: "transcript",
  review: "review",
  revise: "review",
};

// track draws the pipeline as one segment per step. The running step fills as its parts finish.
function track(steps, { compact = false, slug = null } = {}) {
  const items = STEPS.map((info) => {
    const step = steps.find((x) => x.id === info.id) || { id: info.id, state: "todo", done: 0, total: 0 };
    const part = fraction(step);
    const said = { done: "finished", running: "in progress", failed: "failed", todo: "not started" }[step.state];
    const label = h("span", { class: "name" }, info.name);
    const tab = slug && STEP_TAB[info.id];
    return h(
      "li",
      {
        class: `${step.state}${step.state === "running" && part == null ? " unmeasured" : ""}`,
        style: `--p:${Math.round((part ?? 0) * 100)}%`,
        title: compact ? `${info.name}, ${said}` : null,
        "aria-label": `${info.name}, ${said}`,
      },
      compact ? null : tab ? h("a", { href: `#/l/${slug}/${tab}` }, label) : label,
    );
  });
  return h("ol", { class: `track${compact ? " compact" : ""}` }, items);
}

const runningStep = (steps) => steps.find((x) => x.state === "running");

// ---- Library

let libraryTimer = null;

const shortDate = (iso) =>
  new Date(iso).toLocaleDateString(undefined, { month: "short", day: "numeric", year: "numeric" });

function libraryRow(l) {
  const steps = liveSteps(l.steps, l.job);
  const now = runningStep(steps);
  const finished = steps.find((x) => x.id === "render")?.state === "done";
  const failed = l.job?.status === "failed";
  let state;
  if (now) state = h("span", { class: "state doing" }, activity(now));
  else if (failed) state = h("span", { class: "state error" }, `${standing({ ...l, steps })}. ${l.job.error}`);
  else state = h("span", { class: "state" }, standing({ ...l, steps }));
  const when = now
    ? h("span", { class: "date" }, `Running for ${elapsed(Date.now() - new Date(l.job.started))}`)
    : h("span", { class: "date" }, shortDate(l.created));
  return h(
    "li",
    { class: now ? "running" : "" },
    h(
      "a",
      { href: `#/l/${l.slug}` },
      h("span", { class: "title" }, l.title),
      state,
      when,
      finished && !now ? null : track(steps, { compact: true }),
    ),
  );
}

function renderShelves(box, lectures) {
  if (!lectures.length) {
    box.replaceChildren(h("p", { class: "hint" }, "No lectures yet. Describe a topic above to make the first one."));
    return;
  }
  const active = lectures.filter((l) => l.job?.status === "running");
  const rest = lectures.filter((l) => l.job?.status !== "running");
  const kids = [];
  if (active.length) {
    kids.push(h("h2", {}, "Being made now"), h("ul", { class: "shelf active" }, active.map(libraryRow)));
  }
  if (rest.length) {
    if (active.length) kids.push(h("h2", {}, "Library"));
    kids.push(h("ul", { class: "shelf" }, rest.map(libraryRow)));
  }
  box.replaceChildren(...kids);
}

let offered = null;

// loadModels returns the models the server offers, asking for them once.
async function loadModels() {
  if (!offered) {
    try {
      offered = await api("GET", "/models");
    } catch {
      return { default: {}, options: [] };
    }
  }
  return offered;
}

// modelPicker builds a select for each role, set to the given choice, and a function that reads the choice back.
function modelPicker(info, choice) {
  const selects = {};
  const rows = ROLES.map((r) => {
    const sel = h(
      "select",
      { id: `model-${r.id}` },
      h("option", { value: "" }, `Server default, ${modelName(info.default[r.id])}`),
      ...info.options.map((o) => h("option", { value: o }, modelName(o))),
    );
    sel.value = choice?.[r.id] || "";
    selects[r.id] = sel;
    return h("div", { class: "role" }, h("label", { for: sel.id }, r.name), sel);
  });
  const read = () => {
    const out = {};
    for (const r of ROLES) if (selects[r.id].value) out[r.id] = selects[r.id].value;
    return out;
  };
  return { rows, read };
}

function feedNote() {
  const url = `${location.origin}/feed.xml`;
  const copied = h("span", { class: "muted", role: "status" });
  return h(
    "footer",
    { class: "feed" },
    h(
      "p",
      {},
      "Finished lectures are also a podcast. Add this address to a podcast app on a device that can reach this page.",
    ),
    h(
      "div",
      { class: "row" },
      h("a", { href: "/feed.xml" }, url),
      h(
        "button",
        {
          type: "button",
          onclick: async () => {
            try {
              await navigator.clipboard.writeText(url);
              copied.textContent = "Copied.";
            } catch {
              copied.textContent = "Could not copy. Select the address instead.";
            }
          },
        },
        "Copy the address",
      ),
      copied,
    ),
  );
}

async function openLibrary() {
  closeLecture();
  document.title = "Lectures";
  const box = h("div", { class: "shelves" });
  const status = h("p", { class: "muted" });
  const topic = h("textarea", {
    id: "topic",
    required: true,
    placeholder: "Why the night sky is dark, and what that says about the age of the universe",
  });
  const info = await loadModels();
  const picker = modelPicker(info, {});
  const make = h("button", { class: "primary", type: "submit", value: "auto" }, "Make the lecture");
  const plan = h("button", { type: "submit", value: "plan" }, "Plan it with me first");
  const form = h(
    "form",
    {
      class: "new",
      onsubmit: async (e) => {
        e.preventDefault();
        const auto = e.submitter !== plan;
        make.disabled = plan.disabled = true;
        status.className = "muted";
        status.textContent = auto
          ? "Starting."
          : "Reading your topic and thinking of questions. This takes about fifteen seconds.";
        try {
          const l = await api("POST", "/lectures", { topic: topic.value, auto, models: picker.read() });
          location.hash = auto ? `#/l/${l.slug}` : `#/l/${l.slug}/brief`;
        } catch (err) {
          status.className = "error";
          status.textContent = `Could not start the lecture. ${err.message}`;
          make.disabled = plan.disabled = false;
        }
      },
    },
    h("label", { for: "topic" }, "What do you want to hear about?"),
    topic,
    h("div", { class: "row" }, make, plan),
    info.options.length > 1 && h("details", { class: "models" }, h("summary", {}, "Choose the models"), ...picker.rows),
    h(
      "p",
      { class: "hint" },
      "Making the lecture researches, writes, reviews, revises, and narrates it without stopping. A long lecture can take over an hour. Planning first asks you a few questions and lets you check each step.",
    ),
    status,
  );
  app.replaceChildren(h("main", { class: "page library" }, h("h1", {}, "Lectures"), form, box, feedNote()));

  const refresh = async () => {
    try {
      renderShelves(box, await api("GET", "/lectures"));
    } catch (err) {
      box.replaceChildren(h("p", { class: "error" }, `Could not load the lectures. ${err.message}`));
    }
  };
  await refresh();
  if (!view) libraryTimer = setInterval(refresh, 4000);
}

// ---- Lecture

function defaultTab(l) {
  if (l.files.transcript) return "transcript";
  for (const t of ["outline", "research", "brief"]) if (l.files[t]) return t;
  return "brief";
}

async function openLecture(slug, tab) {
  if (view?.slug === slug) {
    if (tab && tab !== view.tab) {
      view.tab = tab;
      view.editing = false;
      renderTabs();
      renderPanel();
    }
    return;
  }
  closeLecture();
  const v = { slug, tab, l: null, job: null, editing: false, draft: "", busy: false, error: "", el: {} };
  view = v;
  app.replaceChildren(h("main", { class: "page" }, h("p", { class: "muted" }, "Loading the lecture.")));
  try {
    v.l = await api("GET", `/lectures/${slug}`);
  } catch (err) {
    if (view !== v) return;
    app.replaceChildren(
      h(
        "main",
        { class: "page" },
        h("a", { class: "back", href: "#/" }, "All lectures"),
        h("p", { class: "error" }, `Could not open this lecture. ${err.message}`),
      ),
    );
    return;
  }
  if (view !== v) return;
  v.job = v.l.job;
  if (!TABS.some(([id]) => id === v.tab)) v.tab = defaultTab(v.l);

  v.el = {
    title: h("h1"),
    meta: h("p", { class: "meta" }),
    models: h("div"),
    audioBox: h("div"),
    strip: h("div", { class: "strip", role: "group", "aria-label": "Sections" }),
    caption: h("p", { class: "caption" }),
    track: h("div"),
    tabs: h("div", { class: "tabs", role: "tablist" }),
    band: h("div"),
    panel: h("div", { role: "tabpanel" }),
    removeError: h("span", { class: "error" }),
  };
  v.el.dock = h("div", { class: "dock" }, v.el.audioBox, v.el.strip, v.el.caption);
  app.replaceChildren(
    h(
      "main",
      { class: "page lecture" },
      h("a", { class: "back", href: "#/" }, "All lectures"),
      v.el.title,
      v.el.meta,
      v.el.models,
      v.el.track,
      v.el.band,
      v.el.dock,
      v.el.tabs,
      v.el.panel,
      h(
        "footer",
        { class: "remove" },
        h("button", { type: "button", class: "danger", onclick: removeLecture }, "Delete this lecture"),
        v.el.removeError,
      ),
    ),
  );
  renderAll();

  v.timer = setInterval(() => {
    const clockEl = v.el.band.querySelector(".since");
    if (clockEl && v.job?.status === "running") {
      clockEl.textContent = `Running for ${elapsed(Date.now() - new Date(v.job.started))}`;
    }
  }, 1000);
  v.events = new EventSource(`/api/lectures/${slug}/events`);
  v.events.onmessage = (e) => {
    if (view === v) onJob(JSON.parse(e.data));
  };
}

async function removeLecture() {
  const v = view;
  const working = v.job?.status === "running" ? " The work in progress will be stopped." : "";
  if (!confirm(`Delete "${v.l.title}"? Its transcript and audio will be removed for good.${working}`)) return;
  try {
    await api("DELETE", `/lectures/${v.slug}`);
  } catch (err) {
    if (view === v) v.el.removeError.textContent = `Could not delete the lecture. ${err.message}`;
    return;
  }
  if (view === v) location.hash = "#/";
}

async function reload() {
  const v = view;
  const l = await api("GET", `/lectures/${v.slug}`);
  if (view !== v) return;
  v.l = l;
  renderAll();
}

function onJob(job) {
  const v = view;
  const before = v.job;
  v.job = job;
  renderTrack();
  renderBand();
  const finished = before?.status === "running" && job?.status !== "running";
  // New text is on disk when a step ends or another section is written.
  const moved = job?.status === "running" && job.step !== before?.step;
  const wrote =
    job?.status === "running" && (job.step === "draft" || job.step === "revise") && job.done !== (before?.done ?? 0);
  if (finished || moved || wrote) reload().catch(() => {});
  else if ((before?.status === "running") !== (job?.status === "running")) renderPanel();
}

const running = () => view.job?.status === "running";

function renderAll() {
  const { l, el } = view;
  document.title = `${l.title} - Lectures`;
  el.title.textContent = l.title;
  const facts = [];
  if (l.minutes) facts.push(`Planned for ${l.minutes} minutes`);
  if (l.words) facts.push(`${count(l.words)} words written, about ${Math.round(l.words / WORDS_PER_MINUTE)} minutes`);
  if (l.audio) facts.push(`${clock(l.audio.seconds)} of audio`);
  if (l.audio_stale) facts.push("The transcript has changed since this audio was made");
  el.meta.textContent = facts.join(". ") + (facts.length ? "." : "Nothing written yet.");
  renderModels();
  renderTrack();
  renderAudio();
  renderStrip();
  renderTabs();
  renderBand();
  renderPanel();
}

// renderModels says which model does each role and offers a change. It is rebuilt only when the
// models change, so a reload does not close the picker while it is in use.
async function renderModels() {
  const v = view;
  const key = JSON.stringify([v.l.models, v.l.models_used]);
  if (v.modelsKey === key) return;
  v.modelsKey = key;
  const line = modelsLine(v.l.models_used);
  const info = await loadModels();
  if (view !== v || v.modelsKey !== key) return;
  if (!line) {
    v.el.models.replaceChildren();
    return;
  }
  if (info.options.length <= 1) {
    v.el.models.replaceChildren(h("p", { class: "models" }, line));
    return;
  }
  const picker = modelPicker(info, v.l.models);
  const status = h("span", { class: "muted", role: "status" });
  const save = h(
    "button",
    {
      type: "button",
      onclick: async () => {
        save.disabled = true;
        try {
          v.l = await api("PUT", `/lectures/${v.slug}/models`, picker.read());
          if (view === v) renderAll();
        } catch (err) {
          status.className = "error";
          status.textContent = `Could not save the models. ${err.message}`;
          save.disabled = false;
        }
      },
    },
    "Save the models",
  );
  v.el.models.replaceChildren(
    h(
      "details",
      { class: "models" },
      h("summary", {}, line),
      ...picker.rows,
      h("div", { class: "row" }, save, status),
      h(
        "p",
        { class: "hint" },
        "Steps that have not started yet use the new models. Finished steps keep what they wrote.",
      ),
    ),
  );
}

function renderAudio() {
  const { l, el, slug } = view;
  if (!l.audio) {
    el.audioBox.replaceChildren();
    view.player = null;
    view.audioKey = "";
    return;
  }
  // The element is kept across reloads so playback is not interrupted.
  const key = `${l.audio.seconds}/${l.audio.rendered}`;
  if (view.audioKey === key) return;
  view.audioKey = key;
  view.player = h("audio", {
    class: "player",
    controls: true,
    preload: "metadata",
    src: `/api/lectures/${slug}/audio?v=${encodeURIComponent(key)}`,
  });
  view.player.addEventListener("timeupdate", updatePlayhead);
  const note =
    l.audio.rendered < l.audio.total &&
    h("p", { class: "partial" }, `This audio stops early. ${l.audio.rendered} of ${l.audio.total} parts are rendered.`);
  el.audioBox.replaceChildren(...[view.player, note].filter(Boolean));
}

function renderStrip() {
  const { l, el } = view;
  const chapters = l.audio?.chapters || [];
  const parts = l.sections.map((s, i) => {
    let weight = s.words || s.target || 1;
    let start = null;
    if (chapters[i]) {
      const end = chapters[i + 1] ? chapters[i + 1].seconds : l.audio.seconds;
      start = chapters[i].seconds;
      weight = Math.max(end - start, 1);
    }
    return { ...s, i, weight, start };
  });
  // Widths follow audio time only when every section has a chapter.
  const timed = l.audio && chapters.length === parts.length && l.audio.rendered === l.audio.total;
  view.timed = timed;
  el.dock.hidden = !l.audio && !parts.length;
  if (!parts.length) {
    el.strip.hidden = true;
    el.caption.textContent = "";
    return;
  }
  el.strip.hidden = false;
  const describePart = (p) => {
    const bits = [`${p.i + 1}. ${p.title}`];
    if (p.start != null) bits.push(`starts at ${clock(p.start)}`);
    bits.push(p.words ? `${count(p.words)} words` : `not written yet, planned for ${count(p.target)} words`);
    return bits.join(", ");
  };
  const idle =
    `${parts.length} sections, sized by ${timed ? "running time" : "length"}.` +
    (chapters.length ? " Select one to play from there." : "");
  view.idleCaption = idle;
  view.nowIndex = -1;
  view.hovering = false;
  const describe = (p) => {
    view.hovering = true;
    el.caption.textContent = describePart(p);
  };
  const restore = () => {
    view.hovering = false;
    showCaption();
  };
  el.strip.replaceChildren(
    ...parts.map((p) =>
      h("button", {
        type: "button",
        class: p.words ? "" : "unwritten",
        style: `--w:${timed ? p.weight : p.words || p.target || 1};--c:${rampColor(parts.length > 1 ? p.i / (parts.length - 1) : 0)}`,
        "aria-label": describePart(p),
        onmouseenter: () => describe(p),
        onfocus: () => describe(p),
        onmouseleave: restore,
        onblur: restore,
        onclick: () => {
          if (p.start != null && view.player) {
            view.player.currentTime = p.start;
            view.player.play();
            restore();
          } else if (p.words) {
            location.hash = `#/l/${view.slug}/transcript`;
            requestAnimationFrame(() =>
              document.getElementById(`section-${p.i + 1}`)?.scrollIntoView({ block: "start" }),
            );
          }
        },
      }),
    ),
  );
  if (timed) el.strip.append(h("div", { class: "playhead" }));
  showCaption();
  updatePlayhead();
}

// showCaption names the section being played, or describes the strip when nothing has been played.
function showCaption() {
  const { l, el, nowIndex } = view;
  if (view.hovering) return;
  const s = l.sections[nowIndex];
  el.caption.textContent = s
    ? `Section ${nowIndex + 1} of ${l.sections.length}, ${s.title}. Select another to jump to it.`
    : view.idleCaption;
}

function updatePlayhead() {
  const { l, el, player } = view;
  if (!view.timed || !player) return;
  const t = player.currentTime;
  el.strip.style.setProperty("--at", `${((100 * t) / l.audio.seconds).toFixed(2)}%`);
  const started = t > 0 || !player.paused;
  const now = started ? l.audio.chapters.findLastIndex((c) => c.seconds <= t) : -1;
  if (now === view.nowIndex) return;
  view.nowIndex = now;
  el.strip.classList.toggle("playing", now >= 0);
  for (const [i, b] of [...el.strip.querySelectorAll("button")].entries()) b.classList.toggle("current", i === now);
  showCaption();
}

function renderTabs() {
  const { l, el, tab, slug } = view;
  el.tabs.replaceChildren(
    ...TABS.map(([id, label]) =>
      h(
        "button",
        {
          type: "button",
          role: "tab",
          class: l.files[id] ? "" : "empty",
          "aria-selected": String(id === tab),
          onclick: () => (location.hash = `#/l/${slug}/${id}`),
        },
        label,
      ),
    ),
  );
}

function renderTrack() {
  const { l, el, job, slug } = view;
  el.track.replaceChildren(track(liveSteps(l.steps, job), { slug }));
}

// renderBand shows what is happening now, or what went wrong, or the offer to finish the lecture in one go.
function renderBand() {
  const { l, job, el, slug } = view;
  const steps = liveSteps(l.steps, job);
  const now = runningStep(steps);
  const auto = job?.stage === "auto";
  const stepName = (id) => STEPS.find((x) => x.id === id)?.name || "The step";
  const head = h("div", { class: "head" });
  let cls = "band";

  if (job?.status === "running") {
    cls += " running";
    const left = steps.filter((x) => x.state === "todo").length;
    head.append(
      h("span", { class: "what" }, now ? activity(now) : "Starting"),
      h("span", { class: "since" }, `Running for ${elapsed(Date.now() - new Date(job.started))}`),
      h(
        "span",
        { class: "last" },
        auto
          ? left
            ? `Then ${left} more ${left === 1 ? "step" : "steps"}, without stopping.`
            : "This is the last step."
          : "",
      ),
      h("button", { type: "button", onclick: () => api("POST", `/lectures/${slug}/cancel`).catch(() => {}) }, "Stop"),
    );
  } else if (job?.status === "failed") {
    cls += " failed";
    head.append(
      h("span", { class: "what error" }, `${stepName(job.step)} failed.`),
      h("span", { class: "last" }, job.error),
      job.stage !== "redraft" &&
        h("button", { type: "button", onclick: () => run(job.stage) }, auto ? "Carry on from here" : "Try again"),
    );
  } else if (job?.status === "cancelled") {
    head.append(
      h("span", { class: "what" }, "Stopped."),
      h("span", { class: "last" }, "Anything already written was kept."),
      auto && h("button", { type: "button", onclick: () => run("auto") }, "Carry on from here"),
    );
  } else if (steps.some((x) => x.id === "render" && x.state !== "done")) {
    const left = steps.filter((x) => x.state !== "done").length;
    head.append(
      h("span", { class: "what" }, `${left} of ${steps.length} steps to go.`),
      h("span", { class: "last" }, "Work through them in the tabs below, or have them all done without stopping."),
      h("button", { type: "button", class: "primary", onclick: () => run("auto") }, "Finish the lecture"),
    );
  } else {
    el.band.replaceChildren();
    return;
  }
  const retry =
    job?.status === "running" &&
    job.attempt > 1 &&
    h("p", { class: "retry" }, `Attempt ${job.attempt}. The one before it failed: ${job.retry_error}`);
  el.band.replaceChildren(h("div", { class: cls }, head, retry));
}

async function run(stage, extra = {}) {
  const v = view;
  v.error = "";
  try {
    await api("POST", `/lectures/${v.slug}/run`, { stage, ...extra });
  } catch (err) {
    if (view !== v) return;
    v.error = err.message;
    renderPanel();
  }
}

function action(label, onclick, kind = "") {
  return h("button", { type: "button", class: kind, disabled: running(), onclick }, label);
}

function renderPanel() {
  const v = view;
  const { l, el, tab } = v;
  const text = l.files[tab];
  const drafted = l.sections.filter((s) => s.words).length;
  // A reload must not replace an editor the user is typing in.
  if (v.editing && !v.error && el.panel.querySelector(".editor")) return;
  const kids = [];
  if (v.error) kids.push(h("p", { class: "error" }, v.error));

  if (v.editing && text != null) {
    const area = h("textarea", { value: text, spellcheck: true });
    kids.push(
      h(
        "div",
        { class: "editor" },
        h(
          "div",
          { class: "actions" },
          h(
            "button",
            {
              type: "button",
              class: "primary",
              onclick: async () => {
                try {
                  v.l = await api("PUT", `/lectures/${v.slug}/files/${tab}`, area.value);
                  v.editing = false;
                  v.error = "";
                  renderAll();
                } catch (err) {
                  v.error = `Could not save. ${err.message}`;
                  renderPanel();
                }
              },
            },
            "Save changes",
          ),
          h(
            "button",
            {
              type: "button",
              onclick: () => {
                v.editing = false;
                renderPanel();
              },
            },
            "Discard changes",
          ),
        ),
        area,
      ),
    );
    el.panel.replaceChildren(...kids);
    return;
  }

  const actions = [];
  const edit =
    text != null &&
    tab !== "research" &&
    tab !== "review" &&
    action("Edit", () => {
      v.editing = true;
      renderPanel();
    });
  let body = text != null ? markdown(text) : null;
  let hint = "";

  if (tab === "brief") {
    if (text == null && (l.auto || running())) {
      hint = "The brief will appear here once it is written.";
    } else if (text == null) {
      body = chatPanel();
    } else {
      if (!l.files.research) actions.push(action("Research this brief", () => run("research"), "primary"));
      actions.push(
        edit,
        action("Write the brief again", () => run("brief")),
      );
      body = h(
        "div",
        {},
        body,
        h("details", { class: "rewrite" }, h("summary", {}, "Planning conversation"), chatPanel()),
      );
    }
  } else if (tab === "research") {
    if (!l.files.brief) hint = "Research starts from the brief. Write the brief first.";
    else if (text == null) {
      actions.push(action("Research this brief", () => run("research"), "primary"));
      hint = "Research searches the web and writes the notes the script is built from. It takes a few minutes.";
    } else {
      if (!l.files.outline) actions.push(action("Write the outline", () => run("outline"), "primary"));
      actions.push(action("Research again", () => run("research")));
    }
  } else if (tab === "outline") {
    if (!l.files.research) hint = "The outline is built from the research notes. Run the research first.";
    else if (text == null) actions.push(action("Write the outline", () => run("outline"), "primary"));
    else {
      if (!l.files.transcript) actions.push(action("Write the transcript", () => run("draft"), "primary"));
      actions.push(
        edit,
        action("Write the outline again", () => run("outline")),
      );
    }
  } else if (tab === "transcript") {
    if (!l.files.outline) hint = "The transcript follows the outline. Write the outline first.";
    else if (text == null) {
      actions.push(action("Write the transcript", () => run("draft"), "primary"));
      hint = "Sections are written one at a time and appear here as each one finishes.";
    } else {
      if (drafted < l.sections.length) {
        actions.push(
          action(`Continue writing (${drafted} of ${l.sections.length} sections done)`, () => run("draft"), "primary"),
        );
      } else {
        actions.push(action(l.audio ? "Render audio again" : "Render audio", () => run("render"), "primary"));
      }
      actions.push(
        edit,
        action("Review the transcript", () => {
          run("review");
          location.hash = `#/l/${v.slug}/review`;
        }),
      );
      actions.push(action("Assemble what is rendered", () => run("render", { cached: true })));
      actions.push(
        action(
          "Start the transcript over",
          () => {
            if (confirm("Discard the whole transcript and write it again from the outline?"))
              run("draft", { fresh: true });
          },
          "danger",
        ),
      );
      body = transcriptPanel(text);
    }
  } else if (tab === "review") {
    if (text != null && l.files.transcript) {
      actions.push(
        action(
          l.files.revision ? "Apply the review again" : "Apply the review",
          () => run("revise"),
          l.files.revision ? "" : "primary",
        ),
      );
    }
    if (text != null && l.files.revision) {
      body = h("div", {}, markdown(l.files.revision), h("hr"), body);
    } else if (text != null) {
      hint = "Applying the review rewrites each section the report has notes on, and leaves the others alone.";
    }
    if (!l.files.transcript) hint = "There is no transcript to review yet.";
    else
      actions.push(
        action(
          text == null ? "Review the transcript" : "Review again",
          () => run("review"),
          text == null ? "primary" : "",
        ),
      );
    if (l.files.transcript && text == null)
      hint =
        "The review checks facts against the research and flags passages that are hard to follow by ear or stay at the surface.";
  }

  if (actions.some(Boolean)) kids.push(h("div", { class: "actions" }, actions));
  if (hint) kids.push(h("p", { class: "hint" }, hint));
  if (body) kids.push(body);
  el.panel.replaceChildren(...kids);
}

function transcriptPanel(text) {
  const v = view;
  const root = h("div", { class: "doc" });
  sections(text).forEach((s, i) => {
    const target = v.l.sections[i]?.target;
    const words = s.paragraphs.join(" ").split(/\s+/).filter(Boolean).length;
    const note = h("textarea", {
      placeholder: "What should change? For example: spend longer on why the fog cleared so late.",
    });
    root.append(
      h("h2", { id: `section-${i + 1}` }, s.title),
      h("p", { class: "count" }, `${count(words)} words${target ? `, planned for ${count(target)}` : ""}`),
      ...s.paragraphs.map((p) => h("p", {}, inline(p))),
      h(
        "details",
        { class: "rewrite" },
        h("summary", {}, "Rewrite this section"),
        note,
        action("Rewrite section", () => run("redraft", { section: i + 1, note: note.value })),
      ),
    );
  });
  return root;
}

function chatPanel() {
  const v = view;
  const hasBrief = v.l.files.brief != null;
  const turns = (v.l.chat || []).map((m) => h("p", { class: `turn ${m.role}` }, m.content));
  const root = h("div", { class: "chat" }, turns);
  if (!turns.length) root.append(h("p", { class: "hint" }, "This lecture has no planning conversation."));
  if (hasBrief) return root;

  const input = h("textarea", {
    value: v.draft,
    placeholder: "Answer the questions, or say what you want changed.",
    oninput: (e) => (v.draft = e.target.value),
  });
  const status = h("p", { class: "muted" });
  const send = h("button", { type: "submit", disabled: v.busy || running() }, "Send");
  const write = action("Write the brief", () => run("brief"), "primary");
  write.disabled = v.busy || running();
  root.append(
    h(
      "form",
      {
        onsubmit: async (e) => {
          e.preventDefault();
          if (!input.value.trim()) return;
          v.busy = true;
          send.disabled = write.disabled = true;
          status.textContent = "Thinking about your answer.";
          try {
            const l = await api("POST", `/lectures/${v.slug}/chat`, { message: input.value });
            if (view !== v) return;
            v.l = l;
            v.draft = "";
            v.error = "";
          } catch (err) {
            if (view !== v) return;
            v.error = `Your message was not sent. ${err.message}`;
          }
          v.busy = false;
          renderPanel();
        },
      },
      input,
      h("div", { class: "actions" }, send, write),
      status,
    ),
  );
  if (!turns.length || v.l.chat.at(-1).role === "assistant") {
    root.append(h("p", { class: "hint" }, "When the scope sounds right, write the brief. You can edit it afterwards."));
  }
  return root;
}

route();

// Pure helpers for the web interface, kept free of the DOM so they can be unit tested.

export const count = (n) => n.toLocaleString("en-US");
export const minutes = (seconds) => Math.max(1, Math.round(seconds / 60));
export function clock(seconds) {
  const s = Math.floor(seconds % 60),
    m = Math.floor(seconds / 60) % 60,
    hrs = Math.floor(seconds / 3600);
  const pad = (n) => String(n).padStart(2, "0");
  return hrs ? `${hrs}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
}

// sections splits a transcript into its "## " sections and their paragraphs.
export function sections(text) {
  const out = [];
  let cur = null;
  for (const line of text.split("\n")) {
    const m = line.match(/^##\s+(.*\S)\s*$/);
    if (m) {
      cur = { title: m[1], lines: [] };
      out.push(cur);
    } else if (cur) cur.lines.push(line);
  }
  return out.map((s) => ({
    title: s.title,
    paragraphs: s.lines
      .join("\n")
      .split(/\n\s*\n/)
      .map((p) => p.trim())
      .filter(Boolean),
  }));
}

// Blue to pale to orange to red, the false-color ramp used for maps of the microwave sky.
const RAMP = [
  [27, 58, 140],
  [72, 150, 214],
  [226, 214, 170],
  [236, 158, 52],
  [196, 62, 40],
];
export function rampColor(t) {
  const x = Math.min(Math.max(t, 0), 1) * (RAMP.length - 1);
  const i = Math.min(Math.floor(x), RAMP.length - 2),
    f = x - i;
  const c = RAMP[i].map((a, k) => Math.round(a + (RAMP[i + 1][k] - a) * f));
  return `rgb(${c.join(" ")})`;
}

// The pipeline steps in order, with the name shown on the track and the
// phrase used while the step is running.
export const STEPS = [
  { id: "brief", name: "Brief", doing: "Writing the brief" },
  { id: "research", name: "Research", doing: "Researching" },
  { id: "outline", name: "Outline", doing: "Writing the outline" },
  { id: "draft", name: "Transcript", doing: "Writing the transcript" },
  { id: "review", name: "Review", doing: "Reviewing the transcript" },
  { id: "revise", name: "Revision", doing: "Applying the review" },
  { id: "render", name: "Audio", doing: "Narrating" },
];
const stepInfo = (id) => STEPS.find((s) => s.id === id) || { id, name: id, doing: id };

// liveSteps overlays a job's newest progress on the steps a lecture was loaded with.
export function liveSteps(steps, job) {
  return (steps || []).map((s) => {
    if (!job || job.step !== s.id) return s.state === "running" ? { ...s, state: "todo" } : s;
    if (job.status === "running") {
      return { ...s, state: "running", done: job.total ? job.done : s.done, total: job.total || s.total };
    }
    if (job.status === "failed") return { ...s, state: "failed" };
    return s.state === "running" ? { ...s, state: "todo" } : s;
  });
}

// activity describes a running step, with how far through its parts it is.
export function activity(step) {
  const { doing } = stepInfo(step.id);
  if (!step.total) return doing;
  if (step.id === "render") return `${doing}, ${count(step.done)} of ${count(step.total)} parts`;
  if (step.done >= step.total) return doing;
  return `${doing}, section ${step.done + 1} of ${step.total}`;
}

// fraction is how much of a step is finished, or null when it has no parts.
export function fraction(step) {
  if (step.state === "done") return 1;
  if (!step.total) return null;
  return Math.min(Math.max(step.done / step.total, 0), 1);
}

// standing describes where a lecture that is not being worked on has got to.
export function standing(l) {
  const steps = l.steps || [];
  const failed = steps.find((s) => s.state === "failed");
  if (failed) return `${stepInfo(failed.id).name} failed`;
  const render = steps.find((s) => s.id === "render");
  if (l.audio && render?.state === "done") return `${minutes(l.audio.seconds)} min of audio`;
  if (l.audio && l.audio_stale) return `${minutes(l.audio.seconds)} min of audio, older than the transcript`;
  const draft = steps.find((s) => s.id === "draft");
  if (draft && draft.state !== "done" && draft.total) return `${draft.done} of ${draft.total} sections written`;
  let last = null;
  for (const s of steps) if (s.state === "done") last = s;
  if (!last) return "Not started";
  if (last.id === "render") return `${minutes(l.audio.seconds)} min of audio`;
  return `${stepInfo(last.id).name} finished`;
}

export function elapsed(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s} sec`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m} min`;
  return `${Math.floor(m / 60)} hr ${m % 60} min`;
}

const BACKENDS = { claude: "Claude", codex: "Codex", openrouter: "OpenRouter", openai: "OpenAI", ollama: "Ollama" };

// modelName turns a backend:model name into one for people, such as "claude-fable-5-2 (Claude)".
export function modelName(spec) {
  if (!spec) return "";
  const at = spec.indexOf(":");
  if (at < 0) return spec;
  const backend = spec.slice(0, at);
  return `${spec.slice(at + 1)} (${BACKENDS[backend] || backend})`;
}

export const ROLES = [
  { id: "write", name: "Writing", did: "Written by" },
  { id: "research", name: "Research", did: "researched by" },
  { id: "review", name: "Review", did: "reviewed by" },
];

// modelsLine says which model does each role, naming a model once when it does several.
export function modelsLine(used) {
  if (!used?.write) return "";
  const same = ROLES.every((r) => used[r.id] === used.write);
  if (same) return `Written, researched, and reviewed by ${modelName(used.write)}.`;
  return `${ROLES.map((r) => `${r.did} ${modelName(used[r.id])}`).join(", ")}.`;
}

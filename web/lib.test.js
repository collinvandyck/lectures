import assert from "node:assert/strict";
import { test } from "node:test";
import {
  activity,
  clock,
  count,
  elapsed,
  fraction,
  liveSteps,
  minutes,
  modelName,
  modelsLine,
  rampColor,
  sections,
  standing,
} from "./lib.js";

test("clock formats seconds with and without hours", () => {
  assert.equal(clock(0), "0:00");
  assert.equal(clock(65.9), "1:05");
  assert.equal(clock(3725), "1:02:05");
});

test("minutes rounds and never reports zero", () => {
  assert.equal(minutes(10), 1);
  assert.equal(minutes(923), 15);
});

test("count groups thousands", () => {
  assert.equal(count(4449), "4,449");
});

test("sections splits a transcript on its second-level headings", () => {
  const text = "# Title\n\nignored\n\n## One\n\nFirst para\nwrapped.\n\nSecond.\n\n## Two\n\nThird.\n";
  assert.deepEqual(sections(text), [
    { title: "One", paragraphs: ["First para\nwrapped.", "Second."] },
    { title: "Two", paragraphs: ["Third."] },
  ]);
  assert.deepEqual(sections("no headings"), []);
});

test("rampColor runs from blue to red and clamps out-of-range input", () => {
  assert.equal(rampColor(0), "rgb(27 58 140)");
  assert.equal(rampColor(1), "rgb(196 62 40)");
  assert.equal(rampColor(-1), rampColor(0));
  assert.equal(rampColor(2), rampColor(1));
});

test("liveSteps overlays the job on the step it is working on", () => {
  const steps = [
    { id: "draft", state: "done", done: 0, total: 0 },
    { id: "render", state: "todo", done: 0, total: 0 },
  ];
  const live = liveSteps(steps, { step: "render", status: "running", done: 3, total: 10 });
  assert.deepEqual(live[1], { id: "render", state: "running", done: 3, total: 10 });
  assert.equal(live[0].state, "done");
  assert.equal(liveSteps(steps, { step: "render", status: "failed" })[1].state, "failed");
  const stale = [{ id: "draft", state: "running", done: 1, total: 4 }];
  assert.equal(liveSteps(stale, { step: "draft", status: "cancelled" })[0].state, "todo");
});

test("activity names the section being written and the parts narrated", () => {
  assert.equal(activity({ id: "research", done: 0, total: 0 }), "Researching");
  assert.equal(activity({ id: "draft", done: 4, total: 11 }), "Writing the transcript, section 5 of 11");
  assert.equal(activity({ id: "render", done: 32, total: 1490 }), "Narrating, 32 of 1,490 parts");
});

test("fraction is null for a step without parts", () => {
  assert.equal(fraction({ state: "running", done: 0, total: 0 }), null);
  assert.equal(fraction({ state: "running", done: 1, total: 4 }), 0.25);
  assert.equal(fraction({ state: "done", done: 0, total: 0 }), 1);
});

test("standing describes a lecture that is not being worked on", () => {
  const step = (id, state, done = 0, total = 0) => ({ id, state, done, total });
  assert.equal(standing({ steps: [step("brief", "todo")] }), "Not started");
  assert.equal(
    standing({ steps: [step("brief", "done"), step("research", "done"), step("outline", "todo")] }),
    "Research finished",
  );
  assert.equal(
    standing({ steps: [step("outline", "done"), step("draft", "todo", 5, 11)] }),
    "5 of 11 sections written",
  );
  assert.equal(standing({ audio: { seconds: 1746 }, steps: [step("render", "done")] }), "29 min of audio");
  assert.equal(standing({ steps: [step("brief", "done"), step("research", "failed")] }), "Research failed");
});

test("elapsed rounds to the largest sensible unit", () => {
  assert.equal(elapsed(42_000), "42 sec");
  assert.equal(elapsed(6.4 * 60_000), "6 min");
  assert.equal(elapsed(83 * 60_000), "1 hr 23 min");
});

test("modelName puts the backend after the model", () => {
  assert.equal(modelName("claude:claude-fable-5-2"), "claude-fable-5-2 (Claude)");
  assert.equal(modelName("openrouter:vendor/model:free"), "vendor/model:free (OpenRouter)");
  assert.equal(modelName("mystery:m"), "m (mystery)");
  assert.equal(modelName(""), "");
});

test("modelsLine names a model once when it does every role", () => {
  const fable = "claude:fable";
  assert.equal(
    modelsLine({ write: fable, research: fable, review: fable }),
    "Written, researched, and reviewed by fable (Claude).",
  );
  assert.equal(
    modelsLine({ write: fable, research: "openrouter:a/b", review: fable }),
    "Written by fable (Claude), researched by a/b (OpenRouter), reviewed by fable (Claude).",
  );
  assert.equal(modelsLine({}), "");
});

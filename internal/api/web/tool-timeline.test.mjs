import test from "node:test";
import assert from "node:assert/strict";
import { roughDuration, toolTimelineModel } from "./modules/tool-timeline.js";

const preview = {
  estimated_duration_ms: 100 * 60000,
  tool_metadata: [{ number: 4, diameter_mm: 3.175, kind: "flat end mill" }],
  operations: [
    { line: 10, tool: 1, start_ms: 0, duration_ms: 30 * 60000 },
    { line: 50, tool: 1, name: "Adaptive", start_ms: 30 * 60000, duration_ms: 40 * 60000 },
    { line: 90, tool: 4, start_ms: 70 * 60000, duration_ms: 30 * 60000 },
  ],
};

test("timeline shows the next tool change, the toolpath and progress per block", () => {
  const job = { planned_ms: 50 * 60000, operation: 1, operation_remaining_ms: 20 * 60000, next_tool: { tool: 4, line: 90 }, tool_change_ms: 20 * 60000, remaining_ms: 50 * 60000 };
  const model = toolTimelineModel(preview, job, "Run");
  assert.equal(model.heading, "Next tool change");
  assert.equal(model.eta, "in ~20 min");
  assert.equal(model.target, "T4 · 3.175 mm flat end mill");
  assert.equal(model.operation, "Toolpath 2 of 3 · Adaptive · ~20 min left");
  assert.deepEqual(model.blocks.map((b) => [b.left, b.width, b.done, b.change]), [[0, 30, 1, true], [30, 40, 0.5, false], [70, 30, 0, true]]);
  assert.equal(model.marker, 50);
});

test("after the last change the strip counts down to the end of the job", () => {
  const model = toolTimelineModel(preview, { planned_ms: 80 * 60000, operation: 2, remaining_ms: 25 * 60000 }, "Run");
  assert.equal(model.heading, "No more tool changes");
  assert.equal(model.eta, "job ends in ~25 min");
  assert.equal(model.operation, "Toolpath 3 of 3");
  assert.equal(toolTimelineModel(preview, null, "Idle"), null);
});

test("rough durations read naturally", () => {
  assert.equal(roughDuration(20000), "under a minute");
  assert.equal(roughDuration(95 * 60000), "1 h 35 min");
});

test("picking a tool summarises its toolpaths and when it is used next", () => {
  const job = { planned_ms: 10 * 60000, operation: 0, remaining_ms: 90 * 60000, next_tool: { tool: 4 }, tool_change_ms: 60 * 60000 };
  const t4 = toolTimelineModel(preview, job, "Run", 4);
  assert.equal(t4.selected, 4);
  assert.equal(t4.operation, "T4 · 1 toolpath · ~30 min · next use in ~1 h");
  assert.equal(toolTimelineModel(preview, job, "Run", 1).operation, "T1 · 2 toolpaths · ~1 h 10 min · in use now");
  assert.equal(toolTimelineModel(preview, job, "Run", 7).selected, null);
  assert.deepEqual(t4.colors, { 1: "#57a6d6", 4: "#44c27b" });
});

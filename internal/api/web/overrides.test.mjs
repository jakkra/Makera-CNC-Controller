import test from "node:test";
import assert from "node:assert/strict";
import { clampOverride, overrideRowModel } from "./modules/overrides.js";

const machine = { state: "Run", connected: true, feed: { override: 120 }, spindle: { override: 100 } };

test("override rows show the reported value and mark the matching preset", () => {
  const feed = overrideRowModel("feed", machine);
  assert.equal(feed.value, "120%");
  assert.equal(feed.changed, true);
  assert.equal(feed.current, 120);
  const spindle = overrideRowModel("spindle", machine);
  assert.equal(spindle.value, "100%");
  assert.equal(spindle.changed, false);
  assert.equal(spindle.presetDisabled, false);
});

test("a pending change shows its target and blocks both rows", () => {
  const pending = { kind: "spindle", percent: 150 };
  assert.equal(overrideRowModel("spindle", machine, pending).value, "150%");
  assert.equal(overrideRowModel("feed", machine, pending).presetDisabled, true);
});

test("limits and unavailable machines", () => {
  assert.equal(overrideRowModel("feed", { ...machine, feed: { override: 50 } }).minusDisabled, true);
  assert.equal(overrideRowModel("feed", { ...machine, feed: { override: 200 } }).plusDisabled, true);
  assert.equal(overrideRowModel("feed", { ...machine, state: "Alarm" }).available, false);
  assert.equal(overrideRowModel("spindle", { ...machine, spindle: undefined }).value, "—");
  assert.equal(clampOverride(37), 50);
  assert.equal(clampOverride(214), 200);
  assert.equal(clampOverride(126), 130);
});

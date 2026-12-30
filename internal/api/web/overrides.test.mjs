import test from "node:test";
import assert from "node:assert/strict";
import { clampOverride, mountOverrides, overrideRowModel } from "./modules/overrides.js";

const machine = { state: "Run", connected: true, feed: { override: 120 }, spindle: { override: 100 } };

test("a spindle preset still targets the spindle when released after 30 seconds", async () => {
  const events = {};
  const row = { dataset: {}, setAttribute() {}, querySelectorAll: () => [] };
  const root = {
    querySelector: (selector) => selector === ".override-row" ? row : null,
    addEventListener(name, fn) { events[name] = fn; },
  };
  const requests = [];
  const timers = [];
  const original = globalThis.setTimeout;
  globalThis.setTimeout = (fn, delay) => timers.push({ fn, delay });
  try {
    mountOverrides({
      document: { getElementById: () => root }, getMachine: () => machine,
      request: async (url, options) => {
        requests.push([url, JSON.parse(options.body)]);
        return { json: async () => ({ verified: true }) };
      },
    });
    const target = (dataset) => ({ dataset, closest() { return this; } });
    events.click({ target: target({ overrideKind: "spindle" }) });
    const preset = { target: target({ overrideSet: "200" }) };
    events.pointerdown?.(preset);
    for (const { fn, delay } of timers) if (delay <= 30000) fn();
    await events.click(preset);
    assert.deepEqual(requests, [["/api/spindle-override", { percent: 200 }]]);
  } finally {
    globalThis.setTimeout = original;
  }
});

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

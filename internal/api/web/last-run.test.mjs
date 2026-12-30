import test from "node:test";
import assert from "node:assert/strict";
import { mountLastRun } from "./modules/last-run.js";
import { mountActiveJobLoader, mountActiveJobRunner, mountActiveJobSelection } from "./modules/active-job.js";
import { relPath } from "./modules/file-paths.js";

const path = "/sd/gcodes/fixtures/left & right.nc";
const md5 = "a".repeat(32);
const changed = "b".repeat(32);
const observed_at = "2026-12-30T12:31:00.123456789Z";
const last = { path, md5, observed_at, current_md5: md5, available: true };
const preview = { path, runnable: true, preview: {}, entry: { md5, upcoming: { id: 45 } } };

function element() {
  const attrs = new Map();
  return {
    attrs,
    setAttribute: (name, value) => attrs.set(name, value),
    removeAttribute: name => attrs.delete(name),
    toggleAttribute: (name, value) => value ? attrs.set(name, "") : attrs.delete(name),
  };
}
function slot(role) {
  const button = element(), name = element(), meta = element();
  const children = { "[data-last-run-name]": name, "[data-last-run-meta]": meta, "[data-last-run-open]": button };
  return { ...element(), dataset: { lastRun: role }, querySelector: key => children[key], name, meta, button };
}

function fixture() {
  const files = slot("files"), job = slot("active-job"), primary = element();
  const requests = [], feedback = [], prompts = [];
  const state = { machine: { state: "Idle", last_run: { ...last } }, active: null, confirmed: false, version: 0 };
  const shared = {
    readOnly: () => state.readOnly,
    relPath,
    machineActionState: () => state.machine.state,
    getPending: () => state.pending || state.selecting,
    setActiveFeedback: (...args) => feedback.push(args),
    renderActiveGcode: () => ui.render(),
    async request(url, options) {
      requests.push([url, JSON.parse(options.body)]);
      return { json: async () => state.reply };
    },
  };
  const { selectActiveGcode } = mountActiveJobSelection({
    ...shared,
    setActiveSelectPendingPath(value) { state.selecting = value; ui.render(); },
    setActiveGcode(value) { state.version++; state.active = value; },
    renderFiles() {},
    showTab(name) { state.tab = name; },
  });
  const { runActiveGcode } = mountActiveJobRunner({
    ...shared, getActiveGcodePending: shared.getPending,
    getLastRun: () => state.machine.last_run,
    getActiveGcode: () => state.active,
    setActiveGcodePending(value) { state.pending = value; },
    confirmRef(prompt) { prompts.push(prompt); return state.confirmed; },
    pollMachine() { return state.poll; }, clearNotice() {}, appendGcodeLine() {},
  });
  const ui = mountLastRun({
    ...shared, document: { querySelectorAll: () => [files, job], getElementById: () => primary },
    bindButtonAction: (button, action) => { button.click = action; },
    getMachine: () => state.machine, getActive: () => state.active, getSelecting: () => state.selecting,
    select: selectActiveGcode, run: runActiveGcode,
  });
  ui.render();
  return { files, job, primary, state, requests, feedback, prompts, render: ui.render, run: runActiveGcode };
}

test("both Last run shortcuts open only the requested preview and stay busy across snapshots", async () => {
  for (const role of ["files", "job"]) {
    const f = fixture();
    f.state.reply = preview;
    const pending = f[role].button.click();
    f.render();
    for (const row of [f.job, f.files]) {
      assert.equal(row.name.textContent, "left & right.nc");
      assert.equal(row.name.title, "fixtures/left & right.nc");
      assert.match(row.meta.textContent, /fixtures/);
      assert.equal(row.button.textContent, "Review");
      assert.match(row.button.attrs.get("aria-label"), /fixtures\/left & right.nc/);
      assert.equal(row.button.disabled, true);
      assert.equal(row.button.attrs.get("aria-busy"), "true");
      row.button.click();
    }
    await pending;
    assert.deepEqual(f.requests, [["/api/gcode/active", { path, last_run: { path, md5, observed_at, current_md5: md5 } }]]);
    assert.equal(f.state.tab, "active-job");
    assert.equal(f.feedback.at(-1)[1], "ok");
    assert.equal(f.files.button.attrs.has("aria-busy"), false);
    assert.equal(f.files.button.textContent, "Run again");
    assert.equal(f.primary.textContent, "Run again");
    assert.ok(f.job.attrs.has("data-last-run-current"));
    assert.deepEqual(f.prompts, []);
  }
});

test("Run again needs confirmation, pins the observed run and submits once across both surfaces", async () => {
  const f = fixture();
  f.state.active = preview;
  f.render();
  await f.files.button.click();
  assert.match(f.prompts[0], /from the beginning\?\nfixtures\/left & right.nc/);
  assert.deepEqual(f.requests, []);
  f.state.confirmed = true;
  f.state.reply = { message: "Playback unconfirmed.", verified: false };
  let refreshed;
  f.state.poll = new Promise(resolve => { refreshed = resolve; });
  const pending = f.files.button.click();
  f.render();
  assert.equal(f.primary.attrs.get("aria-busy"), "true");
  assert.equal(f.files.button.disabled, true);
  assert.equal(f.feedback.at(-1)[2].timeoutMs, 0);
  await f.run();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(f.files.button.disabled, true, "HTTP start response arrived before the new machine status");
  refreshed();
  await pending;
  assert.deepEqual(f.requests, [["/api/gcode/active/run", { path, md5, id: 45, last_run_at: observed_at }]]);
  assert.equal(f.primary.attrs.has("aria-busy"), false);
  assert.deepEqual(f.feedback.at(-1), ["Playback unconfirmed.", ""]);
  f.state.reply = Promise.reject(new Error("Program changed"));
  await f.run();
  assert.deepEqual(f.feedback.at(-1), ["Run failed: Program changed", "error"]);
});

test("a replacement, unknown version or invalid preview cannot be presented as an exact repeat", async () => {
  const f = fixture();
  f.state.active = preview;
  f.state.machine.last_run.current_md5 = changed;
  f.render();
  assert.equal(f.primary.textContent, "Run Active Gcode");
  assert.equal(f.files.button.textContent, "Preview current");
  assert.match(f.files.meta.textContent, /File changed/);
  await f.run();
  assert.equal(f.prompts.length, 0);
  f.state.reply = preview;
  await f.files.button.click();
  assert.equal(f.state.tab, undefined);
  assert.equal(f.feedback.at(-1)[1], "error");
  f.state.reply = { ...preview, entry: { md5: changed } };
  await f.files.button.click();
  assert.equal(f.state.tab, "active-job");
  await f.run();
  assert.equal(f.prompts[0], "Start fixtures/left & right.nc?");
  f.state.machine.last_run.md5 = "";
  f.render();
  assert.match(f.job.meta.textContent, /Version unknown/);
  assert.equal(f.primary.textContent, "Run Active Gcode");
  assert.equal(f.files.button.textContent, "Review");
  assert.ok(f.requests.every(([url]) => url === "/api/gcode/active"));
});

test("Last run cannot replace a live job, missing file or read-only selection", () => {
  const f = fixture();
  for (const change of [
    () => { f.state.readOnly = true; },
    () => { f.state.readOnly = false; f.state.machine.state = "Pause"; },
    () => { f.state.machine.state = "Run"; },
    () => { f.state.machine.state = "Idle"; f.state.machine.last_run.available = false; },
    () => { f.state.machine.last_run = null; },
  ]) {
    change();
    f.render();
    for (const row of [f.job, f.files]) {
      assert.equal(row.button.disabled, true);
      row.button.click();
    }
  }
  assert.equal(f.files.name.textContent, "—");
  assert.deepEqual(f.requests, []);
});

test("a slow active-job GET cannot undo a completed Last run preview selection", async () => {
  const f = fixture();
  let resolve;
  const loader = mountActiveJobLoader({
    request: () => new Promise(done => { resolve = done; }),
    getSelectionVersion: () => f.state.version, getActiveGcodeLoading: () => false,
    setActiveGcodeLoading() {}, setActiveGcode(value) { f.state.active = value; },
    clearConnectivityIssue() {}, renderActiveGcode: f.render, renderAttention() {}, getMachine: () => f.state.machine,
  });
  const pending = loader.loadActiveGcode();
  f.state.reply = preview;
  await f.job.button.click();
  resolve({ json: async () => ({ path: "/sd/gcodes/old.nc" }) });
  await pending;
  assert.equal(f.state.active, preview);
});

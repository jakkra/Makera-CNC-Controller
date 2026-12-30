import test from "node:test";
import assert from "node:assert/strict";
import { createOriginProbing } from "./modules/origin-probing.js";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const originProbingModuleSource = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "modules/origin-probing.js"), "utf8");

const origin = createOriginProbing({ documentRef: { getElementById: () => null, querySelectorAll: () => [] }, getMachine: () => ({ state: "Idle", connected: true }), getUI: () => ({ machine: { learned: {} } }), getJog: () => ({}) });

test("3D probe rules and positioning preserve controller geometry", () => {
  assert.deepEqual(origin.probe3DFieldRules("bore_pocket_x"), { x: true, y: false, z: false, note: "Move the 3D Probe inside the bore or pocket with its contact point below the top surface, and make sure the probe is stable." });
  assert.deepEqual(origin.probe3DInitialPositioning("outside_top_left", 20, 10), { x: -20, y: 10 });
  assert.equal(origin.formatOriginValue(1.25), "1.25");
});

test("3D probe preflight reports learned soft-limit violations", () => {
  const result = origin.probe3DTravelPreflight("outside_top_right", 20, 5, { x: 95, y: 0 }, { x: { min: 0, max: 100 }, y: { min: -20, max: 20 } });
  assert.equal(result.blocked, true);
  assert.match(result.warning, /Soft-limit risk/);
});

test("origin probing interactions bind only on demand and preserve registration and Enter behavior", () => {
  const ids = ["origin-probe-z", "origin-probe-3d", "probe-3d-close", "probe-3d-cancel", "probe-3d-run", "probe-3d-kind", "probe-3d-x", "probe-3d-y", "probe-3d-z", "probe-3d-diameter", "probe-3d-x-field", "probe-3d-y-field", "probe-3d-z-field", "probe-3d-note", "probe-3d-travel", "probe-3d-modal", "origin-set-xyz-open", "origin-set-open", "origin-presets-open", "origin-xyz-close", "origin-set-close", "origin-presets-close", "origin-xyz-x", "origin-xyz-y", "origin-xyz-z", "origin-set-source", "origin-set-x", "origin-set-y", "saved-origin-select", "origin-xyz-apply", "origin-set-apply", "saved-origin-recall", "saved-origin-save", "saved-origin-delete"];
  const nodes = new Map(ids.map((id) => [id, {
    id, value: "", disabled: false, open: false, focused: false, showCount: 0, closeCount: 0,
    classList: { toggle() {} }, setAttribute() {}, addEventListener(type, callback) { this["on" + type] = callback; },
    showModal() { this.open = true; this.showCount++; }, close() { this.open = false; this.closeCount++; }, focus() { this.focused = true; },
  }]));
  nodes.get("probe-3d-kind").value = "outside_top_left";
  nodes.get("origin-xyz-x").value = "not-a-number";
  nodes.get("origin-set-x").value = "not-a-number";
  nodes.get("origin-set-y").value = "2";
  const registrations = [];
  const messages = [];
  let formRenders = 0;
  const feature = createOriginProbing({
    documentRef: { getElementById: (id) => nodes.get(id) || null, querySelectorAll: () => [] },
    getMachine: () => ({ connected: true, state: "Idle", stale: false }),
    getUI: () => ({ machine: { learned: {} } }),
    getJog: () => ({}),
    renderJog: () => {},
    finiteOr: (value, fallback) => Number.isFinite(Number(value)) ? Number(value) : fallback,
    isProbeToolActive: () => true, is3DProbeToolActive: () => true,
    setTextIfChanged: () => { formRenders++; },
    setElementBusy: () => {}, setSoftDisabled: () => {},
    setStatusMessage: (...args) => messages.push(args),
  });
  assert.equal(registrations.length, 0);
  assert.equal(formRenders, 0, "form setup is deferred until init calls the binder");
  feature.bindInteractions({ bindButtonAction: (node, action) => registrations.push([node.id, action]) });
  assert.deepEqual(registrations.map(([id]) => id), [
    "origin-probe-z", "origin-probe-3d", "probe-3d-close", "probe-3d-cancel", "probe-3d-run",
    "origin-set-xyz-open", "origin-set-open", "origin-presets-open", "origin-xyz-close", "origin-set-close", "origin-presets-close",
    "origin-xyz-apply", "origin-set-apply", "saved-origin-recall", "saved-origin-save", "saved-origin-delete",
  ]);
  assert.ok(formRenders > 0, "3D probe form renders at the original setup point");
  assert.equal(nodes.get("probe-3d-kind").onchange, feature.renderProbe3DForm);
  for (const id of ["probe-3d-x", "probe-3d-y", "probe-3d-z", "probe-3d-diameter", "probe-3d-travel"]) assert.equal(nodes.get(id).oninput, feature.renderProbe3DForm);
  let prevented = 0;
  nodes.get("origin-xyz-x").onkeydown({ key: "Enter", preventDefault() { prevented++; } });
  nodes.get("origin-set-x").onkeydown({ key: "Enter", preventDefault() { prevented++; } });
  nodes.get("origin-xyz-x").onkeydown({ key: "x", preventDefault() { prevented += 100; } });
  assert.equal(prevented, 2);
  assert.deepEqual(messages.map((message) => message[1]), ["X value must be finite.", "Origin coordinates must be finite."]);
  const open3D = registrations.find(([id]) => id === "origin-probe-3d")[1];
  open3D();
  assert.equal(nodes.get("probe-3d-modal").showCount, 1);
  assert.equal(nodes.get("probe-3d-kind").focused, true);
  nodes.get("probe-3d-modal").oncancel({ preventDefault() { prevented++; } });
  assert.equal(prevented, 3);
  assert.equal(nodes.get("probe-3d-modal").closeCount, 1);
  assert.match(originProbingModuleSource, /function bindInteractions\(/);
});

test("Probe Z runs with the 3D Probe active and still rejects other tools", async () => {
  const run = async ({ probe, probe3D }) => {
    const requests = [];
    const messages = [];
    const jog = {};
    const feature = createOriginProbing({
      documentRef: { getElementById: () => null, querySelectorAll: () => [] },
      getMachine: () => ({ connected: true, state: "Idle", stale: false }),
      getUI: () => ({ machine: { learned: {} } }),
      getJog: () => jog,
      renderJog: () => {},
      tapMoveTargetBusy: () => false,
      isProbeToolActive: () => probe, is3DProbeToolActive: () => probe3D,
      currentAxisValues: () => ({ wpos: { x: 1, y: 2, z: 3 } }),
      axisValue: (values, axis) => Number.isFinite(values?.[axis]) ? values[axis] : null,
      request: async (url, opts) => { requests.push([url, opts.method]); return { json: async () => ({ verified: true, message: "Work Z zero verified at probe contact." }) }; },
      pollMachine: async () => {},
      appendGcodeLine: () => {},
      setStatusMessage: (...args) => messages.push(args),
    });
    await feature.runAutoZProbe();
    return { requests, messages, jog };
  };
  const with3D = await run({ probe: false, probe3D: true });
  assert.deepEqual(with3D.requests, [["/api/probe/auto-z", "POST"]]);
  assert.equal(with3D.messages.at(-1)[1], "Work Z zero verified at probe contact.");
  assert.equal(with3D.jog.zProbePending, false);
  const withCutter = await run({ probe: false, probe3D: false });
  assert.deepEqual(withCutter.requests, []);
  assert.equal(withCutter.messages.at(-1)[1], "Z probe requires the probe tool or the 3D Probe to be active.");
});

function singleEdgeUI(direction, reply) {
  const values = { kind: "edge_" + direction, travel: "8", diameter: "2.345", x: "", y: "invalid", z: "" };
  const nodes = new Map();
  for (const id of [...Object.keys(values), "modal", "run", "close", "cancel", "note", "sets", "placement", "diagram"]) {
    nodes.set("probe-3d-" + id, {
      value: values[id], classList: { toggle() {} },
      open: id === "modal", close() { this.open = false; },
    });
  }
  const get = (id) => nodes.get("probe-3d-" + id);
  const jog = { target: { x: -40 }, targetLabel: "X -40" };
  const machine = { connected: true, state: "Idle", mpos: { x: -30, y: -25 }, tool: { active: 9999 } };
  const requests = [], feedback = [];
  const feature = createOriginProbing({
    documentRef: { getElementById: (id) => nodes.get(id) || null },
    getMachine: () => machine, getJog: () => jog,
    getUI: () => ({ machine: { learned: { soft_endstop: { x_min: -100, x_max: 0, y_min: -100, y_max: 0 } } } }),
    is3DProbeToolActive: () => machine.tool.active === 9999, tapMoveTargetBusy: () => false,
    setTextIfChanged: (node, text) => { node.textContent = text; },
    setElementBusy: (node, busy) => { node.busy = busy; },
    setStatusMessage: (key, text, kind, opts) => { if (text) feedback.push({ key, text, kind, opts }); },
    renderJog() {}, pollMachine() {}, setTimeoutRef() {}, appendGcodeLine() {},
    request: async (url, opts) => {
      requests.push([opts.method, url, JSON.parse(opts.body)]);
      return { json: async () => reply };
    },
  });
  feature.renderProbe3DForm();
  return { feature, get, jog, machine, requests, feedback };
}

test("single edge submits only the selected approach and preserves the machine operation until verified", async () => {
  for (const direction of ["x+", "x-", "y+", "y-"]) {
    const axis = direction[0];
    const label = axis.toUpperCase();
    const { feature, get, jog, requests, feedback } = singleEdgeUI(direction, { verified: true, axis, machine_edge_mm: -12.345 });
    assert.equal(get("run").textContent, "Set " + label + " zero");
    assert.equal(get("travel").disabled, false);
    for (const name of ["x", "y", "z"]) assert.equal(get(name).disabled, true);
    assert.ok(get("diagram").innerHTML.includes(">" + label + "0<"));
    assert.ok(get("diagram").innerHTML.includes("Ø 2.345 mm"));
    const pending = feature.runProbe3D();
    assert.equal(jog.probe3DPending, true);
    assert.equal(jog.zProbePending, true);
    assert.equal(get("run").busy, true);
    for (const id of ["kind", "travel", "diameter", "close", "cancel", "run"]) assert.equal(get(id).disabled, true);
    assert.equal(feedback.at(-1).opts.timeoutMs, 0);
    feature.closeProbe3D();
    assert.equal(get("modal").open, true);
    await feature.runProbe3D();
    await pending;
    assert.deepEqual(requests, [["POST", "/api/probe/edge/zero", {
      axis, direction: direction[1] === "+" ? 1 : -1, travel_mm: 8, tip_diameter_mm: 2.345,
    }]]);
    assert.equal(get("modal").open, false);
    assert.equal(jog.probe3DPending, false);
    assert.equal(jog.zProbePending, false);
    assert.equal(jog.target, null);
    assert.equal(feedback.at(-1).kind, "ok");
    assert.match(feedback.at(-1).text, /-12\.345 mm/);
  }
});

test("single edge blocks an unsafe setup without sending motion or discarding edits", async () => {
  for (const change of [
    ({ jog }) => { jog.armPending = true; },
    ({ jog }) => { jog.availability = { reason: "busy" }; },
    ({ machine }) => { machine.stale = true; },
    ({ machine }) => { machine.tool.active = 0; },
    ({ machine }) => { machine.mpos.x = -7; },
    ({ get }) => { get("travel").value = "0"; },
    ({ get }) => { get("travel").value = "41"; },
    ({ get }) => { get("diameter").value = "0.001"; },
    ({ get }) => { get("diameter").value = "21"; },
    ({ get }) => { get("kind").value = "edge_z-"; },
  ]) {
    const ui = singleEdgeUI("x+");
    change(ui);
    await ui.feature.runProbe3D();
    assert.deepEqual(ui.requests, []);
    assert.equal(ui.get("modal").open, true);
    assert.equal(ui.feedback.at(-1).kind, "error");
    assert.equal(ui.jog.targetLabel, "X -40");
  }
});

test("single edge rejects missing or mismatched verification, and retains travel across operation changes", async () => {
  for (const reply of [{ verified: false, axis: "x", machine_edge_mm: 5 }, { verified: true, axis: "y", machine_edge_mm: 5 }, { verified: true, axis: "x" }]) {
    const { feature, get, feedback } = singleEdgeUI("x-", reply);
    await feature.runProbe3D();
    assert.equal(get("modal").open, true);
    assert.equal(get("run").busy, false);
    assert.equal(get("travel").disabled, false);
    assert.equal(feedback.at(-1).kind, "error");
    get("kind").value = "outside_bottom_left";
    feature.renderProbe3DForm();
    assert.equal(get("travel").disabled, true);
    assert.equal(get("x").disabled, false);
    get("kind").value = "edge_y+";
    feature.renderProbe3DForm();
    assert.equal(get("travel").value, "8");
    assert.equal(get("run").textContent, "Set Y zero");
  }
});

import assert from "node:assert/strict";
import test from "node:test";
import { createFlattenA } from "./modules/flatten-a.js";

test("selected positions are measured before confirmation and the second readings stay visible", async () => {
  const controls = {};
  for (const id of ["open", "panel", "before", "after", "clearance", "first", "second", "depth", "run"]) {
    controls["flatten-a-" + id] = {
      hidden: id === "panel",
      valueAsNumber: 20,
      setAttribute() {},
      removeAttribute() {},
      replaceChildren(...options) { this.options = options; },
      reportValidity: () => true,
      addEventListener() {},
    };
  }
  const document = { getElementById: (id) => controls[id], createElement: () => ({}) };
  const jog = {};
  const requests = [];
  const notices = [];
  const positions = {
    A: { x: -20, y: -50, z: -25, tool: 0 },
    B: { x: -20, y: -33, z: -26, tool: 9999 },
    D: { x: -20, y: -11, z: -27, tool: 0 },
  };
  const before = { span_mm: 39, delta_z_mm: 1.023, correction_degrees: -1.5026 };
  const after = { span_mm: 39, delta_z_mm: 0.02, correction_degrees: -0.0294 };
  const wizard = createFlattenA({
    document, getSavedPositions: () => positions, getMachine: () => ({ mpos: { a: 180 }, tool: { active: 0 } }),
    getJog: () => jog, machineReady: () => true, hasOtherMotion: () => false, renderJog() {}, pollMachine() {},
    setStatusMessage: (...args) => notices.push(args),
    async request(url, { body }) {
      assert.equal(jog.zProbePending, true);
      assert.equal(controls["flatten-a-run"].disabled, true);
      requests.push([url, JSON.parse(body)]);
      return { json: async () => url.endsWith("/apply") ? { before, after } : { before, plan_id: "confirmed-id" } };
    },
  });
  wizard.bind((node, handler) => { node.click = handler; });
  controls["flatten-a-open"].click();
  assert.deepEqual(controls["flatten-a-first"].options.map((option) => option.value), ["A", "B", "D"]);
  const run = controls["flatten-a-run"];
  await run.click();
  assert.equal(requests.length, 0);
  assert.match(notices.at(-1)[1], /Re-save B/);
  controls["flatten-a-second"].value = "D";
  const measuring = run.click();
  await run.click();
  await measuring;
  assert.deepEqual(requests, [["/api/probe/flatten-a", {
    first: positions.A, second: positions.D, probe_depth_mm: 20,
  }]]);
  assert.equal(run.textContent, "Confirm & re-probe");
  assert.match(controls["flatten-a-before"].textContent, /-1\.5026°/);

  const correcting = run.click();
  await run.click();
  await correcting;
  assert.deepEqual(requests[1], ["/api/probe/flatten-a/apply", { plan_id: "confirmed-id" }]);
  assert.equal(requests.length, 2);
  assert.equal(jog.zProbePending, false);
  assert.equal(run.disabled, false);
  assert.match(controls["flatten-a-after"].textContent, /Residual \+0\.0294°/);
  assert.equal(notices.at(-1)[2], "ok");
});

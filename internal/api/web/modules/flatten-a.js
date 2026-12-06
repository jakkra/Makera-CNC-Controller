import { setElementBusy, setTextIfChanged } from "./dom.js";
import { SAVED_POSITION_SLOTS } from "./surface-saved-positions.js";
import { isWiredProbeTool } from "./tooling.js";

function signed(value, digits) {
  const rounded = Number(value.toFixed(digits));
  return (rounded > 0 ? "+" : "") + rounded.toFixed(digits);
}

function measurementLabel(result) {
  return `ΔZ ${signed(result.delta_z_mm, 3)} mm over ${result.span_mm.toFixed(3)} mm`;
}

export function createFlattenA({
  document, getSavedPositions, getMachine, getJog, machineReady, hasOtherMotion,
  request, pollMachine, renderJog, setStatusMessage,
}) {
  const node = (id) => document.getElementById("flatten-a-" + id);
  let positions = {};
  let result = null;
  let pending = "";

  function feedback(message, kind = "", timeoutMs) {
    setStatusMessage("flatten-a", message, kind, { force: true, ...(timeoutMs == null ? {} : { timeoutMs }) });
  }

  function ready() {
    const machine = getMachine();
    const jog = getJog();
    const tool = machine?.tool?.active;
    return machineReady() && Number.isFinite(machine?.mpos?.a) && (tool === 0 || isWiredProbeTool(tool)) &&
      !jog.armed && !jog.armPending && jog.availability?.reason !== "busy" &&
      !jog.zStepPending && !jog.zProbePending && !hasOtherMotion();
  }

  function render(otherBusy = false, probeReady = ready()) {
    if (!node("panel")) return;
    const busy = pending !== "" || otherBusy;
    const hasCorrection = !!result?.plan_id;
    const run = node("run");
    const before = node("before");
    const after = node("after");
    const panelOpen = !node("panel").hidden;
    node("open").disabled = busy;
    node("open").setAttribute("aria-expanded", String(panelOpen));
    for (const id of ["first", "second", "depth"]) node(id).disabled = busy;
    run.disabled = busy || !probeReady || !ready();
    setElementBusy(run, !!pending);
    setTextIfChanged(run, pending || (hasCorrection ? "Confirm & re-probe" : "Measure points"));
    before.hidden = !result;
    after.hidden = !result?.after;
    node("clearance").hidden = !hasCorrection;
    if (hasCorrection) {
      run.setAttribute("aria-describedby", "flatten-a-before flatten-a-clearance");
    } else {
      run.setAttribute("aria-describedby", "flatten-a-setup");
    }
    if (!result) return;
    setTextIfChanged(before, `${measurementLabel(result.before)} · A correction ${signed(result.before.correction_degrees, 4)}°`);
    if (result.after) {
      setTextIfChanged(after, `After rotation · ${measurementLabel(result.after)} · Residual ${signed(-result.after.correction_degrees, 4)}°`);
    }
  }

  function open() {
    const panel = node("panel");
    panel.hidden = !panel.hidden;
    result = null;
    if (!panel.hidden) {
      positions = getSavedPositions();
      const slots = SAVED_POSITION_SLOTS.filter((slot) => Number.isFinite(positions[slot]?.x) && Number.isFinite(positions[slot]?.y));
      ["first", "second"].forEach((name, i) => {
        const select = node(name);
        const options = (slots.length ? slots : [""]).map((slot) => {
          const option = document.createElement("option");
          option.value = slot;
          const point = positions[slot];
          option.textContent = slot
            ? `${slot} · Y ${point.y.toFixed(1)} · Z ${Number.isFinite(point.z) ? point.z.toFixed(1) : "—"}`
            : "No saved positions";
          return option;
        });
        select.replaceChildren(...options);
        select.value = slots[i] ?? slots[0] ?? "";
      });
      if (slots.length < 2) feedback("Save two positions in Jog before measuring A-axis tilt.", "error");
    }
    render();
  }

  function measureRequest() {
    const firstSlot = node("first").value;
    const secondSlot = node("second").value;
    const first = positions[firstSlot];
    const second = positions[secondSlot];
    if (!first || !second || firstSlot === secondSlot) {
      feedback("Select two different saved positions.", "error");
      return null;
    }
    const activeTool = getMachine()?.tool?.active;
    for (const [slot, point] of [[firstSlot, first], [secondSlot, second]]) {
      if (!Number.isFinite(point.z) || point.tool !== activeTool) {
        feedback(`Re-save ${slot} with the active probe 3–5 mm above the face.`, "error");
        return null;
      }
    }
    const depth = node("depth");
    if (!depth.reportValidity()) return null;
    return { first, second, probe_depth_mm: depth.valueAsNumber };
  }

  async function run() {
    if (pending || !ready()) return;
    const planID = result?.plan_id;
    const body = planID ? { plan_id: planID } : measureRequest();
    if (!body) return;
    result = null;
    pending = planID ? "Correcting A-axis…" : "Measuring…";
    getJog().zProbePending = true;
    render();
    renderJog();
    feedback(planID ? "Rotating A-axis and re-probing both points…" : "Probing both saved positions…", "", 0);
    try {
      const response = await request("/api/probe/flatten-a" + (planID ? "/apply" : ""), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      const measured = await response.json();
      const reading = planID ? measured.after : measured.before;
      if (!Number.isFinite(reading?.correction_degrees)) throw new Error("No measured tilt was reported.");
      result = measured;
      if (planID) {
        feedback(`A-axis re-probed. ${measurementLabel(reading)} · Residual ${signed(-reading.correction_degrees, 4)}°.`, "ok");
      } else {
        feedback(measured.plan_id
          ? `Measured A correction ${signed(reading.correction_degrees, 4)}°.`
          : `Measured A correction ${signed(reading.correction_degrees, 4)}° is below the minimum rotary move.`, "ok");
      }
    } catch (error) {
      feedback(`${planID ? "A-axis correction" : "A-axis measurement"}: ${error.message}`, "error");
    } finally {
      pending = "";
      getJog().zProbePending = false;
      render();
      renderJog();
      pollMachine();
    }
  }

  function bind(bindButtonAction) {
    if (!node("panel")) return;
    bindButtonAction(node("open"), open);
    bindButtonAction(node("run"), run);
    for (const id of ["first", "second", "depth"]) {
      node(id).addEventListener("change", () => { result = null; render(); });
    }
  }

  return { bind, render };
}

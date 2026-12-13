// Overview override panel: feed and spindle scale with ±10 steps and presets.
// Each row sends one absolute percentage, so a preset is a single tap.

export const OVERRIDE_MIN = 50;
export const OVERRIDE_MAX = 200;
export const OVERRIDE_PRESETS = [50, 100, 150, 200];

const KINDS = {
  feed: { label: "Feed", url: "/api/feed-override", reported: (machine) => machine?.feed?.override },
  spindle: { label: "Spindle", url: "/api/spindle-override", reported: (machine) => machine?.spindle?.override },
};

export function clampOverride(percent) {
  const value = Math.round(Number(percent) / 10) * 10;
  if (!Number.isFinite(value)) return null;
  return Math.max(OVERRIDE_MIN, Math.min(OVERRIDE_MAX, value));
}

// One row's state: shown value, which buttons work and which preset is on.
export function overrideRowModel(kind, machine, pending = null, readOnly = false) {
  const raw = KINDS[kind]?.reported(machine);
  const reported = raw === null || raw === undefined || raw === "" ? NaN : Number(raw);
  const shown = pending?.kind === kind ? pending.percent : reported;
  const allowed = ["Idle", "Run", "Hold", "Pause"].includes(String(machine?.state || ""));
  const available = !readOnly && !!machine?.connected && !machine?.stale && Number.isFinite(reported) && allowed;
  const busy = !!pending;
  const current = Number.isFinite(shown) ? Math.round(shown) : null;
  return {
    value: current === null ? "—" : current + "%",
    changed: current !== null && current !== 100,
    available,
    busy: pending?.kind === kind,
    current,
    minusDisabled: busy || !available || reported <= OVERRIDE_MIN,
    plusDisabled: busy || !available || reported >= OVERRIDE_MAX,
    presetDisabled: busy || !available,
  };
}

export function mountOverrides({ document, request, getMachine, readOnly = () => false, setStatusMessage = () => {}, afterChange = async () => {} }) {
  const root = document.getElementById("dashboard-overrides");
  let pending = null;

  async function set(kind, percent) {
    const target = clampOverride(percent);
    if (pending || target === null || !KINDS[kind]) return;
    pending = { kind, percent: target };
    render();
    const label = KINDS[kind].label;
    setStatusMessage("override", `Setting ${label.toLowerCase()} override to ${target}%…`, "info", { force: true, timeoutMs: 0 });
    try {
      const response = await request(KINDS[kind].url, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ percent: target }),
      });
      const result = await response.json();
      setStatusMessage("override", result.message, result.verified ? "ok" : "info", { force: true });
      await afterChange();
    } catch (error) {
      setStatusMessage("override", `${label} override failed: ${error.message}`, "error", { force: true });
    } finally {
      pending = null;
      render();
    }
  }

  function render() {
    if (!root) return;
    root.hidden = readOnly();
    if (root.hidden) return;
    const machine = getMachine() || {};
    for (const row of root.querySelectorAll("[data-override]")) {
      const kind = row.dataset.override;
      const model = overrideRowModel(kind, machine, pending, readOnly());
      const value = row.querySelector("[data-override-value]");
      if (value && value.textContent !== model.value) value.textContent = model.value;
      row.classList.toggle("is-changed", model.changed);
      row.classList.toggle("is-busy", model.busy);
      row.setAttribute("aria-busy", String(model.busy));
      for (const button of row.querySelectorAll("button")) {
        const delta = Number(button.dataset.overrideDelta);
        const preset = Number(button.dataset.overrideSet);
        if (delta < 0) button.disabled = model.minusDisabled;
        else if (delta > 0) button.disabled = model.plusDisabled;
        else {
          button.disabled = model.presetDisabled;
          const on = model.current === preset;
          button.classList.toggle("is-on", on);
          button.setAttribute("aria-pressed", String(on));
        }
        button.title = model.available ? "" : `${KINDS[kind].label} override works while the connected machine is idle, running, held or paused.`;
      }
    }
  }

  root?.addEventListener?.("click", (event) => {
    const button = event.target?.closest?.("button");
    const row = button?.closest?.("[data-override]");
    if (!button || !row || button.disabled) return;
    const kind = row.dataset.override;
    if (button.dataset.overrideSet) return set(kind, Number(button.dataset.overrideSet));
    const delta = Number(button.dataset.overrideDelta);
    const reported = Number(KINDS[kind]?.reported(getMachine()));
    if (delta && Number.isFinite(reported)) return set(kind, reported + delta);
  });

  return { render, set };
}

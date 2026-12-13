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

  // Feed is what the operator adjusts nearly always; Spindle is picked on
  // demand and falls back to Feed after a quiet half minute.
  let kind = "feed";
  let revert;
  function choose(next) {
    kind = KINDS[next] ? next : "feed";
    clearTimeout(revert);
    if (kind !== "feed") revert = setTimeout(() => { kind = "feed"; render(); }, 30000);
    render();
  }

  function render() {
    if (!root) return;
    root.hidden = readOnly();
    if (root.hidden) return;
    const machine = getMachine() || {};
    const row = root.querySelector(".override-row");
    if (!row) return;
    row.dataset.override = kind;
    for (const name of Object.keys(KINDS)) {
      const model = overrideRowModel(name, machine, pending, readOnly());
      const tab = root.querySelector(`[data-override-kind="${name}"]`);
      const value = root.querySelector(`[data-override-value="${name}"]`);
      if (value && value.textContent !== model.value) value.textContent = model.value;
      tab?.classList.toggle("is-changed", model.changed);
      tab?.classList.toggle("is-busy", model.busy);
      tab?.setAttribute("aria-pressed", String(name === kind));
    }
    const model = overrideRowModel(kind, machine, pending, readOnly());
    row.setAttribute("aria-busy", String(!!pending));
    for (const button of row.querySelectorAll(".override-buttons button")) {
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
      if (delta) button.setAttribute("aria-label", `${KINDS[kind].label} override ${delta < 0 ? "down" : "up"} 10 percent`);
      button.title = model.available ? "" : `${KINDS[kind].label} override works while the connected machine is idle, running, held or paused.`;
    }
  }

  root?.addEventListener?.("click", (event) => {
    const button = event.target?.closest?.("button");
    if (!button || button.disabled) return;
    if (button.dataset.overrideKind) return choose(button.dataset.overrideKind);
    if (!button.closest(".override-buttons")) return;
    if (kind !== "feed") choose(kind);
    if (button.dataset.overrideSet) return set(kind, Number(button.dataset.overrideSet));
    const delta = Number(button.dataset.overrideDelta);
    const reported = Number(KINDS[kind]?.reported(getMachine()));
    if (delta && Number.isFinite(reported)) return set(kind, reported + delta);
  });

  return { render, set };
}

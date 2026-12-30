import { basename, dirname, relPath } from "./file-paths.js";
import { setElementBusy, setTextIfChanged } from "./dom.js";

const observedTime = new Intl.DateTimeFormat([], { dateStyle: "short", timeStyle: "short" });

function sameDigest(a, b) {
  return !!a && !!b && a.toLowerCase() === b.toLowerCase();
}

function currentPreview(last, active) {
  return !!(last?.available && last.path === active?.path && active?.preview &&
    sameDigest(last.current_md5, active.entry?.md5));
}

export function needsLastRunReview(last, active) {
  return !!last?.path && last.path === active?.path && !currentPreview(last, active);
}

// A player path alone can locate a file, but cannot distinguish a later
// upload at the same path. Only the exact preview can offer a repeat.
export function isLastRunPreview(last, active) {
  return !!(currentPreview(last, active) && last.observed_at && active.runnable &&
    sameDigest(last.md5, last.current_md5));
}

export function mountLastRun({
  document, bindButtonAction, getMachine, getActive, getPending, getSelecting, readOnly,
  machineActionState, select, run,
}) {
  const slots = [...document.querySelectorAll("[data-last-run]")].map((row) => ({
    row,
    files: row.dataset.lastRun === "files",
    name: row.querySelector("[data-last-run-name]"),
    meta: row.querySelector("[data-last-run-meta]"),
    button: row.querySelector("[data-last-run-open]"),
  }));
  const primary = document.getElementById("active-gcode-run");

  function canReview(last) {
    return last?.available && !readOnly() && !getPending() && !getSelecting() &&
      !["Run", "Hold", "Pause", "Tool", "Wait"].includes(getMachine()?.state);
  }

  for (const slot of slots) {
    bindButtonAction(slot.button, () => {
      const last = getMachine()?.last_run;
      if (!canReview(last)) return;
      if (slot.files && isLastRunPreview(last, getActive()) && machineActionState() === "Idle") {
        return run();
      }
      const { path, md5, observed_at, current_md5 } = last;
      return select(path, { path, md5, observed_at, current_md5 });
    });
  }

  function render() {
    const last = getMachine()?.last_run;
    const active = getActive();
    const repeat = isLastRunPreview(last, active);
    const changed = last?.md5 && last.current_md5 && !sameDigest(last.md5, last.current_md5);
    const current = currentPreview(last, active);
    const folder = dirname(last?.path);
    const revision = !last?.available ? "Unavailable" : changed ? "File changed" : !last.md5 ? "Version unknown" : "";
    const when = Date.parse(last?.observed_at);
    const meta = last ? [revision, Number.isFinite(when) && observedTime.format(when), folder].filter(Boolean).join(" · ") : "";
    if (primary) {
      setTextIfChanged(primary, repeat ? "Run again" : "Run Active Gcode");
      setElementBusy(primary, getPending() === "run");
    }
    for (const { row, files, name, meta: detail, button } of slots) {
      const canRepeat = files && repeat && machineActionState() === "Idle";
      const pending = !!last && (getSelecting() === last.path || (getPending() === "run" && active?.path === last.path));
      const label = canRepeat ? "Run again" : changed ? "Preview current" : "Review";
      const path = relPath(last?.path);
      setTextIfChanged(name, last ? basename(path) : "—");
      setTextIfChanged(detail, meta);
      name.title = path;
      detail.title = meta;
      row.toggleAttribute("data-last-run-current", !files && !!current);
      button.disabled = !canReview(last) || (!files && !!current);
      setElementBusy(button, pending);
      setTextIfChanged(button, label);
      button.setAttribute("aria-label", path ? label + " · " + path : "Review last run");
    }
  }

  return { render };
}

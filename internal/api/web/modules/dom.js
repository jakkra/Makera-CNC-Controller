export function setSoftDisabled(el, disabled) {
  if (!el) return;
  if (disabled) el.setAttribute("aria-disabled", "true");
  else el.removeAttribute("aria-disabled");
}

export function setTextIfChanged(el, text) {
  if (el && el.textContent !== text) el.textContent = text;
}

export function setElementBusy(el, busy) {
  if (!el) return;
  if (busy) el.setAttribute("aria-busy", "true");
  else el.removeAttribute("aria-busy");
}

// A native modal makes everything outside it inert and blurs the page.
// Keep the one fixed bottom bar visible and accessible during a probe.
export function showProbeDialog(dialog) {
  dialog.showModal();
  const doc = dialog.ownerDocument;
  const bar = doc?.getElementById("status-bar");
  if (!bar) return;
  dialog.appendChild(bar);
  dialog.addEventListener("close", () => {
    if (bar.parentNode === dialog && !dialog.open) doc.body.appendChild(bar);
  }, { once: true });
}

export function escapeHtml(value) {
  return String(value ?? "").replace(/[&<>\"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
}

const actionPresses = new WeakMap();
const actionSuppressClicks = new WeakMap();

// lastPointerAction remembers the most recent button that acted on a pointer
// release. Acting on pointerup can close a dialog or move content, and the
// browser then delivers its click to whatever now sits under the finger: on
// the phone layout the GoPro dialog's Close sits right over HALT, so closing
// the dialog halted the machine. A pointer click that lands on another button
// at the same spot just after is that leftover click, not a new press.
let lastPointerAction = null;
const GHOST_CLICK_MS = 700;
const GHOST_CLICK_PX = 40;

function isGhostClick(el, event, now) {
  const last = lastPointerAction;
  if (!last || last.el === el || now - last.at >= GHOST_CLICK_MS) return false;
  // Keyboard activation (Enter/Space) reports detail 0 and is always real.
  if (!(event.detail > 0)) return false;
  return Math.abs(event.clientX - last.x) <= GHOST_CLICK_PX && Math.abs(event.clientY - last.y) <= GHOST_CLICK_PX;
}

export function bindButtonAction(el, handler, {
  documentRef = globalThis.document,
  performanceRef = globalThis.performance,
} = {}) {
  if (!el || el.dataset.actionBound === "true") return;
  el.dataset.actionBound = "true";
  el.addEventListener("pointerdown", (event) => {
    if (typeof event.button === "number" && event.button !== 0) return;
    if (el.disabled) return;
    actionPresses.set(el, { pointerId: event.pointerId, x: event.clientX, y: event.clientY });
    try {
      el.setPointerCapture(event.pointerId);
    } catch {
      // Pointer capture is best-effort; the click fallback remains in place.
    }
  });
  el.addEventListener("pointerup", (event) => {
    const press = actionPresses.get(el);
    if (!press || press.pointerId !== event.pointerId) return;
    actionPresses.delete(el);
    if (el.disabled) return;
    const dx = Math.abs(event.clientX - press.x);
    const dy = Math.abs(event.clientY - press.y);
    const releaseTarget = documentRef.elementFromPoint(event.clientX, event.clientY);
    if (dx > 12 || dy > 12 || (releaseTarget && !el.contains(releaseTarget))) return;
    const now = performanceRef.now();
    actionSuppressClicks.set(el, now);
    lastPointerAction = { el, at: now, x: event.clientX, y: event.clientY };
    event.preventDefault();
    handler(event);
  });
  el.addEventListener("pointercancel", (event) => {
    const press = actionPresses.get(el);
    if (press && press.pointerId === event.pointerId) actionPresses.delete(el);
  });
  el.addEventListener("click", (event) => {
    const last = actionSuppressClicks.get(el) || 0;
    const now = performanceRef.now();
    if (now - last < GHOST_CLICK_MS || isGhostClick(el, event, now)) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (el.disabled) return;
    handler(event);
  });
}

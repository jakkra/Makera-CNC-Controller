// Fixed "Go to" destinations for the Surface jog view. Each destination is a
// machine-coordinate target sent through the ordinary tap move, which raises to
// safe Z before moving XY when Safe Z is enabled.

export const SURFACE_GOTO_KINDS = Object.freeze(["origin", "clearance", "anchor1", "anchor2", "x_min", "x_max", "y_min", "y_max"]);

// Travel-edge moves stop just inside the learned soft limits on X, and keep a
// configurable margin on Y so fixtures standing out front or back are not
// pushed against.
export const SURFACE_EDGE_X_INSET_MM = 0.5;
export const SURFACE_EDGE_Y_MARGIN_MM = 30;

export function surfaceEdgeYMargin(value) {
  const n = Number(value);
  return Number.isFinite(n) && n >= 0 && n <= 100 ? n : SURFACE_EDGE_Y_MARGIN_MM;
}

const EDGE_NAMES = { x_min: "X min edge", x_max: "X max edge", y_min: "Y min edge", y_max: "Y max edge" };

function edgeDestination(kind, limits, yMarginMM) {
  const axis = kind[0];
  const lo = finite(limits?.[axis + "_min"]);
  const hi = finite(limits?.[axis + "_max"]);
  if (lo === null || hi === null || lo >= hi) {
    return { error: "Machine travel limits are unavailable. Learn machine parameters first." };
  }
  const inset = axis === "x" ? SURFACE_EDGE_X_INSET_MM : surfaceEdgeYMargin(yMarginMM);
  if (hi - lo <= 2 * inset) return { error: `${axis.toUpperCase()} travel is too short for a ${inset} mm edge margin.` };
  const value = kind.endsWith("_min") ? lo + inset : hi - inset;
  return { target: { [axis]: Math.round(value * 1000) / 1000 }, label: EDGE_NAMES[kind] };
}

function finite(value) {
  if (value === null || value === undefined || value === "") return null;
  const n = Number(value);
  return Number.isFinite(n) ? n : null;
}

function xyPoint(point) {
  const x = finite(point?.x);
  const y = finite(point?.y);
  return x === null || y === null ? null : { x, y };
}

// Returns { target, label } or { error } for one destination.
export function surfaceGotoDestination(kind, { workOrigin = null, learned = {}, yMarginMM = SURFACE_EDGE_Y_MARGIN_MM } = {}) {
  switch (kind) {
    case "x_min":
    case "x_max":
    case "y_min":
    case "y_max":
      return edgeDestination(kind, learned?.soft_endstop, yMarginMM);
    case "origin": {
      const target = xyPoint(workOrigin);
      return target ? { target, label: "Work origin" } : { error: "Current work origin is unavailable." };
    }
    case "clearance": {
      const target = xyPoint(learned?.clearance);
      if (!target) return { error: "Clearance position is unavailable. Learn machine parameters first." };
      const z = finite(learned?.clearance?.z);
      if (z !== null) target.z = z;
      return { target, label: "Clearance" };
    }
    case "anchor1":
    case "anchor2": {
      const name = kind === "anchor1" ? "Anchor 1" : "Anchor 2";
      const target = learned?.anchors?.available ? xyPoint(learned.anchors[kind]) : null;
      return target ? { target, label: name } : { error: `${name} position is unavailable. Learn machine parameters first.` };
    }
    default:
      return { error: "Unknown destination." };
  }
}

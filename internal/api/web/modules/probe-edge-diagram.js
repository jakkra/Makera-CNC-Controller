// The view from above follows the work area (+Y up). The section looks
// along the chosen edge, with the positive probing axis to the right.
// Contact is at the surface, one tip radius beyond the stylus centre.
const radius = 8;
const gap = 68;
const height = 152;

function label(x, y, text, cls = "p3d-dim-label", anchor = "middle") {
  return `<text x="${x}" y="${y}" class="${cls}" text-anchor="${anchor}">${text}</text>`;
}

function panel(width, title, axes, description, body) {
  return `<svg viewBox="0 0 ${width} 176" xmlns="http://www.w3.org/2000/svg" role="img" aria-label="${description}" focusable="false">` +
    label(0, 13, title, "p3d-view-title", "start") + label(width, 13, axes, "p3d-view-title", "end") +
    `<g transform="translate(0 22)"><rect width="${width}" height="${height}" class="p3d-view-bg"/>${body}</g></svg>`;
}

function stock(x, y, width, height) {
  return `<rect x="${x}" y="${y}" width="${width}" height="${height}" class="p3d-stock"/>`;
}

function approach(x, y, dx, dy) {
  const bx = x + dx * (radius + 3), by = y + dy * (radius + 3);
  const cx = x + dx * gap, cy = y + dy * gap;
  const ex = cx - dx * (radius + 3), ey = cy - dy * (radius + 3);
  const ax = ex - dx * 8, ay = ey - dy * 8;
  return `<circle cx="${x}" cy="${y}" r="${radius}" class="p3d-ball"/>
    <line x1="${bx}" y1="${by}" x2="${ax}" y2="${ay}" class="p3d-probe-move"/>
    <path d="M${ex} ${ey} L${ax + dy * 5} ${ay - dx * 5} L${ax - dy * 5} ${ay + dx * 5} Z" class="p3d-arrowhead-move"/>
    <circle cx="${cx}" cy="${cy}" r="${radius}" class="p3d-ball-ghost"/>
    <circle cx="${cx + dx * radius}" cy="${cy + dy * radius}" r="3.5" class="probe-edge-contact"/>`;
}

function plan(horizontal, sign, direction, step, edge) {
  const dx = horizontal ? sign : 0;
  const dy = horizontal ? 0 : -sign;
  const x = 92 - 42 * dx, y = 76 - 42 * dy;
  const edgeX = x + dx * (gap + radius), edgeY = y + dy * (gap + radius);
  let out = horizontal
    ? stock(dx > 0 ? edgeX : 0, 1, 58, height - 2)
    : stock(1, dy > 0 ? edgeY : 0, 182, 42);
  if (!step) {
    out += approach(x, y, dx, dy);
    out += label(horizontal ? 92 : 112, horizontal ? 64 : 80, direction);
    out += label(edgeX + 28 * dx, edgeY + 24 * dy + 4, edge, "probe-edge-ink");
    return out;
  }

  // This dashed span is manual repositioning after the automatic retract.
  // Either jogging direction is valid. The numbers illustrate the order.
  const ux = horizontal ? 0 : 1, uy = horizontal ? -1 : 0;
  out += `<line x1="${x - ux * 30}" y1="${y - uy * 30}" x2="${x + ux * 30}" y2="${y + uy * 30}" class="p3d-travel"/>`;
  out += label(x - dx * 26, y - dy * 20 + 4, horizontal ? "Jog Y" : "Jog X");
  for (const point of [1, 2]) {
    const shift = point === 1 ? -40 : 40;
    const px = x + ux * shift, py = y + uy * shift;
    const nx = px + (gap + radius + 20) * dx, ny = py + (gap + radius + 20) * dy;
    out += `<g class="probe-edge-point${step === point ? " is-current" : ""}">` +
      approach(px, py, dx, dy) +
      `<circle cx="${nx}" cy="${ny}" r="11" class="probe-edge-number"/>` +
      label(nx, ny + 4, point, "probe-edge-ink") + "</g>";
  }
  return out;
}

function section(sign, direction, travel, diameter, edge) {
  const start = 80 - sign * 44;
  const touch = start + sign * gap;
  const surface = touch + sign * radius;
  const freeSpace = surface - sign * 56;
  return stock(sign > 0 ? surface : 0, 56, 48, 96) +
    `<line x1="${start}" y1="28" x2="${start}" y2="84" class="p3d-stylus"/>
     <line x1="${touch}" y1="28" x2="${touch}" y2="84" class="p3d-stylus-ghost"/>` +
    approach(start, 92, sign, 0) +
    label(start, 17, "Start") + label(touch, 17, "Contact") +
    label((start + touch) / 2, 78, direction) + label(surface + sign * 24, 96, edge, "probe-edge-ink") +
    label(freeSpace, 122, `Max ${travel} mm`) + label(freeSpace, 140, `Ø ${diameter} mm`);
}

function mm(value, min, max) {
  return Number.isFinite(value) && value >= min && value <= max ? String(Math.round(value * 1000) / 1000) : "–";
}

// step is null for a single edge, 1 or 2 for the next measurement and
// "done" for the completed pair. The drawing is a setup guide, not a plot.
export function probeEdgeDiagram(direction, travel, diameter, step = null, setZero = false) {
  if (!["x+", "x-", "y+", "y-"].includes(direction)) return "";
  const horizontal = direction[0] === "x";
  const sign = direction[1] === "+" ? 1 : -1;
  const name = direction.toUpperCase().replace("-", "−");
  const distance = mm(travel, 0.1, 40);
  const tip = mm(diameter, 0.01, 20);
  const edge = setZero ? name[0] + "0" : "Edge";
  const zero = setZero ? ` Sets only the ${name[0]} work zero.` : "";
  const sequence = step ? ` Probe points 1 and 2 on the same edge. Jog along ${horizontal ? "Y" : "X"} between touches.` : "";
  return panel(184, "TOP VIEW", "X+ →   Y+ ↑", `Top view. Probe ${name} toward the stock.${sequence}${zero}`, plan(horizontal, sign, name, step, edge)) +
    panel(160, "SIDE SECTION", "Z+ ↑", `Side section. Start at contact height. Probe ${name} up to ${distance} mm with a ${tip} mm tip, then return to start.${zero}`,
      section(sign, name, distance, tip, edge));
}

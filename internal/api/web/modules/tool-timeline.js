// Overview strip: when the next tool change comes, and where the job is among
// its toolpaths. Times are the server's estimates, scaled by feed override.

const TOOL_COLORS = ["#57a6d6", "#44c27b", "#e0a84a", "#c77dd8", "#e06c6c", "#6cd6c8"];

// The tool picked in Program tools or in the strip, shared by both.
let selectedTool = null;
export function selectedTimelineTool() { return selectedTool; }
export function selectTimelineTool(tool) {
  const number = Number(tool);
  selectedTool = Number.isInteger(number) && number > 0 && selectedTool !== number ? number : null;
  return selectedTool;
}

export function roughDuration(ms) {
  if (!Number.isFinite(ms) || ms < 0) return "";
  const minutes = Math.round(ms / 60000);
  if (minutes < 1) return "under a minute";
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return `${hours} h${rest ? ` ${rest} min` : ""}`;
}

function toolLabel(preview, number) {
  const tool = (preview?.tool_metadata || []).find((item) => Number(item?.number) === Number(number));
  const diameter = Number(tool?.diameter_mm);
  const kind = String(tool?.kind || "").trim();
  const detail = [Number.isFinite(diameter) && diameter > 0 ? `${diameter} mm` : "", kind].filter(Boolean).join(" ");
  return detail ? `T${number} · ${detail}` : `T${number}`;
}

// job is machine.active_job for the program on screen, or null when no job runs.
export function toolTimelineModel(preview = {}, job = null, machineState = "", selected = selectedTool) {
  if (!job) return null;
  const ops = Array.isArray(preview.operations) ? preview.operations : [];
  const total = Number(preview.estimated_duration_ms) || 0;
  const planned = Number(job.planned_ms);
  const tools = [...new Set(ops.map((op) => op.tool))].sort((a, b) => a - b);
  const color = (tool) => TOOL_COLORS[Math.max(0, tools.indexOf(tool)) % TOOL_COLORS.length];
  const colors = Object.fromEntries(tools.map((tool) => [tool, color(tool)]));
  const blocks = total > 0 ? ops.map((op, index) => ({
    tool: op.tool,
    left: (100 * op.start_ms) / total,
    width: (100 * op.duration_ms) / total,
    done: Number.isFinite(planned) && op.duration_ms > 0 ? Math.min(1, Math.max(0, (planned - op.start_ms) / op.duration_ms)) : 0,
    change: index === 0 || ops[index - 1].tool !== op.tool,
    color: color(op.tool),
    title: `Toolpath ${index + 1}${op.name ? " · " + op.name : ""} · T${op.tool} · ${roughDuration(op.duration_ms)}`,
  })) : [];
  const next = job.next_tool;
  let heading = "Next tool change";
  let eta = "";
  let target = "";
  if (machineState === "Tool") {
    heading = "Tool change";
    eta = "now";
    target = next ? toolLabel(preview, next.tool) : "";
  } else if (next) {
    const ms = Number(job.tool_change_ms);
    eta = Number.isFinite(ms) ? (ms < 30000 ? "any moment" : "in ~" + roughDuration(ms)) : "";
    target = toolLabel(preview, next.tool);
  } else {
    heading = "No more tool changes";
    const ms = Number(job.remaining_ms);
    eta = Number.isFinite(ms) ? "job ends in ~" + roughDuration(ms) : "";
    target = "";
  }
  const index = Number.isInteger(job.operation) ? job.operation : -1;
  const current = ops[index];
  let operation = "";
  if (current) {
    const left = Number(job.operation_remaining_ms);
    operation = [`Toolpath ${index + 1} of ${ops.length}`, current.name, Number.isFinite(left) ? `~${roughDuration(left)} left` : ""].filter(Boolean).join(" · ");
  }
  if (selected && ops.some((op) => op.tool === selected)) {
    // Remaining estimate per planned millisecond: feed override and model error.
    const rest = total - planned;
    const ratio = Number.isFinite(planned) && rest > 0 && Number.isFinite(Number(job.remaining_ms)) ? Number(job.remaining_ms) / rest : 1;
    const mine = ops.filter((op) => op.tool === selected);
    const parts = [`T${selected}`, `${mine.length} toolpath${mine.length === 1 ? "" : "s"}`, "~" + roughDuration(mine.reduce((sum, op) => sum + op.duration_ms, 0))];
    if (current?.tool === selected) parts.push("in use now");
    else {
      const upcoming = mine.find((op) => op.start_ms > planned);
      parts.push(upcoming ? "next use in ~" + roughDuration((upcoming.start_ms - planned) * ratio) : "done");
    }
    operation = parts.join(" · ");
  } else selected = null;
  return { heading, eta, target, operation, blocks, colors, selected, marker: total > 0 && Number.isFinite(planned) ? Math.min(100, (100 * planned) / total) : null };
}

export function renderToolTimeline(documentRef, model) {
  const root = documentRef?.getElementById?.("dashboard-tool-timeline");
  if (!root) return;
  root.hidden = !model;
  if (!model) return;
  const set = (id, text) => {
    const node = documentRef.getElementById(id);
    if (node && node.textContent !== text) node.textContent = text;
  };
  set("tool-timeline-heading", model.heading);
  set("tool-timeline-eta", model.eta);
  set("tool-timeline-target", model.target);
  set("tool-timeline-op", model.operation);
  const bar = documentRef.getElementById("tool-timeline-bar");
  if (!bar) return;
  bar.hidden = model.blocks.length === 0;
  const key = model.blocks.map((block) => `${block.tool}:${block.left.toFixed(2)}:${block.width.toFixed(2)}`).join("|");
  if (bar.dataset.key !== key) {
    bar.dataset.key = key;
    bar.replaceChildren(...model.blocks.map((block) => {
      const node = documentRef.createElement("span");
      node.className = "tool-timeline-block" + (block.change ? " is-change" : "");
      node.dataset.tool = String(block.tool);
      node.style.left = block.left + "%";
      node.style.width = block.width + "%";
      node.style.setProperty("--tool-color", block.color);
      node.title = block.title;
      const fill = documentRef.createElement("i");
      node.append(fill);
      if (block.change && block.width >= 7) {
        const label = documentRef.createElement("b");
        label.textContent = "T" + block.tool;
        node.append(label);
      }
      return node;
    }), Object.assign(documentRef.createElement("em"), { className: "tool-timeline-marker" }));
  }
  [...bar.querySelectorAll(".tool-timeline-block > i")].forEach((fill, index) => {
    const width = (model.blocks[index]?.done || 0) * 100 + "%";
    if (fill.style.width !== width) fill.style.width = width;
  });
  const marker = bar.querySelector(".tool-timeline-marker");
  if (marker) {
    marker.hidden = model.marker === null;
    if (model.marker !== null) marker.style.left = model.marker + "%";
  }
  applyToolSelection(documentRef, model);
}

// Colours the Program tools rows like the strip and marks the picked tool in
// both; the rest are dimmed.
export function applyToolSelection(documentRef, model) {
  const selected = model?.selected ?? null;
  const nodes = documentRef?.querySelectorAll?.(".tool-timeline-block[data-tool], [data-program-tool-list] .program-tool-row[data-tool]") || [];
  for (const node of nodes) {
    const tool = Number(node.dataset.tool);
    if (node.classList.contains("program-tool-row")) {
      const color = model?.colors?.[tool];
      if (color) node.style.setProperty("--tool-color", color);
      else node.style.removeProperty("--tool-color");
    }
    node.classList.toggle("is-selected", selected !== null && tool === selected);
    node.classList.toggle("is-dimmed", selected !== null && tool !== selected);
  }
}

// A tap on a tool row or a strip block picks that tool; the same tap again
// clears it. rerender redraws the Overview with the new pick.
export function bindToolSelection(documentRef, rerender = () => {}) {
  documentRef?.addEventListener?.("click", (event) => {
    const node = event.target?.closest?.(".tool-timeline-block[data-tool], [data-program-tool-list] .program-tool-row[data-tool]");
    if (!node) return;
    selectTimelineTool(node.dataset.tool);
    rerender();
  });
}

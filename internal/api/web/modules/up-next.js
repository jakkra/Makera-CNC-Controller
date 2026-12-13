// All controller tabs observe the same queue. Dismissal belongs to this tab.
export function mountUpNext({ document, request, setStatusMessage, canStart, readOnly, relPath }) {
  const list = document.getElementById("up-next-items");
  const popup = document.getElementById("upload-offer");
  const title = document.getElementById("upload-offer-title");
  const start = document.getElementById("upload-offer-start");
  const dismiss = document.getElementById("upload-offer-dismiss");
  const rows = new Map();
  let current = { items: [] };
  let offered = null;
  const dismissed = new Set();
  let timer;
  let busy = false;
  let transferText = "";
  let offerDeadline = 0;
  let shownOffer = null;
  const countdown = document.getElementById("upload-offer-countdown");
  const facts = document.getElementById("upload-offer-facts");
  const notes = document.getElementById("upload-offer-notes");
  const kicker = document.getElementById("upload-offer-kicker");
  const heading = document.getElementById("upload-offer-heading");
  const latest = document.getElementById("latest-upload");
  const latestName = document.getElementById("latest-upload-name");
  const latestMeta = document.getElementById("latest-upload-meta");
  const latestAge = document.getElementById("latest-upload-age");
  const latestOpen = document.getElementById("latest-upload-open");
  // Summaries are fetched once per revision and shared by the prompt and the
  // Overview shortcut.
  const summaries = new Map();
  const requested = new Set();
  let factsFor = null;
  // A prompt the operator opened from the Overview shortcut: no countdown.
  let manual = null;

  async function act(item, action, fromOffer = false, confirmed = false) {
    if (!item || busy || readOnly()) return;
    if (action === "start" && !fromOffer && !confirmed && !globalThis.confirm("Start " + relPath(item.path) + "?")) return;
    busy = true;
    render();
    const label = relPath(item.path);
    const message = (text, kind, options = {}) => setStatusMessage("up-next-action", text, kind, { force: true, ...options });
    message((action === "start" ? "Starting " : "Removing from Up next: ") + label, "info", { timeoutMs: 0 });
    try {
      const response = await request("/api/up-next/" + action, {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: item.path, id: item.id, md5: item.md5, from_offer: fromOffer }),
      });
      const result = await response.json();
      if (action === "remove") {
        apply(result);
        if (result.items.some((entry) => entry.id === item.id)) throw new Error("File still listed in Up next");
        message("Removed from Up next: " + label, "ok");
      } else {
        if (offered?.id === item.id) offered = null;
        if (manual?.id === item.id) manual = null;
        current.items = current.items.filter((entry) => entry.id !== item.id);
        message(result.message, result.verified ? "ok" : "info");
      }
    } catch (error) {
      message(label + ": " + error.message, "error");
    } finally {
      busy = false;
      render();
    }
  }

  function makeRow(item) {
    const row = document.createElement("li");
    const name = document.createElement("span");
    const run = document.createElement("button");
    const remove = document.createElement("button");
    run.textContent = "Start job";
    remove.textContent = "Remove";
    run.type = remove.type = "button";
    run.onclick = () => act(item, "start");
    remove.onclick = () => act(item, "remove");
    run.setAttribute("aria-label", "Start " + relPath(item.path));
    remove.setAttribute("aria-label", "Remove " + relPath(item.path) + " from Up next");
    row.append(name, run, remove);
    return { row, name, run, remove };
  }

  function render() {
    if (!list || !popup) return;
    const ids = new Set(current.items.map((item) => item.id));
    for (const id of dismissed) if (!ids.has(id)) dismissed.delete(id);
    for (const [id, value] of rows) {
      if (!ids.has(id)) { value.row.remove(); rows.delete(id); }
    }
    current.items.forEach((item, index) => {
      const value = rows.get(item.id) || makeRow(item);
      rows.set(item.id, value);
      const path = relPath(item.path);
      if (value.name.textContent !== path) value.name.textContent = path;
      value.run.disabled = busy || readOnly() || !canStart() || !item.ready;
      value.remove.disabled = busy || readOnly();
      if (list.children[index] !== value.row) list.insertBefore(value.row, list.children[index] || null);
    });
    document.getElementById("up-next-count").textContent = String(current.items.length);
    if (manual && !ids.has(manual.id)) manual = null;
    const offer = offered && !dismissed.has(offered.id) ? offered : null;
    const shown = offer || manual;
    popup.hidden = !shown || !canStart() || readOnly();
    popup.classList?.toggle("is-manual", !offer);
    if (kicker) kicker.textContent = offer ? "Upload complete" : "Latest upload" + uploadedAgo(shown?.ready_at, " · ");
    if (heading) heading.textContent = offer ? "Ready to start this job?" : "Start this job?";
    if (!popup.hidden) {
      title.textContent = relPath(shown.path);
      // Run the countdown bar over the time left on this offer.
      if (offer && shownOffer !== offered.id && countdown?.style) {
        shownOffer = offered.id;
        countdown.style.animation = "none";
        void countdown.offsetWidth;
        countdown.style.animation = `upload-offer-countdown ${Math.max(0, offerDeadline - Date.now())}ms linear forwards`;
      }
      if (!offer) shownOffer = null;
      showFacts(shown);
    } else {
      shownOffer = null;
    }
    start.disabled = busy || !shown?.ready;
    start.setAttribute("aria-busy", String(busy));
    renderLatest();
  }

  // The newest upload still waiting in Up next, for the Overview shortcut.
  function renderLatest() {
    if (!latest) return;
    const item = current.items.reduce((best, entry) => (!best || entry.id > best.id ? entry : best), null);
    // An upload from more than an hour ago is not what the operator is about to run.
    const fresh = Date.now() - Date.parse(item?.ready_at || "") <= LATEST_UPLOAD_MAX_AGE_MS;
    latest.hidden = !item || !fresh || readOnly() || !canStart();
    // Idle, the job panel's progress row is empty; Up next takes its place.
    latest.closest?.(".dashboard-job")?.classList.toggle("has-latest-upload", !latest.hidden);
    if (latest.hidden) return;
    const path = relPath(item.path);
    const slash = path.lastIndexOf("/");
    const folder = slash > 0 ? path.slice(0, slash) : "gcodes";
    const estimate = summaries.get(summaryKey(item))?.estimated_ms;
    if (latestName) { latestName.textContent = slash >= 0 ? path.slice(slash + 1) : path; latestName.title = path; }
    if (latestMeta) latestMeta.textContent = [folder, estimate > 0 ? formatDuration(estimate) : "", item.ready ? "" : "uploading to the machine"].filter(Boolean).join(" · ");
    if (latestAge) latestAge.textContent = uploadedAgo(item.ready_at, " · uploaded ");
    if (latestOpen) {
      latestOpen.disabled = busy || !item.ready;
      latestOpen.onclick = () => { manual = item; render(); };
      latestOpen.setAttribute("aria-label", "Review and start " + path);
    }
    loadSummary(item);
  }

  // Estimated time, tools and the program's own header comments, when the
  // file can be read; the prompt works the same without them.
  function summaryKey(item) { return item.id + ":" + item.md5; }

  async function loadSummary(item) {
    const key = summaryKey(item);
    if (requested.has(key)) return;
    requested.add(key);
    try {
      const query = "?path=" + encodeURIComponent(item.path) + "&md5=" + encodeURIComponent(item.md5);
      summaries.set(key, await (await request("/api/up-next/summary" + query)).json());
    } catch {
      return;
    }
    render();
  }

  function showFacts(item) {
    const key = summaryKey(item);
    if (!facts || !notes) return;
    const summary = summaries.get(key);
    if (!summary) {
      facts.hidden = notes.hidden = true;
      factsFor = null;
      loadSummary(item);
      return;
    }
    if (factsFor === key) return;
    factsFor = key;
    const rows = [];
    if (summary.estimated_ms > 0) rows.push(["Estimated time", formatDuration(summary.estimated_ms)]);
    const tools = (summary.tools || []).filter((tool) => tool.number > 0);
    if (tools.length) rows.push([tools.length === 1 ? "Tool" : "Tools", tools.map((tool) => "T" + tool.number + (tool.name ? " " + tool.name : "")).join(", ")]);
    facts.replaceChildren(...rows.flatMap(([label, value]) => {
      const term = document.createElement("dt");
      const detail = document.createElement("dd");
      term.textContent = label;
      detail.textContent = value;
      return [term, detail];
    }));
    facts.hidden = !rows.length;
    notes.replaceChildren(...(summary.notes || []).map((text) => {
      const line = document.createElement("li");
      line.textContent = text;
      return line;
    }));
    notes.hidden = !(summary.notes || []).length;
  }

  function apply(snapshot) {
    if (!Array.isArray(snapshot?.items)) return;
    current = snapshot;
    clearTimeout(timer);
    offered = current.items.find((item) => item.id === current.offer_id) || null;
    if (offered && current.offer_ms > 0) {
      offerDeadline = Date.now() + current.offer_ms;
      timer = setTimeout(() => { offered = null; render(); }, current.offer_ms);
    } else offered = null;
    showTransfer(current.transfer);
    render();
  }

  function showTransfer(t) {
    const text = t ? `Uploading ${relPath(t.path)} to CNC · ${t.percent}%` : "";
    if (text !== transferText) {
      transferText = text;
      setStatusMessage("cnc-transfer", text, "info", { timeoutMs: 0 });
    }
  }

  if (start) {
    // A transfer can replace the prompt between pointer-down and activation.
    let pressedID;
    const shownItem = () => (offered && !dismissed.has(offered.id) ? offered : manual);
    start.onpointerdown = () => { pressedID = shownItem()?.id; };
    start.onkeydown = (e) => {
      if (e.key === "Enter" || e.key === " ") pressedID = shownItem()?.id;
    };
    start.onblur = start.onpointercancel = () => { pressedID = undefined; };
    start.onclick = () => {
      const item = shownItem();
      const matches = pressedID === undefined || pressedID === item?.id;
      pressedID = undefined;
      if (!matches || popup.hidden || !item) return;
      return item === offered ? act(item, "start", true) : act(item, "start", false, true);
    };
  }
  function closePrompt() {
    if (offered) dismissed.add(offered.id);
    manual = null;
    render();
  }
  if (dismiss) dismiss.onclick = closePrompt;
  // A tap on the dimmed backdrop closes the prompt like "Not now".
  if (popup) popup.onclick = (event) => { if (event?.target === popup) closePrompt(); };
  // Keep "uploaded … ago" current while the Overview is open.
  globalThis.setInterval?.(() => { if (latest && !latest.hidden) renderLatest(); }, 30000)?.unref?.();
  return { apply, render, showTransfer };
}

// The Overview shows Up next only for an upload made within the last hour.
export const LATEST_UPLOAD_MAX_AGE_MS = 60 * 60 * 1000;

export function uploadedAgo(when, prefix = "") {
  const at = Date.parse(when || "");
  if (!Number.isFinite(at)) return "";
  const minutes = Math.max(0, Math.round((Date.now() - at) / 60000));
  if (minutes < 1) return prefix + "just now";
  if (minutes < 60) return prefix + minutes + " min ago";
  const hours = Math.round(minutes / 60);
  if (hours < 24) return prefix + hours + " h ago";
  const days = Math.round(hours / 24);
  return prefix + days + (days === 1 ? " day ago" : " days ago");
}

export function formatDuration(ms) {
  const minutes = Math.max(1, Math.round(ms / 60000));
  if (minutes < 60) return `about ${minutes} min`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  return `about ${hours} h${rest ? ` ${rest} min` : ""}`;
}

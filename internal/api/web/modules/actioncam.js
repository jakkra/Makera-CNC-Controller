// Action camera (GoPro) panel: link control, manual capture and the job
// recording policy. All transient feedback goes to the bottom status bar via
// setStatusMessage; the dialog only shows persistent camera readouts.

export const ACTIONCAM_MODES = Object.freeze([
  { value: "timelapse_video", label: "Time-lapse video" },
  { value: "timelapse_photo", label: "Time-lapse photo" },
  { value: "video", label: "Video" },
]);

export const ACTIONCAM_CLIP_CHOICES = Object.freeze([0, 10, 15, 20, 30]);

const STATUS_KEY = "actioncam";

export function actionCamModeLabel(mode) {
  return ACTIONCAM_MODES.find((m) => m.value === mode)?.label || "Other mode";
}

export function actionCamIntervalLabel(seconds) {
  const s = Number(seconds);
  if (!Number.isFinite(s) || s <= 0) return "-";
  if (s < 60) return `${s} s`;
  return `${s / 60} min`;
}

function fmtDuration(totalSeconds) {
  const s = Math.max(0, Math.floor(Number(totalSeconds) || 0));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (h > 0) return `${h}:${String(m).padStart(2, "0")}:${String(sec).padStart(2, "0")}`;
  return `${m}:${String(sec).padStart(2, "0")}`;
}

// actionCamReadout turns the server state into persistent readout strings.
export function actionCamReadout(data) {
  const snap = data?.camera || {};
  const cam = snap.camera || null;
  const linkText = {
    online: { usb: "Online · USB", wifi: "Online · Wi-Fi" }[snap.transport] || "Online",
    connecting: snap.action === "waking" ? "Waking camera" : "Connecting",
    offline: "Offline",
    idle: "Not connected",
  }[snap.link] || "Not connected";
  const out = {
    link: linkText,
    mode: "-",
    recording: "-",
    battery: "-",
    storage: "-",
    recordingActive: false,
    job: "-",
  };
  if (cam && snap.link === "online") {
    const interval = cam.mode === "timelapse_video" ? cam.timelapse_video_interval_seconds
      : cam.mode === "timelapse_photo" ? cam.timelapse_photo_interval_seconds : 0;
    out.mode = cam.mode ? actionCamModeLabel(cam.mode) + (interval ? ` · ${actionCamIntervalLabel(interval)}` : "") : "Other mode";
    out.recordingActive = !!cam.recording;
    out.recording = cam.recording ? `Recording ${fmtDuration(cam.recording_seconds)}` : (cam.encoding ? "Saving file" : "Stopped");
    out.battery = `${cam.battery_percent}%${cam.hot ? " · hot" : ""}`;
    const gb = (Number(cam.remaining_space_mb) || 0) / 1000;
    out.storage = `${gb.toFixed(1)} GB free · ${fmtDuration(cam.remaining_video_seconds)} video`;
  }
  const auto = data?.automation;
  if (auto) {
    const phase = {
      idle: auto.job_active ? "Waiting" : "Idle",
      timelapse: "Time-lapse running",
      clip: "Recording clip",
      held: "Paused (job held)",
      manual: "Manual control",
    }[auto.phase] || "Idle";
    const enabled = auto.policy?.enabled ? phase : "Off";
    out.job = auto.last_event ? `${enabled} · ${auto.last_event}` : enabled;
  }
  return out;
}

export function mountActionCam({
  documentRef = globalThis.document,
  request,
  setStatusMessage,
  bindButtonAction,
  setTextIfChanged,
  getReadOnly = () => false,
  getActiveTab = () => "dashboard",
  setIntervalRef = globalThis.setInterval,
  clearIntervalRef = globalThis.clearInterval,
}) {
  const document = documentRef;
  const state = {
    loaded: false,
    data: null,
    pending: "",
    manualMode: "timelapse_video",
    manualInterval: 1,
    policyDraft: null,
    policyDirty: false,
    timer: null,
    lastError: "",
    optionsBuilt: false,
  };
  const $ = (id) => document.getElementById(id);

  function configured() {
    return !!state.data?.configured;
  }

  function modalOpen() {
    return !!$("actioncam-modal")?.open;
  }

  function shouldPoll() {
    if (!configured() && state.loaded) return false;
    if (modalOpen()) return true;
    return getActiveTab() === "dashboard" && !document.hidden;
  }

  async function load() {
    try {
      const resp = await request("/api/actioncam");
      applyState(await resp.json());
    } catch {
      // A failed read leaves the last known readout; the next poll retries.
    } finally {
      state.loaded = true;
      render();
    }
  }

  function applyState(data) {
    state.data = data;
    if (!state.policyDirty && data?.automation?.policy) {
      state.policyDraft = { ...data.automation.policy };
    }
    const err = data?.camera?.last_error || "";
    if (err && err !== state.lastError && modalOpen()) {
      setStatusMessage(STATUS_KEY, `Action camera: ${err}`, "error", { force: true });
    }
    state.lastError = err;
  }

  function startPolling() {
    if (state.timer) return;
    state.timer = setIntervalRef(() => {
      if (shouldPoll() && !state.pending) load();
    }, 3000);
  }

  function buildOptions() {
    if (state.optionsBuilt) return;
    const choices = state.data?.camera?.interval_choices || [];
    if (!choices.length) return;
    for (const id of ["actioncam-interval", "actioncam-policy-interval"]) {
      const select = $(id);
      if (!select) continue;
      select.replaceChildren(...choices.map((s) => {
        const opt = document.createElement("option");
        opt.value = String(s);
        opt.textContent = actionCamIntervalLabel(s);
        return opt;
      }));
    }
    const clip = $("actioncam-clip-seconds");
    if (clip) {
      clip.replaceChildren(...ACTIONCAM_CLIP_CHOICES.map((s) => {
        const opt = document.createElement("option");
        opt.value = String(s);
        opt.textContent = s ? `${s} s` : "Off";
        return opt;
      }));
    }
    state.optionsBuilt = true;
  }

  function setBusy(el, busy) {
    if (!el) return;
    if (busy) el.setAttribute("aria-busy", "true");
    else el.removeAttribute("aria-busy");
  }

  function render() {
    const open = $("dashboard-actioncam-open");
    const readout = actionCamReadout(state.data);
    if (open) {
      open.hidden = !configured();
      open.classList.toggle("is-recording", readout.recordingActive);
      open.setAttribute("aria-label", readout.recordingActive ? "GoPro action camera (recording)" : "GoPro action camera");
    }
    if (!configured()) return;
    buildOptions();
    setTextIfChanged($("actioncam-link"), readout.link);
    setTextIfChanged($("actioncam-mode"), readout.mode);
    setTextIfChanged($("actioncam-recording"), readout.recording);
    setTextIfChanged($("actioncam-battery"), readout.battery);
    setTextIfChanged($("actioncam-storage"), readout.storage);
    setTextIfChanged($("actioncam-job"), readout.job);

    const snap = state.data.camera || {};
    const readOnly = getReadOnly();
    const busy = !!state.pending;
    const connected = !!snap.enabled;
    const online = snap.link === "online";
    const connect = $("actioncam-connect");
    if (connect) {
      setTextIfChanged(connect, connected ? "Disconnect" : "Connect");
      connect.disabled = readOnly || busy;
      setBusy(connect, state.pending === "connect" || state.pending === "disconnect");
    }
    const refresh = $("actioncam-refresh");
    if (refresh) {
      refresh.disabled = readOnly || busy || !connected;
      setBusy(refresh, state.pending === "refresh");
    }
    for (const button of document.querySelectorAll("[data-actioncam-mode]")) {
      button.setAttribute("aria-pressed", String(button.dataset.actioncamMode === state.manualMode));
      button.disabled = readOnly || busy;
    }
    const interval = $("actioncam-interval");
    if (interval) {
      if (document.activeElement !== interval) interval.value = String(state.manualInterval);
      interval.disabled = readOnly || busy || state.manualMode === "video";
    }
    const start = $("actioncam-start");
    if (start) {
      start.disabled = readOnly || busy;
      setBusy(start, state.pending === "start");
    }
    const stop = $("actioncam-stop");
    if (stop) {
      stop.disabled = readOnly || busy || !online;
      setBusy(stop, state.pending === "stop");
    }
    renderPolicy(readOnly);
  }

  function renderPolicy(readOnly) {
    const p = state.policyDraft;
    if (!p) return;
    const disabled = readOnly || state.pending === "policy";
    const auto = $("actioncam-auto");
    if (auto) { auto.checked = !!p.enabled; auto.disabled = disabled; }
    for (const button of document.querySelectorAll("[data-actioncam-policy-mode]")) {
      button.setAttribute("aria-pressed", String(button.dataset.actioncamPolicyMode === p.mode));
      button.disabled = disabled;
    }
    const interval = $("actioncam-policy-interval");
    if (interval) {
      if (document.activeElement !== interval) interval.value = String(p.interval_seconds);
      interval.disabled = disabled || p.mode === "video";
    }
    const clip = $("actioncam-clip-seconds");
    if (clip) {
      if (document.activeElement !== clip) clip.value = String(p.clip_seconds);
      clip.disabled = disabled;
    }
    const flags = [
      ["actioncam-clip-start", "clip_at_start", true],
      ["actioncam-clip-tool", "clip_at_tool_change", true],
      ["actioncam-clip-end", "clip_near_end", true],
      ["actioncam-stop-on-hold", "stop_on_hold", false],
    ];
    for (const [id, key, needsClips] of flags) {
      const box = $(id);
      if (!box) continue;
      box.checked = !!p[key];
      box.disabled = disabled || (needsClips && !p.clip_seconds);
    }
    const save = $("actioncam-policy-save");
    if (save) {
      save.disabled = disabled || !state.policyDirty;
      setBusy(save, state.pending === "policy");
    }
  }

  async function runAction(name, url, opts, verify, pendingText) {
    if (state.pending) return;
    state.pending = name;
    render();
    setStatusMessage(STATUS_KEY, pendingText);
    try {
      const resp = await request(url, opts);
      const data = await resp.json();
      applyState(data);
      const [ok, text] = verify(data);
      setStatusMessage(STATUS_KEY, text, ok ? "ok" : "error", { force: true });
      if (name === "policy" && ok) state.policyDirty = false;
    } catch (error) {
      setStatusMessage(STATUS_KEY, `Action camera ${name} failed: ${error?.message || "no response"}.`, "error", { force: true });
    } finally {
      state.pending = "";
      if (name === "policy" && !state.policyDirty && state.data?.automation?.policy) {
        state.policyDraft = { ...state.data.automation.policy };
      }
      render();
    }
  }

  const post = { method: "POST" };

  function connectOrDisconnect() {
    if (state.data?.camera?.enabled) {
      runAction("disconnect", "/api/actioncam/disconnect", post,
        (d) => (!d.camera?.enabled ? [true, "Action camera disconnected."] : [false, "Action camera is still connected."]),
        "Disconnecting action camera…");
    } else {
      runAction("connect", "/api/actioncam/connect", post,
        (d) => (d.camera?.link === "online"
          ? [true, `Action camera connected over ${d.camera.transport === "usb" ? "USB" : "Wi-Fi"} · battery ${d.camera.camera?.battery_percent ?? "?"}%.`]
          : [false, "Action camera did not come online."]),
        "Connecting to action camera (may wake it over Bluetooth)…");
    }
  }

  function startCapture() {
    const mode = state.manualMode;
    const body = { mode };
    if (mode !== "video") body.interval_seconds = Number(state.manualInterval);
    runAction("start", "/api/actioncam/start", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) },
      (d) => {
        const cam = d.camera?.camera;
        return cam?.recording && cam.mode === mode
          ? [true, `Action camera recording ${actionCamModeLabel(mode).toLowerCase()}.`]
          : [false, "Action camera did not report recording."];
      },
      `Starting ${actionCamModeLabel(mode).toLowerCase()}…`);
  }

  function stopCapture() {
    runAction("stop", "/api/actioncam/stop", post,
      (d) => (d.camera?.camera && !d.camera.camera.recording
        ? [true, "Action camera stopped; file saved."]
        : [false, "Action camera still reports recording."]),
      "Stopping action camera…");
  }

  function savePolicy() {
    const draft = { ...state.policyDraft };
    runAction("policy", "/api/actioncam/policy", { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(draft) },
      (d) => {
        const saved = d.automation?.policy || {};
        const same = Object.keys(draft).every((k) => saved[k] === draft[k]);
        return same ? [true, "Job recording settings saved."] : [false, "Job recording settings were not applied."];
      },
      "Saving job recording settings…");
  }

  function editPolicy(fn) {
    if (!state.policyDraft) return;
    fn(state.policyDraft);
    state.policyDirty = true;
    render();
  }

  function openModal() {
    const modal = $("actioncam-modal");
    if (!modal) return;
    if (!modal.open && typeof modal.showModal === "function") modal.showModal();
    else modal.setAttribute("open", "");
    load();
  }

  function bind() {
    bindButtonAction($("dashboard-actioncam-open"), openModal);
    bindButtonAction($("actioncam-close"), () => {
      const modal = $("actioncam-modal");
      if (modal?.open) modal.close();
    });
    bindButtonAction($("actioncam-connect"), connectOrDisconnect);
    bindButtonAction($("actioncam-refresh"), () => runAction("refresh", "/api/actioncam/refresh", post,
      (d) => (d.camera?.link === "online" ? [true, "Action camera status updated."] : [false, "Action camera did not answer."]),
      "Reading action camera status…"));
    bindButtonAction($("actioncam-start"), startCapture);
    bindButtonAction($("actioncam-stop"), stopCapture);
    bindButtonAction($("actioncam-policy-save"), savePolicy);
    for (const button of document.querySelectorAll("[data-actioncam-mode]")) {
      bindButtonAction(button, () => { state.manualMode = button.dataset.actioncamMode; render(); });
    }
    for (const button of document.querySelectorAll("[data-actioncam-policy-mode]")) {
      bindButtonAction(button, () => editPolicy((p) => { p.mode = button.dataset.actioncamPolicyMode; }));
    }
    $("actioncam-interval")?.addEventListener("change", (e) => {
      state.manualInterval = Number(e.target.value);
      render();
    });
    $("actioncam-policy-interval")?.addEventListener("change", (e) => editPolicy((p) => { p.interval_seconds = Number(e.target.value); }));
    $("actioncam-clip-seconds")?.addEventListener("change", (e) => editPolicy((p) => { p.clip_seconds = Number(e.target.value); }));
    $("actioncam-auto")?.addEventListener("change", (e) => editPolicy((p) => { p.enabled = e.target.checked; }));
    const boxes = { "actioncam-clip-start": "clip_at_start", "actioncam-clip-tool": "clip_at_tool_change", "actioncam-clip-end": "clip_near_end", "actioncam-stop-on-hold": "stop_on_hold" };
    for (const [id, key] of Object.entries(boxes)) {
      $(id)?.addEventListener("change", (e) => editPolicy((p) => { p[key] = e.target.checked; }));
    }
    $("actioncam-modal")?.addEventListener("close", () => {
      // Closing discards an unsaved policy draft; the server copy is shown next time.
      state.policyDirty = false;
      if (state.data?.automation?.policy) state.policyDraft = { ...state.data.automation.policy };
    });
    startPolling();
  }

  function stop() {
    if (state.timer) clearIntervalRef(state.timer);
    state.timer = null;
  }

  return { load, bind, render, stop, state };
}

// Action camera (GoPro) panel: what the camera is doing right now, a preview
// photo, manual capture and the job recording policy. Transient feedback goes
// to the bottom status bar via setStatusMessage; the dialog only shows
// persistent state derived from the server.

export const ACTIONCAM_MODES = Object.freeze([
  { value: "timelapse_video", label: "Time-lapse video" },
  { value: "timelapse_photo", label: "Time-lapse photo" },
  { value: "video", label: "Video" },
]);

export const ACTIONCAM_CLIP_CHOICES = Object.freeze([0, 10, 15, 20, 30]);

// HERO8 time-lapse video is assembled in the camera at 30 frames per second.
const TIMELAPSE_FPS = 30;

const STATUS_KEY = "actioncam";

export function actionCamModeLabel(mode) {
  if (mode === "photo") return "Photo";
  return ACTIONCAM_MODES.find((m) => m.value === mode)?.label || "Other mode";
}

export function actionCamIntervalLabel(seconds) {
  const s = Number(seconds);
  if (!Number.isFinite(s) || s <= 0) return "-";
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${s / 60} min`;
  return `${s / 3600} h`;
}

function fmtDuration(totalSeconds) {
  const s = Math.max(0, Math.floor(Number(totalSeconds) || 0));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (h > 0) return `${h}:${String(m).padStart(2, "0")}:${String(sec).padStart(2, "0")}`;
  return `${m}:${String(sec).padStart(2, "0")}`;
}

function fmtLength(totalSeconds) {
  const s = Math.max(0, Math.round(Number(totalSeconds) || 0));
  if (s < 60) return `${s} s`;
  const m = Math.floor(s / 60);
  const rest = s % 60;
  return rest ? `${m} min ${rest} s` : `${m} min`;
}

function cameraInterval(cam) {
  if (!cam) return 0;
  if (cam.mode === "timelapse_video") return cam.timelapse_video_interval_seconds;
  if (cam.mode === "timelapse_photo") return cam.timelapse_photo_interval_seconds;
  return 0;
}

// actionCamModeExplain says in one sentence what a capture mode produces.
export function actionCamModeExplain(mode, intervalSeconds, cam = null) {
  const i = Number(intervalSeconds) || 1;
  if (mode === "timelapse_video") {
    return `Takes one frame every ${actionCamIntervalLabel(i)} and builds a ${TIMELAPSE_FPS} fps video in the camera: `
      + `1 hour of machining becomes ${fmtLength(3600 / i / TIMELAPSE_FPS)} of video.`;
  }
  if (mode === "timelapse_photo") {
    return `Saves a separate photo every ${actionCamIntervalLabel(i)}: 1 hour gives ${Math.round(3600 / i)} photos.`;
  }
  const room = cam && Number(cam.remaining_video_seconds) > 0 ? ` The SD card has room for about ${fmtLength(cam.remaining_video_seconds)}.` : "";
  return `Normal real-time video with sound. Uses the most SD space.${room}`;
}

function modePhrase(mode, interval) {
  if (mode === "timelapse_video") return `time-lapse video (one frame every ${actionCamIntervalLabel(interval || 1)})`;
  if (mode === "timelapse_photo") return `time-lapse photos (one every ${actionCamIntervalLabel(interval || 1)})`;
  return "real-time video";
}

// actionCamPolicySummary describes what the saved job policy will do.
export function actionCamPolicySummary(policy) {
  if (!policy) return "-";
  if (!policy.enabled) return "Off: file jobs are not recorded. You can still record by hand above.";
  let text = `When a file job starts, Sensei records ${modePhrase(policy.mode, policy.interval_seconds)}${policy.keep_capture_after_job ? "" : " until it ends"}.`;
  const moments = [
    policy.clip_at_start && "the start",
    policy.clip_at_tool_change && "each tool change",
    policy.clip_near_end && "near the end",
  ].filter(Boolean);
  if (policy.mode !== "video" && policy.clip_seconds > 0 && moments.length) {
    const list = moments.length > 1 ? `${moments.slice(0, -1).join(", ")} and ${moments.at(-1)}` : moments[0];
    text += ` It adds ${policy.clip_seconds} s real-time clips at ${list} (only with at least ${policy.min_clip_battery_percent}% battery).`;
  }
  if (policy.stop_on_hold) text += " Recording pauses while the job is held.";
  if (policy.keep_capture_after_job) text += " Capture continues after the job ends.";
  return text;
}

// actionCamSaveEffect says what pressing Save on the job settings does now.
export function actionCamSaveEffect(data, draft) {
  const auto = data?.automation || {};
  const cam = data?.camera?.camera || null;
  if (!auto.job_active) return "Saved settings are used from the next file job.";
  if (auto.phase === "manual") return "A job is running under manual control: saved settings are used after Resume job recording or from the next job.";
  const recording = !!cam?.recording;
  if (draft && !draft.enabled) {
    return recording ? "A job is running: Save stops the recording now. The file is kept on the SD card." : "A job is running: Save turns job recording off for it.";
  }
  return recording
    ? "A job is running: Save applies now. The current file is closed and recording continues in a new file with these settings."
    : "A job is running: Save applies now and recording starts with these settings.";
}

function fmtWhen(iso) {
  const t = new Date(iso);
  if (Number.isNaN(t.getTime()) || t.getFullYear() < 2021) return "";
  return t.toLocaleString([], { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}

function fmtSize(bytes) {
  const mb = (Number(bytes) || 0) / 1e6;
  return mb >= 1000 ? `${(mb / 1000).toFixed(1)} GB` : `${mb >= 10 ? Math.round(mb) : mb.toFixed(1)} MB`;
}

// actionCamFileRows turns the SD card listing into display rows, newest first.
export function actionCamFileRows(files, limit = 20) {
  return [...(files || [])]
    .sort((a, b) => String(b.created_at || "").localeCompare(String(a.created_at || "")) || String(b.name).localeCompare(String(a.name)))
    .slice(0, limit)
    .map((f) => {
      const video = /\.mp4$/i.test(f.name);
      const path = `/api/actioncam/media/${encodeURIComponent(f.folder)}/${encodeURIComponent(f.name)}`;
      return {
        key: `${f.folder}/${f.name}`,
        title: f.name,
        meta: [video ? "Video" : f.photos > 1 ? `Photo group · ${f.photos} photos` : "Photo", fmtWhen(f.created_at), fmtSize(f.size_bytes)].filter(Boolean).join(" · "),
        video,
        viewUrl: `${path}?inline=1`,
        downloadUrl: path,
      };
    });
}

// actionCamSelection sums up the SD card listing and the files ticked for
// deleting: what the summary line says and what the delete request sends.
export function actionCamSelection(files, selectedKeys) {
  const all = files || [];
  const picked = all.filter((f) => selectedKeys.has(`${f.folder}/${f.name}`));
  const total = all.reduce((n, f) => n + (Number(f.size_bytes) || 0), 0);
  const bytes = picked.reduce((n, f) => n + (Number(f.size_bytes) || 0), 0);
  const plural = (n) => `${n} file${n === 1 ? "" : "s"}`;
  let summary = `${plural(all.length)} · ${fmtSize(total)} on the card`;
  if (picked.length) summary += ` · ${picked.length} selected (${fmtSize(bytes)})`;
  return {
    count: picked.length,
    bytes,
    size: fmtSize(bytes),
    label: plural(picked.length),
    allSelected: all.length > 0 && picked.length === all.length,
    refs: picked.map((f) => ({ folder: f.folder, name: f.name })),
    summary,
  };
}

// actionCamReadout turns the server state into the small readout fields.
export function actionCamReadout(data) {
  const snap = data?.camera || {};
  const cam = snap.camera || null;
  const linkText = {
    online: { usb: "Online · USB", wifi: "Online · Wi-Fi" }[snap.transport] || "Online",
    connecting: snap.action === "waking" ? "Waking camera" : "Connecting",
    offline: "Offline",
    idle: "Not connected",
  }[snap.link] || "Not connected";
  const out = { link: linkText, mode: "-", battery: "-", storage: "-", recordingActive: false };
  if (cam && snap.link === "online") {
    const interval = cameraInterval(cam);
    out.mode = cam.mode ? actionCamModeLabel(cam.mode) + (interval ? ` · ${actionCamIntervalLabel(interval)}` : "") : "Other mode";
    out.recordingActive = !!cam.recording;
    const policy = data?.automation?.policy;
    const lowForClips = policy?.enabled && policy.mode !== "video" && policy.clip_seconds > 0 && cam.battery_percent < policy.min_clip_battery_percent;
    out.battery = `${cam.battery_percent}%${cam.hot ? " · hot" : ""}${lowForClips ? " · too low for clips" : ""}`;
    const gb = (Number(cam.remaining_space_mb) || 0) / 1000;
    out.storage = `${gb.toFixed(1)} GB free · ${fmtDuration(cam.remaining_video_seconds)} video`;
  }
  return out;
}

// actionCamNow is the headline: what the camera is doing right now and why.
// tone is "recording", "warn" or "".
export function actionCamNow(data) {
  const snap = data?.camera || {};
  const cam = snap.camera || null;
  const auto = data?.automation || {};
  const policy = auto.policy || {};
  const jobRecording = !!(policy.enabled && auto.job_active);
  if (!data?.configured) return { headline: "No GoPro configured", detail: "", tone: "" };
  if (snap.link === "idle" || !snap.enabled) {
    return {
      headline: "Not connected",
      detail: policy.enabled
        ? "Sensei connects by itself when a file job starts. Press Connect to check the camera now."
        : "Press Connect to use the camera.",
      tone: "",
    };
  }
  if (snap.link === "connecting") {
    return {
      headline: "Connecting to the camera…",
      detail: snap.action === "waking" ? "Waking it over Bluetooth." : "Looking for it over USB and Wi-Fi.",
      tone: "",
    };
  }
  if (snap.link !== "online" || !cam) {
    return {
      headline: "Camera not reachable",
      detail: `${snap.last_error ? `${snap.last_error}. ` : ""}Sensei keeps retrying (USB, then Wi-Fi and Bluetooth).`,
      tone: "warn",
    };
  }
  if (cam.recording) {
    const manualDuringJob = auto.phase === "manual" && auto.job_active;
    const who = auto.phase === "manual" ? "Recording (started by hand)"
      : (auto.job_active && ["timelapse", "video", "clip"].includes(auto.phase)) ? "Recording the job" : "Recording";
    const what = auto.phase === "clip" ? "real-time clip" : actionCamModeLabel(cam.mode).toLowerCase();
    const interval = cameraInterval(cam) || 1;
    let detail = `Running for ${fmtDuration(cam.recording_seconds)} of real time`;
    if (cam.mode === "timelapse_video") {
      detail += ` · about ${fmtLength(cam.recording_seconds / interval / TIMELAPSE_FPS)} of finished video so far (one frame every ${actionCamIntervalLabel(interval)}).`;
    } else if (cam.mode === "timelapse_photo") {
      detail += ` · about ${Math.floor(cam.recording_seconds / interval)} photos so far (one every ${actionCamIntervalLabel(interval)}).`;
    } else {
      detail += ".";
    }
    if (auto.job_active && !manualDuringJob) detail += " To watch it so far, press Stop under Record now; the file is saved and you can resume job recording after.";
    return { headline: `${who} · ${what}`, detail, tone: "recording", resume: manualDuringJob };
  }
  if (cam.encoding) return { headline: "Saving the file…", detail: "The camera is finishing the recording on the SD card.", tone: "recording" };
  if (snap.action === "preview") return { headline: "Taking a preview photo…", detail: "", tone: "" };
  if (ACTION_PHASES[snap.action] && snap.action !== "preview") {
    return { headline: "Starting…", detail: ACTION_PHASES[snap.action][0], tone: "" };
  }
  if (auto.job_active && auto.phase === "held") {
    return { headline: "Paused · the job is on hold", detail: "Recording continues when the job resumes.", tone: "" };
  }
  if (auto.job_active && auto.phase === "manual") {
    return {
      headline: "Job running · camera stopped by hand",
      detail: "Job recording is paused until you press Resume job recording (or the next job starts). You can watch the saved files under Recordings now.",
      tone: "",
      resume: true,
    };
  }
  if (jobRecording) {
    return {
      headline: "Job running · camera not recording",
      detail: auto.last_error ? `Problem: ${auto.last_error}. Sensei retries by itself.` : "Recording should start in a moment.",
      tone: "warn",
    };
  }
  return {
    headline: "Ready · not recording",
    detail: policy.enabled ? "The next file job is recorded automatically (see below)." : "Job recording is off. Use Record now to film by hand.",
    tone: "",
  };
}

// What the server is doing with the camera right now (Snapshot.action), in
// words. hint says how long it may take, so a slow start is not mistaken
// for a lost press.
const ACTION_PHASES = {
  connecting: ["Connecting to the camera…", "Looking for it over USB, then Wi-Fi."],
  waking: ["Waking the camera over Bluetooth…", "This can take up to a minute. No need to press again."],
  stopping: ["Stopping the previous recording…", "The camera saves the file first."],
  starting: ["Preparing the camera…", "Ending the live view before recording."],
  mode: ["Switching camera mode…", "Slow at low battery: up to 30 s."],
  interval: ["Setting the interval…", ""],
  shutter: ["Pressing the shutter…", "Retried by itself if the camera is not ready yet."],
  confirm: ["Waiting for the camera to confirm…", "Recording starts as soon as the camera reports it."],
  preview: ["Taking a preview photo…", ""],
};

// actionCamProgress returns { text, hint } while a camera command runs, or
// null. pending is this page's own request; elapsedSeconds counts it.
export function actionCamProgress(data, pending = "", elapsedSeconds = 0) {
  const action = data?.camera?.action || "";
  const own = {
    start: "Starting the recording…", stop: "Stopping and saving the file…", connect: "Connecting to the camera…",
    disconnect: "Disconnecting…", refresh: "Reading camera status…", preview: "Taking a preview photo…",
    resume: "Handing the camera back to job recording…", files: "Reading the SD card…", delete: "Deleting files…",
  };
  if (!action && !pending) return null;
  const [text, hint] = ACTION_PHASES[action] || [own[pending] || "Working…", ""];
  const secs = Math.max(0, Math.floor(Number(elapsedSeconds) || 0));
  const timer = pending && secs >= 2 ? `${secs} s` : "";
  return { text, hint: [timer, hint].filter(Boolean).join(" · ") };
}

// A Delete press arms the button; a second press within this window deletes.
const DELETE_CONFIRM_MS = 6000;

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
    // Saving job settings touches no camera, so it runs beside a camera
    // command instead of waiting for it.
    policySaving: false,
    timer: null,
    lastError: "",
    optionsBuilt: false,
    files: null,
    playing: "",
    selected: new Set(),
    deleteArmedAt: 0,
    tab: "preview",
    pendingSince: 0,
    tick: null,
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
      setStatusMessage(STATUS_KEY, `GoPro: ${err}`, "error", { force: true });
    }
    state.lastError = err;
  }

  function startPolling() {
    if (state.timer) return;
    state.timer = setIntervalRef(() => {
      if (!shouldPoll()) return;
      // Once a second while a command runs (to follow its phase), else every 3 s.
      state.pollCount = (state.pollCount || 0) + 1;
      if (state.pending || state.data?.camera?.action || state.pollCount % 3 === 0) load();
    }, 1000);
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
      const label = $("dashboard-actioncam-label");
      const cam = state.data?.camera?.camera;
      setTextIfChanged(label, readout.recordingActive ? `GoPro · REC ${fmtDuration(cam?.recording_seconds)}` : "GoPro");
    }
    if (!configured()) return;
    buildOptions();
    const now = actionCamNow(state.data);
    const nowBox = $("actioncam-now");
    if (nowBox) {
      nowBox.classList.toggle("is-recording", now.tone === "recording");
      nowBox.classList.toggle("is-warn", now.tone === "warn");
    }
    setTextIfChanged($("actioncam-headline"), now.headline);
    setTextIfChanged($("actioncam-detail"), now.detail);
    const nowActions = $("actioncam-now-actions");
    if (nowActions) nowActions.hidden = !now.resume;
    const resume = $("actioncam-resume");
    if (resume) {
      resume.disabled = getReadOnly() || !!state.pending;
      setBusy(resume, state.pending === "resume");
    }
    setTextIfChanged($("actioncam-link"), readout.link);
    setTextIfChanged($("actioncam-mode"), readout.mode);
    setTextIfChanged($("actioncam-battery"), readout.battery);
    setTextIfChanged($("actioncam-storage"), readout.storage);
    const battery = Number(state.data?.camera?.camera?.battery_percent);
    $("actioncam-battery")?.classList.toggle("is-low", state.data?.camera?.link === "online" && Number.isFinite(battery) && battery <= 15);
    renderHeader(readout);
    renderProgress();
    renderTabs();

    const snap = state.data.camera || {};
    const cam = snap.camera || null;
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
    renderPreview(snap, cam, readOnly, busy);
    for (const button of document.querySelectorAll("[data-actioncam-mode]")) {
      button.setAttribute("aria-pressed", String(button.dataset.actioncamMode === state.manualMode));
      button.disabled = readOnly || busy;
    }
    setTextIfChanged($("actioncam-manual-explain"),
      `${actionCamModeExplain(state.manualMode, state.manualInterval, cam)} Start or Stop by hand during a job pauses job recording until you press Resume job recording. Stop always saves the file.`);
    const interval = $("actioncam-interval");
    if (interval) {
      if (document.activeElement !== interval) interval.value = String(state.manualInterval);
      interval.disabled = readOnly || busy || state.manualMode === "video";
    }
    const capturing = online && !!(cam?.recording || cam?.encoding);
    const serverBusy = !!snap.action;
    const start = $("actioncam-start");
    if (start) {
      setTextIfChanged(start, state.pending === "start" || (serverBusy && snap.action !== "stopping") ? "Starting…" : `● Start ${actionCamModeLabel(state.manualMode).toLowerCase()}`);
      start.hidden = capturing;
      start.disabled = readOnly || busy || serverBusy;
      setBusy(start, state.pending === "start");
    }
    const stop = $("actioncam-stop");
    if (stop) {
      setTextIfChanged(stop, state.pending === "stop" || (cam?.encoding && !cam?.recording) ? "Saving…" : "■ Stop and save");
      stop.hidden = !capturing;
      stop.disabled = readOnly || busy || !capturing;
      setBusy(stop, state.pending === "stop");
    }
    renderPolicy(readOnly, cam);
    renderFiles(cam, readOnly, busy);
  }

  function renderHeader(readout) {
    const snap = state.data?.camera || {};
    const cam = snap.camera || null;
    const pill = $("actioncam-pill");
    let text = "Not connected";
    let tone = "";
    if (snap.action || state.pending === "start" || state.pending === "connect") { text = "Working…"; tone = "is-busy"; }
    else if (snap.link === "online" && cam?.recording) { text = `REC ${fmtDuration(cam.recording_seconds)}`; tone = "is-recording"; }
    else if (snap.link === "online" && cam?.encoding) { text = "Saving…"; tone = "is-busy"; }
    else if (snap.link === "online") { text = "Ready"; tone = "is-ready"; }
    else if (snap.link === "connecting") { text = "Connecting…"; tone = "is-busy"; }
    else if (snap.link === "offline") { text = "Offline"; tone = "is-warn"; }
    if (pill) {
      setTextIfChanged(pill, text);
      for (const c of ["is-recording", "is-ready", "is-busy", "is-warn"]) pill.classList.toggle(c, c === tone);
    }
    const meta = snap.link === "online" && cam
      ? [readout.link.replace(/^Online · /, ""), `battery ${readout.battery}`, readout.mode].filter(Boolean).join(" · ")
      : "";
    setTextIfChanged($("actioncam-head-meta"), meta);
    setTextIfChanged($("actioncam-tab-job-badge"), state.data?.automation?.policy?.enabled ? "On" : "Off");
  }

  function renderProgress() {
    const box = $("actioncam-progress");
    if (!box) return;
    const elapsed = state.pendingSince ? (Date.now() - state.pendingSince) / 1000 : 0;
    const progress = actionCamProgress(state.data, state.pending, elapsed);
    box.hidden = !progress;
    if (!progress) return;
    setTextIfChanged($("actioncam-progress-text"), progress.text);
    setTextIfChanged($("actioncam-progress-hint"), progress.hint);
  }

  function renderTabs() {
    for (const button of document.querySelectorAll("[data-actioncam-tab]")) {
      button.setAttribute("aria-selected", String(button.dataset.actioncamTab === state.tab));
    }
    for (const tab of ["preview", "job", "files"]) {
      const panel = $(`actioncam-panel-${tab}`);
      if (panel) panel.hidden = tab !== state.tab;
    }
  }

  function selectTab(tab) {
    if (!["preview", "job", "files"].includes(tab)) return;
    state.tab = tab;
    render();
    if (tab === "files" && !state.files && !state.pending && state.data?.camera?.enabled && !state.data?.camera?.camera?.recording) loadFiles();
  }

  function renderFiles(cam, readOnly, busy) {
    const recording = !!(cam?.recording || cam?.encoding);
    const load = $("actioncam-files-load");
    if (load) {
      setTextIfChanged(load, state.files ? "Refresh list" : "Show recordings");
      load.disabled = readOnly || busy || !state.data?.camera?.enabled;
      setBusy(load, state.pending === "files");
    }
    let note = "Files on the camera's SD card, newest first. Sensei never deletes anything by itself, also not when a job is aborted or halted: tick files and press Delete to free space.";
    if (recording) note += " The camera does not hand out or delete files while it records: stop the recording first.";
    setTextIfChanged($("actioncam-files-note"), note);
    renderDeleteControls(recording, readOnly, busy);
    const list = $("actioncam-files");
    if (!list || !state.files) return;
    const rows = actionCamFileRows(state.files, state.files.length);
    const signature = JSON.stringify([rows.map((r) => r.key), state.playing, recording, [...state.selected].sort()]);
    if (list.dataset.signature === signature) return;
    list.dataset.signature = signature;
    if (!rows.length) {
      const empty = document.createElement("li");
      empty.className = "actioncam-file-empty";
      empty.textContent = "The SD card is empty.";
      list.replaceChildren(empty);
      return;
    }
    list.replaceChildren(...rows.map((row) => {
      const li = document.createElement("li");
      li.className = "actioncam-file";
      const pick = document.createElement("label");
      pick.className = "actioncam-file-pick";
      const box = document.createElement("input");
      box.type = "checkbox";
      box.checked = state.selected.has(row.key);
      box.disabled = recording;
      box.setAttribute("aria-label", `Select ${row.title}`);
      box.addEventListener("change", (e) => {
        if (e.target.checked) state.selected.add(row.key);
        else state.selected.delete(row.key);
        state.deleteArmedAt = 0;
        render();
      });
      const text = document.createElement("div");
      const title = document.createElement("strong");
      title.textContent = row.title;
      const meta = document.createElement("span");
      meta.textContent = row.meta;
      text.append(title, meta);
      pick.append(box, text);
      const view = document.createElement("button");
      view.type = "button";
      view.textContent = row.video ? (state.playing === row.key ? "Playing" : "Play") : "View";
      view.disabled = recording;
      view.addEventListener("click", () => openFile(row));
      const download = document.createElement("a");
      download.className = "actioncam-file-download";
      download.textContent = "Download";
      download.setAttribute("href", row.downloadUrl);
      download.setAttribute("download", row.title);
      li.append(pick, view, download);
      return li;
    }));
  }

  function deleteArmed() {
    return state.deleteArmedAt > 0 && Date.now() - state.deleteArmedAt < DELETE_CONFIRM_MS;
  }

  function renderDeleteControls(recording, readOnly, busy) {
    const has = !!state.files?.length;
    const sel = actionCamSelection(state.files, state.selected);
    const summary = $("actioncam-files-summary");
    if (summary) {
      summary.hidden = !state.files;
      setTextIfChanged(summary, state.files ? sel.summary : "");
    }
    const all = $("actioncam-files-all");
    if (all) {
      all.hidden = !has;
      all.disabled = readOnly || busy || recording;
      setTextIfChanged(all, sel.allSelected ? "Select none" : "Select all");
    }
    const del = $("actioncam-files-delete");
    if (del) {
      del.hidden = !has;
      del.disabled = readOnly || busy || recording || sel.count === 0;
      setBusy(del, state.pending === "delete");
      setTextIfChanged(del, deleteArmed() && sel.count ? `Confirm: delete ${sel.label}` : sel.count ? `Delete ${sel.label}` : "Delete selected");
    }
  }

  function toggleAll() {
    const sel = actionCamSelection(state.files, state.selected);
    state.selected = sel.allSelected ? new Set() : new Set((state.files || []).map((f) => `${f.folder}/${f.name}`));
    state.deleteArmedAt = 0;
    render();
  }

  async function deleteSelected() {
    if (state.pending) return;
    const sel = actionCamSelection(state.files, state.selected);
    if (!sel.count) return;
    if (!deleteArmed()) {
      state.deleteArmedAt = Date.now();
      setStatusMessage(STATUS_KEY, `Press "Confirm" to delete ${sel.label} (${sel.size}) from the GoPro SD card. This cannot be undone.`, "error", { force: true });
      render();
      return;
    }
    state.deleteArmedAt = 0;
    state.pending = "delete";
    render();
    setStatusMessage(STATUS_KEY, `Deleting ${sel.label} from the GoPro…`);
    try {
      await request("/api/actioncam/media/delete", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ files: sel.refs }),
      });
    } catch (error) {
      setStatusMessage(STATUS_KEY, `GoPro delete failed: ${error?.message || "no response"}.`, "error", { force: true });
    }
    // Read the card back and report only what is actually gone.
    try {
      const resp = await request("/api/actioncam/media");
      const data = await resp.json();
      state.files = Array.isArray(data?.files) ? data.files : [];
      const left = new Set(state.files.map((f) => `${f.folder}/${f.name}`));
      const gone = sel.refs.filter((r) => !left.has(`${r.folder}/${r.name}`)).length;
      state.selected = new Set([...state.selected].filter((k) => left.has(k)));
      if (state.playing && !left.has(state.playing)) {
        state.playing = "";
        const player = $("actioncam-player");
        player?.removeAttribute("src");
        if (player) player.hidden = true;
      }
      if (gone === sel.count) {
        setStatusMessage(STATUS_KEY, `Deleted ${sel.label} (${sel.size}) from the GoPro SD card.`, "ok", { force: true });
      } else {
        setStatusMessage(STATUS_KEY, `GoPro deleted ${gone} of ${sel.label}; the rest are still on the card.`, "error", { force: true });
      }
    } catch (error) {
      setStatusMessage(STATUS_KEY, `GoPro delete: could not read the card back: ${error?.message || "no response"}.`, "error", { force: true });
    } finally {
      state.pending = "";
      render();
    }
  }

  function openFile(row) {
    if (!row.video) {
      globalThis.open?.(row.viewUrl, "_blank", "noopener");
      return;
    }
    const player = $("actioncam-player");
    if (!player) return;
    state.playing = row.key;
    player.setAttribute("src", row.viewUrl);
    player.hidden = false;
    setStatusMessage(STATUS_KEY, `Loading ${row.title} from the GoPro…`);
    render();
  }

  async function loadFiles() {
    if (state.pending) return;
    state.pending = "files";
    render();
    try {
      const resp = await request("/api/actioncam/media");
      const data = await resp.json();
      state.files = Array.isArray(data?.files) ? data.files : [];
      setStatusMessage(STATUS_KEY, `GoPro SD card: ${state.files.length} file${state.files.length === 1 ? "" : "s"}.`, "ok", { force: true });
    } catch (error) {
      setStatusMessage(STATUS_KEY, `GoPro recordings failed: ${error?.message || "no response"}.`, "error", { force: true });
    } finally {
      state.pending = "";
      render();
    }
  }

  function renderPreview(snap, cam, readOnly, busy) {
    const img = $("actioncam-preview-img");
    const at = snap.preview_at || "";
    if (img) {
      if (at) {
        const src = `/api/actioncam/preview?t=${encodeURIComponent(at)}`;
        if (img.getAttribute("src") !== src) img.setAttribute("src", src);
        img.hidden = false;
      } else {
        img.hidden = true;
      }
    }
    const recording = !!(cam?.recording || cam?.encoding);
    let note = "No preview photo yet. It takes one photo to show framing and settings, then puts the camera back in its mode.";
    if (at) {
      const t = new Date(at);
      const when = Number.isNaN(t.getTime()) ? "" : ` at ${t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`;
      note = `Photo taken${when}. It is also saved on the SD card.`;
    }
    if (recording) note += " A new preview can be taken when the camera is not recording.";
    setTextIfChanged($("actioncam-preview-note"), note);
    const button = $("actioncam-preview");
    if (button) {
      button.disabled = readOnly || busy || recording;
      setBusy(button, state.pending === "preview");
    }
  }

  function renderPolicy(readOnly, cam) {
    const p = state.policyDraft;
    if (!p) return;
    setTextIfChanged($("actioncam-job-summary"), actionCamPolicySummary(state.data?.automation?.policy));
    const disabled = readOnly || state.policySaving;
    const auto = $("actioncam-auto");
    if (auto) { auto.checked = !!p.enabled; auto.disabled = disabled; }
    for (const button of document.querySelectorAll("[data-actioncam-policy-mode]")) {
      button.setAttribute("aria-pressed", String(button.dataset.actioncamPolicyMode === p.mode));
      button.disabled = disabled || !p.enabled;
    }
    setTextIfChanged($("actioncam-policy-explain"), p.enabled ? actionCamModeExplain(p.mode, p.interval_seconds, cam) : "");
    const interval = $("actioncam-policy-interval");
    if (interval) {
      if (document.activeElement !== interval) interval.value = String(p.interval_seconds);
      interval.disabled = disabled || !p.enabled || p.mode === "video";
    }
    const clip = $("actioncam-clip-seconds");
    if (clip) {
      if (document.activeElement !== clip) clip.value = String(p.clip_seconds);
      clip.disabled = disabled || !p.enabled || p.mode === "video";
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
      box.disabled = disabled || !p.enabled || (needsClips && (!p.clip_seconds || p.mode === "video"));
    }
    const dirty = $("actioncam-policy-dirty");
    if (dirty) dirty.hidden = !state.policyDirty;
    setTextIfChanged($("actioncam-policy-when"), state.policyDirty ? actionCamSaveEffect(state.data, p) : "");
    const save = $("actioncam-policy-save");
    if (save) {
      save.disabled = disabled || !state.policyDirty;
      setBusy(save, state.policySaving);
    }
  }

  async function runAction(name, url, opts, verify, pendingText) {
    const isPolicy = name === "policy";
    if (isPolicy ? state.policySaving : state.pending) return;
    if (isPolicy) state.policySaving = true;
    else { state.pending = name; state.pendingSince = Date.now(); startTick(); }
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
      setStatusMessage(STATUS_KEY, `GoPro ${name} failed: ${error?.message || "no response"}.`, "error", { force: true });
    } finally {
      if (isPolicy) state.policySaving = false;
      else { state.pending = ""; state.pendingSince = 0; stopTick(); }
      if (isPolicy && !state.policyDirty && state.data?.automation?.policy) {
        state.policyDraft = { ...state.data.automation.policy };
      }
      render();
    }
  }

  function startTick() {
    if (state.tick) return;
    state.tick = setIntervalRef(() => renderProgress(), 1000);
  }

  function stopTick() {
    if (state.tick) clearIntervalRef(state.tick);
    state.tick = null;
  }

  const post = { method: "POST" };

  function connectOrDisconnect() {
    if (state.data?.camera?.enabled) {
      runAction("disconnect", "/api/actioncam/disconnect", post,
        (d) => (!d.camera?.enabled ? [true, "GoPro disconnected."] : [false, "GoPro is still connected."]),
        "Disconnecting GoPro…");
    } else {
      runAction("connect", "/api/actioncam/connect", post,
        (d) => (d.camera?.link === "online"
          ? [true, `GoPro connected over ${d.camera.transport === "usb" ? "USB" : "Wi-Fi"} · battery ${d.camera.camera?.battery_percent ?? "?"}%.`]
          : [false, "GoPro did not come online."]),
        "Connecting to GoPro (USB, else Wi-Fi; may wake it over Bluetooth)…");
    }
  }

  function takePreview() {
    const before = state.data?.camera?.preview_at || "";
    runAction("preview", "/api/actioncam/preview", post,
      (d) => (d.camera?.preview_at && d.camera.preview_at !== before
        ? [true, "GoPro preview photo taken."]
        : [false, "GoPro did not take a preview photo."]),
      "Taking GoPro preview photo…");
  }

  function startCapture() {
    const mode = state.manualMode;
    const body = { mode };
    if (mode !== "video") body.interval_seconds = Number(state.manualInterval);
    runAction("start", "/api/actioncam/start", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) },
      (d) => {
        const cam = d.camera?.camera;
        return cam?.recording && cam.mode === mode
          ? [true, `GoPro recording ${actionCamModeLabel(mode).toLowerCase()}.`]
          : [false, "GoPro did not report recording."];
      },
      `Starting ${actionCamModeLabel(mode).toLowerCase()}…`);
  }

  function stopCapture() {
    runAction("stop", "/api/actioncam/stop", post,
      (d) => (d.camera?.camera && !d.camera.camera.recording
        ? [true, "GoPro stopped; file saved."]
        : [false, "GoPro still reports recording."]),
      "Stopping GoPro…");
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

  function closeModal() {
    const modal = $("actioncam-modal");
    if (modal?.open) modal.close();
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
    bindButtonAction($("actioncam-close"), closeModal);
    for (const button of document.querySelectorAll("[data-actioncam-tab]")) {
      bindButtonAction(button, () => selectTab(button.dataset.actioncamTab));
    }
    // A tap on the backdrop (outside the dialog box) closes it. The press
    // must start there too, so a drag out of a scrolling list does not.
    const modalEl = $("actioncam-modal");
    let backdropPress = false;
    const outside = (event) => {
      const r = modalEl?.getBoundingClientRect?.();
      if (!r || event.target !== modalEl) return false;
      return event.clientX < r.left || event.clientX > r.right || event.clientY < r.top || event.clientY > r.bottom;
    };
    modalEl?.addEventListener("pointerdown", (event) => { backdropPress = outside(event); });
    modalEl?.addEventListener("click", (event) => {
      if (backdropPress && outside(event)) closeModal();
      backdropPress = false;
    });
    bindButtonAction($("actioncam-connect"), connectOrDisconnect);
    bindButtonAction($("actioncam-refresh"), () => runAction("refresh", "/api/actioncam/refresh", post,
      (d) => (d.camera?.link === "online" ? [true, "GoPro status updated."] : [false, "GoPro did not answer."]),
      "Reading GoPro status…"));
    bindButtonAction($("actioncam-preview"), takePreview);
    bindButtonAction($("actioncam-files-load"), loadFiles);
    bindButtonAction($("actioncam-files-all"), toggleAll);
    bindButtonAction($("actioncam-files-delete"), deleteSelected);
    bindButtonAction($("actioncam-resume"), () => runAction("resume", "/api/actioncam/resume", post,
      (d) => (d.automation?.phase !== "manual" ? [true, "Job recording resumed."] : [false, "Job recording did not resume."]),
      "Handing the GoPro back to job recording…"));
    $("actioncam-player")?.addEventListener("error", () => {
      setStatusMessage(STATUS_KEY, "GoPro video could not be played. The camera does not hand out files while it records; stop the recording and try again.", "error", { force: true });
    });
    $("actioncam-player")?.addEventListener("loadedmetadata", () => {
      setStatusMessage(STATUS_KEY, "GoPro video ready.", "ok", { force: true });
    });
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
    stopTick();
  }

  return { load, bind, render, stop, state };
}

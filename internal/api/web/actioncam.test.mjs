import test from "node:test";
import assert from "node:assert/strict";
import { actionCamProgress, actionCamSelection, actionCamFileRows, actionCamIntervalLabel, actionCamModeExplain, actionCamNow, actionCamPolicySummary, actionCamReadout, actionCamSaveEffect, mountActionCam } from "./modules/actioncam.js";

const policy = {
  enabled: true, mode: "timelapse_video", interval_seconds: 1, clip_seconds: 15,
  clip_at_start: true, clip_at_tool_change: true, clip_near_end: true, near_end_percent: 97,
  stop_on_hold: true, min_clip_battery_percent: 25, min_clip_free_mb: 2000, min_capture_free_mb: 300,
};

function camState(over = {}) {
  return {
    configured: true,
    camera: {
      configured: true, enabled: true, transport: "usb", link: "online", interval_choices: [0.5, 1, 2, 5, 10, 30, 60, 120, 300, 1800, 3600],
      camera: { mode: "timelapse_photo", recording: false, encoding: false, recording_seconds: 0, battery_percent: 44, hot: false,
        remaining_space_mb: 14945, remaining_video_seconds: 1815, timelapse_video_interval_seconds: 1, timelapse_photo_interval_seconds: 2 },
      ...over.camera,
    },
    automation: { policy: { ...policy }, job_active: false, phase: "idle", ...over.automation },
  };
}

function fakeElement(id, extra = {}) {
  const attrs = new Map();
  const listeners = new Map();
  return {
    id, hidden: false, disabled: false, checked: false, value: "", textContent: "", open: false,
    dataset: {}, children: [],
    classList: { set: new Set(), toggle(c, on) { if (on) this.set.add(c); else this.set.delete(c); }, contains(c) { return this.set.has(c); } },
    setAttribute(k, v) { attrs.set(k, String(v)); if (k === "open") this.open = true; },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    addEventListener(type, fn) { listeners.set(type, fn); },
    dispatch(type, event = {}) { listeners.get(type)?.({ target: this, ...event }); },
    replaceChildren(...kids) { this.children = kids; },
    append(...kids) { this.children.push(...kids); },
    showModal() { this.open = true; },
    close() { this.open = false; listeners.get("close")?.({ target: this }); },
    ...extra,
  };
}

function makeHarness(responses) {
  const ids = ["dashboard-actioncam-open", "actioncam-modal", "actioncam-close", "actioncam-link", "actioncam-mode", "actioncam-recording",
    "actioncam-battery", "actioncam-storage", "actioncam-job", "actioncam-connect", "actioncam-refresh", "actioncam-interval", "actioncam-start",
    "actioncam-stop", "actioncam-auto", "actioncam-policy-interval", "actioncam-clip-seconds", "actioncam-clip-start", "actioncam-clip-tool",
    "actioncam-clip-end", "actioncam-stop-on-hold", "actioncam-policy-save", "actioncam-now", "actioncam-headline", "actioncam-detail",
    "actioncam-preview", "actioncam-preview-img", "actioncam-preview-note", "actioncam-manual-explain", "actioncam-job-summary",
    "actioncam-policy-explain", "actioncam-policy-dirty", "actioncam-now-actions", "actioncam-resume", "actioncam-policy-when",
    "actioncam-files-note", "actioncam-player", "actioncam-files", "actioncam-files-load", "actioncam-files-all", "actioncam-files-delete", "actioncam-files-summary", "dashboard-actioncam-label"];
  const els = Object.fromEntries(ids.map((id) => [id, fakeElement(id)]));
  const modeButtons = ["timelapse_video", "timelapse_photo", "video"].map((m) => { const b = fakeElement("m-" + m); b.dataset.actioncamMode = m; return b; });
  const policyButtons = ["timelapse_video", "timelapse_photo", "video"].map((m) => { const b = fakeElement("p-" + m); b.dataset.actioncamPolicyMode = m; return b; });
  const documentRef = {
    hidden: false, activeElement: null,
    getElementById: (id) => els[id] || null,
    querySelectorAll: (sel) => (sel === "[data-actioncam-mode]" ? modeButtons : sel === "[data-actioncam-policy-mode]" ? policyButtons : []),
    createElement: (tag) => fakeElement(tag),
  };
  const calls = [];
  const statuses = [];
  const handlers = new Map();
  const cam = mountActionCam({
    documentRef,
    request: async (url, opts = {}) => {
      calls.push({ url, method: opts.method || "GET", body: opts.body ? JSON.parse(opts.body) : null });
      const next = responses(url, opts);
      if (next instanceof Error) throw next;
      return { json: async () => next };
    },
    setStatusMessage: (key, text, kind = "") => statuses.push({ key, text, kind }),
    bindButtonAction: (el, fn) => { if (el) handlers.set(el.id, fn); },
    setTextIfChanged: (el, text) => { if (el) el.textContent = text; },
    setIntervalRef: () => 1,
    clearIntervalRef: () => {},
  });
  cam.bind();
  const click = async (id) => { await handlers.get(id)?.({}); };
  return { cam, els, modeButtons, policyButtons, calls, statuses, click };
}

test("readout formats camera state for the panel", () => {
  const r = actionCamReadout(camState({ camera: { camera: { mode: "timelapse_video", recording: true, recording_seconds: 75, battery_percent: 30, hot: true,
    remaining_space_mb: 2500, remaining_video_seconds: 3700, timelapse_video_interval_seconds: 0.5 } } }));
  assert.equal(r.link, "Online · USB");
  assert.equal(actionCamReadout(camState({ camera: { transport: "usb" } })).link, "Online · USB");
  assert.equal(actionCamReadout(camState({ camera: { transport: "wifi" } })).link, "Online · Wi-Fi");
  assert.equal(r.mode, "Time-lapse video · 0.5 s");
  assert.equal(r.battery, "30% · hot");
  assert.equal(actionCamReadout(camState({ camera: { camera: { battery_percent: 5 } } })).battery, "5% · too low for clips");
  assert.equal(r.storage, "2.5 GB free · 1:01:40 video");
  assert.equal(r.recordingActive, true);
  assert.equal(actionCamIntervalLabel(300), "5 min");
  const offline = actionCamReadout(camState({ camera: { link: "offline" } }));
  assert.equal(offline.link, "Offline");
  assert.equal(offline.battery, "-");
});

test("panel stays hidden when the action camera is not configured", async () => {
  const h = makeHarness(() => ({ configured: false, camera: { link: "idle" }, automation: { policy } }));
  h.els["dashboard-actioncam-open"].hidden = false;
  await h.cam.load();
  assert.equal(h.els["dashboard-actioncam-open"].hidden, true);
});

test("start sends the selected mode and interval and reports only a verified result", async () => {
  let recording = false;
  const h = makeHarness((url) => {
    if (url === "/api/actioncam/start") recording = true;
    return camState({ camera: { camera: { mode: recording ? "timelapse_photo" : "video", recording, battery_percent: 44, remaining_space_mb: 1000 } } });
  });
  await h.cam.load();
  assert.equal(h.els["dashboard-actioncam-open"].hidden, false);
  assert.equal(h.els["actioncam-interval"].children.length, 11);
  await h.click("m-timelapse_photo");
  h.cam.state.manualInterval = 10;
  await h.click("actioncam-start");
  const start = h.calls.find((c) => c.url === "/api/actioncam/start");
  assert.deepEqual(start.body, { mode: "timelapse_photo", interval_seconds: 10 });
  const last = h.statuses.at(-1);
  assert.equal(last.key, "actioncam");
  assert.equal(last.kind, "ok");
  assert.match(last.text, /recording time-lapse photo/);
  assert.equal(h.els["dashboard-actioncam-open"].classList.contains("is-recording"), true);
  assert.match(h.els["dashboard-actioncam-label"].textContent, /^GoPro · REC \d+:\d\d$/);
  assert.equal(h.els["actioncam-start"].disabled, false);
});

test("start reports failure when the camera does not confirm recording", async () => {
  const h = makeHarness(() => camState());
  await h.cam.load();
  await h.click("actioncam-start");
  assert.equal(h.statuses.at(-1).kind, "error");
  assert.match(h.statuses.at(-1).text, /did not report recording/);
});

test("request errors land in the bottom status bar", async () => {
  const h = makeHarness((url) => (url === "/api/actioncam/connect" ? new Error("ble: camera not found") : camState({ camera: { enabled: false, link: "idle" } })));
  await h.cam.load();
  assert.equal(h.els["actioncam-connect"].textContent, "Connect");
  await h.click("actioncam-connect");
  assert.equal(h.statuses.at(-1).kind, "error");
  assert.match(h.statuses.at(-1).text, /connect failed: ble: camera not found/);
  assert.equal(h.els["actioncam-connect"].disabled, false);
});

test("a live poll does not overwrite an unsaved policy draft", async () => {
  const h = makeHarness(() => camState());
  await h.cam.load();
  h.els["actioncam-clip-seconds"].value = "30";
  h.els["actioncam-clip-seconds"].dispatch("change");
  assert.equal(h.cam.state.policyDraft.clip_seconds, 30);
  await h.cam.load();
  assert.equal(h.cam.state.policyDraft.clip_seconds, 30);
  assert.equal(h.els["actioncam-policy-save"].disabled, false);
});

test("policy save is confirmed against the stored policy", async () => {
  let stored = { ...policy };
  const h = makeHarness((url, opts) => {
    if (url === "/api/actioncam/policy") stored = JSON.parse(opts.body);
    return camState({ automation: { policy: { ...stored } } });
  });
  await h.cam.load();
  await h.click("p-timelapse_photo");
  h.els["actioncam-auto"].checked = false;
  h.els["actioncam-auto"].dispatch("change");
  await h.click("actioncam-policy-save");
  assert.equal(stored.mode, "timelapse_photo");
  assert.equal(stored.enabled, false);
  assert.equal(h.statuses.at(-1).kind, "ok");
  assert.equal(h.cam.state.policyDirty, false);
  assert.equal(h.els["actioncam-policy-save"].disabled, true);
});

test("headline says what the camera is doing and why", () => {
  const rec = actionCamNow(camState({
    camera: { camera: { mode: "timelapse_video", recording: true, recording_seconds: 600, timelapse_video_interval_seconds: 1 } },
    automation: { job_active: true, phase: "timelapse" },
  }));
  assert.equal(rec.headline, "Recording the job · time-lapse video");
  assert.equal(rec.detail, "Running for 10:00 of real time · about 20 s of finished video so far (one frame every 1 s). To watch it so far, press Stop under Record now; the file is saved and you can resume job recording after.");
  assert.equal(rec.tone, "recording");
  assert.match(rec.detail, /press Stop under Record now/);
  const manual = actionCamNow(camState({ camera: { camera: { mode: "video", recording: true, recording_seconds: 3 } }, automation: { job_active: true, phase: "manual" } }));
  assert.equal(manual.headline, "Recording (started by hand) · video");
  assert.equal(manual.resume, true);
  const stopped = actionCamNow(camState({ automation: { job_active: true, phase: "manual" } }));
  assert.equal(stopped.headline, "Job running · camera stopped by hand");
  assert.equal(stopped.resume, true);
  const stuck = actionCamNow(camState({ automation: { job_active: true, phase: "idle", last_error: "start timelapse_video: camera mode change did not complete within 15s" } }));
  assert.equal(stuck.headline, "Job running · camera not recording");
  assert.equal(stuck.tone, "warn");
  assert.match(stuck.detail, /mode change did not complete.*retries by itself/);
  assert.equal(actionCamNow(camState()).headline, "Ready · not recording");
  assert.equal(actionCamNow(camState({ camera: { enabled: false, link: "idle" } })).headline, "Not connected");
  const off = actionCamNow(camState({ camera: { link: "offline", last_error: "ble: camera not found" } }));
  assert.equal(off.headline, "Camera not reachable");
  assert.match(off.detail, /^ble: camera not found\. Sensei keeps retrying/);
});

test("modes and the saved job policy are explained in words", () => {
  assert.equal(actionCamModeExplain("timelapse_video", 1),
    "Takes one frame every 1 s and builds a 30 fps video in the camera: 1 hour of machining becomes 2 min of video.");
  assert.equal(actionCamModeExplain("timelapse_photo", 5), "Saves a separate photo every 5 s: 1 hour gives 720 photos.");
  assert.match(actionCamModeExplain("video", 0, { remaining_video_seconds: 1815 }), /room for about 30 min 15 s/);
  assert.equal(actionCamPolicySummary(policy),
    "When a file job starts, Sensei records time-lapse video (one frame every 1 s) until it ends. It adds 15 s real-time clips at the start, each tool change and near the end (only with at least 25% battery). Recording pauses while the job is held.");
  assert.match(actionCamPolicySummary({ ...policy, enabled: false }), /^Off: file jobs are not recorded/);
  assert.equal(actionCamPolicySummary({ ...policy, mode: "video", stop_on_hold: false }), "When a file job starts, Sensei records real-time video until it ends.");
});

test("preview photo is taken on request and shown; refused while recording", async () => {
  let previewAt = "";
  let recording = false;
  const h = makeHarness((url) => {
    if (url === "/api/actioncam/preview") previewAt = "2026-12-05T19:00:00+01:00";
    return camState({ camera: { preview_at: previewAt || undefined, camera: { recording } } });
  });
  await h.cam.load();
  assert.equal(h.els["actioncam-preview-img"].hidden, true);
  assert.equal(h.els["actioncam-preview"].disabled, false);
  await h.click("actioncam-preview");
  assert.equal(h.calls.at(-1).url, "/api/actioncam/preview");
  assert.equal(h.calls.at(-1).method, "POST");
  assert.equal(h.statuses.at(-1).kind, "ok");
  assert.equal(h.els["actioncam-preview-img"].hidden, false);
  assert.match(h.els["actioncam-preview-img"].getAttribute("src"), /^\/api\/actioncam\/preview\?t=/);
  assert.match(h.els["actioncam-preview-note"].textContent, /^Photo taken/);
  recording = true;
  await h.cam.load();
  assert.equal(h.els["actioncam-preview"].disabled, true);
  assert.match(h.els["actioncam-preview-note"].textContent, /when the camera is not recording/);
});

test("unsaved job settings are marked until saved", async () => {
  const h = makeHarness(() => camState());
  await h.cam.load();
  assert.equal(h.els["actioncam-policy-dirty"].hidden, true);
  await h.click("p-timelapse_photo");
  assert.equal(h.els["actioncam-policy-dirty"].hidden, false);
  assert.match(h.els["actioncam-policy-explain"].textContent, /^Saves a separate photo/);
  assert.match(h.els["actioncam-job-summary"].textContent, /records time-lapse video/);
});

test("save effect explains what Save does during a job", () => {
  assert.equal(actionCamSaveEffect(camState(), policy), "Saved settings are used from the next file job.");
  const running = camState({ camera: { camera: { recording: true } }, automation: { job_active: true, phase: "timelapse" } });
  assert.match(actionCamSaveEffect(running, policy), /^A job is running: Save applies now\. The current file is closed/);
  assert.match(actionCamSaveEffect(running, { ...policy, enabled: false }), /Save stops the recording now\. The file is kept/);
  assert.match(actionCamSaveEffect(camState({ automation: { job_active: true, phase: "manual" } }), policy), /after Resume job recording/);
});

test("resume button hands the camera back to the job", async () => {
  let phase = "manual";
  const h = makeHarness((url) => {
    if (url === "/api/actioncam/resume") phase = "timelapse";
    return camState({ automation: { job_active: true, phase } });
  });
  await h.cam.load();
  assert.equal(h.els["actioncam-now-actions"].hidden, false);
  await h.click("actioncam-resume");
  assert.equal(h.calls.at(-1).url, "/api/actioncam/resume");
  assert.equal(h.statuses.at(-1).kind, "ok");
  assert.equal(h.els["actioncam-now-actions"].hidden, true);
});

test("recordings are listed newest first with play and download", async () => {
  const files = [
    { folder: "100GOPRO", name: "GOPR0026.JPG", size_bytes: 3942405, created_at: "2026-12-05T11:12:44+01:00" },
    { folder: "100GOPRO", name: "GH010027.MP4", size_bytes: 128491818, created_at: "2026-12-05T18:45:14+01:00" },
  ];
  const rows = actionCamFileRows(files);
  assert.deepEqual(rows.map((r) => r.title), ["GH010027.MP4", "GOPR0026.JPG"]);
  assert.equal(rows[0].viewUrl, "/api/actioncam/media/100GOPRO/GH010027.MP4?inline=1");
  assert.equal(rows[0].downloadUrl, "/api/actioncam/media/100GOPRO/GH010027.MP4");
  assert.match(rows[0].meta, /^Video · .* · 128 MB$/);
  assert.match(actionCamFileRows([{ folder: "100GOPRO", name: "G0010009.JPG", size_bytes: 25866770, photos: 11 }])[0].meta, /^Photo group · 11 photos · 26 MB$/);
  let recording = false;
  const h = makeHarness((url) => (url === "/api/actioncam/media" ? { files } : camState({ camera: { camera: { recording } } })));
  await h.cam.load();
  await h.click("actioncam-files-load");
  const list = h.els["actioncam-files"].children;
  assert.equal(list.length, 2);
  const [, play, download] = list[0].children;
  assert.equal(play.textContent, "Play");
  assert.equal(download.getAttribute("href"), "/api/actioncam/media/100GOPRO/GH010027.MP4");
  play.dispatch("click");
  assert.equal(h.els["actioncam-player"].hidden, false);
  assert.equal(h.els["actioncam-player"].getAttribute("src"), "/api/actioncam/media/100GOPRO/GH010027.MP4?inline=1");
  recording = true;
  await h.cam.load();
  assert.equal(h.els["actioncam-files"].children[0].children[1].disabled, true);
  assert.match(h.els["actioncam-files-note"].textContent, /does not hand out or delete files while it records/);
});

test("selection sums up the card and the files ticked for deleting", () => {
  const files = [
    { folder: "100GOPRO", name: "GOPR0026.JPG", size_bytes: 4000000 },
    { folder: "100GOPRO", name: "GH010027.MP4", size_bytes: 128000000 },
  ];
  const none = actionCamSelection(files, new Set());
  assert.equal(none.summary, "2 files · 132 MB on the card");
  assert.equal(none.count, 0);
  const one = actionCamSelection(files, new Set(["100GOPRO/GH010027.MP4"]));
  assert.equal(one.summary, "2 files · 132 MB on the card · 1 selected (128 MB)");
  assert.deepEqual(one.refs, [{ folder: "100GOPRO", name: "GH010027.MP4" }]);
  assert.equal(one.label, "1 file");
  assert.equal(actionCamSelection(files, new Set(["100GOPRO/GOPR0026.JPG", "100GOPRO/GH010027.MP4"])).allSelected, true);
});

test("delete needs a second press, sends the ticked files and reports what is gone", async () => {
  let files = [
    { folder: "100GOPRO", name: "GOPR0026.JPG", size_bytes: 4000000, created_at: "2026-12-05T11:12:44+01:00" },
    { folder: "100GOPRO", name: "GH010027.MP4", size_bytes: 128000000, created_at: "2026-12-05T18:45:14+01:00" },
  ];
  const h = makeHarness((url, opts) => {
    if (url === "/api/actioncam/media/delete") {
      const gone = new Set(JSON.parse(opts.body).files.map((f) => f.name));
      files = files.filter((f) => !gone.has(f.name));
      return { deleted: gone.size };
    }
    return url === "/api/actioncam/media" ? { files } : camState();
  });
  await h.cam.load();
  await h.click("actioncam-files-load");
  assert.equal(h.els["actioncam-files-delete"].disabled, true);
  const box = h.els["actioncam-files"].children[1].children[0].children[0];
  box.dispatch("change", { target: { checked: true } });
  assert.equal(h.els["actioncam-files-delete"].textContent, "Delete 1 file");
  assert.match(h.els["actioncam-files-summary"].textContent, /1 selected \(4\.0 MB\)/);
  await h.click("actioncam-files-delete");
  assert.equal(h.calls.filter((c) => c.url === "/api/actioncam/media/delete").length, 0, "first press only arms");
  assert.equal(h.els["actioncam-files-delete"].textContent, "Confirm: delete 1 file");
  assert.match(h.statuses.at(-1).text, /cannot be undone/);
  await h.click("actioncam-files-delete");
  const del = h.calls.find((c) => c.url === "/api/actioncam/media/delete");
  assert.deepEqual(del.body, { files: [{ folder: "100GOPRO", name: "GOPR0026.JPG" }] });
  assert.equal(h.statuses.at(-1).text, "Deleted 1 file (4.0 MB) from the GoPro SD card.");
  assert.equal(h.els["actioncam-files"].children.length, 1);
  assert.equal(h.els["actioncam-files-delete"].disabled, true);
});

test("delete controls are off while the camera records", async () => {
  const files = [{ folder: "100GOPRO", name: "GH010027.MP4", size_bytes: 1, created_at: "2026-12-05T18:45:14+01:00" }];
  let recording = false;
  const h = makeHarness((url) => (url === "/api/actioncam/media" ? { files } : camState({ camera: { camera: { recording } } })));
  await h.cam.load();
  await h.click("actioncam-files-load");
  h.els["actioncam-files"].children[0].children[0].children[0].dispatch("change", { target: { checked: true } });
  assert.equal(h.els["actioncam-files-delete"].disabled, false);
  recording = true;
  await h.cam.load();
  assert.equal(h.els["actioncam-files-delete"].disabled, true);
  assert.equal(h.els["actioncam-files-all"].disabled, true);
});

test("job settings save while a slow camera command is still running", async () => {
  let stored = { ...policy };
  let releaseConnect;
  const h = makeHarness((url, opts) => {
    if (url === "/api/actioncam/refresh") return new Promise((resolve) => { releaseConnect = () => resolve(camState()); });
    if (url === "/api/actioncam/policy") stored = JSON.parse(opts.body);
    return camState({ automation: { policy: { ...stored } } });
  });
  await h.cam.load();
  h.click("actioncam-refresh");
  assert.equal(h.cam.state.pending, "refresh");
  h.els["actioncam-auto"].checked = false;
  h.els["actioncam-auto"].dispatch("change");
  assert.equal(h.els["actioncam-policy-save"].disabled, false);
  await h.click("actioncam-policy-save");
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.equal(stored.enabled, false, "the save reached the server");
  assert.equal(h.cam.state.policyDirty, false);
  assert.equal(h.els["actioncam-policy-dirty"].hidden, true);
  releaseConnect();
});

test("progress names the server phase and how long this press has waited", () => {
  assert.equal(actionCamProgress(camState(), ""), null);
  const waking = actionCamProgress(camState({ camera: { action: "waking" } }), "start", 12.4);
  assert.match(waking.text, /Waking the camera over Bluetooth/);
  assert.match(waking.hint, /^12 s · .*up to a minute/);
  const own = actionCamProgress(camState(), "start", 0);
  assert.equal(own.text, "Starting the recording…");
  assert.equal(own.hint, "");
  // Another device's start still shows here.
  assert.match(actionCamProgress(camState({ camera: { action: "mode" } }), "").text, /Switching camera mode/);
});

test("while recording only Stop is offered, and Start comes back after", async () => {
  let recording = true;
  const h = makeHarness((url) => {
    if (url === "/api/actioncam/stop") recording = false;
    return camState({ camera: { camera: { mode: "timelapse_video", recording, battery_percent: 50, remaining_space_mb: 1000 } } });
  });
  await h.cam.load();
  assert.equal(h.els["actioncam-start"].hidden, true);
  assert.equal(h.els["actioncam-stop"].hidden, false);
  await h.click("actioncam-stop");
  assert.equal(h.els["actioncam-start"].hidden, false);
  assert.equal(h.els["actioncam-stop"].hidden, true);
});

test("continuous video is a job recording without clip warnings", () => {
  const continuous = { ...policy, mode: "video", keep_capture_after_job: true };
  const data = camState({
    camera: { camera: { mode: "video", recording: true, battery_percent: 5 } },
    automation: { job_active: true, phase: "video", policy: continuous },
  });
  assert.equal(actionCamReadout(data).battery, "5%");
  assert.match(actionCamNow(data).headline, /Recording the job/);
  assert.doesNotMatch(actionCamPolicySummary(continuous), /clips|until it ends/);
  assert.match(actionCamPolicySummary(continuous), /continues after/);
});

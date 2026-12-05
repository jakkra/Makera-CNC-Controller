import test from "node:test";
import assert from "node:assert/strict";
import { actionCamIntervalLabel, actionCamReadout, mountActionCam } from "./modules/actioncam.js";

const policy = {
  enabled: true, mode: "timelapse_video", interval_seconds: 1, clip_seconds: 15,
  clip_at_start: true, clip_at_tool_change: true, clip_near_end: true, near_end_percent: 97,
  stop_on_hold: true, min_clip_battery_percent: 25, min_clip_free_mb: 2000, min_capture_free_mb: 300,
};

function camState(over = {}) {
  return {
    configured: true,
    camera: {
      configured: true, enabled: true, link: "online", interval_choices: [0.5, 1, 2, 5, 10, 30, 60, 120, 300, 1800, 3600],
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
    showModal() { this.open = true; },
    close() { this.open = false; listeners.get("close")?.({ target: this }); },
    ...extra,
  };
}

function makeHarness(responses) {
  const ids = ["dashboard-actioncam-open", "actioncam-modal", "actioncam-close", "actioncam-link", "actioncam-mode", "actioncam-recording",
    "actioncam-battery", "actioncam-storage", "actioncam-job", "actioncam-connect", "actioncam-refresh", "actioncam-interval", "actioncam-start",
    "actioncam-stop", "actioncam-auto", "actioncam-policy-interval", "actioncam-clip-seconds", "actioncam-clip-start", "actioncam-clip-tool",
    "actioncam-clip-end", "actioncam-stop-on-hold", "actioncam-policy-save"];
  const els = Object.fromEntries(ids.map((id) => [id, fakeElement(id)]));
  const modeButtons = ["timelapse_video", "timelapse_photo", "video"].map((m) => { const b = fakeElement("m-" + m); b.dataset.actioncamMode = m; return b; });
  const policyButtons = ["timelapse_video", "timelapse_photo", "video"].map((m) => { const b = fakeElement("p-" + m); b.dataset.actioncamPolicyMode = m; return b; });
  const documentRef = {
    hidden: false, activeElement: null,
    getElementById: (id) => els[id] || null,
    querySelectorAll: (sel) => (sel === "[data-actioncam-mode]" ? modeButtons : sel === "[data-actioncam-policy-mode]" ? policyButtons : []),
    createElement: () => ({ value: "", textContent: "" }),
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
  assert.equal(r.link, "Online");
  assert.equal(actionCamReadout(camState({ camera: { transport: "usb" } })).link, "Online · USB");
  assert.equal(actionCamReadout(camState({ camera: { transport: "wifi" } })).link, "Online · Wi-Fi");
  assert.equal(r.mode, "Time-lapse video · 0.5 s");
  assert.equal(r.recording, "Recording 1:15");
  assert.equal(r.battery, "30% · hot");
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

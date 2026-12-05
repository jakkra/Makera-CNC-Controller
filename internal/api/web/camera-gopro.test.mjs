import test from "node:test";
import assert from "node:assert/strict";
import { dashboardMainCameraFeed, mountDashboardCamera } from "./modules/camera.js";

const webcam = { configured: true, stream_url: "/api/camera/external", health_configured: true, online: true };

test("main camera shows the GoPro only when chosen, offered and not recording", () => {
  const gopro = { configured: true, stream_url: "/api/actioncam/live", recording: false };
  assert.equal(dashboardMainCameraFeed("gopro", { external: webcam, gopro }).kind, "gopro");
  assert.equal(dashboardMainCameraFeed("external", { external: webcam, gopro }).kind, "external");
  assert.equal(dashboardMainCameraFeed("gopro", { external: webcam, gopro: { configured: false } }).kind, "external");
  const paused = dashboardMainCameraFeed("gopro", { external: webcam, gopro: { ...gopro, recording: true } });
  assert.equal(paused.kind, "external");
  assert.equal(paused.paused, true);
  assert.equal(dashboardMainCameraFeed("external", { external: webcam, gopro: { ...gopro, recording: true } }).paused, false);
});

function makeNodes() {
  const node = () => {
    const classes = new Set();
    return {
      dataset: {}, style: { setProperty() {} }, setAttribute(key, value) { this[key] = value; }, addEventListener() {}, hidden: false,
      classList: { toggle(name, on) { if (on) classes.add(name); else classes.delete(name); }, add(name) { classes.add(name); }, remove(name) { classes.delete(name); }, contains(name) { return classes.has(name); } },
    };
  };
  return new Map([
    ["dashboard-external-camera", node()], ["dashboard-builtin-camera", node()],
    ["dashboard-external-camera-state", node()], ["dashboard-external-camera-detail", node()],
    ["dashboard-external-camera-name", node()], ["dashboard-external-camera-source", { ...node(), hidden: true }],
    ["dashboard-external-camera-image", { ...node(), removeAttribute(key) { delete this[key]; } }],
  ]);
}

test("choosing the GoPro streams its live view and falls back to the webcam while it records", async (t) => {
  const nodes = makeNodes();
  const stored = new Map();
  let gopro = { configured: true, stream_url: "/api/actioncam/live", mode: "mjpeg", recording: false };
  const actions = new Map();
  const feature = mountDashboardCamera({
    getActiveTab: () => "dashboard", getReadOnly: () => false,
    documentRef: { hidden: false, getElementById: (id) => nodes.get(id) || null, querySelector: () => null },
    windowRef: { location: { href: "http://sensei.local/" }, localStorage: { getItem: (k) => stored.get(k) ?? null, setItem: (k, v) => stored.set(k, v) } },
    setTextIfChanged(el, text) { if (el) el.textContent = text; }, setStatusMessage() {},
    bindButtonAction(el, fn) { if (el) actions.set(el, fn); },
    request: async () => ({ json: async () => ({ external: webcam, builtin: { configured: false }, gopro }) }),
  });
  t.after(() => feature.stopDashboardExternalCamera());
  feature.bindDashboardCameraSwitches();
  await feature.loadDashboardCameras();
  const image = nodes.get("dashboard-external-camera-image");
  const button = nodes.get("dashboard-external-camera-source");
  assert.match(image.src, /api\/camera\/external/);
  assert.equal(button.hidden, false, "the GoPro switch is offered");
  assert.equal(button["aria-pressed"], "false");

  actions.get(button)({ stopPropagation() {} });
  assert.equal(stored.get("sensei.dashboard.main-camera-source"), "gopro");
  assert.match(image.src, /api\/actioncam\/live/);
  assert.equal(image.classList.contains("is-gopro"), true, "the GoPro picture is not turned like the webcam");
  assert.equal(button["aria-pressed"], "true");
  image.onload();
  assert.match(nodes.get("dashboard-external-camera-state").textContent, /GoPro live/);
  assert.equal(nodes.get("dashboard-external-camera-name").textContent, "GoPro");

  gopro = { ...gopro, recording: true };
  await feature.loadDashboardCameras();
  assert.match(image.src, /api\/camera\/external/, "the webcam takes over while the GoPro records");
  assert.equal(image.classList.contains("is-gopro"), false);
  assert.equal(nodes.get("dashboard-external-camera-name").textContent, "External camera · GoPro is recording");

  gopro = { ...gopro, recording: false };
  await feature.loadDashboardCameras();
  assert.match(image.src, /api\/actioncam\/live/, "the GoPro returns when it stops recording");

  actions.get(button)({ stopPropagation() {} });
  assert.match(image.src, /api\/camera\/external/);
  assert.equal(stored.get("sensei.dashboard.main-camera-source"), "external");
});

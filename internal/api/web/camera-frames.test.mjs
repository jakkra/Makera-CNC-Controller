import test from "node:test";
import assert from "node:assert/strict";
import { mountDashboardCamera } from "./modules/camera.js";

const z1 = { configured: true, stream_url: "/api/camera/builtin/ws" };
const external = { configured: true, stream_url: "/api/camera/external", frames_url: "/api/camera/external/ws", health_configured: true };

function dashboard(sources, t, readSources = () => structuredClone(sources)) {
  const timers = new Map(), nodes = new Map(), sockets = [], blobs = new Map(), actions = new Map(), notices = [];
  let tick = 0, id = 0, tab = "dashboard";
  const setTimer = (run, ms) => { timers.set(++id, { run, at: tick + ms }); return id; };
  const clearTimer = (timer) => timers.delete(timer);
  function advance(ms) {
    const end = tick + ms;
    for (;;) {
      const first = [...timers.entries()].sort((a, b) => a[1].at - b[1].at)[0];
      if (!first || first[1].at > end) break;
      timers.delete(first[0]);
      tick = first[1].at;
      first[1].run();
    }
    tick = end;
  }
  class Socket {
    constructor(url) { this.url = url; sockets.push(this); }
    sendFrame(data = "test") { this.onmessage({ data: new Blob([data]) }); }
    close() { this.closed = true; }
  }
  class URLs extends URL {
    static createObjectURL(blob) { const url = "blob:" + (++id); blobs.set(url, blob); return url; }
    static revokeObjectURL(url) { blobs.delete(url); }
  }
  function node(id) {
    if (!nodes.has(id)) {
      const classes = new Set();
      nodes.set(id, {
        dataset: {}, style: { setProperty() {} }, hidden: true, naturalWidth: 640, naturalHeight: 480,
        classList: { toggle(k, on) { on ? classes.add(k) : classes.delete(k); }, contains(k) { return classes.has(k); } },
        setAttribute(k,v) { this[k] = v; }, removeAttribute(k) { delete this[k]; }, addEventListener() {},
        showModal() { this.open = true; }, close() { this.open = false; },
      });
    }
    return nodes.get(id);
  }
  const camera = mountDashboardCamera({
    getActiveTab: () => tab, getReadOnly: () => false,
    documentRef: { hidden: false, getElementById: node, querySelector: () => null },
    windowRef: { location: { href: "https://example.test/" } },
    request: async (url, opts) => ({ json: async () => url === "/api/cameras" ? readSources(opts.signal)
      : { available: true, autofocus: false, absolute: opts?.method === "PUT" ? 15 : 30 } }),
    setTextIfChanged(el, text) { el.textContent = text; },
    setStatusMessage(...args) { notices.push(args); },
    bindButtonAction(el, fn) { actions.set(el, fn); },
    webSocketCtor: Socket, urlCtor: URLs, setTimer, clearTimer, now: () => tick,
  });
  const hide = () => { tab = "files"; camera.syncDashboardCameras(); };
  const show = () => { tab = "dashboard"; camera.syncDashboardCameras(); };
  t.after(hide);
  return { camera, sockets, blobs, node, advance, hide, show, timers, actions, notices };
}

test("Z1 goes live only on decode, keeps the displayed URL and drops excess pending frames", async (t) => {
  const { camera, sockets, blobs, node, hide, timers } = dashboard({ builtin: z1 }, t);
  await camera.loadDashboardCameras();
  const image = node("dashboard-builtin-camera-image"), badge = node("dashboard-builtin-camera-badge");
  const ws = sockets[0];
  assert.equal(ws.url, "wss://example.test/api/camera/builtin/ws");
  ws.sendFrame("first");
  const first = image.src;
  for (let i = 0; i < 100; i++) ws.sendFrame(String(i));
  assert.equal(image.src, first);
  assert.equal(blobs.size, 1);
  assert.equal(badge.textContent, "Connecting");
  image.onload();
  assert.equal(badge.textContent, "Live");
  assert.equal(image.hidden, false);
  assert.equal(blobs.size, 2);
  assert.equal(await blobs.get(image.src).text(), "99");
  assert.ok(blobs.has(first), "old frame must survive until the next decode");
  image.onload();
  assert.equal(blobs.size, 1);
  assert.ok(!blobs.has(first));
  const old = image.onload;
  hide();
  assert.equal(timers.size, 0);
  assert.equal(ws.closed, true);
  assert.equal(blobs.size, 0);
  old();
  assert.equal(image.hidden, true);
});

test("broken or frozen streams lose Live, release all blobs and reconnect", async (t) => {
  const { camera, sockets, blobs, node, advance } = dashboard({ builtin: z1 }, t);
  await camera.loadDashboardCameras();
  const image = node("dashboard-builtin-camera-image"), badge = node("dashboard-builtin-camera-badge");
  sockets[0].sendFrame();
  const lateLoad = image.onload;
  image.onerror();
  assert.equal(blobs.size, 0);
  assert.equal(badge.textContent, "Offline");
  advance(3000);
  assert.equal(sockets.length, 2);
  lateLoad();
  assert.equal(badge.textContent, "Connecting");
  sockets[1].sendFrame();
  image.onload();
  advance(5000);
  assert.match(badge.textContent, /Live · 5 s/);
  advance(3000);
  assert.equal(badge.textContent, "Stale");
  assert.equal(image.hidden, true);
  assert.equal(blobs.size, 0);
  assert.equal(sockets[1].closed, true);
  advance(3000);
  sockets[2].sendFrame();
  image.onload();
  assert.equal(badge.textContent, "Live");
  advance(8000);
  advance(3000);
  advance(12000);
  assert.equal(badge.textContent, "Offline", "no first frame");
});

test("a fallback image without streamer health is not Live and health alone cannot restore Live", async (t) => {
  const sources = { external: { ...external, online: false } };
  const { camera, sockets, node } = dashboard(sources, t);
  const image = node("dashboard-external-camera-image"), badge = node("dashboard-external-camera-badge");
  await camera.loadDashboardCameras();
  assert.equal(sockets.length, 0);
  sources.external.online = undefined;
  await camera.loadDashboardCameras();
  sockets[0].sendFrame("fallback");
  image.onload();
  assert.equal(badge.textContent, "Unknown");
  assert.equal(image.hidden, true);
  sources.external.online = true;
  await camera.loadDashboardCameras();
  assert.notEqual(badge.textContent, "Live");
  sockets[0].sendFrame();
  image.onload();
  assert.equal(badge.textContent, "Live");
  sources.external.online = undefined;
  await camera.loadDashboardCameras();
  assert.equal(badge.textContent, "Unknown");
  assert.equal(sockets.length, 1);
  sources.external.online = false;
  await camera.loadDashboardCameras();
  assert.equal(sockets[0].closed, true);
  assert.equal(badge.textContent, "Offline");
});

test("returning to Overview refreshes webcam health once before trusting video", async (t) => {
  let reads = 0, finish;
  const { camera, sockets, node, hide, show, advance } = dashboard({}, t, () => {
    if (++reads === 1) return { external: { ...external, online: true } };
    return new Promise(resolve => { finish = resolve; });
  });
  const image = node("dashboard-external-camera-image"), badge = node("dashboard-external-camera-badge");
  await camera.loadDashboardCameras();
  sockets[0].sendFrame();
  image.onload();
  assert.equal(badge.textContent, "Live");
  hide();
  advance(3600000);
  assert.equal(reads, 1);
  show();
  camera.syncDashboardCameras();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(reads, 2);
  assert.equal(sockets.length, 1, "do not reopen the stream on a cached online result");
  assert.equal(image.hidden, true);
  assert.equal(node("dashboard-external-camera-snapshot").disabled, true);
  finish({ external: { ...external, online: false } });
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(badge.textContent, "Offline");
  assert.equal(sockets.length, 1);
  advance(5000);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(reads, 3, "the regular health poll resumes");
  finish({ external: { ...external, online: true } });
  await new Promise(resolve => setImmediate(resolve));
  sockets[1].sendFrame();
  image.onload();
  assert.equal(badge.textContent, "Live");
});

test("a failed refresh on return cannot reuse an earlier in-flight health result", async (t) => {
  let reads = 0, staleSignal, finishStale;
  const online = { external: { ...external, online: true } };
  const { camera, sockets, node, hide, show } = dashboard({}, t, signal => {
    if (++reads === 1) return online;
    if (reads === 2) {
      staleSignal = signal;
      return new Promise(resolve => { finishStale = resolve; });
    }
    throw new Error("status unavailable");
  });
  await camera.loadDashboardCameras();
  hide();
  show();
  await new Promise(resolve => setImmediate(resolve));
  hide();
  assert.equal(staleSignal.aborted, true);
  show();
  await new Promise(resolve => setImmediate(resolve));
  finishStale(online);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(reads, 3, "a failed response must not trigger an immediate retry loop");
  sockets.at(-1).sendFrame("fallback");
  const image = node("dashboard-external-camera-image");
  image.onload();
  assert.equal(node("dashboard-external-camera-badge").textContent, "Unknown");
  assert.equal(image.hidden, true);
});

test("pending and queued fallback frames stay unverified after health recovers", async (t) => {
  const sources = { external: { ...external } };
  const { camera, sockets, node } = dashboard(sources, t);
  const image = node("dashboard-external-camera-image"), badge = node("dashboard-external-camera-badge");
  await camera.loadDashboardCameras();
  sockets[0].sendFrame("fallback");
  sockets[0].sendFrame("queued fallback");
  sources.external.online = true;
  await camera.loadDashboardCameras();
  for (let i = 0; i < 2; i++) {
    image.onload();
    assert.equal(badge.textContent, "Unknown");
    assert.equal(image.hidden, true);
  }
  sockets[0].sendFrame("before a second outage");
  sources.external.online = undefined;
  await camera.loadDashboardCameras();
  sources.external.online = true;
  await camera.loadDashboardCameras();
  image.onload();
  assert.equal(badge.textContent, "Unknown");
  sockets[0].sendFrame("fresh");
  await camera.loadDashboardCameras();
  image.onload();
  assert.equal(badge.textContent, "Live", "an unchanged health poll should not invalidate the next image");
  assert.equal(image.hidden, false);
});

test("GoPro can be primary without a USB camera and returns after capture", async (t) => {
  const sources = { builtin: z1, gopro: { configured: true, stream_url: "/api/actioncam/live", frames_url: "/api/actioncam/live/ws" } };
  const { camera, sockets, node, actions } = dashboard(sources, t);
  camera.bindDashboardCameraSwitches();
  await camera.loadDashboardCameras();
  assert.equal(camera.dashboardCameraPrimary(), "builtin");
  assert.equal(sockets.length, 1, "do not wake an unselected GoPro");
  const button = node("dashboard-external-camera-source");
  assert.equal(button.hidden, false);
  actions.get(button)({ stopPropagation() {} });
  assert.equal(camera.dashboardCameraPrimary(), "external");
  assert.match(sockets[1].url, /actioncam\/live\/ws$/);
  sockets[1].sendFrame();
  node("dashboard-external-camera-image").onload();
  await camera.loadDashboardCameras();
  assert.equal(node("dashboard-external-camera-badge").textContent, "Live");
  assert.equal(node("dashboard-external-camera-focus-open").disabled, true);
  sources.gopro.recording = true;
  await camera.loadDashboardCameras();
  assert.equal(sockets[1].closed, true);
  assert.equal(camera.dashboardCameraPrimary(), "builtin");
  sources.gopro.recording = false;
  await camera.loadDashboardCameras();
  assert.equal(camera.dashboardCameraPrimary(), "external");
  assert.match(sockets[2].url, /actioncam\/live\/ws$/);
});

test("a different focus readback leaves the dialog open and reports failure", async (t) => {
  const { camera, actions, node, notices, sockets } = dashboard({ external: { ...external, online: true } }, t);
  await camera.loadDashboardCameras();
  sockets[0].sendFrame();
  node("dashboard-external-camera-image").onload();
  camera.bindDashboardCameraSwitches();
  actions.get(node("dashboard-external-camera-focus-open"))({ stopPropagation() {} });
  await new Promise(resolve => setImmediate(resolve));
  await actions.get(node("dashboard-camera-focus-apply"))();
  assert.equal(node("dashboard-camera-focus-modal").open, true);
  assert.equal(notices.at(-1)[2], "error");
  assert.match(notices.at(-1)[1], /different focus/);
});

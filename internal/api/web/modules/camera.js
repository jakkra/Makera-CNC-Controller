import { watchCameraFrames } from "./camera-frames.js";

const EXTERNAL_CAMERA_VIEW_KEY = "cnc-proxy.external-camera-view.v1";
const EXTERNAL_CAMERA_ZOOM_LEVELS = [1, 1.5, 2, 3];
const CAMERA_SNAPSHOT_ZOOM = 2.5;
const MAIN_CAMERA_SOURCE_KEY = "sensei.dashboard.main-camera-source";
const GOPRO_RETRY_MS = 5000;

// dashboardMainCameraFeed picks what the main camera view shows: the GoPro
// live view when the operator chose it and the GoPro is not recording,
// otherwise the external camera.
export function dashboardMainCameraFeed(choice, sources) {
  const gopro = sources?.gopro || { configured: false };
  const external = sources?.external || { configured: false };
  const wantsGoPro = choice === "gopro" && gopro.configured === true;
  if (wantsGoPro && !gopro.recording) {
    return { kind: "gopro", source: gopro, name: "GoPro", paused: false };
  }
  return { kind: "external", source: external, name: "External camera", paused: wantsGoPro };
}

export function dashboardExternalCameraIsSnapshot(source) {
  return source?.mode === "snapshot";
}

export function normalizeDashboardExternalCameraView(value) {
  const zoom = EXTERNAL_CAMERA_ZOOM_LEVELS.includes(Number(value?.zoom)) ? Number(value.zoom) : 1;
  const clampPercent = (input) => {
    if (input === null || input === undefined || input === "") return 50;
    return Math.max(0, Math.min(100, Number.isFinite(Number(input)) ? Number(input) : 50));
  };
  return { zoom, x: clampPercent(value?.x), y: clampPercent(value?.y) };
}

export function mountDashboardCamera({
  getActiveTab,
  getReadOnly,
  documentRef = globalThis.document,
  windowRef = globalThis.window,
  request,
  setStatusMessage,
  bindButtonAction,
  setTextIfChanged,
  blobCtor = globalThis.Blob,
  urlCtor = globalThis.URL,
  webSocketCtor = windowRef?.WebSocket || globalThis.WebSocket,
  now = () => performance.now(),
  setTimer = setTimeout,
  clearTimer = clearTimeout,
}) {
  const cameraState = {
    dashboardCameraPrimary: "external",
    dashboardExternalCameraView: { zoom: 1, x: 50, y: 50 },
    dashboardCameraSnapshotZoomed: false,
    dashboardCameraSnapshotFocus: { x: 50, y: 50 },
    cameraFocus: {
      loaded: false,
      available: false,
      autofocus: true,
      absolute: 5,
      min: 0,
      max: 250,
      step: 5,
      pending: false,
      draftAutofocus: true,
      draftAbsolute: 5,
    },
    cameras: {
      loaded: false,
      sources: { builtin: { configured: false }, external: { configured: false }, gopro: { configured: false } },
      mainSource: "external",
      views: { builtin: {}, external: {} },
      statusRequest: null,
      refreshOnShow: false,
      healthTimer: null,
    },
  };
  const document = documentRef;
  const window = windowRef;
  const Blob = blobCtor;
  const URL = urlCtor;
  const WebSocket = webSocketCtor;
  const state = {
    cameras: cameraState.cameras,
    cameraFocus: cameraState.cameraFocus,
    get activeTab() { return getActiveTab(); },
    get readOnly() { return getReadOnly(); },
    get dashboardCameraPrimary() { return cameraState.dashboardCameraPrimary; },
    set dashboardCameraPrimary(value) { cameraState.dashboardCameraPrimary = value; },
    get dashboardExternalCameraView() { return cameraState.dashboardExternalCameraView; },
    set dashboardExternalCameraView(value) { cameraState.dashboardExternalCameraView = value; },
    get dashboardCameraSnapshotZoomed() { return cameraState.dashboardCameraSnapshotZoomed; },
    set dashboardCameraSnapshotZoomed(value) { cameraState.dashboardCameraSnapshotZoomed = value; },
    get dashboardCameraSnapshotFocus() { return cameraState.dashboardCameraSnapshotFocus; },
    set dashboardCameraSnapshotFocus(value) { cameraState.dashboardCameraSnapshotFocus = value; },
  };
  function dashboardCameraShouldRun() {
    return state.activeTab === "dashboard" && !document.hidden;
  }

  function dashboardCameraSource(kind) {
    return state.cameras.sources?.[kind] || { configured: false };
  }

  function setDashboardCameraState(kind, status, title, detail = "") {
    const root = document.getElementById(`dashboard-${kind}-camera`);
    const image = document.getElementById(`dashboard-${kind}-camera-image`);
    const stateText = document.getElementById(`dashboard-${kind}-camera-state`);
    const detailText = document.getElementById(`dashboard-${kind}-camera-detail`);
    const badge = document.getElementById(`dashboard-${kind}-camera-badge`);
    if (!root) return;
    if (kind === "external") document.querySelector(".dashboard-camera-stage")?.classList.toggle("external-camera-live", status === "live");
    const view = state.cameras.views[kind];
    view.status = status;
    const visible = status === "live" || (status === "unknown" && view.verified);
    root.classList.toggle("is-live", status === "live");
    root.classList.toggle("has-picture", !!visible);
    root.classList.toggle("is-error", status === "error");
    root.classList.toggle("is-connecting", status === "connecting");
    root.classList.toggle("is-unconfigured", status === "unconfigured");
    if (image) image.hidden = !visible;
    if (stateText) stateText.textContent = title;
    if (detailText) detailText.textContent = detail;
    if (badge) badge.textContent = cameraBadge(status);
    if (kind === "external") {
      const snapshot = document.getElementById("dashboard-external-camera-snapshot");
      if (snapshot) snapshot.disabled = status !== "live" || dashboardCameraPrimary() !== "external";
      const focus = document.getElementById("dashboard-external-camera-focus-open");
      if (focus) focus.disabled = state.readOnly || status !== "live" || dashboardCameraPrimary() !== "external" || mainFeed().kind !== "external";
    }
  }

  function mainFeed() {
    return dashboardMainCameraFeed(state.cameras.mainSource, state.cameras.sources);
  }

  function loadDashboardMainSource() {
    try {
      return window.localStorage?.getItem(MAIN_CAMERA_SOURCE_KEY) === "gopro" ? "gopro" : "external";
    } catch {
      return "external";
    }
  }

  function setDashboardMainSource(kind) {
    if (kind !== "gopro" && kind !== "external") return;
    if (kind === "gopro" && !dashboardCameraSource("gopro").configured) return;
    state.cameras.mainSource = kind;
    if (kind === "gopro" && mainFeed().source.configured) setDashboardCameraPrimary("external");
    try {
      window.localStorage?.setItem(MAIN_CAMERA_SOURCE_KEY, kind);
    } catch {
      // The choice still applies for this page load without storage.
    }
    syncDashboardCameras();
  }

  function renderDashboardMainSource() {
    const feed = mainFeed();
    const button = document.getElementById("dashboard-external-camera-source");
    if (button) {
      const offered = dashboardCameraSource("gopro").configured === true;
      button.hidden = !offered;
      const chosen = state.cameras.mainSource === "gopro";
      button.setAttribute("aria-pressed", String(chosen));
      button.title = chosen
        ? (dashboardCameraSource("external").configured ? "Show the external camera again" : "Close GoPro live view")
        : "Show the GoPro live view here";
    }
    document.querySelector(".dashboard-camera-stage")?.classList.toggle("gopro-offered", dashboardCameraSource("gopro").configured === true);
    const name = document.getElementById("dashboard-external-camera-name");
    if (name) setTextIfChanged(name, feed.paused ? (feed.source.configured ? "External camera · GoPro is recording" : "GoPro · Recording") : feed.name);
  }

  function loadDashboardCameraPrimary() {
    try {
      return window.localStorage?.getItem("sensei.dashboard.primary-camera") === "builtin" ? "builtin" : "external";
    } catch {
      return "external";
    }
  }

  function loadDashboardExternalCameraView() {
    try {
      return normalizeDashboardExternalCameraView(JSON.parse(window.localStorage?.getItem(EXTERNAL_CAMERA_VIEW_KEY) || "null"));
    } catch {
      return normalizeDashboardExternalCameraView(null);
    }
  }

  function saveDashboardExternalCameraView() {
    try {
      window.localStorage?.setItem(EXTERNAL_CAMERA_VIEW_KEY, JSON.stringify(state.dashboardExternalCameraView));
    } catch {
      // Camera framing remains available for this page load without storage.
    }
  }

  function renderDashboardExternalCameraView() {
    const view = normalizeDashboardExternalCameraView(state.dashboardExternalCameraView);
    state.dashboardExternalCameraView = view;
    const frame = document.getElementById("dashboard-external-camera-frame");
    const root = document.getElementById("dashboard-external-camera");
    const value = document.getElementById("dashboard-external-camera-zoom-value");
    const zoomOut = document.getElementById("dashboard-external-camera-zoom-out");
    const zoomIn = document.getElementById("dashboard-external-camera-zoom-in");
    const center = document.getElementById("dashboard-external-camera-zoom-center");
    frame?.style.setProperty("--external-camera-zoom", String(view.zoom));
    frame?.style.setProperty("--external-camera-focus-x", view.x + "%");
    frame?.style.setProperty("--external-camera-focus-y", view.y + "%");
    root?.classList.toggle("is-zoomed", view.zoom > 1);
    if (root && dashboardCameraPrimary() === "external") {
      root.setAttribute("aria-label", view.zoom > 1
        ? "Main camera view; drag the zoomed picture or use arrow keys to pan"
        : "External camera is the main view");
    }
    setTextIfChanged(value, view.zoom.toFixed(view.zoom % 1 ? 1 : 0) + "×");
    if (zoomOut) zoomOut.disabled = view.zoom === EXTERNAL_CAMERA_ZOOM_LEVELS[0];
    if (zoomIn) zoomIn.disabled = view.zoom === EXTERNAL_CAMERA_ZOOM_LEVELS[EXTERNAL_CAMERA_ZOOM_LEVELS.length - 1];
    if (center) center.disabled = view.zoom === 1 && view.x === 50 && view.y === 50;
  }

  function setDashboardExternalCameraView(next) {
    state.dashboardExternalCameraView = normalizeDashboardExternalCameraView(next);
    saveDashboardExternalCameraView();
    renderDashboardExternalCameraView();
  }

  function stepDashboardExternalCameraZoom(direction) {
    const view = normalizeDashboardExternalCameraView(state.dashboardExternalCameraView);
    const current = EXTERNAL_CAMERA_ZOOM_LEVELS.indexOf(view.zoom);
    const index = Math.max(0, Math.min(EXTERNAL_CAMERA_ZOOM_LEVELS.length - 1, current + (direction < 0 ? -1 : 1)));
    setDashboardExternalCameraView({ ...view, zoom: EXTERNAL_CAMERA_ZOOM_LEVELS[index] });
  }

  // dragDashboardExternalCamera moves the zoomed picture with the pointer:
  // dragging by dx pixels shifts the scale origin by dx / ((zoom - 1) * width).
  function dragDashboardExternalCamera(start, dx, dy) {
    const { view, width, height } = start;
    if (view.zoom <= 1 || width <= 0 || height <= 0) return;
    setDashboardExternalCameraView({
      ...view,
      x: view.x - (dx / width) * 100 / (view.zoom - 1),
      y: view.y - (dy / height) * 100 / (view.zoom - 1),
    });
  }

  function panDashboardExternalCamera(dx, dy) {
    const view = normalizeDashboardExternalCameraView(state.dashboardExternalCameraView);
    if (view.zoom <= 1) return false;
    setDashboardExternalCameraView({ ...view, x: view.x + dx, y: view.y + dy });
    return true;
  }

  function captureDashboardExternalCameraSnapshot() {
    const image = document.getElementById("dashboard-external-camera-image");
    const modal = document.getElementById("dashboard-camera-snapshot-modal");
    const snapshot = document.getElementById("dashboard-camera-snapshot-image");
    const meta = document.getElementById("dashboard-camera-snapshot-meta");
    if (!image || !modal || !snapshot || !meta || image.hidden || state.cameras.views.external.status !== "live" || !image.naturalWidth || !image.naturalHeight) {
      setStatusMessage("dashboard-camera-snapshot", "Snapshot unavailable: the external camera has no decoded frame.", "error", { force: true });
      return false;
    }
    try {
      const width = image.naturalWidth;
      const height = image.naturalHeight;
      const canvas = document.createElement("canvas");
      canvas.width = width;
      canvas.height = height;
      const context = canvas.getContext("2d");
      if (!context) throw new Error("canvas is unavailable");
      // The live external camera is mounted upside down. Keep the snapshot in
      // the same orientation as the operator sees in the dashboard. The GoPro
      // live view needs no turn.
      if (!image.classList?.contains("is-gopro")) {
        context.translate(width, height);
        context.rotate(Math.PI);
      }
      context.drawImage(image, 0, 0, width, height);
      snapshot.src = canvas.toDataURL("image/jpeg", 0.92);
      meta.textContent = `${width}×${height} pixels · captured from the current frame`;
      const viewport = document.getElementById("dashboard-camera-snapshot-viewport");
      if (viewport) viewport.style.aspectRatio = `${width} / ${height}`;
      state.dashboardCameraSnapshotZoomed = false;
      state.dashboardCameraSnapshotFocus = { x: 50, y: 50 };
      renderDashboardCameraSnapshotView();
      setStatusMessage("dashboard-camera-snapshot", "");
      if (typeof modal.showModal === "function" && !modal.open) modal.showModal();
      else modal.setAttribute("open", "");
      return true;
    } catch (error) {
      setStatusMessage("dashboard-camera-snapshot", `Snapshot failed: ${error?.message || "the frame could not be read"}.`, "error", { force: true });
      return false;
    }
  }

  function renderDashboardCameraSnapshotView() {
    const image = document.getElementById("dashboard-camera-snapshot-image");
    if (!image) return;
    const focus = state.dashboardCameraSnapshotFocus || { x: 50, y: 50 };
    const zoomed = state.dashboardCameraSnapshotZoomed === true;
    image.style.transform = `scale(${zoomed ? CAMERA_SNAPSHOT_ZOOM : 1})`;
    image.style.transformOrigin = `${focus.x}% ${focus.y}%`;
    image.classList.toggle("is-zoomed", zoomed);
    image.setAttribute("aria-pressed", String(zoomed));
    image.setAttribute("aria-label", zoomed
      ? "Reset snapshot zoom"
      : `Zoom snapshot image ${CAMERA_SNAPSHOT_ZOOM} times`);
  }

  function toggleDashboardCameraSnapshotZoom(clientX, clientY) {
    const image = document.getElementById("dashboard-camera-snapshot-image");
    if (!image?.src) return false;
    if (state.dashboardCameraSnapshotZoomed) {
      state.dashboardCameraSnapshotZoomed = false;
      renderDashboardCameraSnapshotView();
      return true;
    }
    const rect = image.getBoundingClientRect?.();
    if (rect && rect.width > 0 && rect.height > 0 && Number.isFinite(clientX) && Number.isFinite(clientY)) {
      state.dashboardCameraSnapshotFocus = {
        x: Math.max(0, Math.min(100, ((clientX - rect.left) / rect.width) * 100)),
        y: Math.max(0, Math.min(100, ((clientY - rect.top) / rect.height) * 100)),
      };
    }
    state.dashboardCameraSnapshotZoomed = true;
    renderDashboardCameraSnapshotView();
    return true;
  }

  function renderDashboardCameraFocusControls() {
    const mode = document.getElementById("dashboard-camera-focus-mode");
    const range = document.getElementById("dashboard-camera-focus-value");
    const label = document.getElementById("dashboard-camera-focus-value-label");
    const apply = document.getElementById("dashboard-camera-focus-apply");
    const focus = state.cameraFocus;
    const auto = focus.draftAutofocus === true;
    if (mode) {
      mode.disabled = focus.pending || !focus.available;
      if (document.activeElement !== mode) mode.value = auto ? "auto" : "manual";
    }
    if (range) {
      range.min = String(focus.min ?? 0);
      range.max = String(focus.max ?? 250);
      range.step = String(focus.step || 5);
      if (document.activeElement !== range) range.value = String(focus.draftAbsolute);
      range.disabled = auto || focus.pending || !focus.available;
    }
    if (label) label.textContent = String(focus.draftAbsolute);
    if (apply) apply.disabled = focus.pending || !focus.available;
  }

  function normalizeDashboardCameraFocus(data) {
    const min = Number.isFinite(Number(data?.min)) ? Number(data.min) : 0;
    const max = Number.isFinite(Number(data?.max)) ? Number(data.max) : 250;
    const step = Number.isFinite(Number(data?.step)) && Number(data.step) > 0 ? Number(data.step) : 5;
    const rawAbsolute = Number.isFinite(Number(data?.absolute)) ? Number(data.absolute) : min;
    const absolute = Math.max(min, Math.min(max, min + Math.round((rawAbsolute - min) / step) * step));
    return {
      available: data?.available === true,
      autofocus: data?.autofocus === true,
      absolute,
      min,
      max,
      step,
    };
  }

  async function loadDashboardCameraFocus() {
    const focus = state.cameraFocus;
    focus.pending = true;
    focus.loaded = false;
    focus.available = false;
    renderDashboardCameraFocusControls();
    setStatusMessage("dashboard-camera-focus", "Reading camera focus…");
    try {
      const response = await request("/api/camera/external/focus");
      const data = normalizeDashboardCameraFocus(await response.json());
      Object.assign(focus, data, {
        loaded: true,
        pending: false,
        draftAutofocus: data.autofocus,
        draftAbsolute: data.absolute,
      });
      setStatusMessage("dashboard-camera-focus", "");
    } catch (error) {
      focus.loaded = true;
      focus.available = false;
      setStatusMessage("dashboard-camera-focus", `Camera focus unavailable: ${error?.message || "the controls could not be read"}.`, "error", { force: true });
    } finally {
      focus.pending = false;
      renderDashboardCameraFocusControls();
    }
  }

  function openDashboardCameraFocus() {
    const modal = document.getElementById("dashboard-camera-focus-modal");
    if (!modal || state.readOnly || state.cameraFocus.pending || mainFeed().kind !== "external") return;
    if (!modal.open && typeof modal.showModal === "function") modal.showModal();
    else modal.setAttribute("open", "");
    loadDashboardCameraFocus();
  }

  async function applyDashboardCameraFocus() {
    const focus = state.cameraFocus;
    const modal = document.getElementById("dashboard-camera-focus-modal");
    if (state.readOnly || focus.pending || !focus.available) return;
    focus.pending = true;
    renderDashboardCameraFocusControls();
    setStatusMessage("dashboard-camera-focus", "Applying camera focus…");
    try {
      const response = await request("/api/camera/external/focus", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ autofocus: focus.draftAutofocus, absolute: focus.draftAbsolute }),
      });
      const actual = await response.json();
      if (!actual.available || actual.autofocus !== focus.draftAutofocus || (!actual.autofocus && actual.absolute !== focus.draftAbsolute)) {
        throw new Error("The camera reported a different focus setting");
      }
      const data = normalizeDashboardCameraFocus(actual);
      Object.assign(focus, data, { draftAutofocus: data.autofocus, draftAbsolute: data.absolute });
      setStatusMessage("dashboard-camera-focus", "Camera focus updated.", "ok", { force: true });
      if (modal?.open) modal.close();
    } catch (error) {
      setStatusMessage("dashboard-camera-focus", `Camera focus failed: ${error?.message || "the controls could not be updated"}.`, "error", { force: true });
    } finally {
      focus.pending = false;
      renderDashboardCameraFocusControls();
    }
  }

  function dashboardCameraPrimary() {
    const preferred = state.dashboardCameraPrimary;
    const external = mainFeed().source;
    const builtin = dashboardCameraSource("builtin");
    if (preferred === "builtin" && builtin.configured) return "builtin";
    if (preferred === "external" && external.configured) return "external";
    if (external.configured) return "external";
    return "builtin";
  }

  function setDashboardCameraPrimary(kind) {
    if (kind !== "external" && kind !== "builtin") return;
    if (!(kind === "external" ? mainFeed().source : dashboardCameraSource(kind)).configured) return;
    state.dashboardCameraPrimary = kind;
    try {
      window.localStorage?.setItem("sensei.dashboard.primary-camera", kind);
    } catch {
      // The layout still works when browser storage is unavailable.
    }
    renderDashboardCameraConfig();
  }

  function renderDashboardCameraConfig() {
    const external = mainFeed().source;
    const builtin = dashboardCameraSource("builtin");
    const stage = document.querySelector(".dashboard-camera-stage");
    const primary = dashboardCameraPrimary();
    const mainName = mainFeed().kind === "gopro" ? "GoPro" : "External camera";
    const image = document.getElementById("dashboard-external-camera-image");
    if (image) image.alt = mainName;
    renderDashboardExternalCameraView();
    renderDashboardMainSource();
    stage?.classList.toggle("builtin-primary", primary === "builtin");
    for (const kind of ["external", "builtin"]) {
      const root = document.getElementById(`dashboard-${kind}-camera`);
      if (!root) continue;
      const isPrimary = kind === primary;
      const configured = (kind === "external" ? external : builtin).configured;
      root.dataset.cameraPrimary = String(isPrimary);
      root.tabIndex = configured ? 0 : -1;
      root.setAttribute("aria-pressed", String(isPrimary));
      const externalZoomed = kind === "external" && isPrimary && state.dashboardExternalCameraView.zoom > 1;
      root.setAttribute("aria-label", externalZoomed
        ? "Main camera view; drag the zoomed picture or use arrow keys to pan"
        : (isPrimary
          ? `${kind === "external" ? mainName : "Z1 camera"} is the main view`
          : `Make ${kind === "external" ? mainName : "Z1 camera"} the main view`));
    }
    if (!state.cameras.loaded) {
      setDashboardCameraState("external", "connecting", "Loading camera configuration", "Cameras run only while Overview is visible.");
      setDashboardCameraState("builtin", "connecting", "Loading Z1 camera", "Waiting for the camera service.");
      return;
    }
    if (!external.configured) {
      if (mainFeed().paused) setDashboardCameraState("external", "recording", "GoPro is recording");
      else setDashboardCameraState("external", "unconfigured", "External camera not configured", "Connect a USB camera to the controller and configure its local stream source.");
    }
    if (!builtin.configured) {
      setDashboardCameraState("builtin", "unconfigured", "Z1 camera not configured", "Configure the Z1 camera WebSocket or start the proxy with a fixed Z1 address.");
    }
    const snapshot = document.getElementById("dashboard-external-camera-snapshot");
    if (snapshot) snapshot.disabled = !external.configured || dashboardCameraPrimary() !== "external" || !document.getElementById("dashboard-external-camera")?.classList.contains("is-live");
    const focus = document.getElementById("dashboard-external-camera-focus-open");
    if (focus) focus.disabled = state.readOnly || !external.configured || dashboardCameraPrimary() !== "external" || mainFeed().kind !== "external" || !document.getElementById("dashboard-external-camera")?.classList.contains("is-live");
    renderDashboardCameraFocusControls();
  }

  function dashboardWebSocketURL(path) {
    const url = new URL(path, window.location.href);
    url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
    return url.href;
  }

  function cameraBadge(status) {
    return { live: "Live", connecting: "Connecting", error: "Offline", stale: "Stale", unknown: "Unknown", recording: "Recording" }[status] || "Not configured";
  }

  function stopView(kind) {
    const view = state.cameras.views[kind];
    clearTimer(view.retry);
    view.stop?.();
    state.cameras.views[kind] = {};
    if (view.status === "live" || view.status === "unknown") {
      setDashboardCameraState(kind, "connecting", "Waiting for camera");
    }
  }

  function stopDashboardBuiltinCamera() {
    stopView("builtin");
  }

  function stopDashboardExternalCamera() {
    clearTimer(state.cameras.healthTimer);
    state.cameras.healthTimer = null;
    state.cameras.statusRequest?.abort();
    state.cameras.statusRequest = null;
    // No health polls run away from Overview. The old result can be hours
    // out of date by the time the operator returns.
    const external = dashboardCameraSource("external");
    state.cameras.refreshOnShow = !state.cameras.loaded || external.health_configured ||
      (state.cameras.mainSource === "gopro" && dashboardCameraSource("gopro").configured);
    if (external.health_configured) state.cameras.sources.external = { ...external, online: undefined };
    stopView("external");
  }

  function updatePicture(kind, view, signalVersion) {
    if (view.at == null) return;
    if (!view.signalOK || signalVersion !== view.signalVersion) {
      if (view.status !== "unknown") setDashboardCameraState(kind, "unknown", "Camera signal unknown");
      return;
    }
    // Only a new decoded frame can promote a recovered source to Live.
    view.verified = true;
    if (view.status !== "live") setDashboardCameraState(kind, "live", view.name + " live");
  }

  function startView(kind, feed) {
    const source = feed.source;
    const isBuiltin = kind === "builtin";
    const path = isBuiltin ? source.stream_url : source.frames_url;
    const key = JSON.stringify([feed.kind, path, source.stream_url, source.mode]);
    let view = state.cameras.views[kind];
    if (view.key && view.key !== key) {
      stopView(kind);
      view = state.cameras.views[kind];
    }
    if (!source.configured || !source.stream_url) return;
    if (feed.kind === "external" && source.online === false) {
      stopView(kind);
      setDashboardCameraState(kind, "error", "External camera has no video");
      return;
    }
    const signalOK = feed.kind !== "external" || !source.health_configured || source.online === true;
    if (signalOK !== view.signalOK) {
      view.signalOK = signalOK;
      view.signalVersion = (view.signalVersion || 0) + 1;
    }
    if (view.stop || view.retry != null) {
      if (!signalOK) updatePicture(kind, view);
      return;
    }
    const image = document.getElementById(`dashboard-${kind}-camera-image`);
    if (!image) return;
    Object.assign(view, { key, name: feed.name, verified: false, at: null });
    image.classList?.toggle("is-gopro", feed.kind === "gopro");
    setDashboardCameraState(kind, "connecting", "Connecting to " + feed.name);
    const failed = (reason, at) => {
      if (state.cameras.views[kind] !== view) return;
      view.stop = null;
      view.at = null;
      view.verified = false;
      const age = at == null ? "" : " · " + Math.floor((now() - at) / 1000) + " s ago";
      const title = reason === "stale" ? "Last frame" + age
        : reason === "decode" ? "Invalid camera image"
        : reason === "busy" ? "Camera in use"
        : feed.name + " offline";
      setDashboardCameraState(kind, reason === "stale" ? "stale" : "error", title);
      view.retry = setTimer(() => {
        view.retry = null;
        if (dashboardCameraShouldRun() && state.cameras.views[kind] === view) {
          if (isBuiltin) syncDashboardCameras();
          else loadDashboardCameras();
        }
      }, feed.kind === "gopro" ? GOPRO_RETRY_MS : 3000);
    };
    try {
      view.stop = watchCameraFrames({
        image, WebSocket, URL, Blob, now, setTimer, clearTimer,
        streamURL: isBuiltin ? "" : new URL(source.stream_url, window.location.href).href,
        socketURL: path ? dashboardWebSocketURL(path) : "",
        snapshot: dashboardExternalCameraIsSnapshot(source),
        startupMs: feed.kind === "gopro" ? 75000 : 12000,
        onFailure: failed,
        getSignalVersion: () => view.signalVersion,
        onFrame(at, signalVersion) {
          if (state.cameras.views[kind] !== view || !dashboardCameraShouldRun()) return;
          view.at = at;
          updatePicture(kind, view, signalVersion);
        },
        onAge(ms) {
          if (state.cameras.views[kind] !== view || !view.verified) return;
          const badge = document.getElementById(`dashboard-${kind}-camera-badge`);
          if (badge) setTextIfChanged(badge, cameraBadge(view.status) + " · " + Math.floor(ms / 1000) + " s");
        },
      });
    } catch {
      failed("offline");
    }
  }

  function syncDashboardCameras() {
    if (!dashboardCameraShouldRun()) {
      stopDashboardBuiltinCamera();
      stopDashboardExternalCamera();
      renderDashboardCameraConfig();
      return;
    }
    startView("builtin", { kind: "builtin", source: dashboardCameraSource("builtin"), name: "Z1 camera" });
    if (state.cameras.refreshOnShow) {
      if (!state.cameras.statusRequest) return loadDashboardCameras();
      return;
    }
    startView("external", mainFeed());
    renderDashboardCameraConfig();
    const watchGoPro = dashboardCameraSource("gopro").configured && state.cameras.mainSource === "gopro";
    if ((!state.cameras.loaded || dashboardCameraSource("external").health_configured || watchGoPro) && state.cameras.healthTimer == null) {
      state.cameras.healthTimer = setTimer(() => {
        state.cameras.healthTimer = null;
        if (dashboardCameraShouldRun()) loadDashboardCameras();
      }, 5000);
    }
  }

  async function loadDashboardCameras() {
    state.cameras.statusRequest?.abort();
    const controller = new AbortController();
    state.cameras.statusRequest = controller;
    const timeout = setTimer(() => controller.abort(), 4000);
    try {
      const response = await request("/api/cameras", { signal: controller.signal });
      const sources = await response.json();
      if (controller !== state.cameras.statusRequest) return;
      state.cameras.sources = {
        builtin: sources?.builtin || { configured: false },
        external: sources?.external || { configured: false },
        gopro: sources?.gopro || { configured: false },
      };
      state.cameras.loaded = true;
      setStatusMessage("camera-status", "");
    } catch (error) {
      if (controller !== state.cameras.statusRequest) return;
      const source = dashboardCameraSource("external");
      if (source.health_configured) state.cameras.sources.external = { ...source, online: undefined };
      setStatusMessage("camera-status", `Camera status unavailable: ${error?.message || "the status could not be read"}.`, "error");
    } finally {
      clearTimer(timeout);
      if (controller === state.cameras.statusRequest) {
        state.cameras.statusRequest = null;
        state.cameras.refreshOnShow = false;
        syncDashboardCameras();
      }
    }
  }

  function bindDashboardCameraSwitches() {
    for (const kind of ["external", "builtin"]) {
      const root = document.getElementById(`dashboard-${kind}-camera`);
      if (!root) continue;
      const select = () => setDashboardCameraPrimary(kind);
      const zoomedMain = () => kind === "external" && dashboardCameraPrimary() === "external" && state.dashboardExternalCameraView.zoom > 1;
      let drag = null;
      let dragged = false;
      root.addEventListener("pointerdown", (event) => {
        if (!zoomedMain() || (event.button !== undefined && event.button !== 0)) return;
        const rect = root.getBoundingClientRect?.();
        if (!rect || rect.width <= 0 || rect.height <= 0) return;
        drag = { id: event.pointerId, x: event.clientX, y: event.clientY, moved: false,
          view: normalizeDashboardExternalCameraView(state.dashboardExternalCameraView), width: rect.width, height: rect.height };
        dragged = false;
        try { root.setPointerCapture?.(event.pointerId); } catch { /* capture is optional */ }
      });
      root.addEventListener("pointermove", (event) => {
        if (!drag || event.pointerId !== drag.id) return;
        const dx = event.clientX - drag.x;
        const dy = event.clientY - drag.y;
        if (!drag.moved && Math.hypot(dx, dy) < 4) return;
        if (!drag.moved) root.classList.toggle("is-dragging", true);
        drag.moved = true;
        event.preventDefault?.();
        dragDashboardExternalCamera(drag, dx, dy);
      });
      const endDrag = (event) => {
        if (!drag || event.pointerId !== drag.id) return;
        dragged = drag.moved;
        drag = null;
        root.classList.toggle("is-dragging", false);
      };
      root.addEventListener("pointerup", endDrag);
      root.addEventListener("pointercancel", endDrag);
      root.addEventListener("click", (event) => {
        if (dragged) {
          dragged = false;
          event.preventDefault?.();
          return;
        }
        // A tap on the zoomed main picture does nothing: it is moved by
        // dragging, so a stray tap must not make it jump.
        if (zoomedMain()) return;
        select();
      });
      root.addEventListener("keydown", (event) => {
        if (kind === "external" && dashboardCameraPrimary() === "external") {
          const amount = event.shiftKey ? 10 : 4;
          const moves = { ArrowLeft: [-amount, 0], ArrowRight: [amount, 0], ArrowUp: [0, -amount], ArrowDown: [0, amount] };
          if (moves[event.key] && panDashboardExternalCamera(...moves[event.key])) {
            event.preventDefault();
            return;
          }
        }
        if (event.key !== "Enter" && event.key !== " ") return;
        event.preventDefault();
        select();
      });
    }
    const bindZoom = (id, handler) => {
      const button = document.getElementById(id);
      if (!button) return;
      bindButtonAction(button, (event) => {
        event.stopPropagation();
        handler();
      });
    };
    bindZoom("dashboard-external-camera-zoom-out", () => stepDashboardExternalCameraZoom(-1));
    bindZoom("dashboard-external-camera-zoom-in", () => stepDashboardExternalCameraZoom(1));
    bindZoom("dashboard-external-camera-zoom-center", () => setDashboardExternalCameraView({ zoom: state.dashboardExternalCameraView.zoom, x: 50, y: 50 }));
    bindZoom("dashboard-external-camera-snapshot", captureDashboardExternalCameraSnapshot);
    bindZoom("dashboard-external-camera-focus-open", openDashboardCameraFocus);
    bindZoom("dashboard-external-camera-source", () => setDashboardMainSource(state.cameras.mainSource === "gopro" ? "external" : "gopro"));
    const snapshotImage = document.getElementById("dashboard-camera-snapshot-image");
    snapshotImage?.addEventListener("click", (event) => {
      toggleDashboardCameraSnapshotZoom(event.clientX, event.clientY);
    });
    snapshotImage?.addEventListener("keydown", (event) => {
      if (event.key !== "Enter" && event.key !== " ") return;
      event.preventDefault();
      toggleDashboardCameraSnapshotZoom(NaN, NaN);
    });
    bindButtonAction(document.getElementById("dashboard-camera-snapshot-close"), () => {
      const modal = document.getElementById("dashboard-camera-snapshot-modal");
      if (modal?.open) modal.close();
    });
    bindButtonAction(document.getElementById("dashboard-camera-focus-close"), () => {
      const modal = document.getElementById("dashboard-camera-focus-modal");
      if (modal?.open) modal.close();
    });
    bindButtonAction(document.getElementById("dashboard-camera-focus-cancel"), () => {
      const modal = document.getElementById("dashboard-camera-focus-modal");
      if (modal?.open) modal.close();
    });
    bindButtonAction(document.getElementById("dashboard-camera-focus-apply"), applyDashboardCameraFocus);
    const focusMode = document.getElementById("dashboard-camera-focus-mode");
    focusMode?.addEventListener("change", () => {
      state.cameraFocus.draftAutofocus = focusMode.value === "auto";
      renderDashboardCameraFocusControls();
    });
    const focusRange = document.getElementById("dashboard-camera-focus-value");
    focusRange?.addEventListener("input", () => {
      const value = Number(focusRange.value);
      if (Number.isFinite(value)) state.cameraFocus.draftAbsolute = value;
      const label = document.getElementById("dashboard-camera-focus-value-label");
      if (label) label.textContent = String(state.cameraFocus.draftAbsolute);
    });
    renderDashboardExternalCameraView();
    renderDashboardCameraFocusControls();
  }

  cameraState.dashboardCameraPrimary = loadDashboardCameraPrimary();
  cameraState.dashboardExternalCameraView = loadDashboardExternalCameraView();
  cameraState.cameras.mainSource = loadDashboardMainSource();

  return {
    dashboardCameraShouldRun,
    dashboardCameraPrimary,
    renderDashboardCameraConfig,
    syncDashboardCameras,
    loadDashboardCameras,
    bindDashboardCameraSwitches,
    stopDashboardBuiltinCamera,
    stopDashboardExternalCamera,
  };
}

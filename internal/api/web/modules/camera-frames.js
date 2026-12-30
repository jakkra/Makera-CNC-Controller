// Display exactly one frame at a time. While the browser decodes it, a
// faster producer can replace the waiting blob, never the active decode.
export function watchCameraFrames({
  image, streamURL, socketURL, snapshot, startupMs, getSignalVersion, onFrame, onFailure, onAge,
  WebSocket, URL, Blob, now, setTimer, clearTimer,
}) {
  const staleMs = 8000;
  let active = true;
  let socket, pending, displayed, waiting, refresh, timer;
  let lastFrame = null;
  const started = now();

  function stop() {
    if (!active) return;
    active = false;
    clearTimer(timer);
    clearTimer(refresh);
    if (socket) {
      socket.onmessage = socket.onclose = socket.onerror = null;
      try { socket.close(1000, "viewer closed"); } catch { /* already closed */ }
    }
    image.onload = image.onerror = null;
    image.removeAttribute?.("src");
    if (pending) URL.revokeObjectURL(pending);
    if (displayed) URL.revokeObjectURL(displayed);
    waiting = null;
  }

  function fail(reason) {
    if (!active) return;
    stop();
    onFailure(reason, lastFrame);
  }

  function checkAge() {
    if (!active) return;
    const age = now() - (lastFrame ?? started);
    if (age >= (lastFrame === null ? startupMs : staleMs)) {
      fail(lastFrame === null ? "offline" : "stale");
      return;
    }
    if (lastFrame !== null) onAge(age);
    timer = setTimer(checkAge, 1000);
  }

  function decoded(at, signalVersion) {
    if (!active) return;
    if (image.naturalWidth === 0 || image.naturalHeight === 0) return fail("decode");
    if (now() - at >= staleMs) return fail("stale");
    lastFrame = at;
    onFrame(at, signalVersion);
  }

  function show(frame) {
    if (pending) {
      waiting = frame;
      return;
    }
    const next = URL.createObjectURL(frame.blob);
    pending = next;
    image.onload = () => {
      if (!active || pending !== next) return;
      if (displayed) URL.revokeObjectURL(displayed);
      displayed = next;
      pending = null;
      decoded(frame.at, frame.signalVersion);
      if (active && waiting) {
        const queued = waiting;
        waiting = null;
        show(queued);
      }
    };
    image.onerror = () => {
      if (pending === next) fail("decode");
    };
    image.src = next;
  }

  function loadHTTP() {
    const url = new URL(streamURL);
    url.searchParams.set("v", String(now()));
    const signalVersion = getSignalVersion();
    image.onload = () => {
      if (!active) return;
      decoded(now(), signalVersion);
      if (active && snapshot) refresh = setTimer(loadHTTP, 1500);
    };
    image.onerror = () => fail("offline");
    image.src = url.href;
  }

  checkAge();
  if (socketURL && WebSocket) {
    try { socket = new WebSocket(socketURL); }
    catch (error) { stop(); throw error; }
    socket.binaryType = "blob";
    socket.onmessage = (event) => {
      if (!active) return;
      if (typeof event.data === "string") return fail("busy");
      const blob = event.data instanceof Blob ? event.data : new Blob([event.data]);
      // Health may change while this image waits for the previous decode.
      show({ blob, at: now(), signalVersion: getSignalVersion() });
    };
    socket.onerror = socket.onclose = () => fail("offline");
  } else if (streamURL) {
    loadHTTP();
  } else {
    stop();
    throw new Error("WebSocket unavailable");
  }
  return stop;
}

// Exposure controls for the external camera, shown in the camera dialog next
// to focus. Each change is applied at once so its effect is visible in the
// stream; the proxy stores it and restores it when the camera reconnects.

export function cameraImageBody(form) {
  return {
    auto_exposure: form.mode === "auto",
    exposure_time: Math.round(Number(form.exposure)),
    gain: Math.round(Number(form.gain)),
    brightness: Math.round(Number(form.brightness)),
    power_line: Number(form.powerLine),
    dynamic_framerate: !!form.dynamicFramerate,
  };
}

export function createCameraImageControls({ document, request, setStatusMessage, setTimeoutRef = setTimeout, clearTimeoutRef = clearTimeout }) {
  const node = (id) => document.getElementById("camera-image-" + id);
  const form = { mode: "auto", exposure: 250, gain: 0, brightness: 128, powerLine: 1, dynamicFramerate: false };
  let available = false;
  let loading = false;
  let pending = false;
  let timer = null;
  let revision = 0;

  function render() {
    const root = node("section");
    if (!root) return;
    root.setAttribute("aria-busy", String(loading || pending || timer !== null));
    node("reset").disabled = !available;
    for (const button of root.querySelectorAll("[data-camera-exposure]")) {
      button.setAttribute("aria-pressed", String(button.dataset.cameraExposure === form.mode));
      button.disabled = !available;
    }
    for (const button of root.querySelectorAll("[data-camera-power-line]")) {
      button.setAttribute("aria-pressed", String(Number(button.dataset.cameraPowerLine) === Number(form.powerLine)));
      button.disabled = !available;
    }
    for (const [name, key] of [["exposure", "exposure"], ["gain", "gain"], ["brightness", "brightness"]]) {
      const input = node(name);
      if (document.activeElement !== input && input.value !== String(form[key])) input.value = String(form[key]);
      const automatic = form.mode === "auto" && name !== "brightness";
      input.disabled = !available || automatic;
      node(name + "-label").textContent = automatic ? "automatic"
        : name === "exposure" ? `${(form[key] / 10).toFixed(1)} ms` : String(form[key]);
    }
    const dynamic = node("dynamic");
    if (dynamic.checked !== form.dynamicFramerate) dynamic.checked = form.dynamicFramerate;
    dynamic.disabled = !available;
  }

  function applyObserved(data) {
    if (data?.available !== true) throw new Error("The camera did not report exposure controls.");
    Object.assign(form, {
      mode: data.auto_exposure ? "auto" : "manual",
      exposure: data.exposure_time,
      gain: data.gain,
      brightness: data.brightness,
      powerLine: data.power_line,
      dynamicFramerate: data.dynamic_framerate,
    });
    node("exposure").min = String(data.exposure_min ?? 3);
    node("exposure").max = String(data.exposure_max ?? 2047);
    available = true;
  }

  async function load() {
    // Reopening during a debounced edit or PUT must preserve the draft.
    // The PUT response contains the camera's verified readback.
    if (timer !== null || pending) return;
    const requested = ++revision;
    loading = true;
    available = false;
    render();
    try {
      const data = await (await request("/api/camera/external/image")).json();
      if (requested === revision) applyObserved(data);
    } catch (error) {
      if (requested !== revision) return;
      setStatusMessage("camera-image", `Camera exposure unavailable: ${error?.message || "the controls could not be read"}.`, "error", { force: true });
    } finally {
      if (requested === revision) {
        loading = false;
        render();
      }
    }
  }

  async function apply() {
    if (!available || pending) return;
    const requested = revision;
    const body = cameraImageBody(form);
    pending = true;
    render();
    try {
      const response = await request("/api/camera/external/image", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      const data = await response.json();
      if (requested !== revision) return;
      for (const [key, value] of Object.entries(body)) {
        if (body.auto_exposure && (key === "gain" || key === "exposure_time")) continue;
        if (data?.[key] !== value) throw new Error("The camera did not confirm the requested exposure settings.");
      }
      applyObserved(data);
      setStatusMessage("camera-image", "Camera exposure settings verified.", "ok", { force: true });
    } catch (error) {
      if (requested === revision) {
        setStatusMessage("camera-image", `Camera exposure failed: ${error?.message || "the controls could not be updated"}`, "error", { force: true });
      }
    } finally {
      pending = false;
      // If the debounce expired during this write, send the newest edit now.
      if (requested !== revision && timer === null) return apply();
      render();
    }
  }

  function schedule() {
    revision++;
    if (!pending && timer === null) {
      setStatusMessage("camera-image", "Applying camera exposure…", "info", { force: true, timeoutMs: 0 });
    }
    if (timer !== null) clearTimeoutRef(timer);
    timer = setTimeoutRef(() => {
      timer = null;
      return apply();
    }, 250);
    render();
  }

  function bind() {
    const root = node("section");
    if (!root) return;
    root.addEventListener("click", (event) => {
      const mode = event.target.closest?.("[data-camera-exposure]");
      const power = event.target.closest?.("[data-camera-power-line]");
      if (mode && !mode.disabled) form.mode = mode.dataset.cameraExposure;
      else if (power && !power.disabled) form.powerLine = Number(power.dataset.cameraPowerLine);
      else return;
      schedule();
    });
    for (const name of ["exposure", "gain", "brightness"]) {
      node(name).addEventListener("input", (event) => {
        form[name] = Number(event.target.value);
        schedule();
      });
      node(name).addEventListener("blur", () => {
        if (node(name).value !== String(form[name])) node(name).value = String(form[name]);
      });
    }
    node("reset").addEventListener("click", () => {
      if (!available) return;
      Object.assign(form, { mode: "auto", gain: 0, brightness: 128, powerLine: 1, dynamicFramerate: false });
      schedule();
    });
    node("dynamic").addEventListener("change", (event) => {
      form.dynamicFramerate = event.target.checked;
      schedule();
    });
    // Read the camera whenever its dialog opens.
    const modal = document.getElementById("dashboard-camera-focus-modal");
    const Observer = document.defaultView?.MutationObserver;
    if (modal && Observer) {
      new Observer(() => { if (modal.open) load(); }).observe(modal, { attributes: true, attributeFilter: ["open"] });
    }
  }

  return { bind, load, render };
}

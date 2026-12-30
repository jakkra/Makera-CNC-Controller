import test from "node:test";
import assert from "node:assert/strict";
import { createCameraImageControls } from "./modules/camera-image.js";

const manual = {
  available: true, auto_exposure: false, exposure_time: 144, gain: 33,
  brightness: 128, power_line: 1, dynamic_framerate: false,
};

function fixture() {
  const nodes = new Map();
  function node(id) {
    if (!nodes.has(id)) nodes.set(id, {
      value: "", checked: false, dataset: {},
      querySelectorAll: () => [],
      addEventListener(name, fn) { this[name] = fn; },
      setAttribute(name, value) { this[name] = value; },
    });
    return nodes.get(id);
  }
  const document = { getElementById: (id) => node(id.replace("camera-image-", "")) };
  const calls = [];
  const messages = [];
  let deferred;
  const ui = createCameraImageControls({
    document,
    request: (url, options = {}) => new Promise((resolve) => {
      assert.equal(url, "/api/camera/external/image");
      calls.push({
        body: options.body && JSON.parse(options.body),
        reply: (data) => resolve({ json: async () => data }),
      });
    }),
    setTimeoutRef: (fn) => { deferred = fn; return 1; },
    clearTimeoutRef: () => { deferred = null; },
    setStatusMessage: (...args) => messages.push(args),
  });
  ui.bind();
  return {
    ui, node, calls, messages, document,
    flush: () => deferred(),
    edit(name, value) {
      const target = node(name);
      document.activeElement = target;
      target.value = String(value);
      target.input({ target });
    },
  };
}

test("reopening preserves a pending camera draft and serializes slider commits", async () => {
  const { ui, node, calls, messages, flush, edit } = fixture();
  const load = ui.load();
  calls[0].reply(manual);
  await load;
  edit("brightness", 135);
  await ui.load();
  assert.equal(calls.length, 1);
  assert.equal(node("section")["aria-busy"], "true");
  const save = flush();
  assert.equal(calls[1].body.brightness, 135);
  edit("brightness", 147);
  await flush();
  await ui.load();
  assert.equal(calls.length, 2);
  calls[1].reply({ ...manual, brightness: 135 });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls[2].body.brightness, 147);
  assert.equal(node("brightness").value, "147");
  assert.equal(node("brightness-label").textContent, "147");
  assert.equal(messages.at(-1)[2], "info");
  calls[2].reply({ ...manual, brightness: 147 });
  await save;
  assert.equal(messages.at(-1)[2], "ok");
  assert.equal(node("section")["aria-busy"], "false");
});

test("exposure rejects mismatched manual readback and ignores stale dialog loads", async () => {
  const { ui, node, calls, messages, flush, edit } = fixture();
  const old = ui.load();
  const next = ui.load();
  calls[1].reply(manual);
  await next;
  calls[0].reply({ ...manual, gain: 220 });
  await old;
  assert.equal(node("gain").value, "33");
  edit("gain", 80);
  const save = flush();
  calls[2].reply(manual);
  await save;
  assert.equal(messages.at(-1)[2], "error");
  assert.equal(node("gain").value, "80");
  assert.equal(node("section")["aria-busy"], "false");
});

test("automatic exposure accepts dynamic gain and reconciles the focused slider on blur", async () => {
  const { ui, node, calls, messages, document, flush } = fixture();
  const load = ui.load();
  calls[0].reply(manual);
  await load;
  document.activeElement = node("gain");
  node("reset").click();
  const save = flush();
  calls[1].reply({ ...manual, auto_exposure: true, gain: 50, exposure_time: 100 });
  await save;
  assert.equal(messages.at(-1)[2], "ok");
  assert.equal(node("gain").value, "33");
  document.activeElement = null;
  node("gain").blur();
  assert.equal(node("gain").value, "50");
  assert.equal(node("exposure").value, "100");
});

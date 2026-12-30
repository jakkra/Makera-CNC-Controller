import test from "node:test";
import assert from "node:assert/strict";
import { bindButtonAction, showProbeDialog } from "./modules/dom.js";

test("probing keeps the one bottom status bar in the active modal and restores it on close", () => {
  const appendChild = function(node) { node.parentNode = this; };
  const body = { appendChild };
  const bar = { parentNode: body };
  const dialog = () => ({
    ownerDocument: { body, getElementById: (id) => id === "status-bar" ? bar : null },
    appendChild,
    showModal() { this.open = true; },
    addEventListener(type, handler) { this[type] = handler; },
  });
  const origin = dialog(), measure = dialog();
  showProbeDialog(origin);
  assert.equal(bar.parentNode, origin);
  origin.open = false;
  showProbeDialog(measure);
  origin.close(); // the previous dialog's close event can be queued
  assert.equal(bar.parentNode, measure);
  measure.open = false;
  measure.close();
  assert.equal(bar.parentNode, body);
});

function makeButton() {
  const listeners = new Map();
  const button = {
    dataset: {},
    disabled: false,
    capturedPointer: null,
    addEventListener(type, handler) {
      const list = listeners.get(type) || [];
      list.push(handler);
      listeners.set(type, list);
    },
    setPointerCapture(pointerId) {
      this.capturedPointer = pointerId;
    },
    contains(node) {
      return node === this;
    },
    dispatch(type, overrides = {}) {
      const event = {
        button: 0,
        pointerId: 1,
        clientX: 10,
        clientY: 10,
        defaultPrevented: false,
        propagationStopped: false,
        preventDefault() { this.defaultPrevented = true; },
        stopPropagation() { this.propagationStopped = true; },
        ...overrides,
      };
      for (const handler of listeners.get(type) || []) handler(event);
      return event;
    },
    listenerCount(type) {
      return (listeners.get(type) || []).length;
    },
  };
  const documentRef = { elementFromPoint: () => button };
  let now = 1000;
  return { button, documentRef, performanceRef: { now: () => now }, setNow: (value) => { now = value; } };
}

test("bindButtonAction captures a primary pointer and invokes on an in-bounds release", () => {
  const { button, documentRef, performanceRef } = makeButton();
  let calls = 0;
  bindButtonAction(button, () => { calls++; }, { documentRef, performanceRef });

  button.dispatch("pointerdown", { pointerId: 7, clientX: 20, clientY: 30 });
  const release = button.dispatch("pointerup", { pointerId: 7, clientX: 25, clientY: 35 });

  assert.equal(button.capturedPointer, 7);
  assert.equal(calls, 1);
  assert.equal(release.defaultPrevented, true);
});

test("bindButtonAction suppresses a drag-out release", () => {
  const { button, documentRef, performanceRef } = makeButton();
  const outside = {};
  documentRef.elementFromPoint = () => outside;
  let calls = 0;
  bindButtonAction(button, () => { calls++; }, { documentRef, performanceRef });

  button.dispatch("pointerdown", { pointerId: 2, clientX: 20, clientY: 30 });
  const release = button.dispatch("pointerup", { pointerId: 2, clientX: 40, clientY: 31 });

  assert.equal(calls, 0);
  assert.equal(release.defaultPrevented, false);
});

test("bindButtonAction suppresses the synthetic click after a pointer release", () => {
  const { button, documentRef, performanceRef } = makeButton();
  let calls = 0;
  bindButtonAction(button, () => { calls++; }, { documentRef, performanceRef });

  button.dispatch("pointerdown");
  button.dispatch("pointerup");
  const click = button.dispatch("click");

  assert.equal(calls, 1);
  assert.equal(click.defaultPrevented, true);
  assert.equal(click.propagationStopped, true);
});

test("bindButtonAction keeps ordinary click as the fallback path", () => {
  const { button, documentRef, performanceRef, setNow } = makeButton();
  let calls = 0;
  bindButtonAction(button, () => { calls++; }, { documentRef, performanceRef });

  setNow(2000);
  const click = button.dispatch("click");

  assert.equal(calls, 1);
  assert.equal(click.defaultPrevented, false);
  assert.equal(click.propagationStopped, false);
});

test("bindButtonAction ignores disabled controls", () => {
  const { button, documentRef, performanceRef } = makeButton();
  let calls = 0;
  bindButtonAction(button, () => { calls++; }, { documentRef, performanceRef });

  button.disabled = true;
  button.dispatch("pointerdown", { pointerId: 3 });
  button.dispatch("pointerup", { pointerId: 3 });
  button.dispatch("click");

  assert.equal(button.capturedPointer, null);
  assert.equal(calls, 0);
});

test("bindButtonAction binds each element only once", () => {
  const { button, documentRef, performanceRef, setNow } = makeButton();
  const calls = [];
  bindButtonAction(button, () => { calls.push("first"); }, { documentRef, performanceRef });
  bindButtonAction(button, () => { calls.push("second"); }, { documentRef, performanceRef });

  assert.equal(button.listenerCount("click"), 1);
  setNow(2000);
  button.dispatch("click");
  assert.deepEqual(calls, ["first"]);
});

test("bindButtonAction ignores the leftover click that lands on the button behind a closed dialog", () => {
  const close = makeButton();
  const halt = makeButton();
  const calls = [];
  bindButtonAction(close.button, () => { calls.push("close"); }, { documentRef: close.documentRef, performanceRef: close.performanceRef });
  bindButtonAction(halt.button, () => { calls.push("halt"); }, { documentRef: halt.documentRef, performanceRef: halt.performanceRef });

  close.setNow(5000);
  halt.setNow(5000);
  close.button.dispatch("pointerdown", { pointerId: 9, clientX: 340, clientY: 30 });
  close.button.dispatch("pointerup", { pointerId: 9, clientX: 340, clientY: 30 });
  halt.setNow(5080);
  const ghost = halt.button.dispatch("click", { detail: 1, clientX: 341, clientY: 31 });

  assert.deepEqual(calls, ["close"]);
  assert.equal(ghost.defaultPrevented, true);
  assert.equal(ghost.propagationStopped, true);
});

test("bindButtonAction still acts on a real tap or key press right after another button", () => {
  const close = makeButton();
  const halt = makeButton();
  const calls = [];
  bindButtonAction(close.button, () => { calls.push("close"); }, { documentRef: close.documentRef, performanceRef: close.performanceRef });
  bindButtonAction(halt.button, () => { calls.push("halt"); }, { documentRef: halt.documentRef, performanceRef: halt.performanceRef });

  close.setNow(9000);
  halt.setNow(9000);
  close.button.dispatch("pointerdown", { pointerId: 4, clientX: 340, clientY: 30 });
  close.button.dispatch("pointerup", { pointerId: 4, clientX: 340, clientY: 30 });
  halt.setNow(9050);
  halt.button.dispatch("pointerdown", { pointerId: 5, clientX: 340, clientY: 30 });
  halt.button.dispatch("pointerup", { pointerId: 5, clientX: 340, clientY: 30 });
  assert.deepEqual(calls, ["close", "halt"]);

  close.setNow(20000);
  halt.setNow(20000);
  close.button.dispatch("pointerdown", { pointerId: 6, clientX: 340, clientY: 30 });
  close.button.dispatch("pointerup", { pointerId: 6, clientX: 340, clientY: 30 });
  halt.setNow(20050);
  halt.button.dispatch("click", { detail: 0, clientX: 0, clientY: 0 });
  assert.deepEqual(calls, ["close", "halt", "close", "halt"]);
});

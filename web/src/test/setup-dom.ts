import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, vi } from "vitest";
import { NOW } from "./fixtures";
import { cleanup } from "@testing-library/react";

// Fixtures are written against a fixed clock; only Date is faked so timers, promises and streams behave normally.
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
  window.localStorage.clear();
});

// jsdom lacks these browser APIs that the vendored components use.
class RO {
  observe() {}
  unobserve() {}
  disconnect() {}
}
globalThis.ResizeObserver ??= RO as unknown as typeof ResizeObserver;
window.matchMedia ??= ((query: string) => ({
  matches: false,
  media: query,
  onchange: null,
  addEventListener() {},
  removeEventListener() {},
  addListener() {},
  removeListener() {},
  dispatchEvent: () => false,
})) as unknown as typeof window.matchMedia;
Element.prototype.animate ??= (() => ({ cancel() {}, finish() {}, onfinish: null })) as unknown as typeof Element.prototype.animate;
Element.prototype.scrollIntoView ??= () => {};

// <dialog>: reflect open/close the way a browser does.
const d = HTMLDialogElement.prototype as HTMLDialogElement & { showModal?: () => void; show?: () => void; close?: () => void };
if (typeof d.showModal !== "function") {
  d.showModal = function (this: HTMLDialogElement) {
    this.setAttribute("open", "");
  };
  d.show = d.showModal;
  d.close = function (this: HTMLDialogElement) {
    if (!this.hasAttribute("open")) return;
    this.removeAttribute("open");
    this.dispatchEvent(new Event("close"));
  };
}

// Shared setup. DOM polyfills only apply to jsdom test files; the Node-environment proxy tests skip them.
if (typeof window !== "undefined") await import("./setup-dom");
export {};

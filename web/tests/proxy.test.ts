// @vitest-environment node
import http from "node:http";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import type { AddressInfo } from "node:net";
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import { createProxyHandler, resolveApiTarget, resolveOperatorToken } from "../proxy.mjs";
import { createAppServer, DEFAULT_PORT } from "../server.mjs";

// A local stand-in for `wolong serve`. It records what reached it and speaks the real wire shapes.
interface Seen {
  method?: string;
  url?: string;
  headers: http.IncomingHttpHeaders;
  body: string;
}
let upstream: http.Server;
let upstreamUrl: string;
let seen: Seen[] = [];
let sseRes: http.ServerResponse | null = null;
let sseClosed = false;

const listen = (s: http.Server) => new Promise<string>((resolve) => s.listen(0, "127.0.0.1", () => resolve(`http://127.0.0.1:${(s.address() as AddressInfo).port}`)));
const close = (s: http.Server) => new Promise<void>((resolve) => { s.closeAllConnections(); s.close(() => resolve()); });

beforeAll(async () => {
  upstream = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => (body += c));
    req.on("end", () => {
      seen.push({ method: req.method, url: req.url, headers: req.headers, body });
      const url = new URL(req.url!, "http://x");
      if (url.pathname === "/v1/health") {
        res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ status: "ok", version: 1 }));
      } else if (url.pathname === "/v1/view" && req.method === "GET") {
        if (req.headers.authorization !== "Bearer good") {
          res.writeHead(401, { "content-type": "application/json", "www-authenticate": 'Bearer realm="wolong"' }).end(JSON.stringify({ error: { kind: "unauthenticated", code: "invalid_token", message: "nope" } }));
        } else if (req.headers["if-none-match"] === "etag_9") {
          res.writeHead(304, { etag: "etag_9", "cache-control": "no-cache" }).end();
        } else {
          res.writeHead(200, { "content-type": "application/json", etag: "etag_9", "cache-control": "no-cache" }).end(JSON.stringify({ version: 1, snapshotEtag: "etag_9" }));
        }
      } else if (url.pathname === "/v1/view/events") {
        sseClosed = false;
        sseRes = res;
        res.on("close", () => (sseClosed = true));
        res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache", connection: "keep-alive" });
        res.write(": hello\n\n");
      } else if (url.pathname.endsWith("/resolve") && req.method === "POST") {
        res.writeHead(409, { "content-type": "application/json" }).end(JSON.stringify({ error: { kind: "conflict", code: "stale_revision", message: "stale" }, echo: JSON.parse(body) }));
      } else if (url.pathname === "/v1/stats") {
        res.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ query: Object.fromEntries(url.searchParams) }));
      } else {
        res.writeHead(404, { "content-type": "application/json" }).end(JSON.stringify({ error: { code: "not_found" } }));
      }
    });
  });
  upstreamUrl = await listen(upstream);
});

afterAll(() => close(upstream));
afterEach(() => {
  seen = [];
  sseRes?.end();
  sseRes = null;
});

async function withProxy<T>(fn: (base: string) => Promise<T>, upstreamTimeoutMs = 2000): Promise<T> {
  const proxy = http.createServer(createProxyHandler({ target: resolveApiTarget(upstreamUrl), upstreamTimeoutMs }));
  const base = await listen(proxy);
  try {
    return await fn(base);
  } finally {
    await close(proxy);
  }
}

describe("proxy: /v1/* forwarding", () => {
  it("forwards the Authorization header and returns the body, status and ETag untouched", async () => {
    await withProxy(async (base) => {
      const res = await fetch(`${base}/v1/view`, { headers: { Authorization: "Bearer good" } });
      expect(res.status).toBe(200);
      expect(res.headers.get("etag")).toBe("etag_9");
      expect(res.headers.get("cache-control")).toBe("no-cache");
      expect(await res.json()).toEqual({ version: 1, snapshotEtag: "etag_9" });
      expect(seen[0]!.headers.authorization).toBe("Bearer good");
    });
  });

  it("passes If-None-Match through and relays 304 Not Modified with its ETag and no body", async () => {
    await withProxy(async (base) => {
      const res = await fetch(`${base}/v1/view`, { headers: { Authorization: "Bearer good", "If-None-Match": "etag_9" } });
      expect(res.status).toBe(304);
      expect(res.headers.get("etag")).toBe("etag_9");
      expect(await res.text()).toBe("");
      expect(seen[0]!.headers["if-none-match"]).toBe("etag_9");
    });
  });

  it("relays 401 with its WWW-Authenticate header and JSON error body", async () => {
    await withProxy(async (base) => {
      const res = await fetch(`${base}/v1/view`, { headers: { Authorization: "Bearer bad" } });
      expect(res.status).toBe(401);
      expect(res.headers.get("www-authenticate")).toBe('Bearer realm="wolong"');
      expect((await res.json()).error.code).toBe("invalid_token");
    });
  });

  it("forwards unauthenticated /v1/health without adding credentials", async () => {
    await withProxy(async (base) => {
      expect((await (await fetch(`${base}/v1/health`)).json()).status).toBe("ok");
      expect(seen[0]!.headers.authorization).toBeUndefined();
    });
  });

  it("forwards POST bodies and content-type exactly, and relays 409 conflicts", async () => {
    await withProxy(async (base) => {
      const payload = JSON.stringify({ expectedDecisionRevision: 3, choiceId: "opt_a" });
      const res = await fetch(`${base}/v1/decisions/dec_1/resolve`, { method: "POST", headers: { Authorization: "Bearer good", "Content-Type": "application/json" }, body: payload });
      expect(res.status).toBe(409);
      const body = await res.json();
      expect(body.error.code).toBe("stale_revision");
      expect(body.echo).toEqual({ expectedDecisionRevision: 3, choiceId: "opt_a" });
      expect(seen[0]!.method).toBe("POST");
      expect(seen[0]!.body).toBe(payload);
      expect(seen[0]!.headers["content-type"]).toBe("application/json");
    });
  });

  it("preserves the query string", async () => {
    await withProxy(async (base) => {
      const res = await fetch(`${base}/v1/stats?project=proj_a&since=1700000000000`, { headers: { Authorization: "Bearer good" } });
      expect((await res.json()).query).toEqual({ project: "proj_a", since: "1700000000000" });
    });
  });

  it("does not leak browser cookies/origin to the daemon and sets Host to the upstream", async () => {
    await withProxy(async (base) => {
      await fetch(`${base}/v1/health`, { headers: { Cookie: "session=secret", Origin: "http://evil.example" } });
      const h = seen[0]!.headers;
      expect(h.cookie).toBeUndefined();
      expect(h.origin).toBeUndefined();
      expect(h.host).toBe(new URL(upstreamUrl).host);
    });
  });

  it("answers 502 with a JSON error when the daemon is unreachable", async () => {
    const dead = http.createServer();
    const url = await listen(dead);
    await close(dead);
    const proxy = http.createServer(createProxyHandler({ target: resolveApiTarget(url) }));
    const base = await listen(proxy);
    try {
      const res = await fetch(`${base}/v1/view`, { headers: { Authorization: "Bearer good" } });
      expect(res.status).toBe(502);
      expect((await res.json()).error.code).toBe("upstream_unreachable");
    } finally {
      await close(proxy);
    }
  });
});

describe("proxy: unbuffered SSE", () => {
  it("delivers each event as soon as the daemon writes it, while the stream is still open", async () => {
    await withProxy(async (base) => {
      const ac = new AbortController();
      const res = await fetch(`${base}/v1/view/events`, { headers: { Authorization: "Bearer good", Accept: "text/event-stream", "If-None-Match": "etag_9" }, signal: ac.signal });
      expect(res.status).toBe(200);
      expect(res.headers.get("content-type")).toBe("text/event-stream");
      expect(res.headers.get("cache-control")).toContain("no-cache");
      expect(res.headers.get("x-accel-buffering")).toBe("no");
      expect(seen[0]!.headers.authorization).toBe("Bearer good");
      expect(seen[0]!.headers["if-none-match"]).toBe("etag_9");

      const reader = res.body!.getReader();
      const dec = new TextDecoder();
      const nextChunk = async (ms = 1500) => {
        const t = new Promise<never>((_, rej) => setTimeout(() => rej(new Error("chunk not delivered while stream open (buffered?)")), ms));
        const r = await Promise.race([reader.read(), t]);
        return dec.decode(r.value);
      };
      expect(await nextChunk()).toBe(": hello\n\n");
      // The upstream response is still open here; nothing may be held back.
      sseRes!.write('id: 1\nevent: view_changed\ndata: {"version":1,"snapshotEtag":"e1","seq":1}\n\n');
      expect(await nextChunk()).toBe('id: 1\nevent: view_changed\ndata: {"version":1,"snapshotEtag":"e1","seq":1}\n\n');
      await new Promise((r) => setTimeout(r, 120));
      sseRes!.write(": keepalive\n\n");
      expect(await nextChunk()).toBe(": keepalive\n\n");
      expect(sseClosed).toBe(false);
      ac.abort();
    });
  });

  it("keeps an idle open SSE stream alive past upstreamTimeoutMs and delivers later chunks", async () => {
    await withProxy(async (base) => {
      const ac = new AbortController();
      const res = await fetch(`${base}/v1/view/events`, { headers: { Authorization: "Bearer good" }, signal: ac.signal });
      expect(res.status).toBe(200);
      const reader = res.body!.getReader();
      expect(new TextDecoder().decode((await reader.read()).value)).toBe(": hello\n\n");

      await new Promise((r) => setTimeout(r, 120));
      expect(sseClosed).toBe(false);
      sseRes!.write(": after-idle\n\n");
      const next = await Promise.race([reader.read(), new Promise<never>((_, reject) => setTimeout(() => reject(new Error("idle SSE stream was timed out")), 1000))]);
      expect(new TextDecoder().decode(next.value)).toBe(": after-idle\n\n");
      ac.abort();
    }, 60);
  });

  it("drops the upstream stream when the browser disconnects (no leaked SSE subscriptions)", async () => {
    await withProxy(async (base) => {
      const ac = new AbortController();
      const res = await fetch(`${base}/v1/view/events`, { headers: { Authorization: "Bearer good" }, signal: ac.signal });
      await res.body!.getReader().read();
      expect(sseClosed).toBe(false);
      ac.abort();
      await expect.poll(() => sseClosed, { timeout: 2000 }).toBe(true);
    });
  });

  it("ends the browser stream when the daemon ends it", async () => {
    await withProxy(async (base) => {
      const res = await fetch(`${base}/v1/view/events`, { headers: { Authorization: "Bearer good" } });
      const reader = res.body!.getReader();
      await reader.read();
      sseRes!.end();
      expect((await reader.read()).done).toBe(true);
    });
  });
});

describe("resolveApiTarget", () => {
  it("defaults to the local daemon", () => {
    expect(resolveApiTarget(undefined).origin).toBe("http://127.0.0.1:7420");
    expect(resolveApiTarget("  ").origin).toBe("http://127.0.0.1:7420");
  });
  it("accepts a configured http(s) origin and rejects anything else", () => {
    expect(resolveApiTarget("https://wolong.internal:8443").origin).toBe("https://wolong.internal:8443");
    expect(() => resolveApiTarget("ftp://x")).toThrow(/http\(s\)/);
    expect(() => resolveApiTarget("not a url")).toThrow(/not a valid URL/);
  });
});

describe("server.mjs: static files + /v1 proxy", () => {
  it("defaults the production server to the documented vite-preview port", () => {
    expect(DEFAULT_PORT).toBe(4173);
  });

  let dist: string;
  beforeAll(() => {
    dist = fs.mkdtempSync(path.join(os.tmpdir(), "wolong-web-dist-"));
    fs.mkdirSync(path.join(dist, "assets"));
    fs.writeFileSync(path.join(dist, "index.html"), "<!doctype html><title>app</title>");
    fs.writeFileSync(path.join(dist, "assets", "app-abc.js"), "console.log(1)");
    fs.writeFileSync(path.join(path.dirname(dist), "secret-outside-dist.txt"), "TOP SECRET");
  });
  afterAll(() => fs.rmSync(dist, { recursive: true, force: true }));

  async function withApp<T>(fn: (base: string) => Promise<T>): Promise<T> {
    const app = createAppServer({ distDir: dist, api: upstreamUrl });
    const base = await listen(app);
    try {
      return await fn(base);
    } finally {
      await close(app);
    }
  }

  it("serves index.html with security headers and no-cache, assets as immutable", async () => {
    await withApp(async (base) => {
      const html = await fetch(`${base}/`);
      expect(html.status).toBe(200);
      expect(html.headers.get("content-type")).toContain("text/html");
      expect(html.headers.get("cache-control")).toBe("no-cache");
      expect(html.headers.get("content-security-policy")).toContain("default-src 'self'");
      expect(html.headers.get("x-content-type-options")).toBe("nosniff");
      const js = await fetch(`${base}/assets/app-abc.js`);
      expect(js.headers.get("content-type")).toContain("javascript");
      expect(js.headers.get("cache-control")).toContain("immutable");
      expect(await js.text()).toBe("console.log(1)");
    });
  });

  it("falls back to index.html for client routes, but 404s a missing asset", async () => {
    await withApp(async (base) => {
      expect(await (await fetch(`${base}/some/route`)).text()).toContain("<title>app</title>");
      expect((await fetch(`${base}/assets/missing.js`)).status).toBe(404);
      expect((await fetch(`${base}/missing.png`)).status).toBe(404);
    });
  });

  it("returns a security-headered 404 for a decoded NUL byte instead of crashing", async () => {
    await withApp(async (base) => {
      const port = Number(new URL(base).port);
      const res = await new Promise<http.IncomingMessage>((resolve, reject) => {
        const req = http.request({ host: "127.0.0.1", port, path: "/%00", method: "GET" }, resolve);
        req.on("error", reject);
        req.end();
      });
      expect(res.statusCode).toBe(404);
      expect(res.headers["content-security-policy"]).toContain("default-src 'self'");
      expect(res.headers["x-content-type-options"]).toBe("nosniff");
      res.resume();
      await new Promise((resolve) => res.on("end", resolve));

      // The same server process is still serving after the hostile request.
      const after = await fetch(`${base}/`);
      expect(after.status).toBe(200);
    });
  });

  it("does not serve files outside dist (path traversal)", async () => {
    await withApp(async (base) => {
      for (const p of ["/../secret-outside-dist.txt", "/..%2fsecret-outside-dist.txt", "/%2e%2e/secret-outside-dist.txt", "/assets/../../secret-outside-dist.txt"]) {
        const res = await fetch(`${base}${p}`);
        expect(await res.text(), p).not.toContain("TOP SECRET");
      }
      // raw (un-normalized) request line, as a hostile client would send it
      const raw = await new Promise<string>((resolve) => {
        const port = new URL(base).port;
        const req = http.request({ host: "127.0.0.1", port, path: "/..%2f..%2fsecret-outside-dist.txt", method: "GET" }, (r) => {
          let b = "";
          r.on("data", (c) => (b += c));
          r.on("end", () => resolve(b));
        });
        req.end();
      });
      expect(raw).not.toContain("TOP SECRET");
    });
  });

  it("proxies /v1/* (Authorization + SSE) and refuses to write to static paths", async () => {
    await withApp(async (base) => {
      const v = await fetch(`${base}/v1/view`, { headers: { Authorization: "Bearer good" } });
      expect(v.status).toBe(200);
      expect(v.headers.get("etag")).toBe("etag_9");
      const post = await fetch(`${base}/index.html`, { method: "POST", body: "x" });
      expect(post.status).toBe(405);
      const ac = new AbortController();
      const sse = await fetch(`${base}/v1/view/events`, { headers: { Authorization: "Bearer good" }, signal: ac.signal });
      const r = sse.body!.getReader();
      expect(new TextDecoder().decode((await r.read()).value)).toBe(": hello\n\n");
      sseRes!.write("event: view_changed\ndata: {}\n\n");
      expect(new TextDecoder().decode((await r.read()).value)).toBe("event: view_changed\ndata: {}\n\n");
      ac.abort();
    });
  });
});

describe("server-held token: the page opens without asking for one", () => {
  /** A raw request, so Host / Origin can be set the way a browser (or an attacker's page) would. */
  const raw = (base: string, opts: { method?: string; path?: string; headers?: Record<string, string>; body?: string } = {}) =>
    new Promise<{ status: number; body: string }>((resolve, reject) => {
      const u = new URL(base);
      const req = http.request({ host: u.hostname, port: u.port, method: opts.method ?? "GET", path: opts.path ?? "/v1/view", headers: opts.headers }, (res) => {
        let body = "";
        res.on("data", (c) => (body += c));
        res.on("end", () => resolve({ status: res.statusCode ?? 0, body }));
      });
      req.on("error", reject);
      req.end(opts.body);
    });

  async function withSignedInProxy<T>(fn: (base: string) => Promise<T>): Promise<T> {
    const proxy = http.createServer(createProxyHandler({ target: resolveApiTarget(upstreamUrl), token: "good" }));
    const base = await listen(proxy);
    try {
      return await fn(base);
    } finally {
      await close(proxy);
    }
  }

  it("signs the request in itself, replacing whatever the browser sent", async () => {
    await withSignedInProxy(async (base) => {
      expect((await raw(base)).status).toBe(200);
      expect(seen[0]!.headers.authorization).toBe("Bearer good");
      expect((await raw(base, { headers: { authorization: "Bearer server-session" } })).status).toBe(200);
      expect(seen[1]!.headers.authorization).toBe("Bearer good");
    });
  });

  it("accepts a same-origin request and refuses one another origin started, before it reaches the daemon", async () => {
    await withSignedInProxy(async (base) => {
      const host = new URL(base).host;
      expect((await raw(base, { headers: { origin: `http://${host}` } })).status).toBe(200);
      seen = [];
      const evil = await raw(base, { method: "POST", path: "/v1/decisions/dec_1/resolve", headers: { origin: "https://evil.example", "content-type": "text/plain" }, body: '{"expectedDecisionRevision":1,"choiceId":"x"}' });
      expect(evil.status).toBe(403);
      expect(JSON.parse(evil.body).error.code).toBe("cross_origin");
      expect((await raw(base, { headers: { origin: "null" } })).status).toBe(403);
      expect((await raw(base, { headers: { "sec-fetch-site": "cross-site" } })).status).toBe(403);
      expect(seen).toHaveLength(0);
    });
  });

  it("answers only as localhost, so a rebound DNS name cannot borrow the token", async () => {
    await withSignedInProxy(async (base) => {
      const rebound = await raw(base, { headers: { host: "attacker.example:4173" } });
      expect(rebound.status).toBe(403);
      expect(JSON.parse(rebound.body).error.code).toBe("host_not_allowed");
      expect(seen).toHaveLength(0);
      expect((await raw(base, { headers: { host: "localhost:4173" } })).status).toBe(200);
    });
  });

  it("tells the web app which mode it is in, and stays in the paste-a-token mode by default", async () => {
    const dist = fs.mkdtempSync(path.join(os.tmpdir(), "wolong-web-auth-"));
    fs.writeFileSync(path.join(dist, "index.html"), "<!doctype html>");
    for (const [token, mode] of [["good", "proxy"], [null, "token"]] as const) {
      const app = createAppServer({ distDir: dist, api: upstreamUrl, token });
      const base = await listen(app);
      try {
        const res = await fetch(`${base}/auth-mode.json`);
        expect(res.headers.get("cache-control")).toBe("no-store");
        expect(await res.json()).toEqual({ mode });
        if (!token) expect((await fetch(`${base}/v1/view`)).status).toBe(401); // nothing is added for the browser
      } finally {
        await close(app);
      }
    }
    fs.rmSync(dist, { recursive: true, force: true });
  });

  it("reads the token from WOLONG_TOKEN, a token file, or the daemon's local tokens file", () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "wolong-web-token-"));
    const plain = path.join(dir, "token");
    const tokens = path.join(dir, "wolong-local-tokens.json");
    fs.writeFileSync(plain, "tok-plain\n");
    fs.writeFileSync(tokens, JSON.stringify({ human: { token: "tok-human" }, service: { token: "tok-service" } }));
    expect(resolveOperatorToken({})).toBeNull();
    expect(resolveOperatorToken({ WOLONG_TOKEN: " tok-env " })).toBe("tok-env");
    expect(resolveOperatorToken({ WOLONG_TOKEN_FILE: plain })).toBe("tok-plain");
    expect(resolveOperatorToken({ WOLONG_TOKEN_FILE: tokens })).toBe("tok-human");
    fs.writeFileSync(tokens, "{}");
    expect(() => resolveOperatorToken({ WOLONG_TOKEN_FILE: tokens })).toThrow(/no operator token/);
    fs.rmSync(dir, { recursive: true, force: true });
  });
});

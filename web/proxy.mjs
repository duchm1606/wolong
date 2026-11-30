// Same-origin reverse proxy for Wolong's /v1/* Operator API.
//
// - Forwards method, path, query, body and the request headers the API needs
//   (notably `Authorization: Bearer ...`, `If-None-Match`) to one fixed upstream
//   (WOLONG_API). It is not an open proxy: the target is fixed at construction
//   and callers only route `/v1/*` here.
// - Streams the upstream response chunk by chunk and flushes headers at once, so
//   Server-Sent Events (GET /v1/view/events) are never buffered.
// - Passes status codes (401/403/409/304 ...) and the ETag header through
//   unchanged. It never reads, stores or logs credentials.
import http from "node:http";
import https from "node:https";

export const DEFAULT_WOLONG_API = "http://127.0.0.1:7420";

// RFC 9110 hop-by-hop headers (plus ones that must not cross the proxy).
const HOP_BY_HOP = new Set([
  "connection",
  "keep-alive",
  "proxy-authenticate",
  "proxy-authorization",
  "te",
  "trailer",
  "transfer-encoding",
  "upgrade",
]);

/** Parses WOLONG_API (an http(s) origin). Falls back to the default for an unset/empty value; throws on a malformed one. */
export function resolveApiTarget(value) {
  const raw = (value ?? "").trim() || DEFAULT_WOLONG_API;
  let url;
  try {
    url = new URL(raw);
  } catch {
    throw new Error(`WOLONG_API is not a valid URL: ${raw}`);
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error(`WOLONG_API must be an http(s) URL, got ${url.protocol}`);
  }
  return url;
}

function jsonError(res, status, code, message) {
  if (res.headersSent) {
    res.destroy();
    return;
  }
  const body = JSON.stringify({ error: { kind: "unavailable", code, message } });
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store", "content-length": Buffer.byteLength(body) });
  res.end(body);
}

/**
 * @param {{ target: URL, upstreamTimeoutMs?: number }} options
 * upstreamTimeoutMs bounds connecting to / waiting for upstream *response headers*; it never limits an open stream.
 */
export function createProxyHandler({ target, upstreamTimeoutMs = 30_000 }) {
  const transport = target.protocol === "https:" ? https : http;
  const basePath = target.pathname.replace(/\/+$/, "");

  return function proxy(req, res) {
    const headers = {};
    for (const [name, value] of Object.entries(req.headers)) {
      const lower = name.toLowerCase();
      if (HOP_BY_HOP.has(lower) || lower === "host" || lower === "cookie" || lower === "origin" || lower === "referer") continue;
      headers[lower] = value;
    }
    headers.host = target.host;

    const upstream = transport.request(
      {
        protocol: target.protocol,
        hostname: target.hostname,
        port: target.port || undefined,
        method: req.method,
        path: basePath + (req.url ?? "/"),
        headers,
      },
      (up) => {
        upstream.setTimeout(0);
        const out = {};
        for (const [name, value] of Object.entries(up.headers)) {
          if (!HOP_BY_HOP.has(name.toLowerCase()) && value !== undefined) out[name] = value;
        }
        const type = String(up.headers["content-type"] ?? "");
        const sse = type.toLowerCase().startsWith("text/event-stream");
        if (sse) {
          out["cache-control"] = "no-cache, no-transform";
          out["x-accel-buffering"] = "no";
        }
        res.writeHead(up.statusCode ?? 502, up.statusMessage, out);
        if (sse) {
          req.socket.setNoDelay(true);
          res.flushHeaders();
        }
        up.on("error", () => res.destroy());
        // Each upstream chunk is written (and, for SSE, delivered) as it arrives.
        up.pipe(res);
      },
    );

    upstream.setTimeout(upstreamTimeoutMs, () => upstream.destroy(Object.assign(new Error("upstream timed out"), { code: "ETIMEDOUT" })));
    upstream.on("socket", (socket) => socket.setNoDelay(true));
    upstream.on("error", (err) => {
      const code = /** @type {{code?: string}} */ (err).code;
      jsonError(res, code === "ETIMEDOUT" ? 504 : 502, "upstream_unreachable", `wolong serve at ${target.origin} is unreachable (${code ?? err.message})`);
    });
    // Client went away (tab closed, logout abort): drop the upstream so an SSE stream does not leak.
    res.on("close", () => {
      if (!res.writableFinished) upstream.destroy();
    });
    req.pipe(upstream);
  };
}

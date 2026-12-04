// Same-origin reverse proxy for Wolong's /v1/* Operator API.
//
// - Forwards method, path, query, body and the request headers the API needs
//   (notably `Authorization: Bearer ...`, `If-None-Match`) to one fixed upstream
//   (WOLONG_API). It is not an open proxy: the target is fixed at construction
//   and callers only route `/v1/*` here.
// - Streams the upstream response chunk by chunk and flushes headers at once, so
//   Server-Sent Events (GET /v1/view/events) are never buffered.
// - Passes status codes (401/403/409/304 ...) and the ETag header through
//   unchanged. It never logs credentials. By default it never holds one either: the browser sends the
//   operator's bearer token. Only when the server is started with WOLONG_TOKEN / WOLONG_TOKEN_FILE does it
//   sign requests in itself (resolveOperatorToken, refuseAutoAuth).
import fs from "node:fs";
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

/**
 * The operator token this web server signs in with, or null. Set WOLONG_TOKEN, or WOLONG_TOKEN_FILE pointing at
 * a file holding the token (or at `wolong-local-tokens.json`, whose `human.token` is used). When it is set the
 * browser needs no token: the proxy adds the Authorization header itself (see `token` below).
 */
export function resolveOperatorToken(env = process.env) {
  const direct = (env.WOLONG_TOKEN ?? "").trim();
  if (direct) return direct;
  const file = (env.WOLONG_TOKEN_FILE ?? "").trim();
  if (!file) return null;
  const text = fs.readFileSync(file, "utf8").trim();
  let token = text;
  if (text.startsWith("{")) {
    try {
      token = String(JSON.parse(text)?.human?.token ?? "").trim();
    } catch {
      token = "";
    }
  }
  if (!token) throw new Error(`WOLONG_TOKEN_FILE has no operator token: ${file}`);
  return token;
}

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "[::1]"]);

/** `host[:port]` -> hostname, keeping IPv6 brackets. */
function hostnameOf(hostHeader) {
  const h = String(hostHeader ?? "").toLowerCase();
  return h.startsWith("[") ? h.slice(0, h.indexOf("]") + 1) : h.split(":")[0];
}

/**
 * With a server-held token every request this proxy forwards is an operator request, so the browser's own
 * protections are all that stands between another web page and the Operator API. Refuse what a hostile page
 * could send: a request for a name that is not this server (DNS rebinding) or one another origin initiated.
 * Returns a refusal `{code, message}` or null.
 */
export function refuseAutoAuth(req, extraHosts = []) {
  const host = String(req.headers.host ?? "").toLowerCase();
  const name = hostnameOf(host);
  if (!LOOPBACK_HOSTS.has(name) && !extraHosts.map((h) => h.toLowerCase()).includes(name)) {
    return { code: "host_not_allowed", message: `this server signs in for you and only answers as localhost, not ${name || "an unnamed host"}` };
  }
  const origin = req.headers.origin;
  if (origin !== undefined) {
    let originHost = "";
    try {
      originHost = new URL(String(origin)).host.toLowerCase();
    } catch {
      /* "null" and malformed origins are cross-origin */
    }
    if (originHost !== host) return { code: "cross_origin", message: "cross-origin requests are refused while the server signs in for you" };
  }
  const site = req.headers["sec-fetch-site"];
  if (site !== undefined && site !== "same-origin" && site !== "none") return { code: "cross_origin", message: "cross-site requests are refused while the server signs in for you" };
  return null;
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
 * @param {{ target: URL, upstreamTimeoutMs?: number, token?: string | null, allowHosts?: string[] }} options
 * upstreamTimeoutMs bounds connecting to / waiting for upstream *response headers*; it never limits an open stream.
 * token: when set, the proxy signs every request in with it (replacing whatever the browser sent) after
 * refuseAutoAuth has passed it. allowHosts: extra hostnames this server may be addressed as in that mode.
 */
export function createProxyHandler({ target, upstreamTimeoutMs = 30_000, token = null, allowHosts = [] }) {
  const transport = target.protocol === "https:" ? https : http;
  const basePath = target.pathname.replace(/\/+$/, "");

  return function proxy(req, res) {
    if (token) {
      const refusal = refuseAutoAuth(req, allowHosts);
      if (refusal) {
        req.resume();
        return jsonError(res, 403, refusal.code, refusal.message);
      }
    }
    const headers = {};
    for (const [name, value] of Object.entries(req.headers)) {
      const lower = name.toLowerCase();
      if (HOP_BY_HOP.has(lower) || lower === "host" || lower === "cookie" || lower === "origin" || lower === "referer") continue;
      headers[lower] = value;
    }
    headers.host = target.host;
    if (token) headers.authorization = `Bearer ${token}`;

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

/** The path the web app asks to learn whether it must collect a token ("token") or is signed in by the server ("proxy"). */
export const AUTH_MODE_PATH = "/auth-mode.json";

export function sendAuthMode(res, token) {
  const body = JSON.stringify({ mode: token ? "proxy" : "token" });
  res.writeHead(200, { "content-type": "application/json; charset=utf-8", "cache-control": "no-store", "content-length": Buffer.byteLength(body), "x-content-type-options": "nosniff" });
  res.end(body);
}

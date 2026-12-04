// Standalone production server: serves web/dist and reverse-proxies /v1/* to
// `wolong serve` (WOLONG_API, default http://127.0.0.1:7420) with unbuffered SSE.
//
//   WOLONG_API=http://127.0.0.1:7420 HOST=127.0.0.1 PORT=4173 node server.mjs
//
// It is deliberately tiny and dependency-free. It binds to loopback by default;
// set HOST=0.0.0.0 only when you accept that anyone who can reach this port can
// reach the Operator API through it (they still need a valid bearer token).
import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { AUTH_MODE_PATH, createProxyHandler, resolveApiTarget, resolveOperatorToken, sendAuthMode } from "./proxy.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));

const TYPES = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".ico": "image/x-icon",
  ".txt": "text/plain; charset=utf-8",
  ".woff2": "font/woff2",
  ".map": "application/json; charset=utf-8",
};

export const DEFAULT_PORT = 4173;

const SECURITY_HEADERS = {
  "content-security-policy": "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
  "x-content-type-options": "nosniff",
  "referrer-policy": "no-referrer",
  "x-frame-options": "DENY",
};

function isProxyPath(url) {
  return url === "/v1" || url.startsWith("/v1/") || url.startsWith("/v1?");
}

/**
 * @param {{ distDir?: string, api?: string, token?: string | null, allowHosts?: string[] }} options
 * token: an operator token the server signs in with, so the page opens without asking for one. Defaults to
 * WOLONG_TOKEN / WOLONG_TOKEN_FILE; pass null to force the paste-a-token flow.
 */
export function createAppServer({ distDir = path.join(here, "dist"), api, token = resolveOperatorToken(), allowHosts = [] } = {}) {
  const root = path.resolve(distDir);
  const proxy = createProxyHandler({ target: resolveApiTarget(api ?? process.env.WOLONG_API), token, allowHosts });

  function statFile(file, callback) {
    try {
      fs.stat(file, callback);
    } catch (err) {
      callback(err, null);
    }
  }

  function sendFile(req, res, file, immutable) {
    statFile(file, (err, st) => {
      if (err || !st.isFile()) return notFound(res);
      res.writeHead(200, {
        ...SECURITY_HEADERS,
        "content-type": TYPES[path.extname(file).toLowerCase()] ?? "application/octet-stream",
        "content-length": st.size,
        "cache-control": immutable ? "public, max-age=31536000, immutable" : "no-cache",
      });
      if (req.method === "HEAD") return res.end();
      fs.createReadStream(file).on("error", () => res.destroy()).pipe(res);
    });
  }

  function notFound(res) {
    res.writeHead(404, { ...SECURITY_HEADERS, "content-type": "text/plain; charset=utf-8" });
    res.end("not found");
  }

  return http.createServer((req, res) => {
    const url = req.url ?? "/";
    if (isProxyPath(url)) return proxy(req, res);
    if (req.method === "GET" && url.split("?")[0] === AUTH_MODE_PATH) return sendAuthMode(res, token);
    if (req.method !== "GET" && req.method !== "HEAD") {
      res.writeHead(405, { allow: "GET, HEAD", ...SECURITY_HEADERS });
      return res.end();
    }
    let pathname;
    try {
      pathname = decodeURIComponent(new URL(url, "http://local").pathname);
    } catch {
      return notFound(res);
    }
    if (pathname.includes("\0")) return notFound(res);
    const file = path.resolve(root, "." + path.posix.normalize("/" + pathname));
    if (file !== root && !file.startsWith(root + path.sep)) return notFound(res);
    const asset = pathname.startsWith("/assets/");
    statFile(file, (err, st) => {
      if (!err && st.isFile()) return sendFile(req, res, file, asset);
      // Missing asset -> 404; any other unknown path is a client-side route -> index.html.
      if (asset || path.extname(pathname)) return notFound(res);
      sendFile(req, res, path.join(root, "index.html"), false);
    });
  });
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href;
if (isMain) {
  const host = process.env.HOST || "127.0.0.1";
  const port = Number(process.env.PORT || DEFAULT_PORT);
  let server;
  let token = null;
  try {
    token = resolveOperatorToken();
    // Signing in for the browser turns "can open this page" into "is the operator". That is fine on loopback;
    // on any other interface it must be asked for explicitly.
    const loopback = ["127.0.0.1", "localhost", "::1"].includes(host);
    if (token && !loopback && process.env.WOLONG_ALLOW_OPEN !== "1") {
      throw new Error(`refusing to sign in automatically on ${host}: everyone who can reach this port would be the operator. Bind HOST=127.0.0.1, unset WOLONG_TOKEN/WOLONG_TOKEN_FILE, or set WOLONG_ALLOW_OPEN=1 to accept that.`);
    }
    server = createAppServer({ token, allowHosts: loopback ? [] : [host] });
  } catch (e) {
    console.error(e instanceof Error ? e.message : e);
    process.exit(1);
  }
  server.listen(port, host, () => {
    const target = resolveApiTarget(process.env.WOLONG_API);
    console.log(`wolong-web listening on http://${host}:${port}  (/v1/* -> ${target.origin})`);
    if (token) console.log("signing in with the configured operator token: the page opens without asking for one");
  });
  const stop = () => {
    server.close(() => process.exit(0));
    server.closeAllConnections(); // open SSE streams would otherwise hold shutdown
  };
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
}

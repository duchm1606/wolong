# Wolong Operator UI (reference)

A standalone React + TypeScript + Tailwind v4 monitoring and operator UI for
[`wolong serve`](../docs/VIEW-PROJECTION.md). It speaks only Wolong's public
contracts: `ViewDoc v1` (`GET /v1/view`), the SSE invalidation stream
(`GET /v1/view/events`), `TailView`, `/v1/stats` and the Operator API commands. It never
touches SQLite, `internal/core`, or the Go binary, and is not embedded in it.

## Run

```sh
cd web && npm install
WOLONG_API=http://127.0.0.1:7420 npm run dev      # Vite dev server, /v1/* proxied
npm run build && npm run serve                    # production: serves dist/ + proxies /v1/* (HOST, PORT, WOLONG_API)
npm run preview                                   # vite preview, /v1/* proxied
npm run typecheck && npm test
```

`WOLONG_API` defaults to `http://127.0.0.1:7420`. `serve` binds `127.0.0.1:4173` by
default (`HOST`, `PORT`). The browser only talks to its own origin; the same-origin
`/v1/*` proxy (`proxy.mjs`, used by `server.mjs` and the Vite dev/preview servers)
forwards `Authorization`, `If-None-Match`, `ETag`/`304`, and streams SSE unbuffered,
so `wolong serve` needs no CORS changes.

## Token

Paste an Operator API token on the sign-in screen and pick where it lives: this tab's
memory (default), `sessionStorage`, or `localStorage`. It is sent only as
`Authorization: Bearer ...` (SSE uses `fetch()` streaming because `EventSource` cannot
set headers, and `?token=` is rejected by the daemon). Nothing is hardcoded. A 401 or a
credential-level 403 (`unknown_principal`, `wrong_credential_type`) returns to the sign-in
screen and clears the stored token; resource-level 403s render where they happen.

## Behaviour notes

- Controls render only for actions present in the item's `allowedActions`; a read-only
  `service` principal gets a read-only UI. `update_quota` has no HTTP route yet and is
  not rendered. `declare_dead` and `stop` require confirmation (`declare_dead` also a reason).
- Untrusted text (titles, evidence, amendments, assumptions, tail lines, `externalRef`)
  is rendered as plain React text and framed as untrusted; only `http(s)` URLs become links.
- Cost is never shown as `$0.00` when unknown: `costRecords < records` is shown as a
  lower bound with "partial n/m" (runs whose usage is unavailable also have unknown cost),
  and `costRecords == 0` as "unknown".

## Components and licensing

`src/components/confluence/` holds unmodified MIT-licensed free components from
[Confluence UI](https://github.com/cavaldos/confluenceUI), with `AFFECTUI-LICENSE.txt`
and a `NOTICE.md`. The Pro-only demos are not vendored. Light/dark `--aui-*` tokens live in
`src/styles/theme.css`.

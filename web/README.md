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

The sign-in screen asks for one access key (the daemon's Operator API token) and offers
"Remember this key". Without the tick the key lives in `sessionStorage` (survives a reload,
gone when the tab closes); with it, in `localStorage` until you sign out. It is sent only as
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

## Views

`Orchestration` (default), `Task Board`, `Decision Inbox`, `Hosts & Connections`, `Alerts`, `Stats`.

**Orchestration** is the live picture, all derived from the `ViewDoc` the app already keeps
current over SSE (`src/lib/orchestration.ts`, pure and unit-tested):

- *Pipeline*: each active/parked task's stage, `Intake/Gate -> Scout -> Builder [Worktree] -> Verify ->
  Independent Review [Evidence Floor] -> Delivery/Done`, from `writeAuthority`, `evidenceFloorStatus`,
  `activeSeats[]` ids and `recentEvents[].kind` (never from free text). Orthogonal *overlays* (`Parked /
  Needs Decision`, `Blocked`, `Waiting`, `Frozen Partition` + TTL) are shown beside it, not merged into it, with
  `homeHostId`, `leaseEpoch`, topology / evidence floor and the active seat role.
- *Agent fleet*: hosts -> tasks -> seats, seat-slot utilisation, queued/parked work, live elapsed timers.
  Elapsed timers measure time since the daemon last changed the thing (heartbeat / task update); the ViewDoc
  has no start time, cost, driver or model, so none is shown.
- *Live monitors*: tasks holding an active seat (at most 6, most recently updated) poll their curated
  `TailView` every 4s with `afterSeq`. The polls go through `WolongClient`, are aborted when the view is left,
  the task finishes, or you sign out, and stop on a refused (401/403) endpoint.
- *Inline decisions*: open decisions resolve in place, all on the same decision card (an irreversible or
  policy-loosening one carries a red risk badge). Same contract as the inbox: exactly
  `{expectedDecisionRevision, choiceId}`, 409 `stale_revision` / `decision_closed` stay visible, and a
  principal without `resolve_decision` sees the choices as inert text.

Clicking any task title, fleet node or queue chip opens the full `TaskDetail` + `TailView` panel.

## Components and licensing

`src/components/confluence/` holds (1) unmodified MIT-licensed free components from
[Confluence UI](https://github.com/cavaldos/confluenceUI), with `AFFECTUI-LICENSE.txt`, and (2) five adapted
AI-agent components (`agent-fleet`, `agent-monitor`, `agent-queue`, `thinking-state`, `decision-card`) that are **not** MIT-covered upstream and are used under the project owner's authorization.
Read `NOTICE.md` before redistributing. Light/dark `--aui-*` tokens live in `src/styles/theme.css`.

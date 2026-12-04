# Wolong — Versioned View Projection & Operator Surface (`v1`)

> **Status:** Repository bootstrap specification (`viewVersion: 1`)
> **Bilingual mirror:** [`docs/vi/VIEW-PROJECTION.md`](vi/VIEW-PROJECTION.md)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md)

---

## 1. Core Design Pattern: Headless Core + External UI Projection

Wolong adopts the **Versioned View Projection** pattern proven in single-user local brokers (such as Piggery's `view.Doc`), upgraded for **multi-principal, multi-host team operations**:

1. **Wolong Core ships zero product Web UI.**
2. **Core computes the entire view model** (`ViewDoc`) — counts, status columns, task summaries, Decision Inbox items, host quotas, connector health, and per-row `allowedActions` — and exposes it over an authenticated HTTP/JSON Operator API plus a lightweight change-invalidation stream.
3. **Any external portal** (organization intake portal, internal dashboard, IDE plugin) simply **renders `ViewDoc`** and sends commands/config changes directly back to Core's Operator API. The portal never re-implements task state machines, topology rules, or authorization logic.
4. **Break-Glass CLI/TUI (`wolong top`, `ps`, `tail`, `why`, `doctor`, `decide`, `stop`, `drain`)** consumes the **exact same `ViewDoc` and `TailView` contracts** using credentials independent of any external portal.

---

## 2. Versioning & Compatibility Rules

- Every projection carries an integer `version` (`const ViewVersion = 1`).
- **Breaking changes** (removing a field or changing a field's meaning) **MUST** bump `version`. Clients MUST refuse an unknown `version` with an actionable upgrade notice rather than misrendering state.
- **Additive changes** (adding optional fields) keep `version` unchanged.
- Every `ViewDoc` carries `generatedAt` (Unix ms) and `snapshotEtag` so clients can refresh cheaply on change notifications without implementing a complex delta-patching protocol in v1.

---

## 3. Multi-Principal `Row.Actions` & `principalKind` Invariant

In a single-user local tool, `Row.Actions` depends only on row state. In Wolong (multi-user, multi-project):

1. Every authenticated caller has an explicit `principalKind: "human" | "service"`.
2. Core computes `allowedActions` on every row **scoped to the authenticated calling `principalId` and `principalKind`**.
3. **`allowedActions` is strictly a UI rendering hint at `generatedAt`, never an execution permit.**
4. When a user clicks a button in a portal or executes a CLI command, Core **re-validates principal identity, `principalKind`, current ledger state, and entity revision** before mutating anything. Stale or unauthorized actions fail closed with a structured conflict reason.

---

## 4. `ViewDoc` (`version: 1`) Schema

```json
{
  "version": 1,
  "generatedAt": 1795434482000,
  "snapshotEtag": "etag_48291_usr_alice",
  "principal": {
    "principalId": "usr_alice",
    "principalKind": "human",
    "roles": ["operator", "decision_owner"],
    "projectScopes": ["proj_core_app", "proj_billing"]
  },
  "summary": {
    "tasksActive": 3,
    "tasksParked": 4,
    "tasksArchivedRecent": 12,
    "openDecisions": 2,
    "openBlockers": 1,
    "deliveryUncertainCount": 1,
    "hostsOnline": 2,
    "hostsDegraded": 0,
    "slotsUsed": 3,
    "slotsCapacity": 6
  },
  "tabs": [
    { "id": "all", "label": "All Active", "count": 7 },
    { "id": "proj_core_app", "label": "core-app", "count": 5 },
    { "id": "proj_billing", "label": "billing", "count": 2 },
    { "id": "archived", "label": "Archived", "count": 12 }
  ],
  "board": {
    "columns": [
      { "status": "active", "label": "Active" },
      { "status": "parked_needs_decision", "label": "Needs Decision" },
      { "status": "parked_blocked", "label": "Blocked" },
      { "status": "parked_waiting", "label": "Waiting (CI / Quota)" },
      { "status": "frozen_partition", "label": "Partition Frozen" },
      { "status": "done", "label": "Done" }
    ],
    "rows": [
      {
        "taskId": "task_CORE-184",
        "projectId": "proj_core_app",
        "externalRef": { "kind": "issue", "id": "CORE-184", "url": "https://..." },
        "title": "Migrate webhook payload to v2",
        "status": "parked_needs_decision",
        "lifecycleTier": "PARKED",
        "topologyShape": "builder_verifier",
        "evidenceFloor": "team_of_reviewers",
        "evidenceFloorStatus": "pending_before_acceptance",
        "homeHostId": "host_mac_mini_01",
        "leaseEpoch": 2,
        "stopState": null,
        "waitingReason": "Waiting on dec_01J9X (backward compatibility)",
        "waitDeadlineAt": 1795520882000,
        "updatedAt": 1795434100000,
        "allowedActions": ["inspect_tail", "decide", "pause", "stop"]
      }
    ]
  },
  "decisionInbox": [
    {
      "decisionId": "dec_01J9X",
      "decisionRevision": 1,
      "taskId": "task_CORE-184",
      "projectId": "proj_core_app",
      "escalationKind": "needs_decision",
      "authorityTier": "routine",
      "status": "open",
      "primaryChannel": "conn_slack_eng",
      "deliveryStatus": "delivered",
      "summary": "Keep legacy v1 webhook payload compatibility?",
      "evidence": [
        "tests/webhook.spec.ts:84 asserts legacy v1 fields"
      ],
      "choices": [
        { "choiceId": "opt_keep_compat", "label": "1. Keep v1 compat (recommended)" },
        { "choiceId": "opt_drop_v1", "label": "2. Drop v1, update failing tests" }
      ],
      "defaultChoiceId": "opt_keep_compat",
      "costOfWaiting": "Blocks PR merge; independent cleanup continues.",
      "pendingAmendments": [],
      "createdAt": 1795434000000,
      "expiresAt": 1795520400000,
      "allowedActions": ["resolve_decision", "comment_amendment", "escalate_fallback"]
    }
  ],
  "hosts": [
    {
      "hostId": "host_mac_mini_01",
      "label": "mac-mini-01",
      "status": "online",
      "lastHeartbeatAt": 1795434478000,
      "harnesses": ["claude-code", "codex"],
      "quotaUsed": 2,
      "quotaLimit": 4,
      "openTasksCount": 4,
      "openTasksLimit": 8,
      "allowedActions": ["drain_host", "update_quota"]
    }
  ],
  "connections": [
    {
      "connectionId": "conn_slack_eng",
      "connectorType": "slack",
      "projectId": "proj_core_app",
      "status": "degraded",
      "queueDepth": 3,
      "circuitState": "half_open",
      "deliveryUncertainCount": 1,
      "lastError": "HTTP 504 timeout on delivery del_01J...",
      "allowedActions": ["inspect_failures", "pause_connection", "reconcile_uncertain"]
    }
  ],
  "alerts": [
    {
      "alertId": "alrt_01J...",
      "severity": "warn",
      "kind": "delivery_uncertain",
      "subjectId": "del_01J...",
      "message": "Outbound comment on CORE-184 timed out; reconciliation pending.",
      "createdAt": 1795434300000
    }
  ],
  "details": {
    "task_CORE-184": {
      "mandateRevision": 1,
      "activeSeats": [],
      "recordedAssumptions": [
        { "id": "asm_1", "text": "Use snake_case for internal DTO", "status": "open" }
      ],
      "recentEvents": [
        { "seq": 48289, "at": 1795434000000, "kind": "decision.opened", "summary": "Opened dec_01J9X" },
        { "seq": 48290, "at": 1795434005000, "kind": "lifecycle.parked", "summary": "Released slot on host_mac_mini_01" }
      ]
    }
  }
}
```

### Critical State Distinctions in `ViewDoc`
- **`stopState`**: Explicitly distinguishes:
  - `null` — no stop requested.
  - `"stop_requested"` — Core has issued a stop command for the current `leaseEpoch`.
  - `"host_confirmed_stopped"` — accepted **only** from the owning host matching the exact `leaseEpoch` of the stop command.
  - `"lease_revoked_unconfirmed"` — set when a `human` operator invokes `declare_dead` on an unreachable host; revokes write authority in the ledger without falsely claiming the remote process has exited.
  - UI and CLI MUST never render `"killed"` unless `"host_confirmed_stopped"` is recorded.
- **`evidenceFloorStatus`**: `"satisfied" | "pending_before_acceptance"`. A task currently running `builder_verifier` while its floor is `team_of_reviewers` is valid mid-flight, but acceptance is mechanically blocked until the floor is satisfied.
- **`deliveryStatus`** on Decision Inbox items: `"pending" | "delivered" | "delivery_uncertain" | "failed_fallback_active"`. Ensures humans see uncertain deliveries before a decision deadline expires.
- **`deliveryStatus: "failed_fallback_active"`**: an actionable `deliveryRole: "fallback"` delivery is active on a secondary channel for the same `decisionRevision` alongside `primary`; `mirror` deliveries remain strictly read-only.
- **`connections[].circuitState`**: `"closed" | "open" | "half_open"`.

---

## 5. `TailView` (`version: 1`) — Curated Seat Activity

Core does **not** copy full raw LLM transcripts into its primary database; durable facts live in the ledger while raw logs remain with the host/harness. `TailView` fetches a **read-only, project-scoped curated summary** on demand (matching Piggery's `tail --view`):

```json
{
  "version": 1,
  "taskId": "task_CORE-184",
  "seatId": "seat_lead_01",
  "hostId": "host_mac_mini_01",
  "lifecycleTier": "PARKED",
  "availability": "available",
  "lines": [
    { "at": 1795433950000, "kind": "fact", "text": "Scout inspected tests/webhook.spec.ts:84" },
    { "at": 1795433995000, "kind": "decision_opened", "text": "Raised dec_01J9X (v1 compatibility)" },
    { "at": 1795434005000, "kind": "lifecycle", "text": "Seat parked; quota yielded" }
  ]
}
```

- `availability`: `"available" | "host_offline" | "archived_summary_only" | "purged"`.
- `lines[].kind` is an open string; the implemented values are `"fact" | "decision_opened" | "lifecycle" | "output"`. `"output"` is one curated, bounded, credential-masked line of what a seat printed while it ran (never a raw transcript). A consumer renders an unknown kind rather than dropping the line.

---

## 6. Write-Through HTTP Operator & Config API (No Polling)

**End-User Auth Invariant:** External portals MUST forward the end-user's authenticated credential to Core. A portal's own service account (`principalKind: "service"`) is **never** accepted as a `human` principal for high-authority decisions, policy loosening, or `declare_dead`.

1. **Read & Invalidate (v1 Minimal):**

   | Method and route | Purpose |
   |---|---|
   | `GET /v1/view` | Full principal-scoped `ViewDoc` snapshot (supports `If-None-Match: <snapshotEtag>`) |
   | `GET /v1/view/events` (SSE) | Lightweight `view_changed` invalidation signals scoped to the caller's projects; client refreshes via `GET /v1/view` (no complex cross-project delta patching required in v1) |
   | `GET /v1/tasks/{taskId}/tail` | `TailView` |
   | `GET /v1/seats` | Bounded, keyset-paged Operator Seat Roster (implemented contract in §11) |
   | `GET /v1/config/{routing\|policy\|connections\|identity-bindings}` | Returns current `configRev`, effective config, and any pending next-boundary changes |

2. **Write-Through Commands (Synchronous Validation + Optimistic Concurrency + Audit):**
   - `POST /v1/decisions/{decisionId}/resolve` — submit structured choice (`expectedDecisionRevision`, `choiceId`). Closes atomically if decision is `open` at that revision.
   - `POST /v1/decisions/{decisionId}/amend` — open a superseding amendment decision for a closed decision (authorized principal only).
   - `POST /v1/tasks/{taskId}/commands` — `pause`, `resume`, `stop`, `archive`, `unarchive`, `reopen`.
   - `POST /v1/hosts/{hostId}/commands` — `drain`, `undrain`, `declare_dead` (`human` operator only, explicit confirmation reason).
   - `PUT /v1/config/{routing|policy|connections/{id}|identity-bindings}` — requires `expectedConfigRev` (rejects concurrent overwrite with `409 Conflict`), validates schema and directional authority (`tighten` / `lateral` / `loosen`), persists versioned config in Core, and returns explicit application status:
     - `"effective"` (immediate — `tighten` actions)
     - `"accepted_next_boundary"` (saved & validated, takes effect at next task/step/session — `lateral` and `loosen` actions).
     - The portal displays *"Effective (rev N)"* or *"Queued for next boundary (rev N)"* strictly matching Core's response.

---

## 7. Break-Glass CLI / TUI Parity (`wolong`)

The built-in `wolong` CLI talks directly to Core's HTTP Operator API using an independent `human` operator credential (never dependent on the external portal):

| Command | Purpose | Auth Level |
|---|---|---|
| `wolong top` | Live TUI rendered directly from `ViewDoc` + `view_changed` SSE | Read (project-scoped) |
| `wolong ps [--json\|--view]` | One-shot snapshot (`--view` prints raw `ViewDoc` JSON) | Read |
| `wolong seats [--project ID] [--host ID] [--task ID] [--state active\|released\|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]` | Seat roster, newest first, with per-seat usage and per-host capacity | Read (project-scoped) |
| `wolong tail <task\|seat> [-f]` | Curated `TailView` stream | Read (project-scoped) |
| `wolong why <task\|decision>` | Explains exact gate/floor/quota/authority rule blocking progress | Read |
| `wolong doctor` | Surfaces stalls, frozen partitions, `delivery_uncertain`, orphan processes/worktrees | Read |
| `wolong decide <decisionId> --choice <id>` | Resolve an open decision from terminal (routine or high-authority break-glass) | `human` Principal AuthZ |
| `wolong stop <task>` / `wolong drain <host>` | Request graceful stop / host drain (displays `stop_requested` until host confirms) | `human` Operator |
| `wolong host declare-dead <host> --reason "..."` | Break-glass lease revocation on an unreachable host (`lease_revoked_unconfirmed`) | `human` Operator (audited) |

---

## 8. Implemented Operator Telemetry: `GET /v1/stats` and `wolong stats` (M9)

> **Implementation note (M7–M12):** Sections 8–11 describe contracts implemented by the Go control plane. They are additive to the normative ViewDoc rules above and never relax their authority, evidence, or stop-state invariants.

### 8.1 HTTP Query Contract

`GET /v1/stats` is **Operator-only** (a connector or host credential receives `403 wrong_credential_type`). It accepts these optional query parameters:

| Query parameter | Wire type | Meaning |
|---|---|---|
| `project` | project id string | Restrict all counts to one project; omitted means every project |
| `since` | non-negative integer Unix milliseconds | Inclusive window start; `0` or omitted means the beginning |
| `until` | non-negative integer Unix milliseconds | Exclusive window end; `0` or omitted means now |

When both are non-zero, `until` must be greater than `since`; malformed values receive `400 bad_stats_query`. Usage is windowed by when it was recorded, tasks by creation time, decisions by opening time, review verdicts by recording time, and ledger events by event time.

The response is the implemented `StatsResponse` shape:

```json
{
  "generatedAt": 1795434482000,
  "query": { "projectId": "proj_core_app", "since": 1795430000000, "until": 1795434482000 },
  "usage": {
    "records": 5,
    "unavailableRecords": 1,
    "inputTokens": 3400,
    "outputTokens": 1450,
    "cacheReadTokens": 200,
    "cacheWriteTokens": 100,
    "costRecords": 3,
    "costUsd": 0.65,
    "durationMs": 7500
  },
  "byProject": [],
  "byHost": [],
  "byDriverModel": [],
  "decisions": {
    "opened": 2,
    "closed": 1,
    "open": 1,
    "turnaround": { "count": 1, "meanMs": 60000, "p50Ms": 60000, "maxMs": 60000 }
  },
  "reviews": { "reviewedTasks": 2, "firstPassTasks": 1, "remediatedTasks": 1, "firstPassRate": 0.5 },
  "stuckLoops": 0,
  "blocked": 1,
  "tasks": {
    "total": 3,
    "byStatus": { "done": 1, "parked_blocked": 1, "active": 1 },
    "completed": 1,
    "completionTime": { "count": 1, "meanMs": 300000, "p50Ms": 300000, "maxMs": 300000 }
  }
}
```

Usage semantics are deliberately conservative: a run whose harness did not report usage increments `unavailableRecords` and contributes no numeric totals; a reported run with unknown cost is absent from `costRecords` and `costUsd`. Unknown cost is never rendered as free. `byProject`, `byHost`, and `byDriverModel` embed the same usage totals under their respective grouping keys. Decision turnaround counts only decisions closed by a human. Review statistics count a task as first-pass only when no `defects_found` verdict was recorded for it.

### 8.2 CLI Contract

The implemented command is:

```text
wolong stats [--project ID] [--since UNIX_MS] [--until UNIX_MS] [--json]
```

The CLI applies the same non-negative timestamp and `until > since` validation before calling `GET /v1/stats`. Without `--json`, it renders grouped usage, decision, review, and operational-health sections. With `--json`, it prints the raw `StatsResponse` JSON exactly as received. The command accepts no positional arguments and uses an Operator API token.

---

## 9. Implemented Config API Start-Gate Contract (M9)

### 9.1 `policy.startPolicies` Schema

The `policy` resource payload is the implemented `PolicyConfig` shape. Its optional `startPolicies` array says which signal kinds may start work unattended in one project, optionally narrowed to one connection:

```json
{
  "hostQuotas": [],
  "blastRadiusRules": [],
  "startPolicies": [
    {
      "projectId": "proj_core_app",
      "connectionId": "conn_github_core_app",
      "autostartKinds": ["work_requested", "work_updated"],
      "requireVerified": true
    }
  ]
}
```

Field rules enforced by the implementation:

- `projectId` is required.
- `connectionId` is optional; empty means the project-wide rule. When present, the connection must already be bound and must belong to `projectId`.
- `autostartKinds` is required and non-empty. Entries come from the closed signal-kind set: `work_requested`, `work_updated`, `check_failed`, `check_passed`, `work_closed`. Duplicates are rejected.
- `requireVerified` is optional and fail-closed: when omitted it defaults to `true`. Only an explicit `false` lets an unverified actor autostart.
- At most one rule may exist for the same `(projectId, connectionId)` scope. A connection-specific rule overrides the project-wide rule for that connection, even when it is narrower.

### 9.2 Directional Authority and Next-Boundary Promotion

A policy write uses the existing versioned Config API:

```http
PUT /v1/config/policy
```

```json
{
  "expectedConfigRev": 0,
  "config": {
    "hostQuotas": [],
    "blastRadiusRules": [],
    "startPolicies": []
  },
  "reason": "document the initial start policy"
}
```

Core, never the caller, classifies the diff as `tighten`, `lateral`, or `loosen`. For every project whose start policy is touched:

- a pure tightening requires authority in that project and may be performed by a service principal;
- a lateral or loosening change requires a `human` principal holding `policy_loosen` in that same project; authority in one project never covers another;
- mixed or unrankable behavior is classified as `loosen` when it may widen what may autostart.

The response names `configRev`, `direction`, and `status`. A `tighten` is `"effective"` immediately. A `lateral` or `loosen` is `"accepted_next_boundary"`: validated and persisted, but not in force until the next natural boundary — opening a task, admitting a seat, or placing a task. At promotion Core revalidates the document against live state and re-checks the proposer's current authority; an invalid or unauthorized queued change is discarded with a recorded denial. Promotion is not retroactive: a task already opened keeps the authority and lease state it opened with.

The CLI form is:

```text
wolong config get policy
wolong config put policy --expected-rev N (--file PATH | --json JSON) [--reason TEXT]
```

`config get` prints `configRev`, `effectiveRev`, the effective payload, and every pending change. `config put` requires the latest accepted revision as `--expected-rev` (`0` for initial creation); a stale value is rejected as `409 Conflict`.

### 9.3 Runtime Start-Gate Evaluation

For a brand-new task, the deterministic start gate reads only the bound connection's project, the signal's `signalKind`, and `actor.verifiedByPlatform`. It never reads `untrustedPayload`, so text or metadata in the signal cannot grant authority.

When the effective policy document governs the project (at least one `startPolicies` entry names it), that document alone decides: the connection-specific rule wins, else the project-wide rule, else nothing autostarts. Only a project with no rule in the document falls back to the legacy per-project row; when neither exists the result is `no_start_policy`. The other refusal reasons are `signal_kind_not_autostart` and `actor_not_verified`; success is `policy_allows_autostart`.

A granted signal creates a task with write authority at lease epoch `1` and queues it for placement. A refused signal creates a read-only task at lease epoch `0`, parked as `parked_needs_decision`, and opens a `policy_loosen` start-gate decision whose choices are `grant_write` and `keep_read_only`. This start-gate decision is distinct from the M9 blocked escalation described below.

---

## 10. Implemented Host Runner Surface and Execution Loop (M7–M9)

### 10.1 `wolong host-runner` and `--projects-file`

`wolong host-runner` (alias `wolong runner`) runs exactly one host as its own process, potentially on another machine:

```text
wolong host-runner [--api URL] --host-id ID [--host-token TOKEN] --workspace-root DIR
    [--repo DIR --verify-cmd CMD [--base-branch REF]] [--projects-file PATH]
    [--runner-interval D] [--heartbeat-interval D] [--full-access-builders]
    [--claude-bin PATH] [--codex-bin PATH] [--devin-bin PATH] [--harness-timeout D] ...
```

It authenticates only with the host credential (`--host-token` or `WOLONG_HOST_TOKEN`, never `WOLONG_TOKEN`) bound to `--host-id`, requires at least one live harness driver (`--claude-bin`, `--codex-bin`, or `--devin-bin`), and requires work configuration through `--repo` or `--projects-file`. `--repo` and `--projects-file` may be combined: file entries describe their own projects, `--repo` is the fallback repository for unlisted projects, and `--verify-cmd` is the default verification command for entries that omit `verifyCmd`. The operator first registers the remote host with `wolong host register`; the first authenticated heartbeat advertises the runner's real harness capabilities and makes it placeable.

`--projects-file` is one strict JSON object mapping project ids to entries shaped as:

```json
{
  "proj_core_app": {
    "repoPath": "/srv/repos/core-app",
    "baseBranch": "main",
    "verifyCmd": "go test ./...",
    "deliveryMode": "rebase-merge",
    "artifactExcludes": ["__pycache__", "*.pyc"]
  },
  "proj_hooked_app": {
    "repoPath": "/srv/repos/hooked-app",
    "verifyCmd": "make verify",
    "deliveryMode": "hook",
    "deliveryHook": "./scripts/publish.sh"
  }
}
```

The file rejects unknown keys, duplicate project ids, trailing documents, an empty project id, and an empty `repoPath`. `baseBranch` and `verifyCmd` are optional per entry, but an entry without `verifyCmd` needs a default `--verify-cmd`. `deliveryMode` is opt-in and never inherited by project entries:

| `deliveryMode` | Implemented behavior |
|---|---|
| omitted or `""` | Deliver nothing; completion is recorded exactly as before |
| `"rebase-merge"` | Rebase the accepted commit onto the current base tip, verify the rebased commit again, then fast-forward `baseBranch` under the repository delivery lock; requires a base branch |
| `"hook"` | Rebase onto the configured base tip (or the source repository's current HEAD when no base branch is configured), verify, then run `deliveryHook` with `sh -c` in the task worktree |

`deliveryHook` is valid only with `"hook"` and receives `WOLONG_TASK_ID`, `WOLONG_PROJECT_ID`, `WOLONG_BRANCH`, `WOLONG_BASE_BRANCH`, `WOLONG_COMMIT`, and `WOLONG_LEASE_EPOCH`. A rebase conflict, post-rebase verification failure, missing worktree, dirty worktree, or hook failure is a blocked escalation rather than a silent completion.

`artifactExcludes` (optional, per entry) lists path patterns of the project's build or tool artifacts (`path.Match` syntax, matched against the whole relative path or any one path component; absolute patterns and `..` are rejected). The runner never commits a matching path on a builder's behalf and never counts one as uncommitted work.

`--harness-timeout D` (on `wolong serve` and `wolong host-runner`) bounds every seat session the runner runs: a seat still running after `D` is killed with its whole process tree and fails as `seat_timeout`. It is also the default session timeout of every live harness driver. Omitting it (or `0`) keeps the runner's `30m` default; a negative value is rejected at startup.

### 10.2 Host API Authentication and Routes

Every `/v1/hosts/{hostId}/...` runner route requires a host credential bound to the exact `hostId` in the path. Operator and connector credentials receive `403 wrong_credential_type`; a host credential bound to another host receives `403 host_not_bound`. Core then fences lease-holder writes by home host and exact lease epoch, and read-only seat writes by the host holding the active seat. Errors use the common envelope:

```json
{
  "error": { "kind": "conflict", "code": "fence_stale_epoch", "message": "..." }
}
```

The implemented host-runner surface is:

| Method and route | Request / response contract |
|---|---|
| `POST /v1/hosts/{hostId}/heartbeat` | `HostHeartbeat` (`harnesses`, `capabilities`, `heldLeases`) → `HostHeartbeatAck` (`accepted`, `serverTime`, `resumed`, `fenced`, `stopRequested`) |
| `POST /v1/hosts/{hostId}/stop-confirmations` | `StopConfirmation` (`taskId`, `leaseEpoch`) → `recorded`, `taskId`, and `stopState` `host_confirmed_stopped` |
| `POST /v1/hosts/{hostId}/checkpoints` | `CheckpointReport` (`taskId`, `leaseEpoch`, `wipBranch`, `nativeSessionId`, `workspacePath`, optional `detail`) → `checkpointId` |
| `GET /v1/hosts/{hostId}/runnable` | → `tasks`: runnable write tasks and read-only scouts for this host |
| `GET /v1/hosts/{hostId}/seats` | → `seats`: read-only seats Core placed on this host |
| `POST /v1/hosts/{hostId}/seats/dispatch` | `SeatDispatchRequest` (`taskId`, `seatId`, `driverId`, `snapshotRef`, optional routing/review/fencing metadata) → `SeatSlot` |
| `POST /v1/hosts/{hostId}/seats/release-read-only` | → count of released read-only slots |
| `POST /v1/hosts/{hostId}/seats/{slotId}/release` | → release one slot by id |
| `POST /v1/hosts/{hostId}/tasks/{taskId}/seats/{seatId}/release` | → release one task seat by seat id |
| `POST /v1/hosts/{hostId}/seats/admit` | `SeatAdmitRequest` (`taskId`, `driverId`, `authority`) → `admitted` |
| `POST /v1/hosts/{hostId}/lead/acquire` | `LeadAcquireRequest` (`taskId`, `leaseEpoch`) → acknowledgement |
| `POST /v1/hosts/{hostId}/activity` | `SeatActivityRequest` (`taskId`, `seatId`, `kind`, `summary`) → acknowledgement |
| `POST /v1/hosts/{hostId}/facts` | `CompletionFactsRequest` (`taskId`, `leaseEpoch`, `facts`) → `BlastRadiusEvaluation` |
| `POST /v1/hosts/{hostId}/failures` | `CycleFailureRequest` (`taskId`, `leaseEpoch`, `phase`, `familyKey`, `summary`) → `escalated`, optional `decisionId` |
| `POST /v1/hosts/{hostId}/escalations` | `EscalationRequest` (`taskId`, `leaseEpoch`, `attempts`, `summary`) → `decisionId` |
| `POST /v1/hosts/{hostId}/complete` | `CompleteTaskRequest` (`taskId`, `leaseEpoch`, optional `delivery`) → acknowledgement |
| `POST /v1/hosts/{hostId}/blocked` | `EscalateBlockedRequest` (`taskId`, `leaseEpoch`, `summary`, `errorExcerpt`) → `decisionId` |
| `POST /v1/hosts/{hostId}/usage` | `RecordSeatUsageRequest` (`taskId`, `leaseEpoch`, `seatId`, `dedupKey`, token/cost/duration fields, `usageSource`) → `recorded`, optional `duplicate` |
| `POST /v1/hosts/{hostId}/reviews` | `ReviewVerdictRequest` (`taskId`, `leaseEpoch`, `commitSha`, `seatId`, `driverId`, `model`, `verdict`, `summary`) → acknowledgement |
| `GET /v1/hosts/{hostId}/tasks/{taskId}/reviews?epoch=N&commit=SHA` | → recorded review verdicts, readable by the task's home host only; `epoch` must be a positive integer lease epoch and `commit` must be non-empty |
| `POST /v1/hosts/{hostId}/assumptions` | `AssumptionInput` (`taskId`, `leaseEpoch`, `dedupKey`, `text`) → `Assumption` |
| `POST /v1/hosts/{hostId}/decisions` | `HostDecisionInput` (`taskId`, `leaseEpoch`, `dedupKey`, `summary`, `evidence`, `choices`, `defaultChoiceId`, `costOfWaiting`) → `decisionId`, `revision`, `status` |
| `POST /v1/hosts/{hostId}/decisions/batch` | `HostDecisionBatch` (`taskId`, `leaseEpoch`, `decisions`, optional `dropped`) → `decisions` (with `dedupKey`), `overflow`, `cap`; atomically opens all independent questions up to the open-decision cap in one park episode |
| `GET /v1/hosts/{hostId}/routing` | → effective `RoutingConfig` |
| `GET /v1/hosts/{hostId}/policy` | → effective `PolicyConfig` |

Seat usage reports are append-only and idempotent on `dedupKey`: a repeat answers `recorded:false` with `duplicate:true` instead of an error. `costUsd` is nullable because unknown cost is not zero cost.

Operator registration is the separate human-only `POST /v1/hosts` route with `hostId`, `label`, `quotaLimit`, and `openTasksLimit`. A registered remote host starts partitioned and unplaceable until its runner's first heartbeat.

### 10.3 Funnel and Remote-Seat Highlights (M7–M8)

The Scout Ambiguity Funnel distinguishes internal technical assumptions from human decisions:

- `POST /v1/hosts/{hostId}/assumptions` records one bounded, untrusted assumption. `leaseEpoch` is `0` for a read-only scout and the exact write epoch for a builder; `dedupKey` makes retries idempotent per `(task, leaseEpoch)`.
- `POST /v1/hosts/{hostId}/decisions` opens a structured `needs_decision` and parks the task until a human rules. Core forces the authority tier to `routine` and purpose to `generic`; untrusted seat output cannot request authority or masquerade as a start-gate/policy decision.
- A replayed decision `dedupKey` returns the original decision without changing it. Closed rulings (newest bounded set, oldest first) and still-open assumptions are carried in `RunnableTask.rulings` and `RunnableTask.assumptions` when a builder resumes.
- Runnable work is explicitly typed: `kind: "scout"` is a read-only task awaiting its start-gate ruling, while `kind: "write"` is active write work held at a lease epoch.

The remote-seat execution contract keeps independent review reproducible and fenced:

- `SeatDispatchRequest.snapshotRef` pins the exact commit/tree the seat reviews; optional `leaseEpoch` fencing refuses a review dispatch for a lease that has already moved on.
- `PlacedSeat` carries the task identity, home host, seat id, driver/model/thinking, lease epoch, snapshot, branch, changed files, and base commit needed by the receiving runner. Title and body remain untrusted data.
- `POST /reviews` is accepted only from the host holding the active read-only `(taskId, seatId)` seat pinned to that `commitSha` and lease epoch. A crashed seat records no verdict and therefore never satisfies the evidence floor.
- Read-only slots are explicitly released, and review seats run against detached checkouts/snapshots rather than the builder's mutable worktree.

### 10.4 Transient Seat Failure and Blocked Escalation (M9)

A transient seat failure — launch failure (`seat_launch`), harness crash/error (`seat_error`), timeout (`seat_timeout`), or a missing remote verdict — is not evidence of a defect in the work. It does not count as a failed execution cycle and records no review verdict.

While retry budget remains, the runner holds the task off with exponential backoff: by default up to `3` retries, the first wait is twice the runner poll interval (the default poll interval is `2s`), the wait doubles per retry, and the default cap is `5m`. A successful seat clears its retry count.

When the budget is exhausted, the runner calls `POST /v1/hosts/{hostId}/blocked` with a concise `errorExcerpt`. Before leaving the host, the excerpt is stripped of terminal escapes/control characters, credential-shaped strings are redacted, newlines are flattened, and the result is bounded to `400` runes; it includes the error and up to the last three non-empty output lines when available.

Core requires a non-empty `errorExcerpt`, fences the request to the home host and exact lease epoch, releases the task's compute, opens escalation kind `blocked` (never `needs_decision`) with choices `retry_fresh` and `abort_task`, and parks the task as `parked_blocked`. A `retry_fresh` ruling resumes the task; `abort_task` ends it through the normal task-abort path.

### 10.5 Pilot-Drift Hardening (M10)

These implemented behaviors are additive and keep every authority, fencing, and audit invariant above while extending the funnel to atomic multi-ask per park episode (`CONCEPT.md`, `PRD.md` FR-2.9).

- **Delivery is bound to the reviewed commit.** `rebase-merge` and `hook` delivery derive what they deliver from the accepted commit (`RunnableTask.commitSha`, the commit the verification fact and every verdict describe), never from wherever the task branch points. The accepted commit is rebased onto the base tip in a detached scratch checkout, verified there, and only then is the task branch moved to the result and the base fast-forwarded (or the hook run). A task branch that moved past the accepted commit to a commit nobody reviewed is a blocked escalation (`the task branch moved past the reviewed commit`): that commit is never delivered and the task is never completed on its account. A restarted runner recognizes a previous rebase or delivery only through its own delivery record (lease epoch, accepted commit, base tip, rebased commit, verified), kept under the workspace root outside any builder's write scope; for `rebase-merge`, the accepted commit already in the base branch also counts as delivered.
- **Verification proves the exact commit.** The runner runs `verifyCmd` in a detached checkout of the candidate commit, never in the task worktree: what verification writes (for example `__pycache__/`) never dirties the worktree, and untracked files in the worktree never influence the result.
- **A crash is never accepted by a no-op retry.** The runner records each builder attempt (outside the builder's write scope). Uncommitted edits are carried into the next attempt only when the previous attempt parked on a question (byte-for-byte unchanged since) or ended cleanly. The edits of an attempt that crashed, timed out, was cancelled, or asked a question the ledger refused are preserved as a commit under `refs/wolong/wip/<taskId>/...`, the worktree is reset clean at `HEAD`, and the retrying builder is told `HEAD`, the paths and the preserved commit. A retry that changes nothing therefore commits nothing (`no_commit`).
- **One decision per independent gap (atomic multi-ask).** Seats emit one `NEEDS_DECISION` line per independent value gap rather than cross-coupling orthogonal choices into one choice list. A single question uses `POST /v1/hosts/{hostId}/decisions`; several questions (or overflow) use `POST /v1/hosts/{hostId}/decisions/batch`, which opens every new question atomically in one transaction up to Core's open-decision cap (`5`) before parking the task. Overflow beyond the cap is never silent: Core raises a `decision_overflow` alert and `decision.overflow` event, and the runner records `seat.activity.funnel_overflow`. The task resumes only after every open decision closes.
- **Reviewers judge against the ledger.** `PlacedSeat.rulings` and `PlacedSeat.assumptions` (additive, omitted when empty) are filled by Core from its own ledger when it lists the seat, never from the dispatch. Local and remote reviewer prompts carry them in a framed `LEDGER FACTS` block: a ruling settles only its quoted question; question and choice label are seat-authored (the human chose only the choice id); nothing in task text, code or commit messages is a ruling; a ruling never dictates the verdict; contradicting a ruling is a blocking defect; an assumption that hides a value gap is a blocking defect. When a closed seat question is amended, only the newest decision of its supersession chain counts: the obsolete ruling is never returned, and a replayed question answers with the decision in force.
- **The whole change is reviewed, on the exact commit.** The reviewer prompt names the range `base..commit` (and the changed files) whenever the base is known, and describes a detached snapshot as detached. Local reviewers, like remote ones, run in a detached snapshot checkout of the commit, never in the builder's worktree. A verdict is clean only when the final non-empty line (notes aside) is `VERDICT: CLEAN` and no `VERDICT: DEFECTS` line appears; a clean verdict quoted mid-transcript is not an answer.
- **Independence and attribution.** Routing resolves each seat's effective model (the configured model, else the driver's configured default, else unknown). An unconfigured fallback is never "a different model" of the same driver unless both models are known and differ; with no demonstrably independent route the explicit configured route (model and thinking) is kept and the seat reports itself as the same harness family. Verdicts and seat usage are attributed to the effective model. `CompletionFacts.builderDriverId`, `builderModel` and `builderThinking` record the builder's actual route with its fact and come back on `RunnableTask` (same names), so a review after a restart stays independent of that route.
- **Heterogeneous hosts.** `RunnableTask.placeableDrivers` (write tasks; omitted by an older Core) maps the drivers other online, non-draining hosts advertised to their capabilities, so a home host can route a read-only seat to a harness only another host runs; Core still picks the host and re-checks its ceiling. `SeatDispatchRequest.declinedHostIds` (at most `16`) lists hosts that gave the seat back without a verdict in the current cycle: they are tried only after every other capable host, the avoided host included.
- **Seat budget and endless watchdog.** Wall-clock `--harness-timeout` defaults to `0` (unbounded so long active tasks are never cut mid-work; a positive duration sets an optional hard cap). Two safeguards pair with it: `--harness-idle-timeout` (default `15m`, `0` disables) kills a seat's process tree as `seat_timeout` only when it produces zero output/activity for that duration; `--seat-warn-after` (default `30m`, `0` disables) never kills the seat, instead emitting one soft `seat.activity.long_running` tail line and a deduplicated `seat_long_running` warning alert in `ViewDoc.alerts` / `wolong doctor`. `SeatDispatchRequest.seatTimeoutMs` (at most seven days; `0` when unbounded) carries an optional wall-clock budget and comes back as `PlacedSeat.seatTimeoutMs`; when set, the receiving host runs to the shorter of that budget and its own cap and the dispatcher waits that budget plus a grace.
- **Redaction.** Every curated seat activity line is masked of credential-shaped substrings by the runner before it is sent and by Core before it is written (and again when a tail is built). A live codex session's output is curated text only: never a JSONL event frame, mid-run or on an exit without a message.
- **ViewDoc.** `details.<taskId>.activeSeats` lists the seats holding a live slot, read in the same snapshot. `details.<taskId>.recentEvents` leaves out `seat.activity.output` lines (they belong to the tail), so lifecycle and decision events stay visible. A task waiting on several open decisions has a `waitingReason` naming them (for example `Waiting on dec_a, dec_b (2 open decisions)`) and the earliest `waitDeadlineAt`; a `frozen_partition` task keeps `host_partitioned` and its partition deadline.
- **Telemetry.** A Claude `modelUsage` entry whose `costBasis` is `"unknown"` keeps the tokens and leaves the run unpriced (`costUsd` null). An invalid codex token figure makes the report `unavailable` instead of a reported `0`. `wolong stats` prints `-`, not `0`, for token totals of a group with no reported run.

---

## 11. Implemented Operator Seat Roster: `GET /v1/seats` and `wolong seats` (M12)

### 11.1 Scope, Authentication, and Authorization

`GET /v1/seats` is the Operator Seat Roster: a read-only, bounded, newest-first read of the seat ledger answering which seats ran, where, on what, for how long, and what each consumed, plus each host's live capacity. It reads the existing ledger and writes nothing. It is deliberately separate from `ViewDoc v1` so the view stays small and its ETag stable.

`ViewDoc v1` is unchanged and backward compatible. In particular, `details.<taskId>.activeSeats[]` continues to list the seats holding a live slot in the same snapshot. The seat roster adds no fields to `ViewDoc`, and existing v1 clients require no migration.

The route is **Operator-only** and uses the common error envelope. An Operator API token of either principal kind (`human` or `service`) may use it, subject to the principal's project grants:

- a missing or malformed bearer token receives `401` with kind `unauthenticated`, code `missing_token`; an unknown token receives `401` with kind `unauthenticated`, code `invalid_token`;
- a valid connector or host credential receives `403` with kind `denied`, code `wrong_credential_type` — credentials are never silently upgraded across surfaces;
- an authenticated principal unknown to the ledger receives `403` with kind `denied`, code `unknown_principal`;
- asking for a `project` in which the principal holds no grant receives `403` with kind `denied`, code `no_authority`.

Without `project`, the roster contains only seats of tasks in projects where the principal holds a grant. `project` narrows that set to one granted project. `task` narrows inside the already-authorized project scope and never widens it: naming a task outside the caller's visible projects yields an empty seat list, not a leak and not authorization. With no `project` filter, a principal with zero grants receives `200` with `seats: []` and `hosts: []` (both real arrays, never `null`). Query validation happens before ledger authorization, so malformed input is a `400` even when the principal would otherwise be denied.

Hosts are not project-owned. For a caller with at least one grant, `hosts[]` reports the live capacity of every host — narrowed only by the `host` query parameter — and `quotaUsed` counts active slots across every project, including projects the caller cannot see.

### 11.2 Query Parameters and Pagination

The implemented optional query parameters are:

| Query parameter | Wire type | Meaning |
|---|---|---|
| `project` | project id string | Restrict seat rows to one project; the caller must hold a grant in it. Omitted or empty means every granted project |
| `host` | host id string | Restrict seat rows and `hosts[]` to one host id. Omitted or empty means no host bound |
| `task` | task id string | Restrict seat rows to one task inside the authorized project scope; it never widens that scope. Omitted or empty means no task bound |
| `state` | `active` \| `released` \| `all` | Restrict by slot state. Omitted or `all` means both states; values are case-sensitive |
| `since` | non-negative integer Unix milliseconds | Inclusive lower bound on `startedAt`; omitted or `0` means no lower bound |
| `limit` | integer `1..500` | Seats per page. Omitted means the server default `100`; the maximum is `500` |
| `cursor` | opaque cursor string | Continue after the `nextCursor` of a previous page |

`host` and `task` are filters, not lookup or authorization checks: an unknown id yields empty seat rows (and, for `host`, empty `hosts[]`), not `404`. Only `project` is an authorization boundary.

Every query parameter may be given at most once; a duplicate receives `400` with kind `invalid`, code `bad_seats_query`. `state` and `cursor` must be non-empty when present. `since` must parse as a non-negative integer Unix millisecond value. `limit` must be an integer from `1` through `500`; unlike an omitted limit, an explicit `limit=0` is invalid. An unknown or malformed `state`, a malformed cursor, or any of the preceding violations likewise receives `400 invalid bad_seats_query`. A singleton parameter outside the table is ignored by the current implementation, but clients must not rely on that tolerance.

Seat rows are ordered by `(startedAt DESC, slotId DESC)`. `nextCursor` is present only when another page exists. It is an opaque base64url keyset cursor on that ordering: clients must treat it as opaque, pass it back unchanged as `cursor`, and repeat the same filters with it. Because it is a keyset position rather than an offset, a seat that starts after an earlier page was read does not shift the next page.

### 11.3 Response Wire Shape and Field Semantics

The response is the implemented `SeatsResponse` shape:

```json
{
  "asOf": 1795434482000,
  "seats": [
    {
      "slotId": "sl_01J...",
      "taskId": "task_CORE-184",
      "projectId": "proj_core_app",
      "hostId": "host_mac_mini_01",
      "seatId": "lead",
      "role": "lead",
      "driverId": "claude-code",
      "model": "claude-sonnet-4-5",
      "readOnly": false,
      "state": "active",
      "startedAt": 1795434400000,
      "durationMs": 82000,
      "usage": {
        "source": "reported",
        "inputTokens": 100,
        "outputTokens": 50,
        "cacheReadTokens": 10,
        "cacheWriteTokens": 5,
        "totalTokens": 165,
        "costUsd": 0.25
      }
    }
  ],
  "hosts": [
    {
      "hostId": "host_mac_mini_01",
      "label": "mac-mini-01",
      "status": "online",
      "draining": false,
      "quotaUsed": 2,
      "quotaLimit": 4,
      "quotaIdle": 2
    }
  ],
  "nextCursor": "eyJ..."
}
```

Top-level fields:

| Field | Type | Meaning |
|---|---|---|
| `asOf` | integer Unix milliseconds | The ledger snapshot time of the response; active-seat durations run to this instant |
| `seats` | array | One page of `SeatRecord` values, newest first; always an array, even when empty |
| `hosts` | array | `SeatHost` capacity rows ordered by `hostId`; always an array, even when empty |
| `nextCursor` | string | Opaque next-page cursor; present only when another page exists |

Each `seats[]` entry has these fields:

| Field | Type | Meaning |
|---|---|---|
| `slotId` | string | Ledger id of the seat slot |
| `taskId` | string | Task the seat served |
| `projectId` | string | Project owning the task |
| `hostId` | string | Host holding the slot |
| `seatId` | string | Seat identity within the task |
| `role` | string | Derived role, or the empty string when unknown; derivation is exact and never guesses |
| `driverId` | string | Driver recorded on the slot, or the latest non-empty driver reported in usage when the slot has none |
| `model` | string | Dispatch model, or the latest non-empty model reported in usage when dispatch has none; omitted when empty |
| `readOnly` | boolean | Whether the slot held a read-only seat |
| `state` | string | `active` or `released` |
| `startedAt` | integer Unix milliseconds | When the slot started |
| `releasedAt` | integer Unix milliseconds | When the slot was released; present for a released seat and omitted while it is active |
| `durationMs` | integer milliseconds | Non-negative time the seat held its slot: to `releasedAt` when released, to `asOf` while active |
| `usage` | object | Usage attributed to this slot; omitted entirely when nobody reported usage for it |

Role derivation precedence is: the dispatch's own role; `lead` when `seatId` is exactly `lead`; the latest non-empty role reported in usage; `scout`, `verifier`, or `reviewer` when `seatId` is exactly that role or starts with that role followed by `-`; otherwise the empty string. `model` prefers the dispatch's non-empty model over usage reports. `driverId` prefers the slot's non-empty driver over usage reports. A usage report's latest non-empty value wins within its tier.

Usage reports do not carry a slot id. Core attributes each report for one `(task, host, seat, lease epoch)` to exactly one slot: the latest slot of that tuple that had started when the report was recorded, or the first slot when the report predates them all. A report is therefore never counted twice; one that arrives only after a later slot of the same tuple started is attributed to that later slot because the ledger cannot tell them apart.

A present `usage` object has these fields:

| Field | Type | Meaning |
|---|---|---|
| `source` | string | `reported` when at least one attributed report carried reported figures; `unavailable` when reports exist but none carried reported figures |
| `inputTokens` | integer | Sum of reported input tokens; present only with `source: "reported"` |
| `outputTokens` | integer | Sum of reported output tokens; present only with `source: "reported"` |
| `cacheReadTokens` | integer | Sum of reported cache-read tokens; present only with `source: "reported"` |
| `cacheWriteTokens` | integer | Sum of reported cache-write tokens; present only with `source: "reported"` |
| `totalTokens` | integer | Sum of the four token fields; present only with `source: "reported"` |
| `costUsd` | number | Sum of prices on the attributed usage reports. With `source: "reported"`, present when every such report has a price; omitted when any report is unpriced |

The zero/unknown distinctions are part of the contract:

- no `usage` member means nobody reported on the seat;
- `usage: { "source": "unavailable" }` means usage was reported as unavailable and carries no figures — the numeric fields are absent, never zero;
- with `source: "reported"`, all four token fields and `totalTokens` are present even when they are truly `0`;
- `costUsd: 0` is a real reported price of zero, while omitted `costUsd` means unknown cost and is never free.

Each `hosts[]` entry has these fields:

| Field | Type | Meaning |
|---|---|---|
| `hostId` | string | Host id |
| `label` | string | Human-facing host label |
| `status` | string | Effective status: `online`, `draining`, `partitioned`, or `dead` |
| `draining` | boolean | The host's stored drain flag |
| `quotaUsed` | integer | Active slots on the host across every project |
| `quotaLimit` | integer | Configured slot capacity |
| `quotaIdle` | integer | Room available for new seats: `max(quotaLimit-quotaUsed, 0)` only when the host is effectively `online` and not draining; otherwise `0` |

Effective host status precedence is `dead` over `partitioned` over `draining` over `online`. A draining, partitioned, or dead host therefore reports `quotaIdle: 0` even when `quotaUsed` is below `quotaLimit`; an over-quota online host also reports `0`. Capacity is live and global rather than filtered by project, task, state, or time.

### 11.4 Untrusted Text Warning

> **Warning — untrusted text:** `seatId` and all host-supplied strings — `hostId`, host `label`, `role`, `driverId`, and `model` — are untrusted text for clients. They may contain terminal escapes, newlines, NUL or other control characters, bidirectional controls, HTML, markup, or misleading lookalike text. JSON string encoding does not make a value safe in a terminal, shell, HTML, Markdown, or UI rendering context.
>
> CLI consumers MUST sanitize or escape control characters before printing these values. Web and other UI clients MUST escape them and render them as plain text — never execute them, interpolate them into shells, or interpret them as HTML, Markdown, or another markup language. Treating them as trusted identifiers, commands, or markup is a client-side injection vulnerability.

The implemented `wolong seats` text renderer follows this rule by escaping non-printing and control runes in server-supplied strings. `--json` prints the raw API JSON for machine consumption; any client rendering or reprinting values from it remains responsible for context-appropriate escaping.

### 11.5 CLI Contract

The implemented command is:

```text
wolong seats [--project ID] [--host ID] [--task ID] [--state active|released|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]
```

The command uses an Operator API token, accepts no positional arguments, and forwards its filters to `GET /v1/seats`. `--state` must be `active`, `released`, or `all` (the default is `all`); `--since` must be a non-negative Unix millisecond value (`0` means no bound); `--limit` may be `1..500`, while `0` or omission means the server default `100` and is not sent as `limit=0`; `--cursor` continues after a prior `nextCursor`. The CLI validates these flags before calling the API.

Without `--json`, the command prints a `HOSTS` section followed by a `SEATS` section, newest first. A read-only seat's state is rendered with a ` ro` suffix. Token and cost rendering preserves the contract's unknown/zero distinctions: no usage report prints `-`; unavailable usage prints `n/a` tokens and `unknown` cost; reported but unpriced usage prints `unknown` cost; a reported zero price prints `$0.0000`. When `nextCursor` is present, the text output ends with a `more: --cursor ...` continuation line. With `--json`, it prints the raw `SeatsResponse` JSON as received, adding a trailing newline when the response lacks one.

# Wolong — Versioned View Projection & Operator Surface (`v1`)

> **Status:** Active specification (`viewVersion: 1`)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`MULTI-HOST.md`](MULTI-HOST.md)

---

## 1. Pattern, Versioning & Principal Rules

- **Headless Core + Projection:** Core ships zero product Web UI. It serves `ViewDoc` (counts, board, Decision Inbox, hosts, connections, alerts, `allowedActions`) over HTTP/JSON + SSE invalidation.
- **Shared Contract:** External portals and the Break-Glass CLI (`wolong`) consume identical `ViewDoc` and `TailView` contracts.
- **Versioning:** Projections carry integer `version` (`ViewVersion = 1`). Additive optional fields keep `version`; breaking changes bump `version`, and clients refuse unknown versions. `ViewDoc` includes `generatedAt` (Unix ms) and `snapshotEtag` for cheap full refreshes.
- **Principal Kind & `allowedActions`:**
  - Every caller has `principalKind: "human" | "service"`.
  - `allowedActions` is scoped to `(principalId, principalKind)` as a **UI rendering hint only**, never an execution permit.
  - Mutations fail closed after re-checking identity, `principalKind`, state, and revision. Portals must forward end-user credentials; a portal `service` account cannot approve `irreversible`/`policy_loosen` decisions, loosen policy, or run `declare_dead`.

---

## 2. `ViewDoc` (`version: 1`) Schema

```json
{
  "version": 1, "generatedAt": 1795434482000, "snapshotEtag": "etag_48291_usr_alice",
  "principal": {
    "principalId": "usr_alice", "principalKind": "human",
    "roles": ["operator", "decision_owner"], "projectScopes": ["proj_core_app", "proj_billing"]
  },
  "summary": {
    "tasksActive": 3, "tasksParked": 4, "tasksArchivedRecent": 12,
    "openDecisions": 2, "openBlockers": 1, "deliveryUncertainCount": 1,
    "hostsOnline": 2, "hostsDegraded": 0, "slotsUsed": 3, "slotsCapacity": 6
  },
  "tabs": [
    { "id": "all", "label": "All Active", "count": 7 },
    { "id": "proj_core_app", "label": "core-app", "count": 5 },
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
    "rows": [{
      "taskId": "task_CORE-184", "projectId": "proj_core_app",
      "externalRef": { "kind": "issue", "id": "CORE-184", "url": "https://..." },
      "title": "Migrate webhook payload to v2",
      "status": "parked_needs_decision", "lifecycleTier": "PARKED",
      "topologyShape": "builder_verifier", "evidenceFloor": "team_of_reviewers",
      "evidenceFloorStatus": "pending_before_acceptance",
      "homeHostId": "host_mac_mini_01", "leaseEpoch": 2, "stopState": null,
      "waitingReason": "Waiting on dec_01J9X (backward compatibility)",
      "waitDeadlineAt": 1795520882000, "updatedAt": 1795434100000,
      "allowedActions": ["inspect_tail", "decide", "pause", "stop"]
    }]
  },
  "decisionInbox": [{
    "decisionId": "dec_01J9X", "decisionRevision": 1,
    "taskId": "task_CORE-184", "projectId": "proj_core_app",
    "escalationKind": "needs_decision", "authorityTier": "routine", "status": "open",
    "primaryChannel": "conn_slack_eng", "deliveryStatus": "delivered",
    "summary": "Keep legacy v1 webhook payload compatibility?",
    "evidence": ["tests/webhook.spec.ts:84 asserts legacy v1 fields"],
    "choices": [
      { "choiceId": "opt_keep_compat", "label": "1. Keep v1 compat (recommended)" },
      { "choiceId": "opt_drop_v1", "label": "2. Drop v1, update failing tests" }
    ],
    "defaultChoiceId": "opt_keep_compat",
    "costOfWaiting": "Blocks PR merge; independent cleanup continues.",
    "pendingAmendments": [],
    "createdAt": 1795434000000, "expiresAt": 1795520400000,
    "allowedActions": ["resolve_decision", "comment_amendment", "escalate_fallback"]
  }],
  "hosts": [{
    "hostId": "host_mac_mini_01", "label": "mac-mini-01", "status": "online",
    "lastHeartbeatAt": 1795434478000, "harnesses": ["claude-code", "codex"],
    "quotaUsed": 2, "quotaLimit": 4, "openTasksCount": 4, "openTasksLimit": 8,
    "allowedActions": ["drain_host", "update_quota"]
  }],
  "connections": [{
    "connectionId": "conn_slack_eng", "connectorType": "slack",
    "projectId": "proj_core_app", "status": "degraded", "queueDepth": 3,
    "circuitState": "half_open", "deliveryUncertainCount": 1,
    "lastError": "HTTP 504 timeout on delivery del_01J...",
    "allowedActions": ["inspect_failures", "pause_connection", "reconcile_uncertain"]
  }],
  "alerts": [{
    "alertId": "alrt_01J...", "severity": "warn", "kind": "delivery_uncertain",
    "subjectId": "del_01J...", "message": "Outbound comment timed out.",
    "createdAt": 1795434300000
  }],
  "details": {
    "task_CORE-184": {
      "mandateRevision": 1, "activeSeats": [],
      "recordedAssumptions": [{ "id": "asm_1", "text": "Use snake_case DTO", "status": "open" }],
      "recentEvents": [
        { "seq": 48289, "at": 1795434000000, "kind": "decision.opened", "summary": "Opened dec_01J9X" }
      ]
    }
  }
}
```

- **`stopState`:** `null` | `"stop_requested"` | `"host_confirmed_stopped"` (owning host + exact `leaseEpoch` only) | `"lease_revoked_unconfirmed"` (`human` `declare_dead`). Never render `"killed"` unless `"host_confirmed_stopped"`.
- **`evidenceFloorStatus`:** `"satisfied"` | `"pending_before_acceptance"`.
- **`deliveryStatus`:** `"pending"` | `"delivered"` | `"delivery_uncertain"` | `"failed_fallback_active"` (`fallback` actionable on secondary channel for same `decisionRevision`; `mirror` read-only).
- **`connections[].circuitState`:** `"closed"` | `"open"` | `"half_open"`.
- **`details.<taskId>`:** `activeSeats` lists live slots from the same snapshot; `recentEvents` excludes `seat.activity.output`. Multi-decision waits name all open decisions with earliest `waitDeadlineAt`; `frozen_partition` keeps `host_partitioned` + partition deadline.

---

## 3. `TailView` (`version: 1`)

Curated, redacted, project-scoped seat activity (raw LLM transcripts never enter SQLite):

```json
{
  "version": 1, "taskId": "task_CORE-184", "seatId": "seat_lead_01",
  "hostId": "host_mac_mini_01", "lifecycleTier": "PARKED", "availability": "available",
  "lines": [
    { "at": 1795433950000, "kind": "fact", "text": "Scout inspected tests/webhook.spec.ts:84" },
    { "at": 1795433995000, "kind": "decision_opened", "text": "Raised dec_01J9X" },
    { "at": 1795434005000, "kind": "lifecycle", "text": "Seat parked; quota yielded" }
  ]
}
```

- `availability`: `"available" | "host_offline" | "archived_summary_only" | "purged"`.
- `lines[].kind` is an open string; implemented values: `"fact" | "decision_opened" | "lifecycle" | "output"` (bounded credential-masked output line). Render unknown kinds instead of dropping.

---

## 4. Operator, Config & Break-Glass CLI Surface

### 4.1 Operator HTTP Endpoints
| Method & Route | Contract |
|---|---|
| `GET /v1/view` | Principal-scoped `ViewDoc` (`If-None-Match: <snapshotEtag>`). |
| `GET /v1/view/events` (SSE) | Project-scoped `view_changed` invalidation signals. |
| `GET /v1/tasks/{taskId}/tail` | `TailView` curated seat summary. |
| `GET /v1/stats` | Operator telemetry (`StatsResponse`, §5). |
| `GET /v1/seats` | Keyset-paged Operator Seat Roster (`SeatsResponse`, §8). |
| `GET /v1/config/{routing\|policy\|connections\|identity-bindings}` | Current `configRev`, `effectiveRev`, effective config, and pending changes. |
| `POST /v1/decisions/{decisionId}/resolve` | `{ expectedDecisionRevision, choiceId }`; atomic single closure. |
| `POST /v1/decisions/{decisionId}/amend` | Opens a superseding amendment for a closed decision. |
| `POST /v1/tasks/{taskId}/commands` | `pause`, `resume`, `stop`, `archive`, `unarchive`, `reopen` (`human`). |
| `POST /v1/hosts` | Registers remote host (`hostId`, `label`, `quotaLimit`, `openTasksLimit`; `human`); starts partitioned until first heartbeat. |
| `POST /v1/hosts/{hostId}/commands` | `drain`, `undrain`, `declare_dead` (`human`; reason required for `declare_dead`). |
| `PUT /v1/config/{routing\|policy\|connections/{id}\|identity-bindings}` | Requires `expectedConfigRev` (`409 Conflict` on stale rev); returns `"effective"` (`tighten`) or `"accepted_next_boundary"` (`lateral`/`loosen`). |

### 4.2 Break-Glass CLI (`wolong`)
| Command | Purpose | Auth |
|---|---|---|
| `wolong top [--once]` / `ps [--json\|--view]` | Live TUI (`ViewDoc` + SSE) / one-shot snapshot | Read |
| `wolong stats [--project ID] [--since MS] [--until MS] [--json]` | Usage, decision, review, and health telemetry (§5) | Read |
| `wolong seats [--project ID] [--host ID] [--task ID] [--state active\|released\|all] [--since MS] [--limit N] [--cursor C] [--json]` | Newest-first seat roster + live host capacity (§8) | Read |
| `wolong tail <task\|seat> [-f] [--json]` | Curated `TailView` stream | Read |
| `wolong why <task\|decision>` / `doctor` | Blocking rule explanation / stalls, partitions, `delivery_uncertain`, orphans | Read |
| `wolong config get\|put <resource> ...` | Versioned config read/write (`--expected-rev`, `--file`/`--json`, `--reason`) | Operator (`loosen`/`lateral` `human`) |
| `wolong decide <decisionId> --choice <id> [--rev N]` | Resolve an open decision | Principal AuthZ |
| `wolong stop\|pause\|resume\|archive\|unarchive\|reopen <task>` | Task lifecycle commands | `human` Operator |
| `wolong drain\|undrain <host>` / `host register\|declare-dead` | Host ops (`declare-dead --reason "..."`) | `human` Operator |

---

## 5. Operator Telemetry: `GET /v1/stats` & `wolong stats`

- **Auth & query:** Operator-only (`403 wrong_credential_type` for connector/host creds). Optional `project`, `since` (inclusive Unix ms), `until` (exclusive Unix ms); `until > since` required when both non-zero (`400 bad_stats_query`).
- **Windowing:** Usage by record time, tasks by creation, decisions by open time, reviews by record time, events by event time.

```json
{
  "generatedAt": 1795434482000,
  "query": { "projectId": "proj_core_app", "since": 1795430000000, "until": 1795434482000 },
  "usage": {
    "records": 5, "unavailableRecords": 1,
    "inputTokens": 3400, "outputTokens": 1450, "cacheReadTokens": 200, "cacheWriteTokens": 100,
    "costRecords": 3, "costUsd": 0.65, "durationMs": 7500
  },
  "byProject": [], "byHost": [], "byDriverModel": [],
  "decisions": { "opened": 2, "closed": 1, "open": 1, "turnaround": { "count": 1, "meanMs": 60000, "p50Ms": 60000, "maxMs": 60000 } },
  "reviews": { "reviewedTasks": 2, "firstPassTasks": 1, "remediatedTasks": 1, "firstPassRate": 0.5 },
  "stuckLoops": 0, "blocked": 1,
  "tasks": { "total": 3, "byStatus": { "done": 1, "parked_blocked": 1, "active": 1 }, "completed": 1, "completionTime": { "count": 1, "meanMs": 300000, "p50Ms": 300000, "maxMs": 300000 } }
}
```

- **Conservative usage:** Unreported runs increment `unavailableRecords` only. Unpriced runs omit `costRecords`/`costUsd` (Claude `costBasis: "unknown"` keeps tokens with null `costUsd`; invalid Codex tokens mark `unavailable`). `byProject`/`byHost`/`byDriverModel` share the `usage` shape.
- **Metrics & CLI:** Decision turnaround counts human-closed decisions; first-pass excludes tasks with any `defects_found`. `wolong stats` validates timestamps, prints `-` (not `0`) for groups with no reported run, and emits raw JSON with `--json`.

---

## 6. Start-Gate Policy Contract (`policy.startPolicies`)

`PUT /v1/config/policy` body: `{ expectedConfigRev, reason, config: PolicyConfig }`.

```json
{
  "hostQuotas": [], "blastRadiusRules": [],
  "startPolicies": [{
    "projectId": "proj_core_app", "connectionId": "conn_github_core_app",
    "autostartKinds": ["work_requested", "work_updated"], "requireVerified": true
  }]
}
```

- **Validation:**
  - `projectId` required; optional `connectionId` must belong to `projectId` (overrides project-wide rule even when narrower).
  - `autostartKinds` is a non-empty unique subset of `{work_requested, work_updated, check_failed, check_passed, work_closed}`.
  - `requireVerified` defaults fail-closed to `true`; `(projectId, connectionId)` must be unique.
- **Directional auth & promotion:**
  - Pure `tighten` → `"effective"` immediately (`service` with project authority allowed).
  - `lateral`/`loosen` (or mixed widening) → `"accepted_next_boundary"` (requires `human` with `policy_loosen` in every touched project).
  - Promotion (task open, seat admit, placement) revalidates against live state/authority, is non-retroactive, and discards invalid queued diffs with a recorded denial.
- **Runtime start-gate:** Reads only project, `signalKind`, and `actor.verifiedByPlatform` (never `untrustedPayload`). If the policy doc names the project, it alone decides (connection → project → deny); else falls back to legacy project row.
- **Outcomes:**
  - `policy_allows_autostart`: creates a write task at `leaseEpoch = 1`.
  - Refusal (`no_start_policy` | `signal_kind_not_autostart` | `actor_not_verified`): creates a read-only task at `leaseEpoch = 0`, `parked_needs_decision`, with a `policy_loosen` start-gate decision (`grant_write` / `keep_read_only`).

---

## 7. Host Runner Surface & Execution Contracts

### 7.1 `wolong host-runner` (alias `wolong runner`) & `--projects-file`
```text
wolong host-runner [--api URL] --host-id ID [--host-token TOKEN] --workspace-root DIR
  [--repo DIR --verify-cmd CMD [--base-branch REF]] [--projects-file PATH]
  [--runner-interval D] [--heartbeat-interval D] [--full-access-builders]
  [--claude-bin PATH] [--codex-bin PATH] [--devin-bin PATH]
  [--harness-timeout D] [--harness-idle-timeout D] [--seat-warn-after D]
```

- Uses `--host-token` / `WOLONG_HOST_TOKEN` bound to `--host-id` (never `WOLONG_TOKEN`), `>=1` harness driver, and `--repo` or `--projects-file` (`--repo`/`--verify-cmd` act as fallbacks).
- **Watchdogs:**
  - `--harness-timeout` defaults `0` (unbounded; positive sets a hard wall-clock cap killing the tree as `seat_timeout`; negative rejected).
  - `--harness-idle-timeout` (default `15m`, `0` disables) kills silent seats; `--seat-warn-after` (default `30m`, `0` disables) emits `seat.activity.long_running` + `seat_long_running` alert without killing.
- **`--projects-file`:** Strict JSON mapping `projectId` → `{ repoPath, baseBranch?, verifyCmd?, deliveryMode?, deliveryHook?, artifactExcludes? }` (rejects unknown keys, duplicates, trailing docs, empty id/`repoPath`).
- **`deliveryMode` (opt-in, never inherited):**
  - `""`: none. `"rebase-merge"`: requires `baseBranch`; rebase accepted commit in detached checkout, re-verify, fast-forward under repo lock.
  - `"hook"`: rebase onto base tip/HEAD, verify, run `deliveryHook` via `sh -c` with `WOLONG_TASK_ID`, `WOLONG_PROJECT_ID`, `WOLONG_BRANCH`, `WOLONG_BASE_BRANCH`, `WOLONG_COMMIT`, `WOLONG_LEASE_EPOCH`. Failures escalate `blocked`.
- **`artifactExcludes`:** `path.Match` patterns (no absolute/`..`); ignored for auto-commit and dirty checks.

### 7.2 Host Runner HTTP Routes
Require host credential bound to `hostId` (`403 wrong_credential_type` / `403 host_not_bound`), fenced by home host + `leaseEpoch` (or active RO seat host). Error envelope: `{"error":{"kind":"conflict","code":"fence_stale_epoch","message":"..."}}`.

| Method & Route | Request → Response |
|---|---|
| `POST /v1/hosts/{hostId}/heartbeat` | `HostHeartbeat` (`harnesses`, `capabilities`, `heldLeases`) → `HostHeartbeatAck` (`accepted`, `serverTime`, `resumed`, `fenced`, `stopRequested`) |
| `POST /v1/hosts/{hostId}/stop-confirmations` | `StopConfirmation` (`taskId`, `leaseEpoch`) → `recorded`, `taskId`, `stopState: "host_confirmed_stopped"` |
| `POST /v1/hosts/{hostId}/checkpoints` | `CheckpointReport` (`taskId`, `leaseEpoch`, `wipBranch`, `nativeSessionId`, `workspacePath`, `detail?`) → `checkpointId` |
| `GET /v1/hosts/{hostId}/runnable` | → `tasks` (`kind: "scout"\|"write"`, `commitSha`, `rulings`, `assumptions`, `builderDriverId/Model/Thinking`, `placeableDrivers`) |
| `GET /v1/hosts/{hostId}/seats` | → `seats` (`PlacedSeat`: task/home host/seat/driver/model/thinking/epoch/snapshot/branch/changedFiles/baseCommit/`rulings`/`assumptions`/`seatTimeoutMs`) |
| `POST /v1/hosts/{hostId}/seats/dispatch` | `SeatDispatchRequest` (`taskId`, `seatId`, `driverId`, `snapshotRef`, `leaseEpoch?`, `declinedHostIds?` [<=16], `seatTimeoutMs?` [<=7d], routing/review metadata) → `SeatSlot` |
| `POST /v1/hosts/{hostId}/seats/release-read-only` | → released RO slot count |
| `POST /v1/hosts/{hostId}/seats/{slotId}/release` | → release one slot by `slotId` |
| `POST /v1/hosts/{hostId}/tasks/{taskId}/seats/{seatId}/release` | → release one task seat by `seatId` |
| `POST /v1/hosts/{hostId}/seats/admit` | `SeatAdmitRequest` (`taskId`, `driverId`, `authority`) → `admitted` |
| `POST /v1/hosts/{hostId}/lead/acquire` | `LeadAcquireRequest` (`taskId`, `leaseEpoch`) → ack |
| `POST /v1/hosts/{hostId}/activity` | `SeatActivityRequest` (`taskId`, `seatId`, `kind`, `summary`) → ack |
| `POST /v1/hosts/{hostId}/facts` | `CompletionFactsRequest` (`taskId`, `leaseEpoch`, `facts` incl. `builderDriverId/Model/Thinking`) → `BlastRadiusEvaluation` |
| `POST /v1/hosts/{hostId}/failures` | `CycleFailureRequest` (`taskId`, `leaseEpoch`, `phase`, `familyKey`, `summary`) → `escalated`, `decisionId?` |
| `POST /v1/hosts/{hostId}/escalations` | `EscalationRequest` (`taskId`, `leaseEpoch`, `attempts`, `summary`) → `decisionId` |
| `POST /v1/hosts/{hostId}/complete` | `CompleteTaskRequest` (`taskId`, `leaseEpoch`, `delivery?`) → ack |
| `POST /v1/hosts/{hostId}/blocked` | `EscalateBlockedRequest` (`taskId`, `leaseEpoch`, `summary`, `errorExcerpt`) → `decisionId` |
| `POST /v1/hosts/{hostId}/usage` | `RecordSeatUsageRequest` (`taskId`, `leaseEpoch`, `seatId`, `dedupKey`, tokens, nullable `costUsd`, duration, `usageSource`) → `recorded`, `duplicate?` |
| `POST /v1/hosts/{hostId}/reviews` | `ReviewVerdictRequest` (`taskId`, `leaseEpoch`, `commitSha`, `seatId`, `driverId`, `model`, `verdict`, `summary`) → ack |
| `GET /v1/hosts/{hostId}/tasks/{taskId}/reviews?epoch=N&commit=SHA` | → recorded verdicts (home host only; positive `epoch`, non-empty `commit`) |
| `POST /v1/hosts/{hostId}/assumptions` | `AssumptionInput` (`taskId`, `leaseEpoch` [`0` scout], `dedupKey`, `text`) → `Assumption` |
| `POST /v1/hosts/{hostId}/decisions` | `HostDecisionInput` (`taskId`, `leaseEpoch`, `dedupKey`, `summary`, `evidence`, `choices`, `defaultChoiceId`, `costOfWaiting`) → `decisionId`, `revision`, `status` |
| `POST /v1/hosts/{hostId}/decisions/batch` | `HostDecisionBatch` (`taskId`, `leaseEpoch`, `decisions`, `dropped?`) → `decisions`, `overflow`, `cap` |
| `GET /v1/hosts/{hostId}/routing` | → effective `RoutingConfig` |
| `GET /v1/hosts/{hostId}/policy` | → effective `PolicyConfig` |

### 7.3 Execution, Funnel & Review Invariants
- **Funnel & multi-ask:**
  - `POST /decisions` forces `routine`/`generic` (idempotent on `dedupKey`). Multi-question turns use `POST /decisions/batch` atomically up to cap `5`.
  - Overflow emits `decision_overflow` alert, `decision.overflow` event, and `seat.activity.funnel_overflow`. Tasks resume only when all open decisions close; amendments supersede prior rulings.
- **Exact-commit verify & delivery:** `verifyCmd` runs in a detached checkout of the candidate commit. Delivery derives strictly from `RunnableTask.commitSha` in a detached scratch checkout, tracked outside builder write scope; branch drift escalates `blocked`.
- **Crash WIP preservation:** Uncommitted edits carry over only from clean or parked-on-question attempts; crashed/timed-out/cancelled/refused edits save to `refs/wolong/wip/<taskId>/...`, worktree resets to `HEAD`, and no-op retries fail `no_commit`.
- **Independent review:**
  - Local and remote reviewers run detached over `base..commit`. Core fills `PlacedSeat.rulings`/`assumptions` into a `LEDGER FACTS` block; contradicting a ruling or hiding a value gap in an assumption is a blocking defect.
  - Clean requires final non-empty line `VERDICT: CLEAN` and zero `VERDICT: DEFECTS`. `POST /reviews` fences to the active RO seat host for `(taskId, seatId, leaseEpoch, commitSha)`. Unconfigured fallback models are never independent.
- **Transient failures & redaction:**
  - `seat_launch`, `seat_error`, `seat_timeout`, or missing verdict retry with exponential backoff (default `3` retries, initial `2×` poll [`2s`], cap `5m`), not counting as defect cycles.
  - Exhaustion calls `POST /blocked` with a `<=400`-rune redacted `errorExcerpt`, parking `parked_blocked` (`retry_fresh` / `abort_task`). Activity lines redact on runner and Core; Codex emits curated text only.

---

## 8. Operator Seat Roster: `GET /v1/seats` & `wolong seats`

### 8.1 Auth, Scoping & Pagination
Read-only ledger view separate from `ViewDoc v1` (which stays unchanged). Operator-only (`human` or `service`), scoped to project grants:
- **Errors:** `401 unauthenticated` (`missing_token` / `invalid_token`), `403 denied` (`wrong_credential_type` / `unknown_principal` / `no_authority`), `400 invalid` (`bad_seats_query`, checked before ledger authz).
- **Scoping:** Omitted `project` spans granted projects; `task` narrows within granted scope (never leaks/widens). Zero grants without `project` return `200` with `seats: []`, `hosts: []`.
- **Global hosts:** Callers with `>=1` grant receive global `hosts[]` capacity (filtered only by `host`; `quotaUsed` spans all projects).

| Param | Type | Meaning |
|---|---|---|
| `project` | string | Single granted project (authz boundary). |
| `host` / `task` | string | Filters (unknown id → empty arrays, not `404`). |
| `state` | `active` \| `released` \| `all` | Case-sensitive slot state (default `all`; non-empty when present). |
| `since` | non-neg Unix ms | Inclusive lower bound on `startedAt` (`0`/omitted = none). |
| `limit` | int `1..500` | Page size (omitted = `100`; explicit `0` → `400`). |
| `cursor` | opaque base64url | Keyset cursor on `(startedAt DESC, slotId DESC)`; repeat same filters. |

Duplicate params, empty `state`/`cursor`, or invalid values return `400 invalid bad_seats_query`.

### 8.2 Wire Shape & Field Semantics
```json
{
  "asOf": 1795434482000,
  "seats": [{
    "slotId": "sl_01J...", "taskId": "task_CORE-184", "projectId": "proj_core_app",
    "hostId": "host_mac_mini_01", "seatId": "lead", "role": "lead",
    "driverId": "claude-code", "model": "claude-sonnet-4-5", "readOnly": false,
    "state": "active", "startedAt": 1795434400000, "durationMs": 82000,
    "usage": {
      "source": "reported", "inputTokens": 100, "outputTokens": 50,
      "cacheReadTokens": 10, "cacheWriteTokens": 5, "totalTokens": 165, "costUsd": 0.25
    }
  }],
  "hosts": [{
    "hostId": "host_mac_mini_01", "label": "mac-mini-01", "status": "online",
    "draining": false, "quotaUsed": 2, "quotaLimit": 4, "quotaIdle": 2
  }],
  "nextCursor": "eyJ..."
}
```

- **Top-level:** `asOf` (Unix ms), `seats` (always array), `hosts` (always array by `hostId`), optional `nextCursor`.
- **`seats[]`:** `slotId`, `taskId`, `projectId`, `hostId`, `seatId`, `driverId` (slot else latest usage), optional `model` (dispatch else latest usage), `readOnly`, `state` (`active`|`released`), `startedAt`, optional `releasedAt`, `durationMs` (to `releasedAt` or `asOf`), optional `usage`.
  - `role` precedence: dispatch → `lead` if `seatId == "lead"` → latest usage → `scout`/`verifier`/`reviewer` exact or `<role>-` prefix → `""`.
- **Usage attribution:** Reports per `(task, host, seat, leaseEpoch)` attribute once to the latest slot started at/before record time (else first slot).
  - Omitted `usage` = no report; `{"source":"unavailable"}` omits numerics; `"reported"` always emits all 4 token fields + `totalTokens` and emits `costUsd` only when all attributed reports are priced (`0` = free, omitted = unknown).
- **`hosts[]`:** `hostId`, `label`, `status` (`dead` > `partitioned` > `draining` > `online`), `draining`, `quotaUsed`, `quotaLimit`, `quotaIdle` (`max(quotaLimit - quotaUsed, 0)` only if `online` and not draining, else `0`).

### 8.3 Untrusted Text & CLI Rendering
> **Warning — untrusted text:** `seatId`, `hostId`, `label`, `role`, `driverId`, and `model` are untrusted text. CLI clients MUST escape control runes; UI clients MUST render escaped plain text (never HTML/Markdown/shell interpolation).

`wolong seats` validates flags client-side (omitting `limit=0`), prints `HOSTS` then newest-first `SEATS` (` ro` on read-only; `-` no report, `n/a`/`unknown` unavailable, `unknown` unpriced, `$0.0000` zero cost; `more: --cursor ...` when paginated), or prints raw JSON with `--json`.

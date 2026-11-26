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

---

## 6. Write-Through HTTP Operator & Config API (No Polling)

**End-User Auth Invariant:** External portals MUST forward the end-user's authenticated credential to Core. A portal's own service account (`principalKind: "service"`) is **never** accepted as a `human` principal for high-authority decisions, policy loosening, or `declare_dead`.

1. **Read & Invalidate (v1 Minimal):**
   - `GET /v1/view` → full principal-scoped `ViewDoc` snapshot (supports `If-None-Match: <snapshotEtag>`).
   - `GET /v1/view/events` (SSE) → lightweight `view_changed` invalidation signals scoped to the caller's projects; client refreshes via `GET /v1/view` (no complex cross-project delta patching required in v1).
   - `GET /v1/tasks/{taskId}/tail` → `TailView`.
   - `GET /v1/config/{routing|policy|connections|identity-bindings}` → returns current `configRev`, effective config, and any pending next-boundary changes.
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
| `wolong tail <task\|seat> [-f]` | Curated `TailView` stream | Read (project-scoped) |
| `wolong why <task\|decision>` | Explains exact gate/floor/quota/authority rule blocking progress | Read |
| `wolong doctor` | Surfaces stalls, frozen partitions, `delivery_uncertain`, orphan processes/worktrees | Read |
| `wolong decide <decisionId> --choice <id>` | Resolve an open decision from terminal (routine or high-authority break-glass) | `human` Principal AuthZ |
| `wolong stop <task>` / `wolong drain <host>` | Request graceful stop / host drain (displays `stop_requested` until host confirms) | `human` Operator |
| `wolong host declare-dead <host> --reason "..."` | Break-glass lease revocation on an unreachable host (`lease_revoked_unconfirmed`) | `human` Operator (audited) |

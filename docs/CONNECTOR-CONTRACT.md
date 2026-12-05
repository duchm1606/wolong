# Wolong — Canonical Connector Contract (`v1`)

> **Status:** Active specification (`schemaVersion: 1`)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md) · [`MULTI-HOST.md`](MULTI-HOST.md)

---

## 1. Zero Vendor Branching in Core

Core never branches on vendor names (`connectorType` is opaque routing/audit metadata). All platform traffic crosses one bidirectional contract:

- **Connector owns:** platform protocols, signature verification, credentials (secret refs), rate limits/backoffs, single-poller leases, inbound normalization, and outbound rendering.
- **Core owns:** ingress deduplication, echo filtering via outbound receipts, task correlation, deterministic text-to-choice matching, principal authz, decision transitions, single outbound voice, and routing.
- **Litmus test:** Adding a project/workspace needs only a runtime `ConnectionBinding` (no code change or restart); removing a connector loses zero Core state.

---

## 2. Core Primitives

### 2.1 `ConnectorType` & `CapabilityManifest`
Static manifest declaring inbound kinds, outbound capabilities, and retry safety:

```json
{
  "schemaVersion": 1, "connectorType": "slack", "version": "1.0.0", "transport": "webhook",
  "inboundKinds": ["decision_reply", "human_chat_turn", "work_updated"],
  "outboundCapabilities": ["deliver_decision", "mirror_decision_status", "post_comment", "update_message"],
  "supportsStructuredChoices": true,
  "idempotentActions": ["update_message", "mirror_decision_status"],
  "reconcilableActions": ["deliver_decision", "post_comment"],
  "singlePollerScope": null
}
```

- `transport`: `"webhook" | "poll" | "stream" | "hybrid"`.
- `idempotentActions`: safe for automatic blind retry on timeout/crash.
- `reconcilableActions`: connector can query upstream before retrying.
- `singlePollerScope`: `null` or `"bot_credential"` (at most one active poller per bot token across all projects).

### 2.2 `ConnectionBinding`
Runtime binding between one external tenant/workspace/channel and a Wolong project:

```json
{
  "schemaVersion": 1, "connectionId": "conn_jira_core_app", "connectorType": "jira",
  "projectId": "proj_core_app", "enabled": true, "externalTenantId": "acme.atlassian.net",
  "scope": { "projectKeys": ["CORE"], "labelFilter": null },
  "credentialRef": "secret://org/connectors/jira/core-app",
  "rateLimit": { "maxRequestsPerMinute": 60, "burst": 10 },
  "circuitBreaker": { "consecutiveFailures": 5, "cooldownSec": 120 },
  "role": { "primaryDecisionChannel": false, "mirrorDecisionStatus": true }
}
```

- **Immutable tuple:** `(connectorType, externalTenantId, projectId)` never changes for a `connectionId`.
- **Isolation:** Per-`connectionId` durable queue, rate limiter, circuit breaker, and `credentialRef`. `429` or expired creds degrade only that connection; Core, Main Bot, Leads, and Peers never see raw platform tokens.

---

## 3. Inbound Contract (Connector → Core)

Connectors MUST verify platform signatures and persist the normalized envelope to durable ingest storage **before returning HTTP `200`/`202`** (meeting tight ack budgets like Slack's 3s rule). Exactly **three** inbound envelopes exist:

### 3.1 `NormalizedSignal`
```json
{
  "schemaVersion": 1, "envelopeType": "NormalizedSignal",
  "connectionId": "conn_github_core_app", "sourceEventId": "gh_delivery_9f2a4c",
  "externalMessageId": "comment_9812734", "originDeliveryKey": null,
  "occurredAt": "2026-11-24T10:12:00Z", "receivedAt": "2026-11-24T10:12:01Z",
  "externalRef": {
    "kind": "pull_request", "id": "acme/core-app#412",
    "url": "https://github.com/acme/core-app/pull/412",
    "parentRef": { "kind": "issue", "id": "CORE-184" }
  },
  "signalKind": "check_failed",
  "actor": { "externalActorId": "github-actions[bot]", "displayName": "GitHub Actions", "verifiedByPlatform": true, "isSelfBot": false },
  "untrustedPayload": { "title": "CI / unit-tests failed", "body": "...", "metadata": { "branch": "wolong/CORE-184", "headSha": "a1b2c3d4" } }
}
```

- Optional `externalMessageId` and `originDeliveryKey` support echo matching.
- **Closed `signalKind` set:** `work_requested`, `work_updated`, `check_failed`, `check_passed`, `work_closed`.
- **`untrustedPayload`:** Framed as `OUTSIDE TEXT IS DATA`; never grants authority.

### 3.2 `DecisionReply`
```json
{
  "schemaVersion": 1, "envelopeType": "DecisionReply",
  "connectionId": "conn_slack_eng", "sourceEventId": "slack_evt_01J...",
  "externalMessageId": "1732443650.004900", "deliveryKey": "del_dec_01J9X_r1_primary",
  "occurredAt": "2026-11-24T10:20:05Z", "receivedAt": "2026-11-24T10:20:05Z",
  "decisionId": "dec_01J9X...", "replyMode": "structured_choice",
  "choiceId": "opt_keep_compat", "untrustedText": null,
  "actor": { "externalActorId": "U04ABC123", "displayName": "Alice", "verifiedByPlatform": true, "isSelfBot": false },
  "channelContext": { "channelId": "C01ENG", "threadId": "1732443600.001200" }
}
```

**Atomic Decision-Closure Rules (Core):**
1. **Connector boundary:** Set `replyMode: "structured_choice"` **only** for native controls (buttons/selects/portal radio) echoing `deliveryKey`. Typed text is always `replyMode: "free_text"` with `choiceId: null`.
2. **`structured_choice` checks:** Core atomically verifies actor → authorized `principalId`, decision is `open`, `deliveryKey` matches active `decisionRevision`, `choiceId` belongs to that revision, and surface allows closure.
   - `irreversible` and `policy_loosen` reject chat and require a `human` Operator API session.
3. **`free_text`:** Core alone may match bare exact text (e.g., `"2"`, zero extra conditions) to an offered choice. Conditional text never closes; Core stores it as untrusted amendment data so the Lead can propose a revised option (bumping `decisionRevision`).
4. **Expiry & single closure:** Passing `expiresAt` alerts and **never** auto-applies `defaultChoiceId`.
   - Closure is once-only in Core commit order (*first valid choice wins*); late replies receive an explicit rejection naming winner/actor/channel. Changing a closed ruling requires an Operator API **amendment**.

### 3.3 `HumanChatTurn`
Pull-surface turn for Main Bot (never spawns Leads or consumes quotas):

```json
{
  "schemaVersion": 1, "envelopeType": "HumanChatTurn",
  "connectionId": "conn_slack_eng", "sourceEventId": "slack_msg_01J...",
  "externalMessageId": "1732443900.000100", "occurredAt": "2026-11-24T10:25:00Z",
  "actor": { "externalActorId": "U04ABC123", "displayName": "Alice", "verifiedByPlatform": true, "isSelfBot": false },
  "conversationKey": "C01ENG:1732443900.000100",
  "untrustedText": "What is currently blocking CORE-184?"
}
```

---

## 4. Outbound Contract (Core → Connector)

Every outbound intent writes atomically to Core's **Transactional Outbox** keyed by immutable `deliveryKey`.

### 4.1 `DecisionDelivery`
```json
{
  "schemaVersion": 1, "intentType": "DecisionDelivery",
  "deliveryKey": "del_dec_01J9X_r1_primary", "connectionId": "conn_slack_eng",
  "deliveryRole": "primary", "decisionId": "dec_01J9X...", "decisionRevision": 1,
  "taskId": "task_CORE-184", "escalationKind": "needs_decision", "authorityTier": "routine",
  "summary": "Keep legacy v1 webhook payload compatibility?",
  "evidence": ["tests/webhook.spec.ts:84 asserts legacy v1 fields"],
  "choices": [
    { "choiceId": "opt_keep_compat", "label": "1. Keep v1 compat (recommended)" },
    { "choiceId": "opt_drop_v1", "label": "2. Drop v1, update failing tests" }
  ],
  "defaultChoiceId": "opt_keep_compat",
  "costOfWaiting": "Blocks PR merge; independent cleanup continues.",
  "portalUrl": "https://portal.example.com/decisions/dec_01J9X...",
  "target": { "channelId": "C01ENG", "threadId": "1732443600.001200" },
  "expiresAt": "2026-11-25T10:15:00Z", "isRetry": false
}
```

- `irreversible` / `policy_loosen`: chat renders summary + `portalUrl` without interactive close buttons.
- `deliveryRole`: `"primary" | "mirror" | "fallback"` (`fallback` actionable alongside `primary` for same `decisionRevision`; `mirror` read-only). On close, mirrors/fallbacks update to `"Closed"` via `ExternalWriteback{action: "update_message"}`.

### 4.2 `ExternalWriteback`
```json
{
  "schemaVersion": 1, "intentType": "ExternalWriteback",
  "deliveryKey": "wb_task_CORE-184_status_4", "connectionId": "conn_jira_core_app",
  "action": "upsert_status_card", "externalRef": { "kind": "issue", "id": "CORE-184" },
  "payload": {
    "canonicalState": "parked_needs_decision",
    "headline": "Waiting on backward-compatibility decision (dec_01J9X)",
    "bodyMarkdown": "...",
    "artifacts": [{ "label": "Draft PR #412", "url": "https://github.com/acme/core-app/pull/412" }]
  }
}
```

- **Closed `action` set:** `post_comment`, `upsert_status_card`, `transition_state`, `attach_artifact`, `update_message`. Connectors map `canonicalState` via `ConnectionBinding`.

### 4.3 `DeliveryReceipt` (Connector → Core)
```json
{
  "schemaVersion": 1, "deliveryKey": "del_dec_01J9X_r1_primary", "connectionId": "conn_slack_eng",
  "status": "delivered", "externalMessageId": "1732443612.004400",
  "externalThreadId": "1732443600.001200", "attemptedAt": "2026-11-24T10:15:02Z", "error": null
}
```

- `status`: `"delivered" | "retryable_error" | "permanent_error" | "delivery_uncertain"`.
- Optional `retriesStopped`: `true` on `delivery_uncertain` when blind retries stop for a non-idempotent/non-reconcilable `ExternalWriteback`.

---

## 5. Echo vs. Duplicate & `delivery_uncertain`

- **Duplicate:** same webhook redelivered; blocked on `(connectionId, sourceEventId)`.
- **Echo:** new `sourceEventId` from Wolong's own writeback; matched via `externalMessageId`/`originDeliveryKey` against `DeliveryReceipt`. If `actor.isSelfBot == true` arrives before receipt lands, store as non-triggering evidence. Never mute the whole thread.
- **`delivery_uncertain`** (upstream timeout or worker crash in-flight without receipt):
  1. `DecisionDelivery`: at-least-once retry (`isRetry: true`, same `deliveryKey`/`decisionId`); single closure makes duplicates safe.
  2. `ExternalWriteback`: auto-retry only if in `idempotentActions` or upstream reconciliation (`reconcilableActions`) confirms non-delivery; else stop (`retriesStopped: true`) and surface `delivery_uncertain`.
  3. **Controlled fallback:** send `deliveryRole: "fallback"` on a secondary channel for the same `decisionRevision` when primary fails past pre-expiry threshold.

---

## 6. Identity Binding & Packaging

| Responsibility | Owner | Rule |
|---|---|---|
| Verify external actor `U` in workspace `W` | **Connector** | Cryptographic webhook signature / platform token check. |
| Bind `(connectorType, externalTenantId, externalActorId) ↔ principalId` | **Portal / CLI** | **Loosen:** self-link needs verified external ownership (OAuth/challenge); else audited `human` admin bind. Never via chat or email/name match. |
| Store bindings & enforce authz | **Core** | Offline resolution so chat decisions survive portal outages. |

Unlinked actors may add untrusted context, never close a `needs_decision`.

- **Packaging:** One Shared Connector Worker (`wolong worker`) with per-`connectionId` queues, rate limiters, and circuit breakers. Single-poller platforms (e.g., Telegram) prefer webhooks; long-polling enforces one epoch-fenced leader lease per bot token hash with epoch-fenced offset checkpoints.
- **Split to separate pods only when:** shared deploys breach provider ack windows, one connection's `429`/burst degrades others' SLOs, or multi-replica scaling / credential isolation is needed.

---

## 7. Durable HTTP Webhook Ingress (`internal/connector`)

Vendor-agnostic building block: `WebhookVerifier` (includes constant-time `NewHMACSHA256Verifier`, optional case-insensitive `sha256=` prefix), `WebhookNormalizer`, `WebhookIngestQueue`, and async drainer `Client`.

- **`WebhookIngress.ServeHTTP`:**
  - Bounds body (`1 MiB`) and total ack deadline (`2s`), verifies signature (`401` missing, `403` invalid, `413` oversized), and validates `NormalizedSignal` (`400` malformed).
  - Durably enqueues before HTTP `202` `{"status":"accepted"}` (`503` on deadline/persistence error; ack path never calls Core; rejected input never persisted).
- **`FileIngestQueue`:**
  - Single-process owner, goroutine-safe; one JSON file per record (temp → fsync → atomic rename → fsync dir; ack removes + fsyncs dir).
  - Quarantine writes fsync'd record + reason/timestamp under `quarantine/`, removes active file, and fsyncs both dirs. Reopen recovers active records and drops incomplete temps.
- **`WebhookIngress.Run` / `DrainOnce`:**
  - Reads oldest-first (batch `100`), posts to `POST /v1/ingress/signals`, and acks on Core success (per-connection FIFO, at-least-once; Core dedups retries).
  - `400`/`422` quarantine; `401`/`403`/`404`/`408`/`429`/`5xx`/transport retry (`3` immediate attempts, `10s` timeout; `200ms`–`5s` backoff).
  - Transient failures pause only that `connectionId` per pass (scans up to `10` pages to avoid head-of-line blocking).

# Wolong — Canonical Connector Contract (`v1`)

> **Status:** Repository bootstrap specification (`schemaVersion: 1`)
> **Bilingual mirror:** [`docs/vi/CONNECTOR-CONTRACT.md`](vi/CONNECTOR-CONTRACT.md)
> **Related specs:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)

---

## 1. Design Invariant: Zero Vendor Branching in Core

Just as Wolong Core never branches on coding-agent harness names, **Wolong Core never branches on external vendor names** (no `if jira`, `if slack`, `if github`, or `if telegram` inside Core — Core stores `connectorType` strictly as opaque metadata for routing and audit).

All communication between Wolong Core and external platforms crosses one strict, bidirectional **Canonical Connector Contract**:

- **Connector owns:** platform protocol, webhook signature verification, platform credentials (via secret references), provider rate-limit/backoff mechanics, single-poller invariants (e.g., Telegram long-polling), translating raw payloads into canonical inbound envelopes, and rendering canonical outbound intents into platform-native API calls.
- **Core owns:** ingress deduplication, echo filtering via outbound receipts, event-to-task correlation, deterministic text-to-choice matching, actor-to-principal authority verification, decision state transitions, single outbound voice, and routing policy.
- **Litmus Test:** Adding a new Jira project or Slack workspace requires only adding a runtime **`ConnectionBinding`** (zero code change, zero Core restart). Removing a connector never loses durable Core state.

---

## 2. Core Primitives: `ConnectorType`, `CapabilityManifest`, and `ConnectionBinding`

### 2.1 `ConnectorType` & `CapabilityManifest`
Every connector implementation registers a static `CapabilityManifest` declaring what it can ingest, which outbound actions it supports, and **which specific actions are idempotent or reconcilable**:

```json
{
  "schemaVersion": 1,
  "connectorType": "slack",
  "version": "1.0.0",
  "transport": "webhook",
  "inboundKinds": [
    "decision_reply",
    "human_chat_turn",
    "work_updated"
  ],
  "outboundCapabilities": [
    "deliver_decision",
    "mirror_decision_status",
    "post_comment",
    "update_message"
  ],
  "supportsStructuredChoices": true,
  "idempotentActions": [
    "update_message",
    "mirror_decision_status"
  ],
  "reconcilableActions": [
    "deliver_decision",
    "post_comment"
  ],
  "singlePollerScope": null
}
```

- `transport`: `"webhook" | "poll" | "stream" | "hybrid"`
- `idempotentActions`: explicit list of outbound actions safe for automatic blind retry on timeout/crash (e.g., `upsert_status_card` may be idempotent while `post_comment` is not).
- `reconcilableActions`: actions where the connector can query the upstream provider to confirm whether a prior attempt landed before retrying.
- `singlePollerScope`: `null` for stateless webhook connectors, or `"bot_credential"` (e.g., Telegram long-polling, where **at most one active poller per actual bot token** may exist, regardless of how many projects share that bot).

### 2.2 `ConnectionBinding`
A runtime configuration unit binding one external tenant/workspace/project/channel to a Wolong workspace/project scope:

```json
{
  "schemaVersion": 1,
  "connectionId": "conn_jira_core_app",
  "connectorType": "jira",
  "projectId": "proj_core_app",
  "enabled": true,
  "externalTenantId": "acme.atlassian.net",
  "scope": {
    "projectKeys": ["CORE"],
    "labelFilter": null
  },
  "credentialRef": "secret://org/connectors/jira/core-app",
  "rateLimit": {
    "maxRequestsPerMinute": 60,
    "burst": 10
  },
  "circuitBreaker": {
    "consecutiveFailures": 5,
    "cooldownSec": 120
  },
  "role": {
    "primaryDecisionChannel": false,
    "mirrorDecisionStatus": true
  }
}
```

**Immutability & Isolation Guarantees:**
- **`(connectorType, externalTenantId, projectId)` are immutable for the lifetime of a `connectionId`.** Re-targeting a different tenant or project requires creating a new `connectionId` so queued inbound replies can never be re-evaluated under the wrong tenant's identity bindings.
- Each `connectionId` has an isolated durable queue, isolated rate limiter, isolated circuit breaker, and isolated `credentialRef`.
- HTTP `429` or expired credentials on `conn_A` degrade only `conn_A`; they never starve `conn_B` or bypass authorization checks.
- Credentials are resolved exclusively inside the Connector runtime (or egress proxy); Core, Main Bot, Leads, and Peers never see raw external tokens.

---

## 3. Inbound Contract (Connector → Core)

Every inbound message crosses into Core's **durable ingest boundary**. The connector **MUST** verify the platform signature and persist the normalized envelope into Core's durable ingest queue **before returning HTTP `200`/`202`** to the upstream provider (satisfying strict provider ack budgets such as Slack's 3-second rule).

Only **three** canonical inbound envelope types exist.

### 3.1 `NormalizedSignal`
Represents an external work or lifecycle event.

```json
{
  "schemaVersion": 1,
  "envelopeType": "NormalizedSignal",
  "connectionId": "conn_github_core_app",
  "sourceEventId": "gh_delivery_9f2a4c",
  "externalMessageId": "comment_9812734",
  "originDeliveryKey": null,
  "occurredAt": "2026-11-24T10:12:00Z",
  "receivedAt": "2026-11-24T10:12:01Z",
  "externalRef": {
    "kind": "pull_request",
    "id": "acme/core-app#412",
    "url": "https://github.com/acme/core-app/pull/412",
    "parentRef": { "kind": "issue", "id": "CORE-184" }
  },
  "signalKind": "check_failed",
  "actor": {
    "externalActorId": "github-actions[bot]",
    "displayName": "GitHub Actions",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "untrustedPayload": {
    "title": "CI / unit-tests failed",
    "body": "AssertionError in billing.spec.ts...",
    "metadata": {
      "branch": "wolong/CORE-184",
      "headSha": "a1b2c3d4"
    }
  }
}
```

- `externalMessageId` *(optional)*: platform ID of the exact comment, status update, or change item (used for echo reconciliation).
- `originDeliveryKey` *(optional)*: outbound `deliveryKey` echoed back when the provider supports custom metadata/headers or embedded markers.
- **Closed `signalKind` set:**
  - `work_requested` (new task assigned / opened for autopilot)
  - `work_updated` (description edited, new comment, priority/label changed)
  - `check_failed` (CI/test/lint failure)
  - `check_passed` (CI/test/lint recovery)
  - `work_closed` (unassigned, moved to terminal status, merged, or deleted)
- **`untrustedPayload` framing:** Every free-text field is tagged untrusted (`OUTSIDE TEXT IS DATA`). Core never grants authority from text inside `untrustedPayload`.

### 3.2 `DecisionReply`
Represents a human response targeting an open `decisionId` in the Decision Inbox.

```json
{
  "schemaVersion": 1,
  "envelopeType": "DecisionReply",
  "connectionId": "conn_slack_eng",
  "sourceEventId": "slack_evt_01J...",
  "externalMessageId": "1732443650.004900",
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "occurredAt": "2026-11-24T10:20:05Z",
  "receivedAt": "2026-11-24T10:20:05Z",
  "decisionId": "dec_01J9X...",
  "replyMode": "structured_choice",
  "choiceId": "opt_keep_compat",
  "untrustedText": null,
  "actor": {
    "externalActorId": "U04ABC123",
    "displayName": "Alice",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "channelContext": {
    "channelId": "C01ENG",
    "threadId": "1732443600.001200"
  }
}
```

**Strict Decision-Closure Rules (Enforced Atomically in Core):**
1. **Connector tagging boundary:** Connector sets `replyMode: "structured_choice"` **only** for platform-native interactive controls (buttons, select menus, portal radio choices) and echoes the prompt's `deliveryKey`. **Typed text is ALWAYS sent as `replyMode: "free_text"` with `choiceId: null`** — connectors never parse text to infer approval.
2. **Core deterministic evaluation (single atomic transaction):**
   - For `structured_choice`, Core verifies: *(i)* verified actor maps to a bound `principalId` with project authority for this decision tier, *(ii)* decision is still `open`, *(iii)* `deliveryKey` belongs to the current active `decisionRevision`, *(iv)* `choiceId` belongs to that revision, and *(v)* surface tier allows closing here (`irreversible` and `policy_loosen` reject chat closure and require an authenticated Operator API session of a `human` principal).
   - For `free_text`, Core alone may deterministically match bare exact text (e.g., `"2"`, with zero extra conditions) to an offered choice of the current revision. Any free text carrying conditions or commentary (e.g., *"ok option 2 but drop the migration"*) **never closes an existing choice**: Core records it as untrusted amendment data while keeping `decisionId` open so the Lead may propose a revised structured option (`opt_2_prime`, bumping `decisionRevision`) for one-tap confirmation.
3. **Expiry never auto-applies `defaultChoiceId`:** When `expiresAt` passes without a valid human ruling, the decision remains `open` (never auto-closed with the default) and Core raises a visible expiry alert.
4. **Commit-Order Single Closure & Amendments:** A decision closes **exactly once** by Core ledger commit order — never by upstream provider timestamps. Any late or conflicting reply receives an explicit recorded reply: *"Not applied: decision already closed as `<choice>` by `<principal>` via `<channel>`."* Changing a closed decision requires opening an **amendment** — defined as a new decision record superseding the closed one, opened through the Operator API by an authorized principal (and delivered to the Lead as new input).

### 3.3 `HumanChatTurn`
Represents an on-demand conversational message directed to the **Main Bot** (pull surface), strictly separated from automated work signals so conversational questions never accidentally spawn Leads or bypass quotas.

```json
{
  "schemaVersion": 1,
  "envelopeType": "HumanChatTurn",
  "connectionId": "conn_slack_eng",
  "sourceEventId": "slack_msg_01J...",
  "externalMessageId": "1732443900.000100",
  "occurredAt": "2026-11-24T10:25:00Z",
  "actor": {
    "externalActorId": "U04ABC123",
    "verifiedByPlatform": true,
    "isSelfBot": false
  },
  "conversationKey": "C01ENG:1732443900.000100",
  "untrustedText": "What is currently blocking CORE-184?"
}
```

---

## 4. Outbound Contract (Core → Connector)

Core writes every outbound intent into a **Transactional Outbox** atomically alongside the ledger state transition, keyed by an immutable `deliveryKey`.

### 4.1 `DecisionDelivery`
Delivers a `needs_decision` or `blocked` packet to the designated primary channel (or mirrors status to secondary channels).

```json
{
  "schemaVersion": 1,
  "intentType": "DecisionDelivery",
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "connectionId": "conn_slack_eng",
  "deliveryRole": "primary",
  "decisionId": "dec_01J9X...",
  "decisionRevision": 1,
  "taskId": "task_CORE-184",
  "escalationKind": "needs_decision",
  "authorityTier": "routine",
  "summary": "Keep legacy v1 webhook payload compatibility?",
  "evidence": [
    "tests/webhook.spec.ts:84 asserts legacy v1 fields",
    "CORE-184 description specifies v2 schema only"
  ],
  "choices": [
    { "choiceId": "opt_keep_compat", "label": "1. Keep v1 compat (recommended)" },
    { "choiceId": "opt_drop_v1", "label": "2. Drop v1, update failing tests" }
  ],
  "defaultChoiceId": "opt_keep_compat",
  "costOfWaiting": "Blocks PR merge; independent migration cleanup continues.",
  "portalUrl": "https://portal.example.com/decisions/dec_01J9X...",
  "target": {
    "channelId": "C01ENG",
    "threadId": "1732443600.001200"
  },
  "expiresAt": "2026-11-25T10:15:00Z",
  "isRetry": false
}
```

- When `authorityTier` is `"irreversible"` or `"policy_loosen"`, chat connectors render the summary + `portalUrl` link **without** interactive close buttons.
- `deliveryRole` is `"primary" | "mirror" | "fallback"`. A `"fallback"` delivery targets a secondary channel for the same `decisionRevision` and is actionable alongside `primary`; `"mirror"` remains strictly read-only.
- When `deliveryRole` is `"mirror"`, connectors render read-only status (and update to `"Closed"` once resolved).
- When a decision closes, each delivered mirror or fallback prompt is updated to `"Closed"`.

### 4.2 `ExternalWriteback`
Executes a capability-checked writeback against an external system without exposing vendor APIs to Core.

```json
{
  "schemaVersion": 1,
  "intentType": "ExternalWriteback",
  "deliveryKey": "wb_task_CORE-184_status_4",
  "connectionId": "conn_jira_core_app",
  "action": "upsert_status_card",
  "externalRef": { "kind": "issue", "id": "CORE-184" },
  "payload": {
    "canonicalState": "parked_needs_decision",
    "headline": "Waiting on backward-compatibility decision (dec_01J9X)",
    "bodyMarkdown": "...",
    "artifacts": [
      { "label": "Draft PR #412", "url": "https://github.com/acme/core-app/pull/412" }
    ]
  }
}
```

- **Closed `action` set:** `post_comment`, `upsert_status_card`, `transition_state`, `attach_artifact`, `update_message`.
- The `"Closed"` prompt update is an `ExternalWriteback{action: "update_message"}` whose `externalRef` targets the delivered mirror/fallback prompt's `externalMessageId`.
- Connector translates `canonicalState` to platform-specific status names using `ConnectionBinding` mapping tables.

### 4.3 `DeliveryReceipt` (Connector → Core)
Every outbound attempt returns a receipt persisted in Core's ledger:

```json
{
  "schemaVersion": 1,
  "deliveryKey": "del_dec_01J9X_r1_primary",
  "connectionId": "conn_slack_eng",
  "status": "delivered",
  "externalMessageId": "1732443612.004400",
  "externalThreadId": "1732443600.001200",
  "attemptedAt": "2026-11-24T10:15:02Z",
  "error": null
}
```

- **`status` values:** `"delivered" | "retryable_error" | "permanent_error" | "delivery_uncertain"`
- **`retriesStopped`** (optional boolean, omitted when false): set on a `delivery_uncertain` receipt when a worker stops blind retries of an `ExternalWriteback` whose action is neither idempotent nor reconcilable (§5.2.2).

---

## 5. Echo vs. Duplicate, Crash Windows, and `delivery_uncertain`

### 5.1 Echo ≠ Duplicate (Including Out-of-Order Receipt Race)
- **Duplicate:** multiple deliveries of the *same* upstream webhook (e.g., 3 replicas or Slack retry). Blocked by Core's Ingress Ledger on `(connectionId, sourceEventId)`.
- **Echo:** a *brand-new* upstream event emitted because Wolong's connector just posted a comment or status update (new `sourceEventId`).
  - **Primary match:** Core matches incoming `externalMessageId` or `originDeliveryKey` against stored `DeliveryReceipt` records.
  - **Receipt-race guard:** Because an upstream webhook may arrive *before* the connector finishes writing its `DeliveryReceipt`, any event flagged `actor.isSelfBot == true` whose receipt has not yet landed is stored as non-triggering observation evidence — it never starts new work or wakes a Lead.
  - **Never mute the whole thread** just because the bot opened it — subsequent replies in that thread may be real human decisions.

### 5.2 Outbound Timeouts & Crash-Before-Receipt (`delivery_uncertain`)
Decided, Sent, and Acknowledged are three separate facts. An outbound attempt is marked **`delivery_uncertain`** both on upstream timeout **and** when a connector worker restarts while an attempt was in-flight without a recorded receipt:

1. **`DecisionDelivery`**: Favor **at-least-once delivery** (retry with `isRetry: true` and the same `deliveryKey`/`decisionId`). Because Core closes decisions once via *first valid structured choice wins*, duplicate prompts are safe, whereas silent drops stall tasks indefinitely.
2. **`ExternalWriteback`**: Retry automatically **only** if `action` is listed in `CapabilityManifest.idempotentActions`, or after a reconciliation query (for `reconcilableActions`) confirms the prior attempt did not land. Otherwise **stop blind retries** and surface `delivery_uncertain` for inspection/reconciliation.
3. **Controlled Fallback:** If a primary channel remains failed or `delivery_uncertain` past a pre-expiry threshold, Core may deliver a fallback `DecisionDelivery` for the **same `decisionRevision`** on a secondary channel. Because commit-order single closure governs all active deliveries of that revision, valid clicks on either channel remain safe (a prior `deliveryKey` is invalidated only when the decision closes or bumps `decisionRevision` via amendment). The fallback prompt carries `deliveryRole: "fallback"`.

---

## 6. Identity Binding & Cross-Channel Authorization

Identity verification is split cleanly across three owners:

| Responsibility | Owner | Rule |
|---|---|---|
| Verify that external account `U` sent the event inside workspace `W` | **Connector** | Cryptographic webhook signature / platform token verification |
| Create binding `(connectorType, externalTenantId, externalActorId) ↔ principalId` | **External Portal / Admin CLI** | Classified as **Loosen**: self-linking requires verified proof of external account ownership (e.g., OAuth/challenge); otherwise only an authenticated `human` admin may bind with audit logging — **never via chat**, never auto-linked by matching display name or email |
| Store bindings & enforce decision authority | **Wolong Core** | Core resolves `principalId` offline from the portal so routine chat decisions keep working even if the portal is down |

An unlinked external account may supply untrusted informational context, never close a `needs_decision`.

---

## 7. Packaging & Scaling Thresholds

- **v1 Default Packaging:** Run all connectors inside a **Shared Connector Worker Process** (separate process from Core, communicating exclusively over this contract, with per-`connectionId` durable queues, rate limiters, and circuit breakers). No distributed message broker or 1-pod-per-connector sprawl in v1.
- **Single-Poller Platforms (e.g., Telegram):** Prefer webhook mode whenever public ingress is available. When long-polling is required:
  - Enforce **exactly one active poller per actual bot credential** (fenced leader lease keyed by bot token hash, never by project key).
  - **Epoch-fenced checkpoint handoff:** Only the holder of the current lease epoch may advance/write the bot's durable offset checkpoint; a poller that loses its lease MUST stop issuing subsequent polls; the new poller resumes strictly from the durable bot offset after fully ingested updates.
- **When to Split a Connector into an Independent Service/Pod:** Split only upon observing at least one concrete threshold:
  1. Shared worker-pool restarts/deploys cause inbound latency to breach an upstream provider's retry window.
  2. Burst traffic or `429` backpressure on one connection degrades SLOs of another connection despite per-connection queues.
  3. Horizontal multi-replica scaling or process-level credential isolation (e.g., distinct security domain / second organization) is required.

---

## 8. Implemented Durable HTTP Webhook Ingress Building Block (M9)

### 8.1 Verification-to-Durable-Ack Boundary

`internal/connector` now contains a vendor-agnostic HTTP webhook ingress building block. A connector composes it from four narrow parts: a `WebhookVerifier` (authenticates the exact raw body), a `WebhookNormalizer` (translates that verified payload into canonical `NormalizedSignal`), a durable `WebhookIngestQueue`, and a connector `Client` used only by the asynchronous drainer. `NewHMACSHA256Verifier` is the included vendor-neutral helper for the common HMAC-SHA256 scheme; it accepts lowercase or uppercase hex with an optional case-insensitive `sha256=` prefix and compares signatures in constant time.

`WebhookIngress.ServeHTTP` is deliberately decoupled from Core. For a `POST` it:

1. bounds the raw body size (default `1 MiB`) and applies the total ack deadline (default `2s`) to the body read itself as well as later ack work;
2. verifies the signature over the exact body bytes;
3. normalizes and validates the canonical `NormalizedSignal` shape;
4. durably enqueues the signal; and
5. only then returns HTTP `202` with `{"status":"accepted"}`.

The ack path never calls Core. Rejected input is never persisted: a missing signature is `401`, an invalid signature is `403`, an oversized body is `413`, malformed normalized input is `400`, and ack-budget or durable-persistence failure is `503`. A stalled or slow body that crosses the ack deadline receives `503` within that budget and persists no partial data. If cancellation happens after the record is already fsync'd, the handler may still answer `503`; the safely persisted record is delivered later and a provider retry is deduplicated by Core.

### 8.2 Durable Queue and Asynchronous Drainer

`FileIngestQueue` is the included durable queue implementation: one JSON file per record in a dedicated local directory. Each enqueue writes a temporary file, fsyncs its contents, atomically renames it into place, and fsyncs the directory before returning. Acknowledgement removes the record file and fsyncs the directory. Quarantine first writes the original record plus its refusal reason and timestamp as one fsync'd JSON envelope under `quarantine/`, then removes the active record and fsyncs both directories, so a crash can duplicate the evidence but cannot silently drop it. Reopening the queue recovers every unacknowledged active record, leaves quarantined evidence in place, and discards incomplete temporary writes. The queue is safe for concurrent goroutines in one process; exactly one process may own a queue directory at a time.

`WebhookIngress.Run` / `DrainOnce` is the only part that talks to Core. It reads unacknowledged records oldest-first (default batch `100`) and posts each signal to `POST /v1/ingress/signals` through the connector client. A queue record is acknowledged only after Core returns success, preserving per-connection FIFO order and at-least-once delivery. Only permanent per-signal Core refusals — HTTP `400` and `422` — are written durably to `quarantine/` with their reason instead of being retried or dropped, and draining continues with later records so one invalid signal cannot block the connection. Connection-state and credential refusals (HTTP `401`, `403`, and `404`) stay active for retry exactly like transport or context errors and HTTP `408`, `429`, or `5xx`, because the same signal can be accepted after the connection is re-enabled, bound, or given the correct credential. Within one drain pass, a transient failure pauses only that record's `connectionId`: later records for that connection remain queued behind it in FIFO order, while records for other connections continue draining in the same pass, so a disabled connection does not head-of-line block healthy connections. A pass forwards at most one batch of records, and records held back behind a paused connection do not use up that batch: when a whole page was held back the drainer reads the next page of the queue (at most `10` pages per pass), so a paused connection with a full batch of the oldest records cannot starve the healthy connections queued behind it, while its own records stay queued in their original order. One drain makes at most `3` immediate forwarding attempts per record for transient failures (default per-attempt timeout `10s`), while failed drains retry with exponential backoff (default initial `200ms`, capped at `5s`) and never permanently drop a transient record. Core's ingress ledger deduplicates retries on `(connectionId, sourceEventId)`.

This is a building block for connector implementations, not vendor logic inside Core: `wolong serve` still exposes only the canonical ingress API, while a vendor connector supplies its own signature verifier and normalizer around this durable boundary. Core continues to know nothing about vendor-specific webhook headers, payload shapes, credentials, or retry rules.

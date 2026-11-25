# Reference Adopter #1 — Trustsoft Integration Blueprint

> **Purpose:** Illustrates how an organization (**Trustsoft**) adopts the neutral **Wolong OSS Core** to replace its legacy single-bridge dispatcher **without modifying Wolong Core**.
> **OSS Hygiene Note:** Internal hostnames, private repository slugs, and secret paths are redacted into placeholders (`<org-portal-host>`, `proj-alpha`, `proj-beta`) to keep public OSS git history clean.
> **Bilingual mirror:** [`docs/vi/trustsoft-adoption.md`](../vi/trustsoft-adoption.md)

---

## 1. Topology Overview: OSS Core + Organization Connectors & Portal

<p align="center">
  <img src="../assets/trustsoft-adoption.svg" alt="Reference Adopter #1 Organization Integration Topology with Jira, GitHub, Slack/Telegram, Wolong Shared Connector Worker, Org Intake Portal, Break-Glass CLI, and Cloud plus Local VM Hosts" width="100%">
</p>

---

## 2. Role Mapping: What Changes vs. What Stays

| Legacy Component | Role in Wolong Architecture | Action |
|---|---|---|
| **Org Intake Portal** (`https://<org-portal-host>`) — Web UI & AuthN | **External Portal Client** rendering Wolong `ViewDoc v1` (tickets, Decision Inbox, host quotas, connector health) | **Keep & Upgrade:** switch seat-routing page to write-through against Wolong Core Config API (forwarding end-user human credentials); add identity linking UI (`Slack/Jira/Telegram ↔ Org Principal`) |
| **Org Intake Portal** — Secret Manager token distribution | **External Secret Distribution** for machine/seat tokens | **Keep Separate:** remains independent of orchestration state and dispatch authority |
| **Org Intake Portal** — `POST /reply` Slack relay | Replaced by **Slack Connector** directly connected to Wolong Core | **Retire** once Slack Connector cutover completes |
| **Legacy Ticket Bridge** — Jira webhook, Telegram poller, Slack bridge | Replaced by **Wolong Connector Worker** bindings (`conn_jira_a`, `conn_jira_b`, `conn_slack_*`, `conn_tg_ops`) | **Decompose & Retire** |
| **Legacy Ticket Bridge** — periodic routing poll, hardcoded secondary-host overflow, direct supervisor calls | Replaced natively by **Wolong Core** (write-through config, multi-host quota admission, single ledger) | **Delete permanently** |
| **Existing Agent Rooms** (on Cloud Workspace + Local VM) | **First Execution Harness Adapter** under Wolong Host Daemons | **Keep as initial runtime**, gradually mixing native Claude Code / Codex / DSH drivers |

---

## 3. Connection Bindings Example (Zero Core Changes)

Adding multiple projects (`PROJ_A` and `PROJ_B`) is purely runtime configuration:

- **`conn_jira_a`**: `connectorType: "jira"`, `projectId: "proj_alpha"`, `scope.projectKeys: ["PROJ_A"]`, `role.mirrorDecisionStatus: true`.
- **`conn_jira_b`**: `connectorType: "jira"`, `projectId: "proj_beta"`, `scope.projectKeys: ["PROJ_B"]`, `role.mirrorDecisionStatus: true`.
- **`conn_slack_a`**: `connectorType: "slack"`, `projectId: "proj_alpha"`, `role.primaryDecisionChannel: true`.
- **`conn_slack_b`**: `connectorType: "slack"`, `projectId: "proj_beta"`, `role.primaryDecisionChannel: true`.
- **`conn_tg_ops`**: `connectorType: "telegram"`, `singlePollerScope: "bot_credential"` (one epoch-fenced poller per actual bot token, or webhook mode behind existing ingress), used for operator/escalation mirrors.

If the organization adds a third repository or client project tomorrow, **admins** register new `ConnectionBinding` records via the Org Intake Portal — **zero changes to Wolong Core or connector binaries**.

---

## 4. Zero-Overlap Migration Plan (Replacing Legacy Bridge)

**Golden Rule:** At no point may both the legacy bridge and Wolong hold start authority for the same Jira project key.

1. **Phase 0 — Prerequisites:**
   - Stand up Wolong Core (headless) + Shared Connector Worker + Break-Glass CLI (`wolong`) with independent `human` operator credentials.
   - Populate principal identity bindings via the Org Intake Portal (with admin audit or ownership verification).
2. **Phase 1 — Shadow Mode:**
   - Mirror Jira/GitHub events into Wolong Core in observe-only mode (no task starts, no outbound writes).
   - Compare Wolong's planned intake/triage/blast-radius decisions against the legacy bridge's behavior.
3. **Phase 2 — Connector Isolation:**
   - Enable Jira inbound and Slack Connector against Wolong's durable ingest queue; temporarily bridge legacy `POST /reply` only during transition with single-path closure enforcement.
   - Pilot Telegram Connector on a **second dedicated bot token** to prevent `409 Conflict` with the legacy bridge.
4. **Phase 3 — Project-by-Project Cutover (Config + Start Authority Together, Break-Before-Make):**
   - Migrate **`PROJ_B`** first:
     1. Switch `PROJ_B`'s seat routing to Wolong Core (write-through from Org Intake Portal); keep `PROJ_A`'s legacy routing valid (or explicitly frozen) while the legacy bridge still owns `PROJ_A`.
     2. Revoke legacy bridge start permission on `PROJ_B` (wait for active tasks to drain cleanly), then enable Wolong start authority on `PROJ_B`.
     3. Validate pilot falsification criteria (net human attention drop, zero silent authority breaches, chaos test with Portal down + Core restart + webhook replay).
   - Repeat cutover for **`PROJ_A`**, replacing hardcoded secondary-host overflow with Wolong's Cloud + Local VM Host Quotas.
5. **Phase 4 — Decommission Legacy:**
   - Only after the **final project** completes cutover: disable legacy routing polling globally, shut down the legacy bridge, remove `POST /reply` relay from the Org Intake Portal, and retire the legacy Telegram bot.

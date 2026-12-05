# Wolong — Multi-Host Architecture & Execution Plane

> **Related:** [`CONCEPT.md`](CONCEPT.md) · [`PRD.md`](PRD.md) · [`CONNECTOR-CONTRACT.md`](CONNECTOR-CONTRACT.md) · [`VIEW-PROJECTION.md`](VIEW-PROJECTION.md)

Extends [`CONCEPT.md`](CONCEPT.md) and [`PRD.md`](PRD.md) for multi-host fleets under one headless Core:
- Ledger-enforced Harness Ceilings, typed `human`/`service` principals, and epoch-fenced write locality.
- Read mobility on pinned commits, fail-closed partitions, immediate `Tighten`, and zero raw secrets in Core.

## 1. 4-Tier Outbound-Only Hub-and-Spoke Topology

<p align="center">
  <img src="assets/multi-host-topology.svg" alt="Wolong Multi-Host 4-Tier Hub-and-Spoke Topology" width="100%">
</p>

| Tier | Components | Role |
|---|---|---|
| **1. External** | Trackers, Git/CI, chat, `<org-portal>`, CLI | Signals, decisions, `ViewDoc v1`, break-glass ops. |
| **2. Edge** | `wolong worker`, portal shim, Broker, WIP Mirror, MCP | Out-of-Core; write-through Config API; MCP = RO + scoped `Tighten`. |
| **3. Core** | Single `wolong serve` + SQLite WAL (`modernc.org/sqlite`) | Canonical ledger and authoritative transitions. |
| **4. Fleet** | Worker hosts (`host-primary`, `host-worker-*`) | Two-UID split: `host-runner` (UID A) vs seats/verify (UID B). |

- **Zero inbound worker ports:** Outbound TLS only (never Core→worker SSH, tunnels, or webhooks).
- **Permitted egress:** Core TLS, read-only Git source/gateway, WIP Bare Mirror (UID A), LLM APIs / Edge Broker, allowlisted package registries for local `verify_cmd`.
- **Zero host-to-host overflow:** No peer forwarding of tasks/seats/tokens; local files are hints only.

## 2. Outbound TLS WS (`/v1/hosts/{hostId}/ws`) & Fenced REST

- **WS control & telemetry:** Carries `work_available`, `cancel_turn`, `stop_lease`, `tighten`, 4 `host_rpc` calls, `seat_stream`, `health_sample`; never unrecoverable claims or shown-once tokens.
- **Idempotent fenced REST:** Durable mutations (claims, Lead turns, facts, verdicts, stop acks, completions) are fenced by `(hostId, connection_generation, leaseEpoch)` + `operationId` and payload hash (`409 idempotency_conflict`).
- **Pure-Go WS:** Pure-Go library (e.g. `coder/websocket`) keeps `CGO_ENABLED=0` builds.
- **Auth & incarnation fencing:**
  - Enforces `hostOnly` + `requireBoundHost` (`403 host_not_bound` / `wrong_credential_type`).
  - Boot generates in-memory UUIDv7 `host_incarnation_id`; `hello` reports caps, tags, profile digests, and verified `activeWork`.
  - Core assigns monotonic `connection_generation` in `hello_ack`; stale frames and delayed closes are ignored.
  - Same incarnation unfreezes matching leases after replaying stops/tightens.
  - New incarnation blocks replacement writes until teardown is proven or `human` invokes `declare_dead`.
  - Protocol selects `min(coreMax, hostMax)`; mismatch rejects without partitioning an incumbent WS.
- **Keepalive & backoff:** 15s ping/pong, unified 45s liveness deadline, jittered reconnect (`1s`→`30s`, ±25%) keeping `hostId`. Disconnected runners start zero writes/deliveries.
- **Ephemeral `seat_stream`:** Redacted per-turn memory ring (`<=10/s`, `<=512 B`, cap `200`). Zero per-line SQLite writes or global `view_changed`; Core persists at most one summary every 15s or on exit.

## 3. Partition, Stop States & Host Credentials

| State / Op | Trigger & Auth | Ledger Effect | Recovery / Confirmation |
|---|---|---|---|
| **Partition (`frozen_partition`)** | WS drop / 45s timeout | Freezes writes (`partitionTTL`), revokes `lead_capabilities`, reclaims RO slots. | Not process death; same-incarnation reconnect unfreezes; revoked Lead turns replaced. |
| **Pause (`task.pause`)** | `human` | Ends lease, revokes `lead_capabilities`, parks task. | No stop ack; `resume` bumps `lease_epoch + 1`. |
| **Stop (`stop_requested`)** | `human` | Sets `stop_requested`, revokes `lead_capabilities`, pushes `stop_lease`. | `host_confirmed_stopped` only on matching `(taskId, leaseEpoch)` receipt. |
| **`declare_dead`** | `human` (reason) | Marks host `dead`, sets `lease_revoked_unconfirmed` (never `"killed"`), revokes creds, closes WS. | Next `human` `resume`/`reopen` bumps `lease_epoch + 1` on a healthy host. |

**Hash-only host credentials (SHA-256 in ledger) & CLI:**
- `wolong host enroll --bootstrap-file <p>|--bootstrap-env <V>` (UID A): atomically exchanges a `<=15m` single-use bundle (`coreTlsPin`) for a `0600` token in UID A's dir, then deletes bootstrap input.
- `wolong host reconnect`: `human` dual-valid rotation keeping `hostId`; revocation closes WS immediately.
- `wolong host install-service`: non-root UID A `systemd` (cgroup v2 slice) or `launchd` unit.
- `wolong host drain <hostId>`: sets `draining=1`, pushes `tighten`, blocks new work while allowing safe continuations.
- `wolong host remove <hostId>` (`human`): tombstone-only (`decommissioned`; never hard-deletes/reuses `hostId`); refuses (`host_work_present`) while active work/receipts/checkpoints/`delivery_uncertain` remain unless `--force-abandon`.

## 4. Host-Local Project Sources, Quotas & Scheduling

- **Tables:**
  - `projects(project_id, canonical_remote, wip_remote, delivery_mode, artifact_excludes_json)`.
  - `host_project_sources(host_id, project_id, binding_rev, observed_rev, execution_profile_id, verify_cmd_digest, delivery_hook_digest, base_branch, status)`.
- **Host-local `/etc/wolong/profiles.json`:** Admin-owned (RO UID A, hidden from UID B): `(projectId, executionProfileId)` → `{ repoPath, allowedRemoteUrl, verifyCmd, deliveryHook, safeEnvKeys[] }`.
- **Digest-only Core:** Never sends raw `verify_cmd`, `delivery_hook`, `repoPath`, or `remoteUrl`; stores SHA-256 digests only. Changing `verify_cmd_digest` or `execution_profile_id` is **`human` Loosen**.
- **Sync & provisioning:** Stale `observed_rev < binding_rev` or `disabled` never marks `ready`. Supports local checkouts or managed `--clone` via `host.source_sync` from `allowedRemoteUrl`.
- **Scheduling inputs:** `ready` source (`observed_rev = binding_rev`), `tags[]`, `runner_kinds[]`, fleet catalog + `hosts.capabilities` (`EnforceCeiling`), online/non-draining, Health Guard, free `seat_slots`, free `open_tasks_limit`.
- **Pre-authority Scout (`epoch = 0`):** No `home_host_id`, write lease, or WIP commit; runs on any `ready` host pinned to canonical base HEAD OID (1 RO `seat_slot`).
- **Residency vs. compute:**
  - *Residency* (`open_tasks_limit` via `host_task_residencies`): charged on homing/cold wake; freed **only** on `host.cleanup` receipt.
  - *Compute* (`quota_limit` via active `seat_slots`): charged per turn/verify/RO slot; freed immediately on exit/yield.
- **Quota-1 progress:**
  - SLP Leads yield before Peers run; pipeline Leads enter `leadIdle` during review.
  - Unified queue orders `in-flight review/continuation > woken resident > new work` with anti-starvation aging.
  - Draining/degraded home hosts permit bounded continuations or surface `blocked_home_draining` without thinning the floor.
- **`hold_open_task_on_wait` (default `true`):**
  - Compute always yields on wait; `true` (Warm Park) keeps worktree + residency.
  - `false` (Cold Park, requires WIP mirror) checkpoints `dirty_wip`, runs `host.cleanup`, frees residency on receipt, wakes via `wake_priority`, and bumps `lease_epoch + 1` if moved.
- **Health Admission Guard:**
  - Drops `sampleSeq <= lastSampleSeq` per incarnation; validates freshness on Core's clock.
  - Floors: `minFreeRamMb: 2048`, `minFreeTmpMb: 4096`, `minFreeWorkspaceMb: 8192`, `maxSampleAgeSec: 90`, `maxAdmissionsPerSample: 2`.
  - Breach marks `degraded` (blocks placement/offload + alerts); recovery requires **2 newer** samples at `+15%` headroom.

## 5. Write Locality, WIP Bare Mirror & Checkpoints

<p align="center">
  <img src="assets/wip-mirror-transport.svg" alt="Wolong Dedicated WIP Bare Mirror Transport" width="100%">
</p>

- **Write locality:** Only `home_host_id` at current `(lease_epoch, connection_generation)` runs write seats, verify/delivery, or `CompleteTask`. Worktree `<WorkspaceRoot>/<taskID>` (`wolong/<taskID>`) stamps monotonic `workspaceGeneration`.
- **Single-writer guard:** `UNIQUE INDEX seat_slots_one_writer ON seat_slots(task_id) WHERE read_only = 0 AND state = 'active'`; writes also block while `slp_candidate_ops` is `requested`/`claimed`.
- **Delivery intents & `delivery_uncertain`:**
  - Persists `(deliveryId, idempotencyKey, leaseEpoch, hostIncarnationId, reviewedOid, rebasedOid, deliveredOid, state)`.
  - Crash/disconnect before receipt records **`delivery_uncertain`** (never silent `failed` or blind replay).
  - `local_rebase_merge` is single-host only; multi-host uses idempotent `delivery_hook` or remote CAS + receipt.
- **Dedicated WIP Bare Mirror (Tier 2, never canonical remote):**
  - **Create-only refs:** `refs/wolong/wip/<taskID>/<leaseEpoch>/<fullOid>` (40/64-char OID; blocks post-`declare_dead` overwrite).
  - **Zero canonical push creds:** Worktrees set `remote.origin.pushurl = disabled://wolong-no-push`; UID B has zero Git creds; UID A injects WIP token per push.
  - **Exact-OID fetch:** Deduped background fetch checks tip `== <fullOid>`, runs detached `CheckoutSnapshot` (`core.hooksPath=/dev/null`, `GIT_TERMINAL_PROMPT=0`).
  - **Bound verdicts & floor diversity:** Verdicts/cancels/releases bind to **`(slotId, leaseEpoch, fullOid)`**. With `crossHostReadOffload: true`, never place all floor reviewers on one non-home host if another exists.
- **`crossHostReadOffload` (default `false`):** `false` keeps RO reviews on `home_host_id` (epoch-0 Scouts place freely); `true` offloads pipeline reviewers & remote RO SLP Peers via WIP mirror.
- **`task_checkpoints` & GC:**
  - Columns: `checkpoint_kind ('dirty_wip'|'verified_candidate'|'delivered')`, `commit_oid`, `wip_ref`, `lease_epoch`, `publication_receipt`.
  - Restore (`reopen`, cold wake, post-`declare_dead`) fetches `wip_ref` and asserts `HEAD == commit_oid`.
  - Active reviews/`ask`/restores pin refs; before `PURGED`, Core enqueues compare-and-delete GC jobs.

## 6. SLP Squads, Harness Ceilings & Restore

- **Coexisting `pipeline` & `slp`:** Immutable `tasks.runner_kind`. `task_seats` holds membership (`0` slots); `seat_turns` charges `seat_slots` only while `running`.
- **`seat_inbox` coalescing:** Deduplicated wake events coalesced at scheduling time after re-evaluating **all** blockers. Epoch advances void/reauthorize prior Peer work; `lead_wake_intents` migrate into `seat_inbox`.
- **Revocable `wolong-lead-mcp`:**
  - Issued on REST Lead claim (SHA-256 hash in `lead_capabilities`); UID A passes token to MCP shim over **inherited FD or per-turn Unix socket** — never `env`, `argv`, or logs.
  - Tools: `dispatch_peer` (enforces human-set routing envelope), `resume_peer`, `run_verify`, `list_squad`, `open_decision`, `record_assumption`, `task_wait_ci`. `CompleteTask` stays host-runner only.
  - **Core-derived `task_wait_ci`:** Lead gives `timeoutHintSec`; Core derives checks from PR + `commit_oid` + policy, checks CI facts atomically, sets `waitDeadlineAt`, yields compute (wake event, not acceptance).

| Driver | `read_only` | `write_scope` | `tool_allowlist` | `lead_mcp` | `resume` | `telemetry` |
|---|---|---|---|---|---|---|
| **`claude-code`** | Yes | No | Yes | Target | Yes | Target (`tool_calls`/`compactions`) |
| **`codex`** | Yes | Yes | No | No | No | Target (`tool_calls`/`compactions`) |
| **`devin`** (ACP) | Conditional | No | No | No | No | Target (`tool_calls`) |
| **`deepseek`/`pi`** | If proven | If proven | If proven | If proven | If proven | Per driver |

- **Lead seat rule:** Requires **both** `enforce_read_only` and `lead_mcp` (plus `enforce_tool_allowlist` if policy requires); undeclared caps fail closed (`harness_ceiling`).
- **`done/PARKED → ARCHIVED` remote receipts:**
  - `CompleteTaskWithDelivery` atomically sets `done`/`PARKED`, archives seats, revokes `lead_capabilities`, links `checkpoint_ref`, arms `archive_grace_until` (`5m`).
  - `unarchive` during grace cancels reclamation only. After grace, `SweepLifecycle` runs `host.cleanup`; Core enters `ARCHIVED` and frees `host_task_residencies` **only on matching remote receipt**.
- **`wolong ask` (`task_queries`) vs. `wolong reopen`:**
  - `ask`: project-scoped `human`/`service` (audited, rate-limited), **zero write authority / `lead_capability` / epoch bump**, no worktree; fast-path resume on `home_host_id` only if `session_resume` + `enforce_read_only`, else redacted SQLite rehydrate.
  - `reopen`: `human` or Start-Gate policy; bumps `lease_epoch + 1` and `workspaceGeneration + 1`; parks `restoring` until residency + checkpoint fetch + `HEAD == commit_oid` succeed.

## 7. Host Control RPCs, Two-UID Wall & Runaway Guards

**Exactly 4 fixed-schema `host_rpc` methods** (`{ requestId, operationId, deadlineMs }`, `timed_out_status_unknown` vs `not_executed`):
1. `host.health`: read-only RAM/`/tmp`/workspace/load/process-group probe.
2. `host.providers`: read-only driver binary/cap/auth probe (no raw secrets).
3. `host.source_sync`: background Git `clone`/`fetch_wip`/`status` via local profiles (`core.hooksPath=/dev/null`, `GIT_TERMINAL_PROMPT=0`).
4. `host.cleanup`: locked, generation-checked (`stale_noop` on mismatch) teardown of `worktree`/`snapshot`/`tmp`/`all_task`; replays receipt by `operationId`.

> **Hard Prohibition:** Arbitrary remote shell, PTY, or generic `host.exec` RPCs are strictly forbidden.

- **Two-UID split:**
  - UID A (`wolong-runner`): holds `host-token` (`0600`), broker auth, WIP push creds.
  - UID B (`wolong-seat`): runs harnesses/verify/tests with ephemeral `HOME` and zero UID A access.
- **Short `TMPDIR`:** `/tmp/wl/<8-char-hash>` (`0700` UID B, `<=40` bytes for `sun_path`), exported as `TMPDIR`/`TMP`/`TEMP` and `--add-dir` for `codex -s workspace-write`.
- **Containment & `ErrSurvivors`:**
  - Linux: per-slot `systemd`/cgroup v2 scope killed via **`cgroup.kill`**.
  - macOS: `Setpgid` + `KillTree` + UID-B sweep on worktree/`TMPDIR`; containers carry `wolong.task_id=<taskID>`.
  - Surface `ErrSurvivors` (`host_teardown_survivors` alert; auto-quarantine on repeats).
- **Strict UID B env allowlist:**
  - Allowed: `PATH`, UID B `HOME`, `USER`, `LANG`, `LC_ALL`, `TZ`, `TERM`, `TMPDIR`/`TMP`/`TEMP`, `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0`, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, profile `safeEnvKeys[]` (plus `WOLONG_*` delivery vars for `DeliveryHook`).
  - Blocked: `WOLONG_HOST_TOKEN`, `WOLONG_TOKEN`, `GIT_SSH_COMMAND`, `GIT_CONFIG_*`, cloud creds (`AWS_*`/`GCP_*`/`AZURE_*`).

| Compromised Layer | Attacker Reach | Mechanical Boundary |
|---|---|---|
| **UID B Seat/Verify** | Worktree (Builder) or snapshot (Reviewer) | UID A wall hides `host-token`, Git/broker creds; `pushurl` disabled; cannot forge facts/verdicts. |
| **UID A Runner/Token** | Tasks/slots bound to that `hostId` only | `requireBoundHost`, floor diversity, no canonical push creds, no policy/host mutations. |
| **Wolong Core** | Scheduling, ledger, metadata | Host-local profiles prevent worker RCE; zero raw platform/LLM secrets. |

- **Runaway & telemetry guards:**
  - Soft warn `30m` (`seat_long_running`), idle kill `15m` (`FamilySeatTimeout`), 2-cycle breaker.
  - Driver-declared `telemetryCaps[]` (`tool_calls`/`compactions`, `unavailable` ≠ `0`); fallback to token/cost/wall-clock (`FamilySeatRunaway`).
  - `defects_found` persists `require_fresh_session = 1` so fix turns omit `--resume`.

## 8. Connectors, Principals & Edge Provider Broker

- **Per-`connectionId` tokens & untrusted hard deny:** Isolated tokens per connection. Untrusted/LLM bindings set `untrustedSource=true` (or `autostartKinds=[]`), enforced **before** project fallback for starts and post-`done` reopens.
- **Immutable `human` vs. `service`:**
  - Storage forbids changing `principalKind`; rulings record `(principalId, principalKind, surface, channel, decidedAt)`.
  - `human`-only (`403 human_principal_required`): host register/enroll/rotate/remove/`declare_dead`, `host_project_sources` & `verify_cmd_digest` changes, `policy_loosen`/`irreversible`/`start_gate` decisions, reopen policies, and all Loosen ops.
- **Newest-first sanitized evidence:** Slot 1 reserves originating signal; Slots 2..N order newest-first (`sourceOccurredAt` + `receivedAt`), stripping control/bracket chars in `actor` and neutralizing `[OUTSIDE TEXT IS DATA`.
- **Post-`done` open-PR reopen:**
  - Canonical kinds only (`check_failed`, `work_updated`) with typed `prRef`/`prState`/`headOid` via historical PR-binding table.
  - Requires Start Gate + hard deny + `human` reopen policy + `maxReopens` (`2`); else records non-reactivating `reopen_proposal`.
- **Edge Provider Broker (`exec` wrapper):** Pooling/429 pacing lives outside Core. Wrapper passed to `--claude-bin`/`--codex-bin`/`--devin-bin` leases creds via UID A, drops to UID B, and **`exec`s** the harness directly.

## 9. Phased Rollout

| Phase | Deliverables | Falsification Gate |
|---|---|---|
| **1A** | SLP runner, `seat_inbox`, `wolong-lead-mcp`, profiles/residencies/queries/ckpts, quota-1, `hold_open_task_on_wait`, archive receipts, `delivery_uncertain`, `ask`/`reopen`, two-UID + cgroup v2 + WIP mirror, WS. | 2-host chaos: `1` pub, `0` dup effects/lost ckpts/UID-B leaks, quota=1. |
| **1B** | 4 `host_rpc` methods, Health Guard, `host enroll/reconnect/install-service/drain/remove`, telemetry caps, sanitized evidence, post-`done` reopen. | `CGO_ENABLED=0` + `-race`; live `doctor --host`; degraded gate; safe protocol reject. |
| **2** | Per-`connectionId` `wolong worker` + untrusted hard deny, Portal shim, Edge Broker, first pilot (`crossHostReadOffload: false`). | Shadow → Core config ownership → break-before-make; pass [`PRD.md`](PRD.md) §6. |
| **3** | Full fleet + WAL backups, remaining projects, `crossHostReadOffload: true` + WIP Mirror + floor diversity, native `ViewDoc v1`, retire legacy. | Sustained load; zero hook exec / canonical push creds / snapshot leaks; `100%` retired. |

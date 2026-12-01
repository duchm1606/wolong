-- Milestone 12a, stage 1: the SLP squad ledger. Forward-only, additive.
--
-- The CHECK constraints on tasks.status and tasks.lifecycle_tier are NOT widened:
-- everything below is new columns and new tables, so a v9 database upgrades in
-- place and every existing task keeps running exactly as before ('pipeline').

-- ---- tasks.runner_kind -------------------------------------------------------
-- Which runner strategy executes the task. Immutable after creation: a task that
-- began as 'pipeline' can never be re-read as 'slp' (or back) by a later writer.
ALTER TABLE tasks ADD COLUMN runner_kind TEXT NOT NULL DEFAULT 'pipeline' CHECK (runner_kind IN ('pipeline','slp'));
CREATE TRIGGER tasks_runner_kind_immutable BEFORE UPDATE OF runner_kind ON tasks
WHEN NEW.runner_kind IS NOT OLD.runner_kind
BEGIN SELECT RAISE(ABORT, 'tasks.runner_kind is immutable'); END;

-- ---- hosts.runner_kinds ------------------------------------------------------
-- JSON []string of the runner kinds the host reports it can execute. A host that
-- never reported (every host that exists at this migration) is pipeline-only, so
-- ListRunnableTasks can never offer it an 'slp' task.
ALTER TABLE hosts ADD COLUMN runner_kinds TEXT NOT NULL DEFAULT '["pipeline"]';

-- ---- single-writer guard (D1) ------------------------------------------------
-- At most ONE active write slot per task, whatever restarts happened in between.
-- A pipeline task's only write slot is its Lead; an 'slp' task's is its write
-- Engineer's turn. Read-only slots (Scouts, Reviewers, the 'slp' Lead, which is a
-- coordinator) are unconstrained by this index.
CREATE UNIQUE INDEX seat_slots_one_writer ON seat_slots(task_id) WHERE read_only = 0 AND state = 'active';

-- ---- task_seats: squad membership --------------------------------------------
-- Durable identity of a seat in a task's squad. NOT compute: a seat that waits
-- holds no slot. Compute is charged to an ACTIVE TURN (seat_turns.slot_id ->
-- seat_slots), never to membership.
CREATE TABLE task_seats (
  seat_id           TEXT    PRIMARY KEY,
  task_id           TEXT    NOT NULL REFERENCES tasks(task_id),
  parent_seat_id    TEXT    REFERENCES task_seats(seat_id),
  role              TEXT    NOT NULL CHECK (role IN ('lead','peer')),
  disposition       TEXT    NOT NULL CHECK (disposition IN ('coordinator','engineer','scout','reviewer','architect','auditor')),
  host_id           TEXT    NOT NULL DEFAULT '',
  driver_id         TEXT    NOT NULL DEFAULT '',
  model             TEXT    NOT NULL DEFAULT '',
  native_session_id TEXT    NOT NULL DEFAULT '',
  status            TEXT    NOT NULL CHECK (status IN ('idle','queued','running','archived')),
  handback_summary  TEXT    NOT NULL DEFAULT '',
  archived_at       INTEGER,
  created_at        INTEGER NOT NULL,
  updated_at        INTEGER NOT NULL,
  CHECK ((role = 'lead') = (disposition = 'coordinator')),
  CHECK ((role = 'lead') = (parent_seat_id IS NULL))
);
CREATE INDEX task_seats_task ON task_seats(task_id, created_at);
-- A task has exactly one Lead seat for its whole life (its native session persists across turns).
CREATE UNIQUE INDEX task_seats_one_lead ON task_seats(task_id) WHERE role = 'lead';

-- ---- seat_turns: one durable record per attempt ------------------------------
-- state: queued -> running -> completed | failed | interrupted.
-- lease_epoch is the epoch the turn was queued at while 'queued' and the epoch it
-- runs (ran) at once started. slot_id names the compute the running turn holds.
-- consumed_by_turn_id is the Lead turn that was handed this turn's outcome.
CREATE TABLE seat_turns (
  turn_id             TEXT    PRIMARY KEY,
  task_id             TEXT    NOT NULL REFERENCES tasks(task_id),
  seat_id             TEXT    NOT NULL REFERENCES task_seats(seat_id),
  role                TEXT    NOT NULL CHECK (role IN ('lead','peer')),
  host_id             TEXT    NOT NULL DEFAULT '',
  lease_epoch         INTEGER NOT NULL CHECK (lease_epoch >= 0),
  state               TEXT    NOT NULL CHECK (state IN ('queued','running','completed','failed','interrupted')),
  prompt              TEXT    NOT NULL DEFAULT '',
  result_kind         TEXT    NOT NULL DEFAULT '' CHECK (result_kind IN ('','handback','candidate','lead_exit','failed','interrupted')),
  handback_summary    TEXT    NOT NULL DEFAULT '',
  candidate_sha       TEXT    NOT NULL DEFAULT '',
  native_session_id   TEXT    NOT NULL DEFAULT '',
  slot_id             TEXT    REFERENCES seat_slots(slot_id),
  dispatched_by_turn_id TEXT,
  consumed_by_turn_id TEXT,
  queued_at           INTEGER NOT NULL,
  started_at          INTEGER,
  ended_at            INTEGER,
  CHECK ((state IN ('completed','failed','interrupted')) = (ended_at IS NOT NULL))
);
CREATE INDEX seat_turns_task ON seat_turns(task_id, state);
CREATE INDEX seat_turns_seat ON seat_turns(seat_id, queued_at);
CREATE INDEX seat_turns_slot ON seat_turns(slot_id);
-- A task has at most one live Lead turn, and a seat at most one live turn.
CREATE UNIQUE INDEX seat_turns_one_live_lead ON seat_turns(task_id) WHERE role = 'lead' AND state IN ('queued','running');
CREATE UNIQUE INDEX seat_turns_one_live_per_seat ON seat_turns(seat_id) WHERE state IN ('queued','running');

-- ---- lead_wake_intents: the durable "wake the Lead" fact ---------------------
-- Written in the same transaction as the handback / decision ruling that made the
-- Lead's next turn due, so a restart between "handback recorded" and "Lead
-- started" cannot lose it. At most one pending intent per task: waking is
-- idempotent. Consuming it (the Lead turn's creation) is one transaction.
CREATE TABLE lead_wake_intents (
  intent_id        TEXT    PRIMARY KEY,
  task_id          TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch      INTEGER NOT NULL CHECK (lease_epoch > 0),
  reason           TEXT    NOT NULL,
  state            TEXT    NOT NULL CHECK (state IN ('pending','consumed','void')),
  consumed_turn_id TEXT,
  created_at       INTEGER NOT NULL,
  resolved_at      INTEGER,
  CHECK ((state = 'pending') = (resolved_at IS NULL))
);
CREATE UNIQUE INDEX lead_wake_one_pending ON lead_wake_intents(task_id) WHERE state = 'pending';

-- ---- lead_capabilities: revocable, turn-bound Lead credential ----------------
-- Only the SHA-256 of the bearer token is stored. Everything the Lead may do is
-- derived from this row inside the mutation transaction; the request body names
-- no task, host, epoch, seat or turn.
CREATE TABLE lead_capabilities (
  capability_id  TEXT    PRIMARY KEY,
  token_hash     TEXT    NOT NULL UNIQUE CHECK (length(token_hash) = 64),
  task_id        TEXT    NOT NULL REFERENCES tasks(task_id),
  home_host_id   TEXT    NOT NULL CHECK (home_host_id <> ''),
  lease_epoch    INTEGER NOT NULL CHECK (lease_epoch > 0),
  lead_seat_id   TEXT    NOT NULL REFERENCES task_seats(seat_id),
  turn_id        TEXT    NOT NULL UNIQUE REFERENCES seat_turns(turn_id),
  allowed_ops    TEXT    NOT NULL,
  issued_at      INTEGER NOT NULL,
  revoked_at     INTEGER,
  revoked_reason TEXT
);
CREATE INDEX lead_capabilities_task ON lead_capabilities(task_id) WHERE revoked_at IS NULL;

-- ---- slp_ops: Lead operation idempotency -------------------------------------
-- (task, op_id) -> the response the first successful application returned. A
-- retry of the same op_id and payload gets that response back and changes nothing.
CREATE TABLE slp_ops (
  task_id      TEXT    NOT NULL REFERENCES tasks(task_id),
  op_id        TEXT    NOT NULL CHECK (length(op_id) > 0),
  op           TEXT    NOT NULL,
  request_hash TEXT    NOT NULL,
  response     TEXT    NOT NULL,
  turn_id      TEXT    NOT NULL,
  created_at   INTEGER NOT NULL,
  PRIMARY KEY (task_id, op_id)
);

-- ---- slp_candidate_ops: verification / delivery of the candidate commit ------
-- kind 'verify' is what the Lead's run_verify records: a TRUSTED request for the
-- host to verify one candidate commit with the host's own configured command. It
-- carries no command, fact, verdict or done. kind 'delivery' is the host's own
-- claim that it is delivering the verified candidate. While either is live
-- (requested|claimed) the task's candidate may not change: no write Engineer turn
-- starts. A result is accepted only for the candidate the request named.
CREATE TABLE slp_candidate_ops (
  op_id         TEXT    PRIMARY KEY,
  task_id       TEXT    NOT NULL REFERENCES tasks(task_id),
  kind          TEXT    NOT NULL CHECK (kind IN ('verify','delivery')),
  lease_epoch   INTEGER NOT NULL CHECK (lease_epoch > 0),
  candidate_sha TEXT    NOT NULL CHECK (length(candidate_sha) >= 7),
  state         TEXT    NOT NULL CHECK (state IN ('requested','claimed','passed','failed','stale')),
  requested_by_turn_id TEXT NOT NULL DEFAULT '',
  summary       TEXT    NOT NULL DEFAULT '',
  consumed_by_turn_id TEXT,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL
);
CREATE INDEX slp_candidate_ops_task ON slp_candidate_ops(task_id, state);
CREATE UNIQUE INDEX slp_candidate_ops_one_live ON slp_candidate_ops(task_id, kind) WHERE state IN ('requested','claimed');

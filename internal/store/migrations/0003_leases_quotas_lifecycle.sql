-- Milestone 3: fenced leases, multi-host quotas and the 4-tier lifecycle. Forward-only.

-- ---- hosts ---------------------------------------------------------------
-- status stays one of online|partitioned|dead; draining is an orthogonal flag
-- (the effective, displayed status is derived: dead > partitioned > draining > online).
-- capabilities is a JSON object driverId -> [capability]. quota_used and
-- open_tasks_count (0001) are legacy: live values are derived from seat_slots / tasks.
ALTER TABLE hosts ADD COLUMN capabilities         TEXT    NOT NULL DEFAULT '{}';
ALTER TABLE hosts ADD COLUMN draining             INTEGER NOT NULL DEFAULT 0 CHECK (draining IN (0,1));
ALTER TABLE hosts ADD COLUMN partitioned_at       INTEGER;
ALTER TABLE hosts ADD COLUMN declared_dead_at     INTEGER;
ALTER TABLE hosts ADD COLUMN declared_dead_by     TEXT;
ALTER TABLE hosts ADD COLUMN declared_dead_reason TEXT;

-- ---- tasks ---------------------------------------------------------------
ALTER TABLE tasks ADD COLUMN home_host_id        TEXT    NOT NULL DEFAULT '';
-- NULL = no stop requested. Never "killed": only host_confirmed_stopped is a fact about the process.
ALTER TABLE tasks ADD COLUMN stop_state          TEXT    CHECK (stop_state IS NULL OR stop_state IN ('stop_requested','host_confirmed_stopped','lease_revoked_unconfirmed'));
ALTER TABLE tasks ADD COLUMN stop_epoch          INTEGER;
ALTER TABLE tasks ADD COLUMN frozen_from_status  TEXT;
ALTER TABLE tasks ADD COLUMN wait_deadline_at    INTEGER;
ALTER TABLE tasks ADD COLUMN ever_started        INTEGER NOT NULL DEFAULT 0 CHECK (ever_started IN (0,1));
-- queued_at: NULL = not in the scheduling queue (held); otherwise the unix-ms the task joined it.
ALTER TABLE tasks ADD COLUMN queued_at           INTEGER;
ALTER TABLE tasks ADD COLUMN waiting_reason      TEXT    NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN archive_grace_until INTEGER;
-- archive_claimed_at: a lifecycle sweep is checkpointing/tearing this task down right now.
ALTER TABLE tasks ADD COLUMN archive_claimed_at  INTEGER;
ALTER TABLE tasks ADD COLUMN archived_at         INTEGER;
ALTER TABLE tasks ADD COLUMN purge_after         INTEGER;
ALTER TABLE tasks ADD COLUMN checkpoint_ref      TEXT;
ALTER TABLE tasks ADD COLUMN wip_branch          TEXT;
ALTER TABLE tasks ADD COLUMN native_session_id   TEXT;

-- Milestone 1/2 tasks that already hold a write lease were homed on the one
-- local host that existed then.
UPDATE tasks SET home_host_id = 'host_local' WHERE write_authority = 1;
UPDATE tasks SET ever_started = 1 WHERE write_authority = 1 AND status = 'active';

-- ---- leases --------------------------------------------------------------
CREATE TABLE task_leases (
  task_id      TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch  INTEGER NOT NULL,
  host_id      TEXT    NOT NULL,
  state        TEXT    NOT NULL CHECK (state IN ('active','ended')),
  granted_at   INTEGER NOT NULL,
  ended_at     INTEGER,
  ended_reason TEXT,
  PRIMARY KEY (task_id, lease_epoch)
);
INSERT INTO task_leases(task_id, lease_epoch, host_id, state, granted_at)
  SELECT task_id, lease_epoch, 'host_local', 'active', created_at FROM tasks WHERE write_authority = 1 AND lease_epoch > 0;

-- ---- seat slots ----------------------------------------------------------
-- One row per seat holding (or having held) compute on a host. quota_used is
-- COUNT(state='active'), evaluated inside the single-writer transaction.
CREATE TABLE seat_slots (
  slot_id      TEXT    PRIMARY KEY,
  task_id      TEXT    NOT NULL REFERENCES tasks(task_id),
  host_id      TEXT    NOT NULL REFERENCES hosts(host_id),
  seat_id      TEXT    NOT NULL,
  driver_id    TEXT    NOT NULL DEFAULT '',
  read_only    INTEGER NOT NULL DEFAULT 0 CHECK (read_only IN (0,1)),
  lease_epoch  INTEGER NOT NULL DEFAULT 0,
  snapshot_ref TEXT    NOT NULL DEFAULT '',
  state        TEXT    NOT NULL CHECK (state IN ('active','released')),
  started_at   INTEGER NOT NULL,
  released_at  INTEGER
);
CREATE INDEX seat_slots_host ON seat_slots(host_id, state);
CREATE INDEX seat_slots_task ON seat_slots(task_id, state);
-- A task has at most one live Lead slot.
CREATE UNIQUE INDEX seat_slots_one_lead ON seat_slots(task_id) WHERE seat_id = 'lead' AND state = 'active';

-- Active slots of tasks that were already running on the local host. The quota
-- is a hard ceiling, so only the first quota_limit of them (oldest first, ties
-- by task_id) get a slot; the trigger below is created after this backfill, so
-- the ceiling has to be honoured here.
INSERT INTO seat_slots(slot_id, task_id, host_id, seat_id, read_only, lease_epoch, state, started_at)
  SELECT 'slot_m2_' || t.task_id, t.task_id, 'host_local', 'lead', 0, t.lease_epoch, 'active', t.updated_at
  FROM tasks t
  WHERE t.write_authority = 1 AND t.status = 'active' AND EXISTS (SELECT 1 FROM hosts WHERE host_id = 'host_local')
    AND (SELECT COUNT(*) FROM tasks u
         WHERE u.write_authority = 1 AND u.status = 'active'
           AND (u.created_at < t.created_at OR (u.created_at = t.created_at AND u.task_id < t.task_id)))
        < (SELECT quota_limit FROM hosts WHERE host_id = 'host_local');

-- The active tasks above the quota are not running: quarantine them in the
-- scheduling queue (they take capacity when it frees, ahead of never-started work).
UPDATE tasks SET status = 'parked_waiting', lifecycle_tier = 'PARKED', waiting_reason = 'host_quota_exhausted', ever_started = 1, queued_at = created_at
  WHERE write_authority = 1 AND status = 'active' AND EXISTS (SELECT 1 FROM hosts WHERE host_id = 'host_local')
    AND NOT EXISTS (SELECT 1 FROM seat_slots s WHERE s.task_id = tasks.task_id AND s.seat_id = 'lead' AND s.state = 'active');

-- Mechanical backstop for the hard per-host quota: no code path (present or
-- future) can hold more active slots on a host than its quota_limit.
CREATE TRIGGER seat_slots_quota_ceiling BEFORE INSERT ON seat_slots WHEN NEW.state = 'active'
BEGIN
  SELECT RAISE(ABORT, 'host quota exhausted')
  WHERE (SELECT COUNT(*) FROM seat_slots s WHERE s.host_id = NEW.host_id AND s.state = 'active')
        >= COALESCE((SELECT quota_limit FROM hosts WHERE host_id = NEW.host_id), 0);
END;

-- ---- checkpoints ---------------------------------------------------------
CREATE TABLE task_checkpoints (
  checkpoint_id     TEXT    PRIMARY KEY,
  task_id           TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch       INTEGER NOT NULL,
  wip_branch        TEXT    NOT NULL DEFAULT '',
  native_session_id TEXT    NOT NULL DEFAULT '',
  workspace_path    TEXT    NOT NULL DEFAULT '',
  summary           TEXT    NOT NULL DEFAULT '',
  created_at        INTEGER NOT NULL
);
CREATE INDEX task_checkpoints_task ON task_checkpoints(task_id, created_at);

-- ---- outbox --------------------------------------------------------------
-- 0 = authored by Core itself (unfenced). >0 = an external effect fenced to that
-- lease epoch: ClaimOutbound refuses it once the task's lease moved on.
ALTER TABLE outbox ADD COLUMN lease_epoch INTEGER NOT NULL DEFAULT 0;

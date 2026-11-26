-- Milestone 8: remote read-only seats. Forward-only.

-- ---- seat_dispatches -----------------------------------------------------
-- What a host needs to run a read-only seat Core placed on it (Scout, Verifier,
-- Team-of-Reviewers member), beyond what seat_slots already carries (host,
-- seat, driver, lease epoch, snapshot_ref): the role the seat plays, the model
-- and thinking level routing chose, its place in a review team, and the base
-- commit its diff is measured from. One row per dispatched slot, written in the
-- same transaction as the slot; a slot dispatched before this migration simply
-- has no row (every column below has a neutral default, readers LEFT JOIN).
-- The dispatch row is data the DISPATCHER chose for the seat; it grants nothing.
-- A slot's authority is still decided by seat_slots (host, seat, read_only,
-- state, snapshot_ref) alone.
CREATE TABLE seat_dispatches (
  slot_id      TEXT    PRIMARY KEY REFERENCES seat_slots(slot_id),
  task_id      TEXT    NOT NULL REFERENCES tasks(task_id),
  host_id      TEXT    NOT NULL REFERENCES hosts(host_id),
  role         TEXT    NOT NULL DEFAULT '',
  model        TEXT    NOT NULL DEFAULT '',
  thinking     TEXT    NOT NULL DEFAULT '',
  lease_epoch  INTEGER NOT NULL DEFAULT 0 CHECK (lease_epoch >= 0),
  review_index INTEGER NOT NULL DEFAULT 0 CHECK (review_index >= 0),
  review_total INTEGER NOT NULL DEFAULT 0 CHECK (review_total >= 0),
  base_commit  TEXT    NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  CHECK (review_index <= review_total)
);
CREATE INDEX seat_dispatches_host ON seat_dispatches(host_id, task_id);

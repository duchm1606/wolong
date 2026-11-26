-- Milestone 7: Scout Ambiguity Funnel. Forward-only.

-- ---- task_assumptions ----------------------------------------------------
-- Internal technical assumptions a Scout (lease_epoch 0, read-only) or a
-- Builder (lease_epoch >= 1) recorded instead of asking a human. They are
-- reversible bookkeeping, never rulings: a human can read them (wolong why,
-- ViewDoc details.<taskId>.recordedAssumptions) and a later pass can close them.
-- (task_id, lease_epoch, dedup_key) makes a retried or replayed call a no-op.
CREATE TABLE task_assumptions (
  assumption_id TEXT    PRIMARY KEY,
  task_id       TEXT    NOT NULL REFERENCES tasks(task_id),
  project_id    TEXT    NOT NULL,
  lease_epoch   INTEGER NOT NULL CHECK (lease_epoch >= 0),
  dedup_key     TEXT    NOT NULL CHECK (length(dedup_key) > 0),
  text          TEXT    NOT NULL CHECK (length(trim(text)) > 0),
  status        TEXT    NOT NULL DEFAULT 'open' CHECK (status IN ('open','closed')),
  opened_at     INTEGER NOT NULL,
  opened_by     TEXT    NOT NULL DEFAULT '',
  closed_at     INTEGER,
  closed_by     TEXT,
  close_reason  TEXT,
  UNIQUE (task_id, lease_epoch, dedup_key)
);
CREATE INDEX task_assumptions_task ON task_assumptions(task_id, opened_at, assumption_id);

-- ---- task_host_decisions -------------------------------------------------
-- Dedup ledger for needs_decision packets a host opened on behalf of a seat
-- (OpenHostDecision). The decision itself lives in decisions /
-- decision_revisions unchanged; this only maps the caller's idempotency key
-- to the decision it created.
CREATE TABLE task_host_decisions (
  task_id     TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch INTEGER NOT NULL CHECK (lease_epoch >= 0),
  dedup_key   TEXT    NOT NULL CHECK (length(dedup_key) > 0),
  decision_id TEXT    NOT NULL REFERENCES decisions(decision_id),
  created_at  INTEGER NOT NULL,
  PRIMARY KEY (task_id, lease_epoch, dedup_key)
);

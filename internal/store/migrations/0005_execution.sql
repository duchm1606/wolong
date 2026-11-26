-- Milestone 5: execution loop, evidence floor and the stuck-loop breaker. Forward-only.

-- ---- tasks ---------------------------------------------------------------
-- topology_shape is the shape the blast-radius evaluation requires ('' until facts exist).
ALTER TABLE tasks ADD COLUMN topology_shape         TEXT    NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN evidence_floor_rule_id TEXT    NOT NULL DEFAULT '';
-- '' = no evaluation yet; pending_before_acceptance = independent review still owed; satisfied = may complete.
ALTER TABLE tasks ADD COLUMN evidence_floor_status  TEXT    NOT NULL DEFAULT '' CHECK (evidence_floor_status IN ('','pending_before_acceptance','satisfied'));
ALTER TABLE tasks ADD COLUMN required_reviewers     INTEGER NOT NULL DEFAULT 0 CHECK (required_reviewers >= 0);

-- ---- task_facts ----------------------------------------------------------
-- Immutable, externally verifiable facts the runner observed about a seat's
-- work (the commit, what it touched, the verification command's exit code).
-- Rows are only ever inserted.
CREATE TABLE task_facts (
  fact_id              TEXT    PRIMARY KEY,
  task_id              TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch          INTEGER NOT NULL,
  seat_id              TEXT    NOT NULL DEFAULT '',
  branch               TEXT    NOT NULL DEFAULT '',
  commit_sha           TEXT    NOT NULL,
  changed_paths_json   TEXT    NOT NULL DEFAULT '[]',
  markers_json         TEXT    NOT NULL DEFAULT '[]',
  verify_cmd           TEXT    NOT NULL DEFAULT '',
  verify_exit_code     INTEGER NOT NULL,
  verify_output_digest TEXT    NOT NULL DEFAULT '',
  created_at           INTEGER NOT NULL
);
CREATE INDEX task_facts_task ON task_facts(task_id, lease_epoch, created_at);

-- ---- task_cycles ---------------------------------------------------------
-- One row per execution cycle outcome of a (task, lease epoch). Two
-- consecutive failed cycles of the same family_key trip the stuck-loop breaker.
CREATE TABLE task_cycles (
  cycle_id    TEXT    PRIMARY KEY,
  task_id     TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch INTEGER NOT NULL,
  phase       TEXT    NOT NULL DEFAULT '',
  family_key  TEXT    NOT NULL DEFAULT '',
  outcome     TEXT    NOT NULL CHECK (outcome IN ('ok','failed')),
  summary     TEXT    NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL
);
CREATE INDEX task_cycles_task ON task_cycles(task_id, lease_epoch, created_at);

-- ---- task_reviews --------------------------------------------------------
-- Verdicts of independent read-only Verifier / Team-of-Reviewers seats, each
-- against one specific commit_sha.
CREATE TABLE task_reviews (
  review_id   TEXT    PRIMARY KEY,
  task_id     TEXT    NOT NULL REFERENCES tasks(task_id),
  lease_epoch INTEGER NOT NULL,
  commit_sha  TEXT    NOT NULL,
  seat_id     TEXT    NOT NULL,
  driver_id   TEXT    NOT NULL DEFAULT '',
  model       TEXT    NOT NULL DEFAULT '',
  verdict     TEXT    NOT NULL CHECK (verdict IN ('clean','defects_found')),
  summary     TEXT    NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL
);
CREATE INDEX task_reviews_task ON task_reviews(task_id, lease_epoch, commit_sha);

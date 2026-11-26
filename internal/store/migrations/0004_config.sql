-- Milestone 4: versioned Config API storage. Forward-only.
--
-- configRev is tracked per (resource, resource_key): ("routing","default"),
-- ("policy","default"), ("connections","<connectionId>"), ("identity-bindings","default").
-- A key with no config_state row is at config_rev 0 (initial creation expects
-- expectedConfigRev 0).

-- The current EFFECTIVE config of one key. config_rev is the latest revision
-- that has taken effect; body is that revision's JSON payload.
CREATE TABLE config_state (
  resource     TEXT    NOT NULL CHECK (resource IN ('routing','policy','connections','identity-bindings')),
  resource_key TEXT    NOT NULL CHECK (resource_key <> ''),
  config_rev   INTEGER NOT NULL CHECK (config_rev >= 1),
  body         TEXT    NOT NULL,
  updated_by   TEXT    NOT NULL,
  updated_at   INTEGER NOT NULL,
  PRIMARY KEY (resource, resource_key)
);

-- Append-only audit history: every accepted revision (effective or queued),
-- with the directional classification Core assigned and how it was applied.
CREATE TABLE config_revisions (
  resource     TEXT    NOT NULL CHECK (resource IN ('routing','policy','connections','identity-bindings')),
  resource_key TEXT    NOT NULL CHECK (resource_key <> ''),
  config_rev   INTEGER NOT NULL CHECK (config_rev >= 1),
  body         TEXT    NOT NULL,
  direction    TEXT    NOT NULL CHECK (direction IN ('tighten','lateral','loosen')),
  status       TEXT    NOT NULL CHECK (status IN ('effective','accepted_next_boundary')),
  principal_id TEXT    NOT NULL,
  reason       TEXT    NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  PRIMARY KEY (resource, resource_key, config_rev)
);

-- Accepted-but-not-yet-effective changes (lateral / loosen) waiting for the
-- next natural boundary. A row leaves this table when its revision is applied
-- to config_state; its config_revisions row is the permanent record.
CREATE TABLE config_pending (
  resource     TEXT    NOT NULL CHECK (resource IN ('routing','policy','connections','identity-bindings')),
  resource_key TEXT    NOT NULL CHECK (resource_key <> ''),
  config_rev   INTEGER NOT NULL CHECK (config_rev >= 1),
  body         TEXT    NOT NULL,
  direction    TEXT    NOT NULL CHECK (direction IN ('lateral','loosen')),
  principal_id TEXT    NOT NULL,
  created_at   INTEGER NOT NULL,
  PRIMARY KEY (resource, resource_key, config_rev),
  FOREIGN KEY (resource, resource_key, config_rev) REFERENCES config_revisions(resource, resource_key, config_rev)
);

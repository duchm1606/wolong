-- Wolong ledger, v1. Forward-only: never edit an applied migration; add 000N_*.sql.

CREATE TABLE connections (
  connection_id            TEXT PRIMARY KEY,
  connector_type           TEXT NOT NULL,   -- opaque metadata; Core never branches on it
  project_id               TEXT NOT NULL,
  external_tenant_id       TEXT NOT NULL,
  enabled                  INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  primary_decision_channel INTEGER NOT NULL DEFAULT 0 CHECK (primary_decision_channel IN (0,1)),
  mirror_decision_status   INTEGER NOT NULL DEFAULT 0 CHECK (mirror_decision_status IN (0,1)),
  created_at               INTEGER NOT NULL
);
CREATE TRIGGER connections_identity_immutable
BEFORE UPDATE OF connector_type, external_tenant_id, project_id ON connections
BEGIN SELECT RAISE(ABORT, 'connection identity (connectorType, externalTenantId, projectId) is immutable'); END;

CREATE TABLE principals (
  principal_id TEXT PRIMARY KEY,
  kind         TEXT NOT NULL CHECK (kind IN ('human','service')),
  display_name TEXT NOT NULL DEFAULT ''
);

-- tiers: comma-separated authority tiers the principal may rule on in the project.
CREATE TABLE principal_grants (
  principal_id TEXT NOT NULL REFERENCES principals(principal_id),
  project_id   TEXT NOT NULL,
  tiers        TEXT NOT NULL,
  PRIMARY KEY (principal_id, project_id)
);

CREATE TABLE identity_bindings (
  connector_type     TEXT NOT NULL,
  external_tenant_id TEXT NOT NULL,
  external_actor_id  TEXT NOT NULL,
  principal_id       TEXT NOT NULL REFERENCES principals(principal_id),
  bound_by           TEXT NOT NULL,
  created_at         INTEGER NOT NULL,
  PRIMARY KEY (connector_type, external_tenant_id, external_actor_id)
);

-- No row => nothing auto-starts (fail closed).
CREATE TABLE start_policies (
  project_id            TEXT PRIMARY KEY,
  autostart_kinds       TEXT NOT NULL,
  require_verified      INTEGER NOT NULL DEFAULT 1 CHECK (require_verified IN (0,1)),
  updated_by            TEXT NOT NULL,
  updated_at            INTEGER NOT NULL
);

-- Durable ingress ledger: dedup key for every inbound envelope.
CREATE TABLE ingress (
  connection_id  TEXT NOT NULL,
  source_event_id TEXT NOT NULL,
  envelope_type  TEXT NOT NULL,
  received_at    INTEGER NOT NULL,
  PRIMARY KEY (connection_id, source_event_id)
);

CREATE TABLE tasks (
  task_id             TEXT PRIMARY KEY,
  project_id          TEXT NOT NULL,
  origin_connection_id TEXT NOT NULL,
  ref_kind            TEXT NOT NULL,
  ref_id              TEXT NOT NULL,
  ref_url             TEXT NOT NULL DEFAULT '',
  title               TEXT NOT NULL DEFAULT '',
  status              TEXT NOT NULL CHECK (status IN ('active','parked_needs_decision','parked_blocked','parked_waiting','frozen_partition','done')),
  lifecycle_tier      TEXT NOT NULL CHECK (lifecycle_tier IN ('ACTIVE','PARKED','ARCHIVED','PURGED')),
  write_authority     INTEGER NOT NULL DEFAULT 0 CHECK (write_authority IN (0,1)),
  lease_epoch         INTEGER NOT NULL DEFAULT 0,
  created_at          INTEGER NOT NULL,
  updated_at          INTEGER NOT NULL
);

CREATE TABLE task_refs (
  project_id TEXT NOT NULL,
  ref_kind   TEXT NOT NULL,
  ref_id     TEXT NOT NULL,
  task_id    TEXT NOT NULL REFERENCES tasks(task_id),
  PRIMARY KEY (project_id, ref_kind, ref_id)
);

-- kind: 'signal' (may influence work) | 'observation' (echo / self-bot, never triggering).
CREATE TABLE task_evidence (
  evidence_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id         TEXT NOT NULL REFERENCES tasks(task_id),
  connection_id   TEXT NOT NULL,
  source_event_id TEXT NOT NULL,
  kind            TEXT NOT NULL CHECK (kind IN ('signal','observation')),
  signal_kind     TEXT NOT NULL,
  payload         TEXT NOT NULL,
  at              INTEGER NOT NULL
);

CREATE TABLE decisions (
  decision_id           TEXT PRIMARY KEY,
  task_id               TEXT NOT NULL REFERENCES tasks(task_id),
  project_id            TEXT NOT NULL,
  escalation_kind       TEXT NOT NULL CHECK (escalation_kind IN ('needs_decision','blocked')),
  authority_tier        TEXT NOT NULL CHECK (authority_tier IN ('routine','irreversible','policy_loosen')),
  purpose               TEXT NOT NULL DEFAULT 'generic' CHECK (purpose IN ('generic','start_gate')),
  status                TEXT NOT NULL CHECK (status IN ('open','closed')),
  revision              INTEGER NOT NULL,
  created_at            INTEGER NOT NULL,
  expires_at            INTEGER,
  closed_choice_id      TEXT,
  closed_principal_id   TEXT,
  closed_channel        TEXT,
  closed_at             INTEGER,
  closed_event_seq      INTEGER,
  supersedes_decision_id TEXT,
  superseded_by_decision_id TEXT
);
CREATE INDEX decisions_open ON decisions(status, project_id);

CREATE TABLE decision_revisions (
  decision_id      TEXT NOT NULL REFERENCES decisions(decision_id),
  revision         INTEGER NOT NULL,
  summary          TEXT NOT NULL,
  evidence         TEXT NOT NULL,   -- JSON []string
  choices          TEXT NOT NULL,   -- JSON []Choice
  default_choice_id TEXT NOT NULL DEFAULT '',
  cost_of_waiting  TEXT NOT NULL DEFAULT '',
  created_at       INTEGER NOT NULL,
  PRIMARY KEY (decision_id, revision)
);

-- Untrusted free text that did not close a decision.
CREATE TABLE amendments (
  amendment_id      TEXT PRIMARY KEY,
  decision_id       TEXT NOT NULL REFERENCES decisions(decision_id),
  decision_revision INTEGER NOT NULL,
  connection_id     TEXT NOT NULL,
  source_event_id   TEXT NOT NULL,
  external_actor_id TEXT NOT NULL,
  principal_id      TEXT,
  untrusted_text    TEXT NOT NULL,
  at                INTEGER NOT NULL
);

-- Transactional outbox: written in the same tx as the ledger transition.
CREATE TABLE outbox (
  delivery_key      TEXT PRIMARY KEY,
  connection_id     TEXT NOT NULL,
  intent_type       TEXT NOT NULL,
  delivery_role     TEXT NOT NULL,
  decision_id       TEXT,
  decision_revision INTEGER,
  payload           TEXT NOT NULL,
  created_at        INTEGER NOT NULL
);
CREATE INDEX outbox_decision ON outbox(decision_id, decision_revision);

CREATE TABLE delivery_receipts (
  receipt_id          INTEGER PRIMARY KEY AUTOINCREMENT,
  delivery_key        TEXT NOT NULL,
  connection_id       TEXT NOT NULL,
  status              TEXT NOT NULL CHECK (status IN ('delivered','retryable_error','permanent_error','delivery_uncertain')),
  external_message_id TEXT NOT NULL DEFAULT '',
  external_thread_id  TEXT NOT NULL DEFAULT '',
  attempted_at        INTEGER NOT NULL,
  error               TEXT,
  recorded_at         INTEGER NOT NULL
);
CREATE INDEX receipts_msg ON delivery_receipts(connection_id, external_message_id);
CREATE INDEX receipts_key ON delivery_receipts(connection_id, delivery_key);

-- Single append-only ledger of events and audit records. seq is the commit order.
CREATE TABLE events (
  seq            INTEGER PRIMARY KEY AUTOINCREMENT,
  at             INTEGER NOT NULL,
  task_id        TEXT,
  project_id     TEXT,
  kind           TEXT NOT NULL,
  summary        TEXT NOT NULL,
  principal_id   TEXT NOT NULL DEFAULT '',
  principal_kind TEXT NOT NULL DEFAULT '',
  surface        TEXT NOT NULL DEFAULT '',
  channel        TEXT NOT NULL DEFAULT '',
  outcome        TEXT NOT NULL CHECK (outcome IN ('ok','denied','conflict','info')),
  detail         TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX events_task ON events(task_id, seq);
CREATE TRIGGER events_no_update BEFORE UPDATE ON events BEGIN SELECT RAISE(ABORT, 'events are immutable'); END;
CREATE TRIGGER events_no_delete BEFORE DELETE ON events BEGIN SELECT RAISE(ABORT, 'events are immutable'); END;

CREATE TABLE alerts (
  alert_id   TEXT PRIMARY KEY,
  project_id TEXT,
  severity   TEXT NOT NULL CHECK (severity IN ('info','warn','critical')),
  kind       TEXT NOT NULL,
  subject_id TEXT NOT NULL,
  message    TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  UNIQUE (kind, subject_id)
);

CREATE TABLE hosts (
  host_id           TEXT PRIMARY KEY,
  label             TEXT NOT NULL,
  status            TEXT NOT NULL,
  last_heartbeat_at INTEGER NOT NULL,
  harnesses         TEXT NOT NULL,  -- JSON []string of driver ids
  quota_used        INTEGER NOT NULL DEFAULT 0,
  quota_limit       INTEGER NOT NULL DEFAULT 0,
  open_tasks_count  INTEGER NOT NULL DEFAULT 0,
  open_tasks_limit  INTEGER NOT NULL DEFAULT 0
);

-- Conversational pull surface; never creates tasks.
CREATE TABLE chat_turns (
  chat_turn_id     INTEGER PRIMARY KEY AUTOINCREMENT,
  connection_id    TEXT NOT NULL,
  source_event_id  TEXT NOT NULL,
  conversation_key TEXT NOT NULL,
  external_actor_id TEXT NOT NULL,
  untrusted_text   TEXT NOT NULL,
  at               INTEGER NOT NULL
);

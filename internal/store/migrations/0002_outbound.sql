-- Milestone 2: connector worker pool & outbound delivery loop. Forward-only.

-- Idempotent receipt persistence (runs first so the attempt_count backfill below counts distinct attempts): a connector re-posting the same attempt is a no-op.
DELETE FROM delivery_receipts WHERE receipt_id NOT IN (
  SELECT MIN(receipt_id) FROM delivery_receipts GROUP BY connection_id, delivery_key, status, attempted_at);
CREATE UNIQUE INDEX receipts_attempt ON delivery_receipts(connection_id, delivery_key, status, attempted_at);

-- Per-connection routing, rate limit and circuit-breaker configuration, plus
-- the breaker state the decoupled worker reports back. An empty target
-- channel means "fall back to external_tenant_id" (the Milestone 1 behavior).
ALTER TABLE connections ADD COLUMN target_channel_id       TEXT    NOT NULL DEFAULT '';
ALTER TABLE connections ADD COLUMN target_thread_id        TEXT    NOT NULL DEFAULT '';
ALTER TABLE connections ADD COLUMN rate_limit_rpm          INTEGER NOT NULL DEFAULT 60;
ALTER TABLE connections ADD COLUMN rate_burst              INTEGER NOT NULL DEFAULT 10;
ALTER TABLE connections ADD COLUMN cb_consecutive_failures INTEGER NOT NULL DEFAULT 5;
ALTER TABLE connections ADD COLUMN cb_cooldown_sec         INTEGER NOT NULL DEFAULT 120;
ALTER TABLE connections ADD COLUMN circuit_state           TEXT    NOT NULL DEFAULT 'closed' CHECK (circuit_state IN ('closed','open','half_open'));
ALTER TABLE connections ADD COLUMN circuit_changed_at      INTEGER NOT NULL DEFAULT 0;
ALTER TABLE connections ADD COLUMN consecutive_failures    INTEGER NOT NULL DEFAULT 0;

-- Outbox claim/retry state. claim_expires_at is the claim lease end: the
-- sweeper has no claimTTL argument, so the TTL each worker asked for is
-- stored with the claim. terminal=1 means no further attempt will be made
-- (delivered, permanent error, obsolete decision revision, superseded card).
ALTER TABLE outbox ADD COLUMN attempt_count     INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN claimed_at        INTEGER;
ALTER TABLE outbox ADD COLUMN claim_owner       TEXT    NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN claim_expires_at  INTEGER;
ALTER TABLE outbox ADD COLUMN next_attempt_at   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE outbox ADD COLUMN task_id           TEXT    NOT NULL DEFAULT '';
ALTER TABLE outbox ADD COLUMN terminal          INTEGER NOT NULL DEFAULT 0 CHECK (terminal IN (0,1));

-- Rows written by Milestone 1 predate these columns: derive them from the ledger.
UPDATE outbox SET task_id = COALESCE((SELECT d.task_id FROM decisions d WHERE d.decision_id = outbox.decision_id), '');
UPDATE outbox SET attempt_count = (SELECT COUNT(*) FROM delivery_receipts r WHERE r.delivery_key = outbox.delivery_key AND r.connection_id = outbox.connection_id);
UPDATE outbox SET terminal = 1 WHERE EXISTS (SELECT 1 FROM delivery_receipts r WHERE r.delivery_key = outbox.delivery_key AND r.connection_id = outbox.connection_id AND r.status IN ('delivered','permanent_error'));
CREATE INDEX outbox_claim ON outbox(connection_id, terminal, next_attempt_at);

-- Monotonic wb_<task>_status_<n> keys for canonical status-card writebacks.
ALTER TABLE tasks ADD COLUMN writeback_seq INTEGER NOT NULL DEFAULT 0;

-- Disabled-connection ingress denials are audited once per (connection, source event):
-- a connector retrying the same event must not append an unbounded run of denial rows,
-- yet the event stays processable once the connection is re-enabled (it is NOT in ingress).
CREATE TABLE ingress_denials (
  connection_id   TEXT NOT NULL,
  source_event_id TEXT NOT NULL,
  denied_at       INTEGER NOT NULL,
  PRIMARY KEY (connection_id, source_event_id)
);

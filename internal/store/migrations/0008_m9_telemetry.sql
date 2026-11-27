-- Milestone 9: seat usage telemetry. Forward-only.

-- ---- seat_usage -----------------------------------------------------------
-- What one seat run consumed, as the host that ran it reported it. APPEND-ONLY:
-- the triggers below refuse every UPDATE and DELETE, so a figure that was
-- recorded is the figure `wolong stats` sums, and a retried report can only be
-- recognised, never rewritten. dedup_key is the reporter's identity of one seat
-- run: a second report with the same key is a clean no-op in Core, so a runner
-- that retries after a lost answer can never double-count.
--
-- Unavailable usage is explicit, never zero. usage_source says which it is:
--   'reported'    the harness told us. The token counts are what it said (0 is a
--                 real zero); cost_usd is NULL when it gave tokens but no price.
--   'unavailable' the harness gave us nothing. The CHECK below makes every
--                 figure NULL/0 then, so a sum over rows cannot mistake "we do
--                 not know" for "it was free"; stats counts these rows apart.
-- cost_usd is nullable REAL for the same reason: NULL is "unknown", 0.0 is free.
--
-- host_id, project_id and task_id are what the report was attributed to when it
-- was accepted; role, driver_id and model are the seat's own description. None
-- of them grants anything: Core authorises the report before it writes the row.
CREATE TABLE seat_usage (
  usage_id           INTEGER PRIMARY KEY AUTOINCREMENT,
  dedup_key          TEXT    NOT NULL UNIQUE CHECK (length(dedup_key) > 0),
  task_id            TEXT    NOT NULL REFERENCES tasks(task_id),
  project_id         TEXT    NOT NULL,
  host_id            TEXT    NOT NULL REFERENCES hosts(host_id),
  seat_id            TEXT    NOT NULL,
  role               TEXT    NOT NULL DEFAULT '',
  driver_id          TEXT    NOT NULL DEFAULT '',
  model              TEXT    NOT NULL DEFAULT '',
  lease_epoch        INTEGER NOT NULL DEFAULT 0 CHECK (lease_epoch >= 0),
  input_tokens       INTEGER NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
  output_tokens      INTEGER NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
  cache_read_tokens  INTEGER NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
  cache_write_tokens INTEGER NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
  cost_usd           REAL    CHECK (cost_usd IS NULL OR cost_usd >= 0),
  usage_source       TEXT    NOT NULL CHECK (usage_source IN ('reported','unavailable')),
  duration_ms        INTEGER NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
  recorded_at        INTEGER NOT NULL,
  CHECK (usage_source = 'reported' OR (cost_usd IS NULL AND input_tokens = 0 AND output_tokens = 0 AND cache_read_tokens = 0 AND cache_write_tokens = 0))
);
CREATE INDEX seat_usage_task ON seat_usage(task_id);
CREATE INDEX seat_usage_project ON seat_usage(project_id, recorded_at);
CREATE INDEX seat_usage_host ON seat_usage(host_id, recorded_at);
CREATE TRIGGER seat_usage_no_update BEFORE UPDATE ON seat_usage BEGIN SELECT RAISE(ABORT, 'seat usage is append-only'); END;
CREATE TRIGGER seat_usage_no_delete BEFORE DELETE ON seat_usage BEGIN SELECT RAISE(ABORT, 'seat usage is append-only'); END;

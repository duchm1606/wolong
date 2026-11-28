-- Milestone 10: pilot-drift hardening. Forward-only, additive.

-- ---- task_facts: the builder's actual route --------------------------------
-- The route (driver, model, thinking) the builder seat that produced the fact's
-- commit actually ran on, as its runner observed it ('' when unknown: a fact
-- recorded before this migration, or a runner that does not say). A reviewer
-- dispatched after a restart is kept independent of THIS route instead of a guess
-- from whatever the routing table says now. It is a description, never authority.
ALTER TABLE task_facts ADD COLUMN builder_driver_id TEXT NOT NULL DEFAULT '';
ALTER TABLE task_facts ADD COLUMN builder_model     TEXT NOT NULL DEFAULT '';
ALTER TABLE task_facts ADD COLUMN builder_thinking  TEXT NOT NULL DEFAULT '';

-- ---- seat_dispatches: the seat's execution budget --------------------------
-- How long the dispatching host allows the seat to run, in milliseconds (0: the
-- dispatcher said nothing; the host that runs the seat then applies its own cap
-- alone). The host that runs the seat runs it to the minimum of this budget and
-- its own cap; the dispatching host waits this budget plus a grace for a verdict.
ALTER TABLE seat_dispatches ADD COLUMN seat_timeout_ms INTEGER NOT NULL DEFAULT 0 CHECK (seat_timeout_ms >= 0);

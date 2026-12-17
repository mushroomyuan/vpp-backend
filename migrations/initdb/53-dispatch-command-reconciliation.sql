\c dispatch

-- Dispatch command reconciliation: optimistic-concurrency token, acceptance
-- and execution-wait observations for the phase-2 timeout/reconcile semantics.
--
-- deadline_at is repurposed as "next time the scanner should reconcile this
-- command": after BeginDispatch it is sent_at + timeout_ms; after acceptance it
-- is advanced by the scanner (or set to now when the resolver should check
-- immediately). Existing rows keep their values and are reconciled once.
--
-- dispatching is a new status value (no CHECK constraint exists on status).

ALTER TABLE dispatch_tasks
    ADD COLUMN IF NOT EXISTS version BIGINT NOT NULL DEFAULT 1;

ALTER TABLE control_commands
    ADD COLUMN IF NOT EXISTS accepted_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS execution_wait_exceeded_at TIMESTAMPTZ;

-- The old partial index only covered status='sending'. The reconciler reads
-- both dispatching and sending commands, ordered by the due time.
DROP INDEX IF EXISTS idx_control_commands_timeout_scan;
CREATE INDEX IF NOT EXISTS idx_control_commands_reconcile
    ON control_commands (deadline_at)
    WHERE status IN ('dispatching', 'sending');

DROP INDEX IF EXISTS idx_control_commands_reconcile;
CREATE INDEX IF NOT EXISTS idx_control_commands_timeout_scan
    ON control_commands (deadline_at)
    WHERE status = 'sending';

ALTER TABLE control_commands
    DROP COLUMN IF EXISTS execution_wait_exceeded_at,
    DROP COLUMN IF EXISTS accepted_at;

ALTER TABLE dispatch_tasks
    DROP COLUMN IF EXISTS version;

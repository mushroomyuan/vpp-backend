DROP INDEX IF EXISTS idx_command_executions_due;
ALTER TABLE command_executions
    DROP CONSTRAINT IF EXISTS chk_command_executions_attempt_count,
    DROP COLUMN IF EXISTS last_error,
    DROP COLUMN IF EXISTS next_attempt_at,
    DROP COLUMN IF EXISTS lease_expires_at,
    DROP COLUMN IF EXISTS lease_token,
    DROP COLUMN IF EXISTS attempt_count,
    DROP COLUMN IF EXISTS target_value,
    DROP COLUMN IF EXISTS target_address,
    DROP COLUMN IF EXISTS execution_plan_version;

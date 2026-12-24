-- Durable execution plan and worker lease for gateway-owned command records.
--
-- execution_plan_version=0 marks records written before this migration. They
-- have no persisted delivery target and are deliberately not picked up by the
-- recovery worker; operators must reconcile those rows explicitly.
ALTER TABLE command_executions
    ADD COLUMN execution_plan_version SMALLINT NOT NULL DEFAULT 0,
    ADD COLUMN target_address          TEXT NOT NULL DEFAULT '',
    ADD COLUMN target_value            DOUBLE PRECISION NOT NULL DEFAULT 0,
    ADD COLUMN attempt_count           INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN lease_token             UUID NULL,
    ADD COLUMN lease_expires_at        TIMESTAMPTZ NULL,
    ADD COLUMN next_attempt_at         TIMESTAMPTZ NULL,
    ADD COLUMN last_error              TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT chk_command_executions_attempt_count CHECK (attempt_count >= 0);

CREATE INDEX IF NOT EXISTS idx_command_executions_due
    ON command_executions (next_attempt_at, command_id)
    WHERE execution_plan_version = 1
      AND status IN ('accepted', 'executing');

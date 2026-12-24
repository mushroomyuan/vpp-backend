CREATE TABLE IF NOT EXISTS command_event_outbox (
    id              UUID        PRIMARY KEY,
    command_id      VARCHAR(64) NOT NULL UNIQUE REFERENCES command_executions(command_id),
    tenant_id       VARCHAR(64) NOT NULL,
    event_type      TEXT        NOT NULL,
    payload         JSONB       NOT NULL,
    occurred_at     TIMESTAMPTZ NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending',
    attempts        INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT        NOT NULL DEFAULT '',
    claimed_at      TIMESTAMPTZ NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    published_at    TIMESTAMPTZ NULL,
    dropped_at      TIMESTAMPTZ NULL,
    CONSTRAINT chk_command_event_outbox_status
        CHECK (status IN ('pending', 'publishing', 'published', 'dropped')),
    CONSTRAINT chk_command_event_outbox_attempts CHECK (attempts >= 0)
);

CREATE INDEX IF NOT EXISTS idx_command_event_outbox_due
    ON command_event_outbox (next_attempt_at, id)
    WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_command_event_outbox_undelivered_created
    ON command_event_outbox (created_at)
    WHERE status IN ('pending', 'publishing');

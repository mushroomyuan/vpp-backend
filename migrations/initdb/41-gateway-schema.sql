-- Gateway service schema: device_mappings, command_executions and command event outbox.
-- Applied against the gateway database (see 40-gateway-db.sh).

\c gateway

CREATE TABLE IF NOT EXISTS device_mappings (
    id              VARCHAR(36)  PRIMARY KEY,
    tenant_id       VARCHAR(64)  NOT NULL,
    external_system VARCHAR(64)  NOT NULL,
    external_id     VARCHAR(128) NOT NULL,
    cu_code         VARCHAR(128) NOT NULL,
    status          VARCHAR(16)  NOT NULL DEFAULT 'active',
    resource_version BIGINT      NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    UNIQUE (tenant_id, external_system, external_id)
);

CREATE INDEX IF NOT EXISTS idx_device_mappings_cu
    ON device_mappings(tenant_id, cu_code);

CREATE INDEX IF NOT EXISTS idx_device_mappings_status
    ON device_mappings(tenant_id, status);

CREATE TABLE IF NOT EXISTS command_executions (
    command_id      VARCHAR(64)  PRIMARY KEY,
    tenant_id       VARCHAR(64)  NOT NULL,
    cu_code         VARCHAR(128) NOT NULL,
    point_key       VARCHAR(128) NOT NULL,
    request_hash    CHAR(64)     NOT NULL,
    external_system VARCHAR(64)  NOT NULL,
    external_id     VARCHAR(128) NOT NULL,
    status          VARCHAR(16)  NOT NULL,
    error_code      VARCHAR(64)  NOT NULL DEFAULT '',
    error_message   TEXT         NOT NULL DEFAULT '',
    accepted_at     TIMESTAMPTZ  NOT NULL,
    ack_at          TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ  NOT NULL,
    version         BIGINT       NOT NULL DEFAULT 1,
    execution_plan_version SMALLINT NOT NULL DEFAULT 0,
    target_address        TEXT NOT NULL DEFAULT '',
    target_value          DOUBLE PRECISION NOT NULL DEFAULT 0,
    attempt_count         INTEGER NOT NULL DEFAULT 0,
    lease_token           UUID NULL,
    lease_expires_at      TIMESTAMPTZ NULL,
    next_attempt_at       TIMESTAMPTZ NULL,
    last_error            TEXT NOT NULL DEFAULT '',
    CONSTRAINT chk_command_executions_attempt_count CHECK (attempt_count >= 0)
);

CREATE INDEX IF NOT EXISTS idx_command_executions_due
    ON command_executions (next_attempt_at, command_id)
    WHERE execution_plan_version = 1
      AND status IN ('accepted', 'executing');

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

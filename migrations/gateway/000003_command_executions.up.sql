-- Gateway-owned lifecycle of accepted control commands.
--
-- command_id is the idempotency claim (globally unique, assigned by dispatch):
-- only the caller that inserts the row may invoke the external EMS adapter.
-- status: accepted -> executing -> succeeded | failed.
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
    version         BIGINT       NOT NULL DEFAULT 1
);

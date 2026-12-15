-- Transactional outbox for resource lifecycle events (mirrors
-- migrations/resource/000005_event_outbox.up.sql +
-- migrations/resource/000008_outbox_dropped.up.sql for fresh docker initdb).
CREATE TABLE IF NOT EXISTS resource_event_outbox (
    id              UUID        PRIMARY KEY,
    tenant_id       TEXT        NOT NULL,
    event_type      TEXT        NOT NULL,
    resource_id     TEXT        NOT NULL DEFAULT '',
    payload         JSONB       NOT NULL,
    subject_version BIGINT      NOT NULL DEFAULT 0,
    status          TEXT        NOT NULL DEFAULT 'pending',
    attempts        INTEGER     NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_error      TEXT        NOT NULL DEFAULT '',
    claimed_at      TIMESTAMPTZ NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    published_at    TIMESTAMPTZ NULL,
    dropped_at      TIMESTAMPTZ NULL,
    CONSTRAINT chk_resource_event_outbox_status
        CHECK (status IN ('pending', 'publishing', 'published', 'dropped')),
    CONSTRAINT chk_resource_event_outbox_attempts CHECK (attempts >= 0)
);

-- Relay poll: due pending rows (and stale 'publishing' rows reclaimed by the
-- claimed_at predicate in ClaimOutboxBatch).
CREATE INDEX IF NOT EXISTS idx_resource_event_outbox_due
    ON resource_event_outbox (next_attempt_at, id)
    WHERE status = 'pending';

-- Backlog gauges (count(*) / min(created_at) over pending rows).
CREATE INDEX IF NOT EXISTS idx_resource_event_outbox_pending_created
    ON resource_event_outbox (created_at)
    WHERE status = 'pending';

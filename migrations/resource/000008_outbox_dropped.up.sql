-- The relay now publishes synchronously and requires broker acknowledgement, so
-- 'published' means delivered. Rows that can never be delivered (unmarshalable
-- payload, oversize record) get their own terminal state instead of being
-- retried forever (which would starve the backlog behind them) or recorded as
-- published (which would hide the loss).
ALTER TABLE resource_event_outbox
    DROP CONSTRAINT IF EXISTS chk_resource_event_outbox_status;

ALTER TABLE resource_event_outbox
    ADD CONSTRAINT chk_resource_event_outbox_status
    CHECK (status IN ('pending', 'publishing', 'published', 'dropped'));

ALTER TABLE resource_event_outbox
    ADD COLUMN IF NOT EXISTS dropped_at TIMESTAMPTZ NULL;

-- Backlog gauges: count(*) / min(created_at) over pending rows stays index-only,
-- so the relay's 30 s stats tick does not scan the table.
CREATE INDEX IF NOT EXISTS idx_resource_event_outbox_pending_created
    ON resource_event_outbox (created_at)
    WHERE status = 'pending';

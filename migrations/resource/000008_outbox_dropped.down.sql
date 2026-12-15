DROP INDEX IF EXISTS idx_resource_event_outbox_pending_created;

ALTER TABLE resource_event_outbox DROP COLUMN IF EXISTS dropped_at;

-- 'dropped' disappears with this migration: keep the rows but record them as
-- published so no history is lost.
UPDATE resource_event_outbox
SET    status = 'published', published_at = COALESCE(published_at, NOW())
WHERE  status = 'dropped';

ALTER TABLE resource_event_outbox
    DROP CONSTRAINT IF EXISTS chk_resource_event_outbox_status;

ALTER TABLE resource_event_outbox
    ADD CONSTRAINT chk_resource_event_outbox_status
    CHECK (status IN ('pending', 'publishing', 'published'));

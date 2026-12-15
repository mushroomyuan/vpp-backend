-- Events now carry the version of their subject (nodes.version / points.revision)
-- at publish time. Consumers use it to apply state changes idempotently and to
-- reject replays that are older than what they already applied.
--
-- 0 means "unknown": rows written before this migration, and events that only
-- invalidate a cache. Consumers treat 0 as "apply unconditionally".
ALTER TABLE resource_event_outbox
    ADD COLUMN IF NOT EXISTS subject_version BIGINT NOT NULL DEFAULT 0;

COMMENT ON COLUMN resource_event_outbox.subject_version IS
    'Monotonic version of the event subject (nodes.version / points.revision) at publish time; 0 = unknown.';

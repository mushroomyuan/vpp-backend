-- DeviceMapping remembers the resource version it was last reconciled with.
--
-- The Kafka consumer applies a disable transition only when the event's
-- subject_version is newer than this column, so a replayed or reordered event
-- cannot overwrite newer state. Events without a version (0, e.g. produced
-- before the field existed) still disable unconditionally.
ALTER TABLE device_mappings
    ADD COLUMN IF NOT EXISTS resource_version BIGINT NOT NULL DEFAULT 0;

ALTER TABLE points
    ADD COLUMN IF NOT EXISTS node_id UUID NULL,
    ADD CONSTRAINT fk_points_node FOREIGN KEY (node_id) REFERENCES nodes (id);

CREATE INDEX IF NOT EXISTS idx_points_node_id ON points (node_id);

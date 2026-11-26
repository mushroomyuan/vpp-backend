-- points.node_id is a vestige of the abandoned "point as tree node" design:
-- nothing ever wrote it (always NULL). Points are CU ↔ metric bindings and
-- live outside the nodes tree, so drop the dead column, its FK and index.
DROP INDEX IF EXISTS idx_points_node_id;

ALTER TABLE points
    DROP CONSTRAINT IF EXISTS fk_points_node,
    DROP COLUMN IF EXISTS node_id;

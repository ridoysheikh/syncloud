-- +goose Up
-- Nodes that stand in for the controller (Phase 30d). A standby holds a copy
-- of the database and every key; a witness only votes and holds nothing.
CREATE TABLE controllers (
    node_id  TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    role     TEXT NOT NULL CHECK (role IN ('standby', 'witness')),
    added_at INTEGER NOT NULL
);

-- +goose Down
DROP TABLE controllers;

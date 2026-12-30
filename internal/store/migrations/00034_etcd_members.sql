-- +goose Up
-- The platform etcd, Patroni's store: one row per member, pinned to its node.
CREATE TABLE etcd_members (
    id          TEXT PRIMARY KEY,
    ordinal     INTEGER NOT NULL UNIQUE,
    node_id     TEXT NOT NULL,
    state       TEXT NOT NULL DEFAULT 'pending',
    ip          TEXT NOT NULL DEFAULT '',
    error       TEXT NOT NULL DEFAULT '',
    spec_hash   TEXT NOT NULL DEFAULT '',
    cluster     TEXT NOT NULL DEFAULT '', -- initial-cluster it was started with
    new_cluster INTEGER NOT NULL DEFAULT 1, -- initial-cluster-state new (1) or existing (0)
    member_id   TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);

-- +goose Down
DROP TABLE etcd_members;

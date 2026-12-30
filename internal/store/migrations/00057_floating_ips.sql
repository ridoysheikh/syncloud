-- +goose Up
-- Addresses a person linked to a load balancer (Phase 30c). The provider
-- moves them; SynCloud keeps which server should hold each one.
CREATE TABLE floating_ips (
    id          TEXT PRIMARY KEY,
    provider_id TEXT NOT NULL REFERENCES cloud_providers(id) ON DELETE RESTRICT,
    address_id  TEXT NOT NULL,               -- what the provider calls it
    ip          TEXT NOT NULL,
    project     TEXT NOT NULL DEFAULT '',    -- whose load balancer; '' is the default
    configure   INTEGER NOT NULL DEFAULT 0,  -- the holder sets it on its interface
    holder      TEXT NOT NULL DEFAULT '',    -- node ID
    moved_at    INTEGER NOT NULL DEFAULT 0,
    created_at  INTEGER NOT NULL,
    UNIQUE (provider_id, address_id)
);

-- +goose Down
DROP TABLE floating_ips;

-- +goose Up
-- A provider's load balancers linked to ours (Phase 30c). Their targets are
-- kept equal to the healthy servers; what the provider last said is kept, so
-- a restart does not change what Traefik trusts.
CREATE TABLE cloud_balancers (
    id             TEXT PRIMARY KEY,
    provider_id    TEXT NOT NULL REFERENCES cloud_providers(id) ON DELETE RESTRICT,
    balancer_id    TEXT NOT NULL,               -- what the provider calls it
    project        TEXT NOT NULL DEFAULT '',    -- whose load balancer; '' is the default
    name           TEXT NOT NULL DEFAULT '',
    ips            TEXT NOT NULL DEFAULT '',    -- space separated
    sources        TEXT NOT NULL DEFAULT '',    -- space separated
    proxy_protocol INTEGER NOT NULL DEFAULT 0,
    forwards       INTEGER NOT NULL DEFAULT 0,
    note           TEXT NOT NULL DEFAULT '',
    created_at     INTEGER NOT NULL,
    UNIQUE (provider_id, balancer_id)
);

-- +goose Down
DROP TABLE cloud_balancers;

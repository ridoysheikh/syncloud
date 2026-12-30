-- +goose Up
-- Names that follow the load balancers (Phase 30c): their records are kept
-- equal to the addresses that are healthy. proxied NULL = leave as it is.
CREATE TABLE dns_followed_names (
    zone       TEXT NOT NULL REFERENCES dns_zones(name) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    project    TEXT NOT NULL DEFAULT '', -- whose load balancer ('' = the default)
    proxied    INTEGER,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (zone, name)
);

-- +goose Down
DROP TABLE dns_followed_names;

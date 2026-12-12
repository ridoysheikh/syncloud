-- +goose Up
-- What each tag in the built-in registry points to, so image watches need not
-- ask the registry (and its storage). Written from push notifications and
-- from every lookup SynCloud makes. digest is '' while unknown.
CREATE TABLE registry_tags (
    repository TEXT NOT NULL,
    tag        TEXT NOT NULL,
    digest     TEXT NOT NULL DEFAULT '',
    seen_at    INTEGER NOT NULL DEFAULT 0, -- unix ms: when digest was last learnt
    asked_at   INTEGER NOT NULL DEFAULT 0, -- unix ms: when the registry was last asked
    PRIMARY KEY (repository, tag)
);

-- +goose Down
DROP TABLE registry_tags;

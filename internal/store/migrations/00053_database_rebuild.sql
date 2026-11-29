-- +goose Up
-- A database rebuilt in place after the cluster was lost (Phase 29c): the
-- generation of its archive and the rebuild under way. Apart from the state
-- column, which several loops save from a copy they read earlier.
ALTER TABLE databases ADD COLUMN rebuild TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE databases DROP COLUMN rebuild;

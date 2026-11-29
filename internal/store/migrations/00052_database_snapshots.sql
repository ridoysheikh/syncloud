-- +goose Up
-- What a Valkey database's snapshots and its restore from one have done
-- (Phase 29b). Apart from the state column, which several loops save from a
-- copy they read earlier: that must not undo a finished restore.
ALTER TABLE databases ADD COLUMN snapshots TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE databases DROP COLUMN snapshots;

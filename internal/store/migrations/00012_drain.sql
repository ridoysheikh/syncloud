-- +goose Up

-- A draining node gets no new tasks; its tasks move, replacements first.
ALTER TABLE nodes ADD COLUMN draining INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE nodes DROP COLUMN draining;

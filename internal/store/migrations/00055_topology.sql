-- +goose Up
-- Where servers are (Phase 30b). '' means not set by hand: the node pool's
-- label or the provider's metadata then applies. A project's home region is
-- where its services run unless a service says otherwise ('' = anywhere).
ALTER TABLE nodes ADD COLUMN region TEXT NOT NULL DEFAULT '';
ALTER TABLE nodes ADD COLUMN zone TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN home_region TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE projects DROP COLUMN home_region;
ALTER TABLE nodes DROP COLUMN zone;
ALTER TABLE nodes DROP COLUMN region;

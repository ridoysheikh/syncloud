-- +goose Up
-- Nodes serving a project's public traffic (empty = shared ones). ingress_move
-- holds the previous ingress while DNS moves.
ALTER TABLE projects ADD COLUMN ingress_nodes TEXT NOT NULL DEFAULT '[]';
ALTER TABLE projects ADD COLUMN ingress_move TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE projects DROP COLUMN ingress_move;
ALTER TABLE projects DROP COLUMN ingress_nodes;

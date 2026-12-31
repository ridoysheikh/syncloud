-- +goose Up
ALTER TABLE users ADD COLUMN mfa_step INTEGER NOT NULL DEFAULT 0; -- last TOTP step accepted

-- Keyed by email, known or not, so a lock does not show which accounts exist.
CREATE TABLE login_failures (
    email        TEXT PRIMARY KEY COLLATE NOCASE,
    failures     INTEGER NOT NULL,
    last_at      INTEGER NOT NULL,
    locked_until INTEGER NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE login_failures;
ALTER TABLE users DROP COLUMN mfa_step;

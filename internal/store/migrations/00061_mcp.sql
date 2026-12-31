-- +goose Up
-- AI agents connected over MCP, and the changes they ask their person for.
CREATE TABLE mcp_clients (              -- registered by themselves (RFC 7591)
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    redirect_uris TEXT NOT NULL,
    created_at    INTEGER NOT NULL
);

CREATE TABLE mcp_codes (
    code_hash    TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_id    TEXT NOT NULL,
    client_name  TEXT NOT NULL,
    redirect_uri TEXT NOT NULL,
    challenge    TEXT NOT NULL,
    projects     TEXT NOT NULL,
    logs         INTEGER NOT NULL,
    mfa          INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL
);

CREATE TABLE mcp_connections (
    id             TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_id      TEXT NOT NULL,
    client_name    TEXT NOT NULL,
    projects       TEXT NOT NULL,
    logs           INTEGER NOT NULL,
    mfa            INTEGER NOT NULL,
    access_hash    TEXT NOT NULL UNIQUE,
    access_expires INTEGER NOT NULL,
    refresh_hash   TEXT NOT NULL UNIQUE,
    used_refresh   TEXT NOT NULL DEFAULT '', -- the one just replaced
    created_at     INTEGER NOT NULL,
    last_used_at   INTEGER NOT NULL,
    last_ip        TEXT NOT NULL DEFAULT '',
    window_until   INTEGER NOT NULL DEFAULT 0, -- changes run unasked until then
    window_ip      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX mcp_connections_user ON mcp_connections(user_id);

CREATE TABLE mcp_requests (
    id            TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL REFERENCES mcp_connections(id) ON DELETE CASCADE,
    user_id       TEXT NOT NULL,
    op            TEXT NOT NULL,
    method        TEXT NOT NULL,
    path          TEXT NOT NULL,
    query         TEXT NOT NULL,
    body_enc      BLOB,
    merge         INTEGER NOT NULL,
    confirm       INTEGER NOT NULL,
    summary       TEXT NOT NULL,
    status        TEXT NOT NULL,
    ip            TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    http_status   INTEGER NOT NULL DEFAULT 0,
    result_enc    BLOB
);
CREATE INDEX mcp_requests_connection ON mcp_requests(connection_id, created_at);

-- +goose Down
DROP TABLE mcp_requests;
DROP TABLE mcp_connections;
DROP TABLE mcp_codes;
DROP TABLE mcp_clients;

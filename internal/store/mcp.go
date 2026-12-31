package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// MCPIdle is how long a connection stays without being used.
const MCPIdle = 30 * 24 * time.Hour

// MCPConsent is what a person allowed an agent's client.
type MCPConsent struct {
	UserID     string
	ClientID   string
	ClientName string
	Projects   []string // empty: everything the person can
	Logs       bool
	MFA        bool // consented from a session signed in with MFA
}

// MCPCode is a one-time authorization code.
type MCPCode struct {
	MCPConsent
	Hash        string
	RedirectURI string
	Challenge   string // PKCE S256
	ExpiresAt   time.Time
}

// MCPConnection is one connected agent.
type MCPConnection struct {
	MCPConsent
	ID            string
	AccessHash    string
	AccessExpires time.Time
	RefreshHash   string
	CreatedAt     time.Time
	LastUsedAt    time.Time
	LastIP        string
	WindowUntil   time.Time
	WindowIP      string
}

// MCPRequest is a change an agent asked for.
type MCPRequest struct {
	ID, ConnectionID, UserID string
	Op, Method, Path, Query  string
	Body                     []byte // sealed
	Merge, Confirm           bool
	Summary, Status, IP      string
	CreatedAt, ExpiresAt     time.Time
	HTTPStatus               int
	Result                   []byte // sealed
}

// MCPClient is a client that registered itself.
type MCPClient struct {
	ID, Name     string
	RedirectURIs []string
}

func (s *Store) CreateMCPClient(ctx context.Context, c MCPClient, now time.Time) error {
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return err
	}
	// Anyone may register: drop the ones nobody connected with.
	if _, err := s.W.ExecContext(ctx, `DELETE FROM mcp_clients WHERE created_at < ? AND id NOT IN (SELECT client_id FROM mcp_connections)`,
		now.Add(-24*time.Hour).Unix()); err != nil {
		return err
	}
	_, err = s.W.ExecContext(ctx, `INSERT INTO mcp_clients (id, name, redirect_uris, created_at) VALUES (?, ?, ?, ?)`,
		c.ID, c.Name, string(uris), now.Unix())
	return err
}

func (s *Store) MCPClient(ctx context.Context, id string) (MCPClient, error) {
	c := MCPClient{ID: id}
	var uris string
	err := s.R.QueryRowContext(ctx, `SELECT name, redirect_uris FROM mcp_clients WHERE id = ?`, id).Scan(&c.Name, &uris)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	} else if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(uris), &c.RedirectURIs)
}

func (s *Store) CreateMCPCode(ctx context.Context, c MCPCode, now time.Time) error {
	if _, err := s.W.ExecContext(ctx, `DELETE FROM mcp_codes WHERE expires_at <= ?`, now.Unix()); err != nil {
		return err
	}
	projects, err := json.Marshal(c.Projects)
	if err != nil {
		return err
	}
	_, err = s.W.ExecContext(ctx, `INSERT INTO mcp_codes (code_hash, user_id, client_id, client_name, redirect_uri, challenge, projects, logs, mfa, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.Hash, c.UserID, c.ClientID, c.ClientName, c.RedirectURI, c.Challenge, string(projects),
		c.Logs, c.MFA, c.ExpiresAt.Unix())
	return err
}

// TakeMCPCode returns a live code and deletes it: a code works once.
func (s *Store) TakeMCPCode(ctx context.Context, hash string, now time.Time) (MCPCode, error) {
	c := MCPCode{Hash: hash}
	var projects string
	var expires int64
	err := s.W.QueryRowContext(ctx, `DELETE FROM mcp_codes WHERE code_hash = ?
		RETURNING user_id, client_id, client_name, redirect_uri, challenge, projects, logs, mfa, expires_at`, hash).
		Scan(&c.UserID, &c.ClientID, &c.ClientName, &c.RedirectURI, &c.Challenge, &projects, &c.Logs, &c.MFA, &expires)
	if errors.Is(err, sql.ErrNoRows) || err == nil && expires <= now.Unix() {
		return c, ErrNotFound
	} else if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(projects), &c.Projects)
}

const mcpConnCols = `SELECT id, user_id, client_id, client_name, projects, logs, mfa, access_hash, access_expires, refresh_hash,
	created_at, last_used_at, last_ip, window_until, window_ip FROM mcp_connections`

func scanMCPConn(r scanner) (MCPConnection, error) {
	var c MCPConnection
	var projects string
	var access, created, used, window int64
	err := r.Scan(&c.ID, &c.UserID, &c.ClientID, &c.ClientName, &projects, &c.Logs, &c.MFA, &c.AccessHash, &access, &c.RefreshHash,
		&created, &used, &c.LastIP, &window, &c.WindowIP)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	} else if err != nil {
		return c, err
	}
	c.AccessExpires, c.CreatedAt, c.LastUsedAt = time.Unix(access, 0).UTC(), time.Unix(created, 0).UTC(), time.Unix(used, 0).UTC()
	if window > 0 {
		c.WindowUntil = time.Unix(window, 0).UTC()
	}
	return c, json.Unmarshal([]byte(projects), &c.Projects)
}

func (s *Store) CreateMCPConnection(ctx context.Context, c MCPConnection) error {
	projects, err := json.Marshal(c.Projects)
	if err != nil {
		return err
	}
	_, err = s.W.ExecContext(ctx, `INSERT INTO mcp_connections (id, user_id, client_id, client_name, projects, logs, mfa, access_hash,
		access_expires, refresh_hash, created_at, last_used_at, last_ip) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.UserID, c.ClientID, c.ClientName, string(projects), c.Logs, c.MFA, c.AccessHash, c.AccessExpires.Unix(), c.RefreshHash,
		c.CreatedAt.Unix(), c.LastUsedAt.Unix(), c.LastIP)
	return err
}

func (s *Store) MCPConnection(ctx context.Context, id string) (MCPConnection, error) {
	return scanMCPConn(s.R.QueryRowContext(ctx, mcpConnCols+` WHERE id = ?`, id))
}

// MCPConnectionByAccess finds the connection of a live access token.
func (s *Store) MCPConnectionByAccess(ctx context.Context, hash string, now time.Time) (MCPConnection, error) {
	return scanMCPConn(s.R.QueryRowContext(ctx, mcpConnCols+` WHERE access_hash = ? AND access_expires > ?`, hash, now.Unix()))
}

// MCPConnectionByRefresh finds the connection a refresh token belongs to.
// reused says the token was already replaced: someone else holds a copy.
func (s *Store) MCPConnectionByRefresh(ctx context.Context, hash string, now time.Time) (c MCPConnection, reused bool, err error) {
	c, err = scanMCPConn(s.R.QueryRowContext(ctx, mcpConnCols+` WHERE refresh_hash = ? AND last_used_at > ?`, hash, now.Add(-MCPIdle).Unix()))
	if errors.Is(err, ErrNotFound) {
		c, err = scanMCPConn(s.R.QueryRowContext(ctx, mcpConnCols+` WHERE used_refresh = ?`, hash))
		reused = err == nil
	}
	return c, reused, err
}

// RotateMCPTokens replaces both tokens; false if the refresh token was
// replaced meanwhile.
func (s *Store) RotateMCPTokens(ctx context.Context, id, oldRefresh, access, refresh string, accessExpires, now time.Time, ip string) (bool, error) {
	res, err := s.W.ExecContext(ctx, `UPDATE mcp_connections SET access_hash = ?, access_expires = ?, refresh_hash = ?, used_refresh = ?,
		last_used_at = ?, last_ip = ? WHERE id = ? AND refresh_hash = ?`, access, accessExpires.Unix(), refresh, oldRefresh, now.Unix(), ip, id, oldRefresh)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) TouchMCPConnection(ctx context.Context, id, ip string, at time.Time) error {
	_, err := s.W.ExecContext(ctx, `UPDATE mcp_connections SET last_used_at = ?, last_ip = ? WHERE id = ?`, at.Unix(), ip, id)
	return err
}

// ListMCPConnections lists a user's connections, newest first.
func (s *Store) ListMCPConnections(ctx context.Context, userID string, now time.Time) ([]MCPConnection, error) {
	rows, err := s.R.QueryContext(ctx, mcpConnCols+` WHERE user_id = ? AND last_used_at > ? ORDER BY created_at DESC`,
		userID, now.Add(-MCPIdle).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPConnection{}
	for rows.Next() {
		c, err := scanMCPConn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteMCPConnection(ctx context.Context, id string) error {
	_, err := s.W.ExecContext(ctx, `DELETE FROM mcp_connections WHERE id = ?`, id)
	return err
}

// SetMCPWindow opens (or, with a zero time, closes) a connection's window.
func (s *Store) SetMCPWindow(ctx context.Context, id, ip string, until time.Time) error {
	var u int64
	if !until.IsZero() {
		u = until.Unix()
	}
	_, err := s.W.ExecContext(ctx, `UPDATE mcp_connections SET window_until = ?, window_ip = ? WHERE id = ?`, u, ip, id)
	return err
}

const mcpReqCols = `SELECT id, connection_id, user_id, op, method, path, query, body_enc, merge, confirm, summary, status, ip,
	created_at, expires_at, http_status, result_enc FROM mcp_requests`

func scanMCPRequest(r scanner) (MCPRequest, error) {
	var q MCPRequest
	var created, expires int64
	err := r.Scan(&q.ID, &q.ConnectionID, &q.UserID, &q.Op, &q.Method, &q.Path, &q.Query, &q.Body, &q.Merge, &q.Confirm, &q.Summary,
		&q.Status, &q.IP, &created, &expires, &q.HTTPStatus, &q.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return q, ErrNotFound
	}
	q.CreatedAt, q.ExpiresAt = time.Unix(created, 0).UTC(), time.Unix(expires, 0).UTC()
	return q, err
}

func (s *Store) CreateMCPRequest(ctx context.Context, q MCPRequest) error {
	// Answers can hold new secrets, so they are not kept for long.
	if _, err := s.W.ExecContext(ctx, `DELETE FROM mcp_requests WHERE created_at < ?`, q.CreatedAt.Add(-24*time.Hour).Unix()); err != nil {
		return err
	}
	_, err := s.W.ExecContext(ctx, `INSERT INTO mcp_requests (id, connection_id, user_id, op, method, path, query, body_enc, merge, confirm,
		summary, status, ip, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.ID, q.ConnectionID, q.UserID, q.Op, q.Method, q.Path, q.Query, q.Body, q.Merge, q.Confirm, q.Summary, q.Status, q.IP,
		q.CreatedAt.Unix(), q.ExpiresAt.Unix())
	return err
}

func (s *Store) MCPRequest(ctx context.Context, id string) (MCPRequest, error) {
	return scanMCPRequest(s.R.QueryRowContext(ctx, mcpReqCols+` WHERE id = ?`, id))
}

// CountPendingMCPRequests counts a connection's undecided requests.
func (s *Store) CountPendingMCPRequests(ctx context.Context, connectionID, status string, now time.Time) (int, error) {
	var n int
	err := s.R.QueryRowContext(ctx, `SELECT count(*) FROM mcp_requests WHERE connection_id = ? AND status = ? AND expires_at > ?`,
		connectionID, status, now.Unix()).Scan(&n)
	return n, err
}

// ListMCPRequests lists a user's requests, newest first.
func (s *Store) ListMCPRequests(ctx context.Context, userID string, limit int) ([]MCPRequest, error) {
	rows, err := s.R.QueryContext(ctx, mcpReqCols+` WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MCPRequest{}
	for rows.Next() {
		q, err := scanMCPRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// DecideMCPRequest moves a live request from one status to another; false if
// it was not in that status, so it can only be decided once.
func (s *Store) DecideMCPRequest(ctx context.Context, id, from, to string, now time.Time) (bool, error) {
	res, err := s.W.ExecContext(ctx, `UPDATE mcp_requests SET status = ? WHERE id = ? AND status = ? AND expires_at > ?`, to, id, from, now.Unix())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) FinishMCPRequest(ctx context.Context, id, status string, httpStatus int, result []byte) error {
	_, err := s.W.ExecContext(ctx, `UPDATE mcp_requests SET status = ?, http_status = ?, result_enc = ? WHERE id = ?`, status, httpStatus, result, id)
	return err
}

package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Node statuses (§5.6).
const (
	NodePending  = "pending" // joined, never connected
	NodeReady    = "ready"
	NodeSuspect  = "suspect"   // no heartbeat for 20s
	NodeNotReady = "not_ready" // no heartbeat for 60s
)

type Node struct {
	ID         string
	Name       string
	Status     string
	Info       string // JSON
	CertSerial string
	CreatedAt  time.Time
	StatusAt   time.Time
	LastSeenAt *time.Time
	// Schedulable allows new tasks on the node.
	Schedulable bool
	// Draining moves the node's tasks elsewhere.
	Draining bool
	// PoolID is the node pool ("" for none: the default pool).
	PoolID string
	// ScaleInProtected keeps the cluster autoscaler from removing the node.
	ScaleInProtected bool
	// Region and Zone were set by hand ("" = not set, see package topology).
	Region, Zone string
}

type JoinToken struct {
	ID          string
	TokenHash   string
	Description string
	CreatedBy   string
	CreatedAt   time.Time
	ExpiresAt   time.Time
	SingleUse   bool
	Uses        int
	// PoolID puts nodes joining with the token in a pool; NodeName forces
	// their name (servers created by a pool).
	PoolID   string
	NodeName string
}

var ErrNameTaken = errors.New("name already taken")

func (s *Store) CreateJoinToken(ctx context.Context, t JoinToken) error {
	var by any
	if t.CreatedBy != "" {
		by = t.CreatedBy
	}
	_, err := s.W.ExecContext(ctx,
		`INSERT INTO join_tokens (id, token_hash, description, created_by, created_at, expires_at, single_use, pool_id, node_name) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.TokenHash, t.Description, by, t.CreatedAt.Unix(), t.ExpiresAt.Unix(), t.SingleUse, nullStr(t.PoolID), t.NodeName)
	return err
}

func (s *Store) ListJoinTokens(ctx context.Context, now time.Time) ([]JoinToken, error) {
	rows, err := s.R.QueryContext(ctx,
		`SELECT id, token_hash, description, coalesce(created_by, ''), created_at, expires_at, single_use, uses
		 FROM join_tokens WHERE expires_at > ? AND NOT (single_use AND uses > 0) ORDER BY created_at`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JoinToken
	for rows.Next() {
		var t JoinToken
		var created, expires int64
		if err := rows.Scan(&t.ID, &t.TokenHash, &t.Description, &t.CreatedBy, &created, &expires, &t.SingleUse, &t.Uses); err != nil {
			return nil, err
		}
		t.CreatedAt, t.ExpiresAt = time.Unix(created, 0), time.Unix(expires, 0)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteExpiredJoinTokens removes tokens that can no longer be used.
func (s *Store) DeleteExpiredJoinTokens(ctx context.Context, now time.Time) error {
	_, err := s.W.ExecContext(ctx, `DELETE FROM join_tokens WHERE expires_at <= ? OR (single_use AND uses > 0)`, now.Unix())
	return err
}

func (s *Store) DeleteJoinToken(ctx context.Context, id string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM join_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// JoinNode consumes a join token and creates the node in one transaction.
// It returns ErrNotFound if the token is unknown, expired or used up, and
// ErrNameTaken if the node name exists.
func (s *Store) JoinNode(ctx context.Context, tokenHash string, n Node, now time.Time) error {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var poolID sql.NullString
	var forced string
	err = tx.QueryRowContext(ctx, `SELECT pool_id, node_name FROM join_tokens WHERE token_hash = ? AND expires_at > ? AND NOT (single_use AND uses > 0)`,
		tokenHash, now.Unix()).Scan(&poolID, &forced)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if forced != "" && forced != n.Name {
		return ErrNameTaken
	}
	if _, err := tx.ExecContext(ctx, `UPDATE join_tokens SET uses = uses + 1 WHERE token_hash = ?`, tokenHash); err != nil {
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM nodes WHERE name = ?`, n.Name).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 && forced == n.Name {
		// A token bound to an existing node re-joins it (a reinstalled or
		// restored host): same ID, pool and tasks, new certificate.
		if _, err := tx.ExecContext(ctx, `UPDATE nodes SET cert_serial = ?, prev_cert_serial = '', status = ?, status_at = ? WHERE id = ? AND name = ?`,
			n.CertSerial, NodePending, now.Unix(), n.ID, n.Name); err != nil {
			return err
		}
		return tx.Commit()
	}
	if exists > 0 {
		return ErrNameTaken
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable, pool_id) VALUES (?, ?, ?, '{}', ?, ?, ?, ?, ?)`,
		n.ID, n.Name, NodePending, n.CertSerial, n.CreatedAt.Unix(), n.CreatedAt.Unix(), n.Schedulable, poolID); err != nil {
		return err
	}
	return tx.Commit()
}

// RejoinTarget is the existing node a join token re-joins, if any: the token
// is bound to a node name that exists.
func (s *Store) RejoinTarget(ctx context.Context, tokenHash string, now time.Time) (Node, bool, error) {
	var name string
	err := s.R.QueryRowContext(ctx, `SELECT node_name FROM join_tokens WHERE token_hash = ? AND expires_at > ? AND NOT (single_use AND uses > 0)`,
		tokenHash, now.Unix()).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) || name == "" {
		return Node{}, false, nil
	} else if err != nil {
		return Node{}, false, err
	}
	n, err := s.NodeByName(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return Node{}, false, nil
	}
	return n, err == nil, err
}

func (s *Store) NodeByID(ctx context.Context, id string) (Node, error) {
	n, err := scanNode(s.R.QueryRowContext(ctx, nodeCols+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	return n, err
}

func (s *Store) NodeByName(ctx context.Context, name string) (Node, error) {
	n, err := scanNode(s.R.QueryRowContext(ctx, nodeCols+` WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return n, ErrNotFound
	}
	return n, err
}

func (s *Store) ListNodes(ctx context.Context) ([]Node, error) {
	rows, err := s.R.QueryContext(ctx, nodeCols+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// UpdateNodeInfo stores the NodeInfo from an agent's Hello.
func (s *Store) UpdateNodeInfo(ctx context.Context, id, info string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE nodes SET info = ? WHERE id = ?`, info, id)
	return err
}

// SetNodePlace records where a node is, as set by hand ("" clears).
func (s *Store) SetNodePlace(ctx context.Context, id, region, zone string) error {
	return s.execOne(ctx, `UPDATE nodes SET region = ?, zone = ? WHERE id = ?`, region, zone, id)
}

// SetNodeStatus records a status transition.
func (s *Store) SetNodeStatus(ctx context.Context, id, status string, at, lastSeen time.Time) error {
	_, err := s.W.ExecContext(ctx, `UPDATE nodes SET status = ?, status_at = ?, last_seen_at = ? WHERE id = ?`,
		status, at.Unix(), lastSeen.Unix(), id)
	return err
}

func (s *Store) DeleteNode(ctx context.Context, id string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

const nodeCols = `SELECT id, name, status, info, cert_serial, created_at, status_at, last_seen_at, schedulable, draining, coalesce(pool_id, ''), scale_in_protected, region, zone FROM nodes`

func scanNode(r scanner) (Node, error) {
	var n Node
	var created, statusAt int64
	var seen sql.NullInt64
	err := r.Scan(&n.ID, &n.Name, &n.Status, &n.Info, &n.CertSerial, &created, &statusAt, &seen, &n.Schedulable, &n.Draining, &n.PoolID, &n.ScaleInProtected, &n.Region, &n.Zone)
	n.CreatedAt, n.StatusAt, n.LastSeenAt = time.Unix(created, 0), time.Unix(statusAt, 0), nullTime(seen)
	return n, err
}

// RotateNodeCert records a renewed certificate; the current serial becomes
// the previous one and stays valid until the node connects with the new one.
func (s *Store) RotateNodeCert(ctx context.Context, id, newSerial string) error {
	res, err := s.W.ExecContext(ctx, `UPDATE nodes SET prev_cert_serial = cert_serial, cert_serial = ? WHERE id = ?`, newSerial, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// NodeCertSerials returns the accepted serials (current, previous).
func (s *Store) NodeCertSerials(ctx context.Context, id string) (cur, prev string, err error) {
	err = s.R.QueryRowContext(ctx, `SELECT cert_serial, prev_cert_serial FROM nodes WHERE id = ?`, id).Scan(&cur, &prev)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// ConfirmNodeCert drops the previous serial once the node uses the current one.
func (s *Store) ConfirmNodeCert(ctx context.Context, id string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE nodes SET prev_cert_serial = '' WHERE id = ? AND prev_cert_serial != ''`, id)
	return err
}

// SetNodePool moves a node into a pool ("" for none).
func (s *Store) SetNodePool(ctx context.Context, id, poolID string, protected bool) error {
	res, err := s.W.ExecContext(ctx, `UPDATE nodes SET pool_id = ?, scale_in_protected = ? WHERE id = ?`, nullStr(poolID), protected, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

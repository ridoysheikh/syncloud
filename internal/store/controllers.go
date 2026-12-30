package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"
)

// Roles of a node that stands in for the controller.
const (
	ControllerStandby = "standby" // holds a copy of everything
	ControllerWitness = "witness" // only votes
)

type Controller struct {
	NodeID, Role string
	AddedAt      time.Time
}

func (s *Store) SetController(ctx context.Context, nodeID, role string, now time.Time) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO controllers (node_id, role, added_at) VALUES (?, ?, ?)
		ON CONFLICT (node_id) DO UPDATE SET role = excluded.role`, nodeID, role, now.Unix())
	return err
}

func (s *Store) RemoveController(ctx context.Context, nodeID string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM controllers WHERE node_id = ?`, nodeID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ControllerRole is "" for a node that is neither standby nor witness.
func (s *Store) ControllerRole(ctx context.Context, nodeID string) (string, error) {
	var role string
	err := s.R.QueryRowContext(ctx, `SELECT role FROM controllers WHERE node_id = ?`, nodeID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

func (s *Store) ListControllers(ctx context.Context) ([]Controller, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT node_id, role, added_at FROM controllers ORDER BY added_at, node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Controller
	for rows.Next() {
		var c Controller
		var added int64
		if err := rows.Scan(&c.NodeID, &c.Role, &added); err != nil {
			return nil, err
		}
		c.AddedAt = time.Unix(added, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}

// epochSetting is the newest epoch a leader of this cluster had. It is set
// only once a cluster has had standby controllers.
const epochSetting = "ha.epoch"

// Epoch is the cluster's epoch (0: it never had standbys).
func (s *Store) Epoch(ctx context.Context) (uint64, error) {
	v, ok, err := s.GetSetting(ctx, epochSetting)
	if err != nil || !ok {
		return 0, err
	}
	return strconv.ParseUint(v, 10, 64)
}

// SetEpoch records a leader's epoch.
func (s *Store) SetEpoch(ctx context.Context, epoch uint64) error {
	return s.SetSetting(ctx, epochSetting, strconv.FormatUint(epoch, 10))
}

// ResetControllers is for a cluster restored or moved to another server: the
// standbys of the old one are not its standbys, and its epoch must be newer
// than any its agents have seen (epochs grow with the clock).
func (s *Store) ResetControllers(ctx context.Context, now time.Time) error {
	if _, err := s.W.ExecContext(ctx, `DELETE FROM controllers`); err != nil {
		return err
	}
	old, err := s.Epoch(ctx)
	if err != nil {
		return err
	}
	// Even from 0: the backup may be older than the epoch the agents know.
	return s.SetEpoch(ctx, max(old+1, uint64(now.UnixMilli())))
}

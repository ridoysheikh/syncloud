package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type AuditEvent struct {
	At        time.Time
	ActorID   string // empty for unauthenticated actions (e.g. failed login)
	Action    string // e.g. "auth:Login", "setup:CreateRoot"
	Resource  string // e.g. "srn:syncloud:user/<id>"
	IP        string
	UserAgent string
	Detail    map[string]any
}

// LastChange is the id of the newest audit event that changed something:
// reads and sign-ins do not count (0: none).
func (s *Store) LastChange(ctx context.Context) (int64, error) {
	var id int64
	err := s.R.QueryRowContext(ctx, `SELECT id FROM audit_events WHERE action NOT LIKE 'auth:%'
		AND action NOT LIKE '%:Get%' AND action NOT LIKE '%:List%' AND action NOT LIKE '%:Describe%'
		ORDER BY id DESC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Store) WriteAudit(ctx context.Context, e AuditEvent) error {
	detail := []byte("{}")
	if len(e.Detail) > 0 {
		var err error
		if detail, err = json.Marshal(e.Detail); err != nil {
			return err
		}
	}
	var actor any
	if e.ActorID != "" {
		actor = e.ActorID
	}
	_, err := s.W.ExecContext(ctx,
		`INSERT INTO audit_events (at, actor_id, action, resource, ip, user_agent, detail) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		e.At.UnixMilli(), actor, e.Action, e.Resource, e.IP, e.UserAgent, string(detail))
	return err
}

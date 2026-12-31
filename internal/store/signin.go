package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	// MaxSignInFailures wrong passwords or codes lock an email for SignInLock.
	MaxSignInFailures = 5
	SignInLock        = 15 * time.Minute
)

// TakeSignInAttempt counts an attempt before it is checked, so parallel
// guesses cannot pass the limit. Call ClearSignInFailures on success. A
// non-zero result means the email is locked until then: check nothing.
func (s *Store) TakeSignInAttempt(ctx context.Context, email string, now time.Time) (time.Time, error) {
	tx, err := s.W.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	stale := now.Add(-SignInLock).Unix()
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_failures WHERE last_at <= ? AND locked_until <= ?`, stale, now.Unix()); err != nil {
		return time.Time{}, err
	}
	var failures, locked int64
	err = tx.QueryRowContext(ctx, `SELECT failures, locked_until FROM login_failures WHERE email = ?`, email).Scan(&failures, &locked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, err
	}
	if locked > now.Unix() {
		return time.Unix(locked, 0), nil
	}
	if locked > 0 {
		failures, locked = 0, 0
	}
	if failures++; failures >= MaxSignInFailures {
		locked = now.Add(SignInLock).Unix()
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO login_failures (email, failures, last_at, locked_until) VALUES (?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET failures = excluded.failures, last_at = excluded.last_at, locked_until = excluded.locked_until`,
		email, failures, now.Unix(), locked); err != nil {
		return time.Time{}, err
	}
	return time.Time{}, tx.Commit()
}

// ReturnSignInAttempt takes back an attempt that guessed nothing.
func (s *Store) ReturnSignInAttempt(ctx context.Context, email string) error {
	_, err := s.W.ExecContext(ctx, `UPDATE login_failures SET failures = failures - 1, locked_until = 0 WHERE email = ?`, email)
	return err
}

// ClearSignInFailures forgets an email's failures and lifts its lock.
func (s *Store) ClearSignInFailures(ctx context.Context, email string) error {
	_, err := s.W.ExecContext(ctx, `DELETE FROM login_failures WHERE email = ?`, email)
	return err
}

// SignInLocks maps each locked email to when its lock ends.
func (s *Store) SignInLocks(ctx context.Context, now time.Time) (map[string]time.Time, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT lower(email), locked_until FROM login_failures WHERE locked_until > ?`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var email string
		var until int64
		if err := rows.Scan(&email, &until); err != nil {
			return nil, err
		}
		out[email] = time.Unix(until, 0)
	}
	return out, rows.Err()
}

// UseTOTPStep records a code's time step; false if it was already used.
func (s *Store) UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	res, err := s.W.ExecContext(ctx, `UPDATE users SET mfa_step = ? WHERE id = ? AND mfa_step < ?`, step, userID, step)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteUserSessions signs a user out of the dashboard and disconnects their
// agents.
func (s *Store) DeleteUserSessions(ctx context.Context, userID string) error {
	for _, table := range []string{"sessions", "mcp_codes", "mcp_connections"} {
		if _, err := s.W.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id = ?`, userID); err != nil {
			return err
		}
	}
	return nil
}

// DeleteUserTempCredentials revokes device logins and assumed roles.
func (s *Store) DeleteUserTempCredentials(ctx context.Context, userID string) error {
	_, err := s.W.ExecContext(ctx, `DELETE FROM temp_credentials WHERE user_id = ?`, userID)
	return err
}

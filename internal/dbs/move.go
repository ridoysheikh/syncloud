package dbs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A planned move to a new server (Phase 29d). A database whose primary is on
// the server being left either switches to a replica elsewhere, or stops
// taking writes, puts everything it has in the recovery storage and notes
// where it stopped, so that the new server can show it has all of it.

const (
	switchLimit      = 3 * time.Minute
	archiveLimit     = 2 * time.Minute
	stopLimit        = 2 * time.Minute
	snapshotLimit    = 5 * time.Minute
	movePollEvery    = time.Second
	pauseWritesMilli = 3_600_000 // longer than any move: it ends with the container
)

// MoveDatabase is a database as a move sees it.
type MoveDatabase struct {
	RecoveryDatabase
	Health  string
	Primary int
	// Here: its primary is on the server asked about. CanSwitch: a replica
	// elsewhere is up to date and can take over. Cache: it keeps nothing on
	// disk.
	Here, CanSwitch, Cache bool
}

// Position is where a database stopped.
type Position struct {
	LSN      string // PostgreSQL
	Snapshot string // Valkey
}

// pgAdmin is what a move asks of a PostgreSQL primary.
type pgAdmin interface {
	// LoginRoles are the roles applications sign in with.
	LoginRoles(ctx context.Context) ([]string, error)
	SetLogin(ctx context.Context, role string, on bool) error
	// EndSessions returns once the applications' sessions are gone.
	EndSessions(ctx context.Context) error
	// Position is the write position, and the WAL file that holds it.
	Position(ctx context.Context) (lsn, wal string, err error)
	SwitchWAL(ctx context.Context) error
	// Archived is the file last put in the archive.
	Archived(ctx context.Context) (string, error)
	// Current is how far the writes got, asked without writing anything.
	Current(ctx context.Context) (string, error)
	// ReplayedTo is how far a recovery replayed ("" when it cannot say).
	ReplayedTo(ctx context.Context) (string, error)
	Close()
}

func pick(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// until asks done again and again until it says yes, fails, or limit passes.
func (m *Manager) until(ctx context.Context, limit time.Duration, done func() (bool, error)) (bool, error) {
	deadline := time.After(limit)
	for {
		ok, err := done()
		if ok || err != nil {
			return ok, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline:
			return false, nil
		case <-time.After(pick(m.movePoll, movePollEvery)):
		}
	}
}

// replicaOff is a data member on another node that is up to date.
func (m *Manager) replicaOff(st State, members []store.DatabaseMember, node string) (store.DatabaseMember, bool) {
	var best store.DatabaseMember
	var lag int64 = -1
	for _, mb := range members {
		l := m.liveOf(mb.ID)
		if mb.Kind != KindData || mb.Ordinal == st.Primary || mb.NodeID == node || !m.connected(mb.NodeID) ||
			mb.State != store.TaskRunning || l == nil || l.Role != "slave" || !l.LinkUp || l.Error != "" {
			continue
		}
		if lag < 0 || l.LagBytes < lag {
			best, lag = mb, l.LagBytes
		}
	}
	return best, lag >= 0
}

func primaryMember(st State, members []store.DatabaseMember) (store.DatabaseMember, bool) {
	for _, mb := range members {
		if mb.Kind == KindData && mb.Ordinal == st.Primary {
			return mb, true
		}
	}
	return store.DatabaseMember{}, false
}

// MoveList lists the databases as a move away from node sees them.
func (m *Manager) MoveList(ctx context.Context, node string) ([]MoveDatabase, error) {
	list, err := m.RecoveryList(ctx)
	if err != nil {
		return nil, err
	}
	var out []MoveDatabase
	for _, r := range list {
		d, err := m.st.DatabaseByID(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		spec, err := parseSpec(d.Spec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		spec.ForEngine(d.Engine)
		members, err := m.st.DatabaseMembers(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		st := parseState(d.State)
		x := MoveDatabase{RecoveryDatabase: r, Health: m.View(ctx, d).Health, Primary: st.Primary,
			Cache: d.Engine == EngineValkey && spec.Persistence == "none"}
		if p, ok := primaryMember(st, members); ok {
			x.Here = p.NodeID == node
		}
		if x.Here {
			_, x.CanSwitch = m.replicaOff(st, members, node)
		}
		out = append(out, x)
	}
	return out, nil
}

// SwitchAway makes a replica on another node the primary, losing no write.
func (m *Manager) SwitchAway(ctx context.Context, id, node string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	sec, err := m.secrets(d)
	if err != nil {
		return err
	}
	st := parseState(d.State)
	to, ok := m.replicaOff(st, members, node)
	if !ok {
		return errors.New("no replica on another server is up to date")
	}
	if d.Engine == EnginePostgres {
		// Patroni stops the primary cleanly; the replica has all it wrote.
		if err := m.pgSwitchover(ctx, d, sec, memberName(to)); err != nil {
			return err
		}
	} else {
		from, ok := primaryMember(st, members)
		if !ok || from.IP == "" {
			return ErrUnavailable
		}
		old := m.cl.get(addr(from.IP, Port), adminUser, sec.AdminPassword)
		// Valkey replicates after it answers: writes stop until the replica
		// has them all and has taken over.
		if err := old.Do(ctx, "CLIENT", "PAUSE", "120000", "WRITE").Err(); err != nil {
			return fmt.Errorf("pause writes: %w", err)
		}
		defer func() { _ = old.Do(context.WithoutCancel(ctx), "CLIENT", "UNPAUSE").Err() }()
		replica := m.cl.get(addr(to.IP, Port), adminUser, sec.AdminPassword)
		caughtUp, err := m.until(ctx, stopLimit/4, func() (bool, error) {
			a, err := old.Info(ctx, "replication").Result()
			if err != nil {
				return false, err
			}
			b, err := replica.Info(ctx, "replication").Result()
			if err != nil {
				return false, err
			}
			r := parseInfo(b)
			return r["master_link_status"] == "up" && r.Int("slave_repl_offset") >= parseInfo(a).Int("master_repl_offset"), nil
		})
		if err != nil {
			return err
		} else if !caughtUp {
			return errors.New("the replica did not catch up")
		}
		if err := m.Failover(ctx, id); err != nil {
			return err
		}
	}
	moved, err := m.until(ctx, switchLimit, func() (bool, error) {
		now, err := m.st.DatabaseByID(ctx, id)
		if err != nil {
			return false, err
		}
		all, err := m.st.DatabaseMembers(ctx, id)
		if err != nil {
			return false, err
		}
		p, ok := primaryMember(parseState(now.State), all)
		l := m.liveOf(p.ID)
		return ok && p.NodeID != node && l != nil && l.Role == "master", nil
	})
	if err != nil {
		return err
	} else if !moved {
		return errors.New("the primary did not move to another server")
	}
	return nil
}

func (m *Manager) frozenRoles(ctx context.Context, id string) ([]string, bool, error) {
	raw, ok, err := m.st.GetSetting(ctx, frozenKey(id))
	if err != nil || !ok {
		return nil, false, err
	}
	var roles []string
	return roles, true, json.Unmarshal([]byte(raw), &roles)
}

// frozenKey holds the roles a move stopped from signing in. It travels in the
// controller's backup, so they are let in again whatever happens next.
func frozenKey(id string) string { return "db.frozen." + id }

func (m *Manager) admin(ctx context.Context, d store.Database) (pgAdmin, error) {
	if m.pgAdminFn != nil {
		return m.pgAdminFn(ctx, d)
	}
	sec, err := m.secrets(d)
	if err != nil {
		return nil, err
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return nil, err
	}
	p, ok := primaryMember(parseState(d.State), members)
	if !ok || p.IP == "" || p.State != store.TaskRunning {
		return nil, ErrUnavailable
	}
	c, err := pgConnect(ctx, p.IP, sec, "postgres")
	if err != nil {
		return nil, err
	}
	return sqlAdmin{c}, nil
}

// Freeze stops a database taking writes, makes sure everything written is in
// the recovery storage and says where it stopped. PostgreSQL's applications
// are signed out and kept out; Valkey pauses writes.
func (m *Manager) Freeze(ctx context.Context, id string) (Position, error) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return Position{}, err
	}
	if d.Engine != EnginePostgres {
		return m.freezeValkey(ctx, d)
	}
	a, err := m.admin(ctx, d)
	if err != nil {
		return Position{}, err
	}
	defer a.Close()
	roles, err := a.LoginRoles(ctx)
	if err != nil {
		return Position{}, err
	}
	recorded, _, err := m.frozenRoles(ctx, id)
	if err != nil {
		return Position{}, err
	}
	all := append(recorded, roles...)
	slices.Sort(all)
	b, _ := json.Marshal(slices.Compact(all))
	// Recorded first: whatever happens, they are let in again.
	if err := m.st.SetSetting(ctx, frozenKey(id), string(b)); err != nil {
		return Position{}, err
	}
	for _, r := range roles {
		if err := a.SetLogin(ctx, r, false); err != nil {
			return Position{}, fmt.Errorf("keep %s out: %w", r, err)
		}
	}
	if err := a.EndSessions(ctx); err != nil {
		return Position{}, fmt.Errorf("sign the applications out: %w", err)
	}
	lsn, wal, err := a.Position(ctx)
	if err != nil {
		return Position{}, err
	}
	if err := a.SwitchWAL(ctx); err != nil {
		return Position{}, err
	}
	var last string
	done, err := m.until(ctx, pick(m.archiveWait, archiveLimit), func() (bool, error) {
		var err error
		last, err = a.Archived(ctx)
		// Only a segment counts: history files sort between them.
		return len(last) == len(wal) && last >= wal, err
	})
	if err != nil {
		return Position{}, err
	} else if !done {
		return Position{}, fmt.Errorf("the last writes did not reach the archive (it has %q, they are in %s)", last, wal)
	}
	m.event(ctx, id, "move", "", "", "writes stopped at "+lsn+" and archived", "syncloud")
	return Position{LSN: lsn}, nil
}

func (m *Manager) freezeValkey(ctx context.Context, d store.Database) (Position, error) {
	cl, err := m.primaryClient(ctx, d)
	if err != nil {
		return Position{}, err
	}
	if err := cl.Do(ctx, "CLIENT", "PAUSE", strconv.Itoa(pauseWritesMilli), "WRITE").Err(); err != nil {
		return Position{}, fmt.Errorf("pause writes: %w", err)
	}
	var snap Snapshot
	done, err := m.until(ctx, snapshotLimit, func() (bool, error) {
		var err error
		snap, err = m.TakeSnapshot(ctx, d)
		if err == error(errSnapshotBusy) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return Position{}, err
	} else if !done {
		return Position{}, errors.New("another snapshot kept running")
	}
	return Position{Snapshot: snap.Name}, nil
}

// thaw lets the applications of a frozen database in again, once a move says
// it may: after a cancel, after the switch, or after a later recovery from a
// backup made during a move.
func (m *Manager) thaw(ctx context.Context, d store.Database) {
	roles, ok, err := m.frozenRoles(ctx, d.ID)
	if err != nil || !ok || (m.Thaw != nil && !m.Thaw(d.ID)) {
		return
	}
	a, err := m.admin(ctx, d)
	if err != nil {
		return
	}
	defer a.Close()
	for _, r := range roles {
		if err := a.SetLogin(ctx, r, true); err != nil {
			m.log.Warn("let an application sign in again", "database", d.Name, "role", r, "err", err)
			return // tried again at the next look
		}
	}
	if err := m.st.DeleteSetting(ctx, frozenKey(d.ID)); err != nil {
		m.log.Warn("forget the frozen roles", "database", d.Name, "err", err)
		return
	}
	m.event(ctx, d.ID, "move", "", "", "applications can sign in again", "syncloud")
}

// StopMembers stops a database's data containers and keeps their volumes.
// Release sends them again.
func (m *Manager) StopMembers(ctx context.Context, id string) error {
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	for _, mb := range members {
		if mb.Kind != KindData {
			continue
		}
		if !m.connected(mb.NodeID) {
			return fmt.Errorf("server %s of member %s is not connected", m.nodeName(mb.NodeID), memberName(mb))
		}
		m.sendStop(mb, nil)
	}
	var running string
	stopped, err := m.until(ctx, pick(m.stopWait, stopLimit), func() (bool, error) {
		all, err := m.st.DatabaseMembers(ctx, id)
		if err != nil {
			return false, err
		}
		for _, mb := range all {
			if mb.Kind == KindData && mb.State == store.TaskRunning {
				running = memberName(mb)
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		return err
	} else if !stopped {
		return fmt.Errorf("member %s did not stop", running)
	}
	all, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	for _, mb := range all {
		if mb.Kind != KindData {
			continue
		}
		mb.SpecHash = ""
		if err := m.st.UpdateDatabaseMember(ctx, mb, m.now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

// Release gives a database back after a cancelled move: writes resume and
// its members are sent again. PostgreSQL's applications are let in by the
// next look at it.
func (m *Manager) Release(ctx context.Context, id string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	if d.Engine == EngineValkey {
		if cl, err := m.primaryClient(ctx, d); err == nil {
			// A stopped member has nothing paused when it starts.
			_ = cl.Do(ctx, "CLIENT", "UNPAUSE").Err()
		}
	}
	m.Enqueue(id)
	return nil
}

// parseLSN reads a PostgreSQL write position ("16/B374D848").
func parseLSN(s string) (uint64, bool) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	return h<<32 | l, err1 == nil && err2 == nil
}

// Reached reports whether a database brought back has everything up to p.
func (m *Manager) Reached(ctx context.Context, id string, p Position) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	if d.Engine != EnginePostgres {
		r := parseSnapRecord(d.Snapshots).Restore
		if p.Snapshot == "" || r == nil || !r.Done || r.Name != p.Snapshot {
			return fmt.Errorf("%s: the last snapshot of the old server (%s) is not loaded", d.Name, p.Snapshot)
		}
		return nil
	}
	want, ok := parseLSN(p.LSN)
	if !ok {
		return fmt.Errorf("%s: the old server recorded no write position", d.Name)
	}
	have := ""
	if r := parseRebuild(d.Rebuild).Rebuild; r != nil {
		have = r.RecoveredLSN
	}
	if have == "" {
		a, err := m.admin(ctx, d)
		if err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
		defer a.Close()
		if have, err = a.ReplayedTo(ctx); err != nil {
			return fmt.Errorf("%s: %w", d.Name, err)
		}
	}
	got, ok := parseLSN(have)
	if !ok {
		return fmt.Errorf("%s: it cannot say how far it was restored", d.Name)
	}
	if got < want {
		return fmt.Errorf("%s: the restored data ends at %s, before the old server's last write at %s", d.Name, have, p.LSN)
	}
	return nil
}

// UsedBy reports whether a service uses a database: one of its environment,
// or one its variables name.
func UsedBy(d RecoveryDatabase, environmentID string, env []string) bool {
	if environmentID != "" && d.EnvironmentID == environmentID {
		return true
	}
	return slices.ContainsFunc(d.Hosts, func(host string) bool {
		return slices.ContainsFunc(env, func(v string) bool { return strings.Contains(v, host) })
	})
}

// sqlAdmin is pgAdmin over a connection as SynCloud's superuser.
type sqlAdmin struct{ c *pgx.Conn }

// ourRoles are SynCloud's own: they are never stopped from signing in.
var ourRoles = []string{pgSuperuser, pgReplication}

func (a sqlAdmin) Close() { _ = a.c.Close(context.Background()) }

func (a sqlAdmin) LoginRoles(ctx context.Context) ([]string, error) {
	rows, err := a.c.Query(ctx, `SELECT rolname FROM pg_roles WHERE rolcanlogin AND rolname <> ALL($1) ORDER BY 1`, ourRoles)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (a sqlAdmin) SetLogin(ctx context.Context, role string, on bool) error {
	word := " NOLOGIN"
	if on {
		word = " LOGIN"
	}
	_, err := a.c.Exec(ctx, `ALTER ROLE `+pgx.Identifier{role}.Sanitize()+word)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42704" {
		return nil // dropped since
	}
	return err
}

func (a sqlAdmin) EndSessions(ctx context.Context) error {
	var left int
	err := a.c.QueryRow(ctx, `SELECT count(*) FILTER (WHERE NOT pg_terminate_backend(pid, 10000)) FROM pg_stat_activity
		WHERE backend_type = 'client backend' AND pid <> pg_backend_pid() AND usename <> ALL($1)`, ourRoles).Scan(&left)
	if err == nil && left > 0 {
		err = fmt.Errorf("%d sessions did not end", left)
	}
	return err
}

func (a sqlAdmin) Position(ctx context.Context) (lsn, wal string, err error) {
	// A record of our own: the switch that follows then always closes the
	// file this position is in.
	if _, err = a.c.Exec(ctx, `SELECT pg_logical_emit_message(true, 'syncloud', 'move')`); err != nil {
		return "", "", err
	}
	err = a.c.QueryRow(ctx, `SELECT l::text, pg_walfile_name(l) FROM (SELECT pg_current_wal_insert_lsn() AS l) x`).Scan(&lsn, &wal)
	return lsn, wal, err
}

func (a sqlAdmin) SwitchWAL(ctx context.Context) error {
	_, err := a.c.Exec(ctx, `SELECT pg_switch_wal()`)
	return err
}

func (a sqlAdmin) Archived(ctx context.Context) (string, error) {
	var name string
	err := a.c.QueryRow(ctx, `SELECT coalesce(last_archived_wal, '') FROM pg_stat_archiver`).Scan(&name)
	return name, err
}

func (a sqlAdmin) Current(ctx context.Context) (string, error) {
	var lsn string
	err := a.c.QueryRow(ctx, `SELECT pg_current_wal_lsn()::text`).Scan(&lsn)
	return lsn, err
}

func (a sqlAdmin) ReplayedTo(ctx context.Context) (string, error) {
	var lsn string
	err := a.c.QueryRow(ctx, `SELECT coalesce(pg_last_wal_replay_lsn()::text, '')`).Scan(&lsn)
	return lsn, err
}

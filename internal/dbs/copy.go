package dbs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A short-downtime move (Phase 29e). The new server builds a copy of each
// database that has to move, from the recovery storage and while the old
// cluster still runs, in the volume the database will use. A copy that
// reached the last write is then taken over instead of restored.

// Position is how far the writes of a PostgreSQL primary got. It writes
// nothing.
func (m *Manager) Position(ctx context.Context, id string) (string, error) {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return "", err
	}
	a, err := m.admin(ctx, d)
	if err != nil {
		return "", err
	}
	defer a.Close()
	return a.Current(ctx)
}

// CopySpec is what a copy of a database is built from and into.
type CopySpec struct {
	ID, Name, Version string
	// Volume is the primary's data volume, which the copy fills.
	Volume    string
	MemoryMiB int
	// LastFailover numbers the database's newest failover (0: none). A copy
	// made across one may hold writes the database never kept.
	LastFailover int64
	// Env lets the copy read the archive the database writes now, and only
	// read it.
	Env map[string]string
}

// CopySpecs describes the copies of those of ids that can be copied ahead:
// PostgreSQL databases with backups whose primary is on node.
func (m *Manager) CopySpecs(ctx context.Context, node string, ids []string) ([]CopySpec, error) {
	failovers, err := m.st.DatabaseEventsAfter(ctx, "failover", 0)
	if err != nil {
		return nil, err
	}
	var out []CopySpec
	for _, id := range ids {
		d, err := m.st.DatabaseByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, err
		}
		spec, err := parseSpec(d.Spec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		spec.ForEngine(d.Engine)
		if d.Deleting || d.Engine != EnginePostgres || spec.Postgres == nil || spec.Postgres.Backup == nil {
			continue
		}
		members, err := m.st.DatabaseMembers(ctx, id)
		if err != nil {
			return nil, err
		}
		st := parseState(d.State)
		primary, ok := primaryMember(st, members)
		if !ok || primary.NodeID != node {
			continue
		}
		sec, err := m.secrets(d)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		b := spec.Postgres.Backup
		st.Restore = &RestoreState{Source: d.ID, SourceName: d.Name, Endpoint: b.Endpoint, Bucket: b.Bucket, Prefix: liveArchive(d, b), Backup: "LATEST"}
		sec.RestoreWalgKey = sec.WalgKey
		pg := *spec.Postgres
		pg.Backup = nil // no settings that would let it archive
		spec.Postgres = &pg
		env, err := m.walgEnv(ctx, d, spec, st, sec)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
		var last int64
		for _, e := range failovers { // oldest first
			if e.DatabaseID == d.ID {
				last = e.ID
			}
		}
		out = append(out, CopySpec{ID: d.ID, Name: d.Name, Version: d.Version, Volume: Volume(d, primary.Kind, primary.Ordinal),
			MemoryMiB: st.LimitMiB, LastFailover: last, Env: env})
	}
	return out, nil
}

// AdoptCopy takes over a copy that reached lsn, for the recovery begun at
// since: the database runs on it as its data, and archives into a new
// generation like any recovered one.
func (m *Manager) AdoptCopy(ctx context.Context, id string, since time.Time, lsn string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return err
	}
	if d.Engine != EnginePostgres || spec.Postgres == nil || spec.Postgres.Backup == nil {
		return fmt.Errorf("%s: it has no backups, so it has no copy", d.Name)
	}
	if r := parseRebuild(d.Rebuild).Rebuild; r != nil && r.Copied && !r.Since.Before(since) {
		return nil
	}
	if _, ok := parseLSN(lsn); !ok {
		return fmt.Errorf("%s: the copy did not say how far it got", d.Name)
	}
	sec, err := m.secrets(d)
	if err != nil {
		return err
	}
	b := spec.Postgres.Backup
	source, gen, err := m.rebuildSource(ctx, d, b, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", d.Name, err)
	}
	if err := m.forgetCluster(ctx, d); err != nil {
		return err
	}
	old := *b
	old.Prefix = source.Prefix
	if err := m.addKept(ctx, d, store.KeptArchive{EndpointID: old.Endpoint, Bucket: old.Bucket, Prefix: old.Prefix, AppDB: PgDatabase(d)}, sec.WalgKey); err != nil {
		return err
	}
	st := parseState(d.State)
	st.DCSHash = ""
	if err := m.st.SetDatabaseState(ctx, id, encode(st)); err != nil {
		return err
	}
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	// The primary stays whether or not its agent has arrived: the data is on it.
	remaining, err := m.dropLostMembers(ctx, members, st.Primary)
	if err != nil {
		return err
	}
	record := rebuildRecord{Gen: gen, Rebuild: &RebuildState{Source: source, Since: m.now().UTC().Truncate(time.Second),
		Done: true, Copied: true, RecoveredLSN: lsn}}
	if err := m.st.SetDatabaseRebuild(ctx, id, encode(record)); err != nil {
		return err
	}
	for _, mb := range remaining {
		mb.SpecHash = ""
		if err := m.st.UpdateDatabaseMember(ctx, mb, m.now().UTC()); err != nil {
			return err
		}
	}
	m.clearDataMissing(id)
	m.event(ctx, id, "restore", source.Prefix, d.Name, "took over the copy made ahead of the move, at "+lsn, "syncloud")
	m.Enqueue(id)
	return nil
}

// LSNBehind is how many bytes of writes the position have is behind want;
// zero or less means it has them all.
func LSNBehind(have, want string) (int64, bool) {
	h, ok1 := parseLSN(have)
	w, ok2 := parseLSN(want)
	if !ok1 || !ok2 {
		return 0, false
	}
	return int64(w) - int64(h), true
}

// forgetCluster removes the old cluster's records from the platform etcd. One
// that survived in part still names it, and Patroni would wait for its leader.
func (m *Manager) forgetCluster(ctx context.Context, d store.Database) error {
	if !m.etcdHealthy() {
		return errors.New("the platform etcd is not ready yet")
	}
	prefix := pgNamespace + d.ID + "/"
	end := prefix[:len(prefix)-1] + string(prefix[len(prefix)-1]+1)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	if err := m.etcdCall(ctx, "kv/deleterange", map[string]string{"key": b64(prefix), "range_end": b64(end)}, nil); err != nil && !strings.Contains(err.Error(), "not found") {
		return fmt.Errorf("clear the old cluster from etcd: %w", err)
	}
	return nil
}

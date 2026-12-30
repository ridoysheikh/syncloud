package dbs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// snapRecord is what a Valkey database's snapshots, and its restore from
// one, have done. It has its own column: the reconciler and others save the
// state column from a copy they read earlier.
type snapRecord struct {
	// At: when the last snapshot succeeded, and Store where it went (the
	// database's folder there). It stays there if the recovery storage
	// changes.
	At    *time.Time      `json:"at,omitempty"`
	Store *backup.Storage `json:"store,omitempty"`
	// TriedAt and Error: the last attempt.
	TriedAt *time.Time `json:"triedAt,omitempty"`
	Error   string     `json:"error,omitempty"`
	// Changes is the primary's writeMark when At was copied, SameAt when it
	// was last seen unchanged, TookSeconds how long that copy ran, and
	// Failures the attempts since.
	Changes     string     `json:"changes,omitempty"`
	SameAt      *time.Time `json:"sameAt,omitempty"`
	TookSeconds int        `json:"tookSeconds,omitempty"`
	Failures    int        `json:"failures,omitempty"`
	// Restore: the database was created from a snapshot.
	Restore *SnapshotRestoreState `json:"restore,omitempty"`
}

func parseSnapRecord(raw string) snapRecord {
	var r snapRecord
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

// sure is when the newest copy was last known to hold the data.
func (r snapRecord) sure() *time.Time {
	if r.At != nil && r.SameAt != nil && r.SameAt.After(*r.At) {
		return r.SameAt
	}
	return r.At
}

// stale reports whether the last snapshot is not in the current storage.
func (r snapRecord) stale(current backup.Storage) bool {
	return r.Store != nil && *r.Store != current
}

// snapshotLocation is where a database's snapshots are: where the last one
// went, else its folder in the current recovery storage.
func (m *Manager) snapshotLocation(d store.Database) (backup.Storage, bool) {
	if r := parseSnapRecord(d.Snapshots); r.Store != nil {
		return *r.Store, true
	}
	return m.snapshotStorage(d)
}

// updateSnapRecord changes a database's record, reading it again first.
func (m *Manager) updateSnapRecord(ctx context.Context, id string, change func(*snapRecord)) error {
	m.recordMu.Lock()
	defer m.recordMu.Unlock()
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	r := parseSnapRecord(d.Snapshots)
	change(&r)
	return m.st.SetDatabaseSnapshots(ctx, id, encode(r))
}

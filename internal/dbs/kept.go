package dbs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Deleting a database keeps where its backups are and the key that opens
// them (Phase 29b), until someone purges the record: a database deleted by
// mistake, or one a controller restored from an older backup no longer
// knows, can still be brought back.

// Kept is the backup of a deleted database.
type Kept struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Engine      string    `json:"engine"`
	Version     string    `json:"version"`
	Project     string    `json:"project,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Endpoint    string    `json:"endpoint"`
	Bucket      string    `json:"bucket"`
	Prefix      string    `json:"prefix"`
	Database    string    `json:"database,omitempty"` // PostgreSQL: the app database
	DeletedAt   time.Time `json:"deletedAt"`
}

func keptAAD(id string) []byte { return []byte("kept-archive:" + id) }

// keep records a database's backups as it is deleted; nothing without any.
func (m *Manager) keep(ctx context.Context, d store.Database, spec Spec, sec Secrets) error {
	switch {
	case d.Engine == EnginePostgres && spec.Postgres != nil && spec.Postgres.Backup != nil:
		if err := m.keepArchive(ctx, d, spec.Postgres.Backup, sec); err != nil {
			return err
		}
	case d.Engine == EngineValkey:
		if s, ok := m.snapshotLocation(d); ok {
			if err := m.keepSnapshots(ctx, d, s, sec); err != nil {
				return err
			}
		}
	}
	// Places recorded while it lived are dated by the deletion too.
	return m.st.StampKeptArchives(ctx, d.ID, m.now().UTC().Truncate(time.Second))
}

// keepArchive records where a PostgreSQL database's archive is, with its key.
func (m *Manager) keepArchive(ctx context.Context, d store.Database, b *PgBackupSpec, sec Secrets) error {
	if sec.WalgKey == "" {
		return nil
	}
	return m.addKept(ctx, d, store.KeptArchive{EndpointID: b.Endpoint, Bucket: b.Bucket, Prefix: liveArchive(d, b), AppDB: PgDatabase(d)}, sec.WalgKey)
}

// keepSnapshots records where a Valkey database's snapshots are, with their
// key.
func (m *Manager) keepSnapshots(ctx context.Context, d store.Database, s backup.Storage, sec Secrets) error {
	if sec.SnapshotKey == "" {
		return nil
	}
	return m.addKept(ctx, d, store.KeptArchive{EndpointID: s.EndpointID, Bucket: s.Bucket, Prefix: s.Prefix}, sec.SnapshotKey)
}

func (m *Manager) addKept(ctx context.Context, d store.Database, k store.KeptArchive, key string) error {
	k.ID, k.DatabaseID, k.Name, k.Engine, k.Version = auth.NewID("kept_"), d.ID, d.Name, d.Engine, d.Version
	k.Project, k.Environment, k.DeletedAt = d.Project, d.Environment, m.now().UTC().Truncate(time.Second)
	k.KeyEnc = m.box.Seal([]byte(key), keptAAD(k.ID))
	if err := m.st.AddKeptArchive(ctx, k); err != nil {
		return fmt.Errorf("keep the backup of %s: %w", d.Name, err)
	}
	return nil
}

// EndpointInUse blocks deleting an S3 connection that holds the backups of a
// deleted database, which could then not be restored, or that a database
// backs up to.
func (m *Manager) EndpointInUse(ctx context.Context, id string) string {
	all, err := m.st.ListDatabases(ctx)
	if err != nil {
		return "database backups (the databases could not be read: " + err.Error() + ")"
	}
	for _, d := range all {
		if spec, err := parseSpec(d.Spec); err == nil && spec.Backup != nil && spec.Backup.Endpoint == id {
			return "the backups of the database " + d.Name + "; choose another place for them first"
		}
	}
	ks, err := m.st.KeptArchives(ctx)
	if err != nil {
		return "kept database backups (they could not be read: " + err.Error() + ")"
	}
	for _, k := range ks {
		if k.EndpointID == id {
			return "the kept backups of the deleted database " + k.Name + "; restore or purge them first (synctl db kept)"
		}
	}
	return ""
}

func keptView(k store.KeptArchive) Kept {
	return Kept{ID: k.ID, Name: k.Name, Engine: k.Engine, Version: k.Version, Project: k.Project, Environment: k.Environment,
		Endpoint: k.EndpointID, Bucket: k.Bucket, Prefix: k.Prefix, Database: k.AppDB, DeletedAt: k.DeletedAt}
}

// KeptArchives lists the backups of deleted databases.
func (m *Manager) KeptArchives(ctx context.Context) ([]Kept, error) {
	ks, err := m.st.KeptArchives(ctx)
	if err != nil {
		return nil, err
	}
	out := []Kept{}
	for _, k := range ks {
		out = append(out, keptView(k))
	}
	return out, nil
}

// keptKey opens a kept record's key.
func (m *Manager) keptKey(ctx context.Context, id string) (string, error) {
	k, err := m.st.KeptArchive(ctx, id)
	if err != nil {
		return "", err
	}
	b, err := m.box.Open(k.KeyEnc, keptAAD(k.ID))
	if err != nil {
		return "", fmt.Errorf("open the kept key: %w", err)
	}
	return string(b), nil
}

// resolveKept turns a restore from a kept record into a restore from its
// archive, with its key.
func (m *Manager) resolveKept(ctx context.Context, r *PgRestore) error {
	if r.Kept == "" {
		return nil
	}
	if r.From != "" || r.Archive != nil {
		return ErrInvalid{errors.New("restore from a kept backup, a database or an archive, only one")}
	}
	k, err := m.st.KeptArchive(ctx, r.Kept)
	if errors.Is(err, store.ErrNotFound) {
		return ErrInvalid{fmt.Errorf("no kept backup %q (synctl db kept)", r.Kept)}
	} else if err != nil {
		return err
	}
	if k.Engine != EnginePostgres {
		return ErrInvalid{fmt.Errorf("%s was a %s database", k.Name, k.Engine)}
	}
	key, err := m.keptKey(ctx, k.ID)
	if err != nil {
		return err
	}
	r.Archive = &PgArchive{Endpoint: k.EndpointID, Bucket: k.Bucket, Prefix: k.Prefix, Key: key, KeyTransform: "hex", Database: k.AppDB}
	r.Kept = ""
	return nil
}

// PurgeKept forgets a kept backup: without its key, what is in S3 can no
// longer be opened.
func (m *Manager) PurgeKept(ctx context.Context, id string) error {
	if err := m.st.DeleteKeptArchive(ctx, id); err != nil {
		return err
	}
	m.lifecycle()
	return nil
}

package dbs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestValkeyBackupSpec(t *testing.T) {
	s := Spec{Backup: &SnapshotSpec{}}
	s.ForEngine(EngineValkey)
	if err := s.Normalize(); err != nil || s.Backup.EveryHours != 6 || s.Backup.Keep != 28 {
		t.Fatalf("defaults: %+v %v", s.Backup, err)
	}
	for name, bad := range map[string]SnapshotSpec{
		"an endpoint without a bucket": {Endpoint: "s3"},
		"a bucket without an endpoint": {Bucket: "b"},
		"too rare":                     {EveryHours: 169},
		"negative":                     {EveryHours: -1},
		"too many kept":                {Keep: 501},
		"none kept":                    {Keep: -1},
	} {
		s := Spec{Backup: &bad}
		s.ForEngine(EngineValkey)
		if err := s.Normalize(); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	pg := Spec{Backup: &SnapshotSpec{}}
	pg.ForEngine(EnginePostgres)
	if pg.Backup != nil {
		t.Error("a PostgreSQL database has Valkey backup settings")
	}
}

// valkeyDB is a database with persistence and a registered second storage.
func valkeyDB(t *testing.T, spec Spec) (*Manager, store.Database) {
	t.Helper()
	ctx := context.Background()
	m, now := testManager(t, true)
	withRecovery(m)
	if err := m.st.PutS3Endpoint(ctx, store.S3Endpoint{ID: "s3e_own", Name: "offsite", URL: "http://s3:9000", AccessKeyID: "ak", SecretEnc: []byte("x"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	v, err := m.Create(ctx, CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test", Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	d, err := m.st.DatabaseByID(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	return m, d
}

func TestValkeyBackupDestination(t *testing.T) {
	m, d := valkeyDB(t, Spec{})
	got, ok := m.snapshotStorage(d)
	if want := (backup.Storage{EndpointID: "s3e_rec", Bucket: "recovery", Prefix: "prod/syncloud-valkey/" + d.ID}); !ok || got != want {
		t.Errorf("default: %+v %v", got, ok)
	}

	// A bucket of its own, with the connection named: it is stored by ID.
	m, d = valkeyDB(t, Spec{Backup: &SnapshotSpec{Endpoint: "offsite", Bucket: "valkey-copies"}})
	want := backup.Storage{EndpointID: "s3e_own", Bucket: "valkey-copies", Prefix: "syncloud-valkey/" + d.ID}
	if got, ok = m.snapshotStorage(d); !ok || got != want {
		t.Errorf("own bucket: %+v %v", got, ok)
	}
	m.Recovery = nil
	if got, ok = m.snapshotStorage(d); !ok || got != want {
		t.Errorf("own bucket without a recovery storage: %+v %v", got, ok)
	}

	m, d = valkeyDB(t, Spec{Backup: &SnapshotSpec{Off: true}})
	if got, ok = m.snapshotStorage(d); ok {
		t.Errorf("off: %+v", got)
	}
	if _, err := m.TakeSnapshot(context.Background(), d); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("a snapshot with backups off: %v", err)
	}
}

func TestValkeyBackupUnknownEndpoint(t *testing.T) {
	m, _ := testManager(t, true)
	m.S3 = func(context.Context, string) (S3Access, error) { return S3Access{}, store.ErrNotFound }
	_, err := m.Create(context.Background(), CreateRequest{Name: "cache", Engine: EngineValkey, Actor: "test",
		Spec: Spec{Backup: &SnapshotSpec{Endpoint: "nope", Bucket: "b"}}})
	var invalid ErrInvalid
	if !errors.As(err, &invalid) {
		t.Errorf("%v", err)
	}
}

// The dashboard and older clients rebuild the spec: leaving the settings out
// keeps them; new settings replace them.
func TestUpdateKeepsValkeyBackup(t *testing.T) {
	ctx := context.Background()
	m, d := valkeyDB(t, Spec{Backup: &SnapshotSpec{Endpoint: "offsite", Bucket: "copies", EveryHours: 2, Keep: 5}})
	spec := storedSpec(t, m, d.ID)
	spec.Backup = nil
	if _, err := m.Update(ctx, d.ID, spec, "test"); err != nil {
		t.Fatal(err)
	}
	if b := storedSpec(t, m, d.ID).Backup; b == nil || b.Bucket != "copies" || b.EveryHours != 2 || b.Keep != 5 {
		t.Fatalf("left out: %+v", b)
	}
	spec.Backup = &SnapshotSpec{} // back to the recovery storage and the defaults
	if _, err := m.Update(ctx, d.ID, spec, "test"); err != nil {
		t.Fatal(err)
	}
	if b := storedSpec(t, m, d.ID).Backup; b == nil || b.Bucket != "" || b.EveryHours != 6 || b.Keep != 28 {
		t.Errorf("reset: %+v", b)
	}
}

func TestSnapshotDueFollowsTheSchedule(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Hour)
	here := backup.Storage{EndpointID: "s3e_1", Bucket: "b", Prefix: "p"}
	r := snapRecord{At: &at, Store: &here}
	for every, want := range map[int]bool{2: true, 4: false} {
		if got := snapshotDue(Spec{Persistence: "aof", Backup: &SnapshotSpec{EveryHours: every, Keep: 1}}, r, here, now, ""); got != want {
			t.Errorf("every %d h: %v", every, got)
		}
	}
}

func TestValkeyProtectionFollowsTheSettings(t *testing.T) {
	ctx := context.Background()
	m, d := valkeyDB(t, Spec{Backup: &SnapshotSpec{Endpoint: "offsite", Bucket: "copies", EveryHours: 48}})
	now := m.now()
	to, _ := m.snapshotStorage(d)
	m.recordSnapshot(ctx, d.ID, to, now.Add(-72*time.Hour), "", 0, nil)
	it := itemOf(m.ProtectionItems(ctx), "cache")
	if it.State != dr.StateProtected || it.Location != "s3://copies/syncloud-valkey/"+d.ID {
		t.Errorf("a 3 day old copy of a 2 day schedule: %+v", it)
	}

	m, d = valkeyDB(t, Spec{Backup: &SnapshotSpec{Off: true}})
	// At risk, which also keeps a planned move from starting.
	if it := itemOf(m.ProtectionItems(ctx), "cache"); it.State != dr.StateAtRisk || !strings.Contains(it.Reason, "turned off") {
		t.Errorf("off: %+v", it)
	}
}

// With backups off, a recovery never loads an old copy by itself, and does
// not wait for a new one.
func TestRecoveryLeavesTurnedOffBackupsAlone(t *testing.T) {
	ctx := context.Background()
	m, d := valkeyDB(t, Spec{})
	to, _ := m.snapshotStorage(d)
	m.recordSnapshot(ctx, d.ID, to, m.now(), "", 0, nil) // taken before they were turned off
	spec := storedSpec(t, m, d.ID)
	spec.Backup = &SnapshotSpec{Off: true}
	if _, err := m.Update(ctx, d.ID, spec, "test"); err != nil {
		t.Fatal(err)
	}
	if err := m.RebuildValkey(ctx, d.ID, m.now()); !errors.Is(err, backup.ErrNothingToRestore) || !strings.Contains(err.Error(), "turned off") {
		t.Errorf("restore: %v", err)
	}
	list, err := m.RecoveryList(ctx)
	if err != nil || len(list) != 1 || list[0].BackedUp {
		t.Errorf("recovery list: %+v %v", list, err)
	}
	d, _ = m.st.DatabaseByID(ctx, d.ID)
	if _, backedUp, _, err := m.rebuiltValkey(ctx, d, m.now()); err != nil || !backedUp {
		t.Errorf("waits for a backup that never comes: %v %v", backedUp, err)
	}
}

// What was copied before can still be listed, and where it is, even when the
// storage cannot be read.
func TestSnapshotStatus(t *testing.T) {
	ctx := context.Background()
	m, d := valkeyDB(t, Spec{Backup: &SnapshotSpec{Endpoint: "offsite", Bucket: "copies"}})
	s3 := s3test.New(t, "copies")
	m.S3 = func(context.Context, string) (S3Access, error) {
		return S3Access{URL: s3.URL, Region: "us-east-1", AccessKeyID: "ak", SecretAccessKey: "sk", PathStyle: true}, nil
	}
	at := m.now().UTC()
	s3.Put("copies", "syncloud-valkey/"+d.ID+"/"+snapshotName(at), []byte("data"), at)
	to, _ := m.snapshotStorage(d)
	m.recordSnapshot(ctx, d.ID, to, at, "", 0, nil)
	d, _ = m.st.DatabaseByID(ctx, d.ID)
	st, err := m.SnapshotStatus(ctx, d)
	if err != nil || st.Off || st.Location != "s3://copies/syncloud-valkey/"+d.ID || st.LastAt == nil || len(st.Items) != 1 || st.ListError != "" {
		t.Fatalf("%+v %v", st, err)
	}
	s3.Deny("AccessDenied")
	if st, err = m.SnapshotStatus(ctx, d); err != nil || st.ListError == "" || st.Location == "" {
		t.Errorf("unreadable storage: %+v %v", st, err)
	}
}

// A connection a database copies itself to cannot be deleted.
func TestValkeyBackupEndpointIsInUse(t *testing.T) {
	ctx := context.Background()
	m, _ := valkeyDB(t, Spec{Backup: &SnapshotSpec{Endpoint: "offsite", Bucket: "copies"}})
	if by := m.EndpointInUse(ctx, "s3e_own"); !strings.Contains(by, "cache") {
		t.Errorf("in use: %q", by)
	}
	if by := m.EndpointInUse(ctx, "s3e_other"); by != "" {
		t.Errorf("another: %q", by)
	}
}

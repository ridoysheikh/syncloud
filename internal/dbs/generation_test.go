package dbs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

func TestArchivePrefix(t *testing.T) {
	for gen, want := range map[int]string{0: "a/b", 1: "a/b", 2: "a/b/g2", 11: "a/b/g11"} {
		if got := archivePrefix("a/b", gen); got != want {
			t.Errorf("generation %d: %q, want %q", gen, got, want)
		}
	}
}

// putBackup stores what listBackups reads of one base backup.
func putBackup(s *s3test.Server, prefix, name string, finished time.Time) {
	s.Put("pg-backups", prefix+"/basebackups_005/"+name+"_backup_stop_sentinel.json",
		[]byte(`{"StartTime":"`+finished.Add(-time.Minute).Format(time.RFC3339)+`","FinishTime":"`+finished.Format(time.RFC3339)+`","PgVersion":170000}`), finished)
}

func fakeArchive(t *testing.T, m *Manager) *s3test.Server {
	s := s3test.New(t, "pg-backups")
	m.S3 = func(context.Context, string) (S3Access, error) {
		return S3Access{URL: s.URL, Region: "us-east-1", AccessKeyID: "ak", SecretAccessKey: "sk", PathStyle: true}, nil
	}
	return s
}

func TestGenerations(t *testing.T) {
	ctx := context.Background()
	m, now := testManager(t, true)
	s := fakeArchive(t, m)
	all, newest, err := m.generations(ctx, "s3", "pg-backups", "p/db_1")
	if err != nil || len(all) != 0 || newest != 0 {
		t.Fatalf("empty archive: %v %d %v", all, newest, err)
	}
	putBackup(s, "p/db_1", "base_1", now.Add(-48*time.Hour))
	putBackup(s, "p/db_1/g2", "base_2", now.Add(-24*time.Hour))
	s.Put("pg-backups", "p/db_1/g3/wal_005/000000010000000000000001.zst", []byte("x"), now)
	s.Put("pg-backups", "p/db_1/gx/wal_005/000000010000000000000001.zst", []byte("x"), now)
	s.Put("pg-backups", "p/db_10/g9/wal_005/000000010000000000000001.zst", []byte("x"), now)
	all, newest, err = m.generations(ctx, "s3", "pg-backups", "p/db_1")
	if err != nil || !slices.Equal(all, []int{1, 2, 3}) || newest != 2 {
		t.Errorf("generations %v, newest with a backup %d, %v", all, newest, err)
	}
}

// A database writes to, lists and keeps the generation it is on.
func TestDatabaseUsesItsGeneration(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	s := fakeArchive(t, f.m)
	base := "syncloud-pg/" + f.d.ID
	walg, err := f.m.walgEnv(ctx, f.d, f.spec, f.st, f.sec)
	if err != nil || walg["WALG_S3_PREFIX"] != "s3://pg-backups/"+base {
		t.Fatalf("first generation: %q %v", walg["WALG_S3_PREFIX"], err)
	}
	putBackup(s, base, "base_old", f.now.Add(-48*time.Hour))
	s.Put("pg-backups", base+"/wal_005/000000010000000000000002.zst", []byte("x"), f.now.Add(-20*time.Hour))
	// No server to ask about archiving: the archive alone answers.
	if err := f.m.st.DeleteDatabaseMember(ctx, f.mb.ID); err != nil {
		t.Fatal(err)
	}
	putBackup(s, base+"/g2", "base_new", f.now.Add(-time.Hour))
	if err := f.m.st.SetDatabaseRebuild(ctx, f.d.ID, encode(rebuildRecord{Gen: 2})); err != nil {
		t.Fatal(err)
	}
	d := mustDB(t, f.m, f.d.ID)
	if walg, _ = f.m.walgEnv(ctx, d, f.spec, f.st, f.sec); walg["WALG_S3_PREFIX"] != "s3://pg-backups/"+base+"/g2" {
		t.Errorf("second generation: %q", walg["WALG_S3_PREFIX"])
	}
	status, err := f.m.Backups(ctx, d)
	if err != nil || !strings.HasSuffix(status.Location, "/g2") || len(status.Backups) != 1 || status.Backups[0].Name != "base_new" {
		t.Errorf("status: %+v %v", status, err)
	}

	// A restore reads the newest generation that reaches the moment asked for.
	for name, c := range map[string]struct {
		target             *time.Time
		wantPrefix, backup string
	}{
		"latest":               {nil, base + "/g2", "base_new"},
		"before the new chain": {ptr(f.now.Add(-24 * time.Hour)), base, "base_old"},
	} {
		_, rs, err := f.m.planRestore(ctx, PgRestore{From: "orders", TargetTime: c.target})
		if err != nil || rs.Prefix != c.wantPrefix || rs.Backup != c.backup {
			t.Errorf("%s: %+v %v", name, rs, err)
		}
	}

	// A new generation with no base backup yet: "the latest" is not served
	// from an older one without saying.
	if err := f.m.st.SetDatabaseRebuild(ctx, d.ID, encode(rebuildRecord{Gen: 3})); err != nil {
		t.Fatal(err)
	}
	if _, rs, err := f.m.planRestore(ctx, PgRestore{From: "orders"}); err == nil || !strings.Contains(err.Error(), "no base backup yet") {
		t.Errorf("latest without a backup: %+v %v", rs, err)
	}
	if err := f.m.st.SetDatabaseRebuild(ctx, d.ID, encode(rebuildRecord{Gen: 2})); err != nil {
		t.Fatal(err)
	}
	d = mustDB(t, f.m, d.ID)

	if err := f.m.Delete(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	f.m.reconcile(ctx, d.ID)
	kept, _ := f.m.KeptArchives(ctx)
	if len(kept) != 1 || kept[0].Prefix != base+"/g2" {
		t.Errorf("kept: %+v", kept)
	}
}

func ptr[T any](v T) *T { return &v }

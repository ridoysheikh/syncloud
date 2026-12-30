package backup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func s3Config(s *s3test.Server, prefix string) Config {
	return Config{Endpoint: s.URL, Region: "us-east-1", Bucket: "backups", Prefix: prefix, AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true}
}

// restoredFrom is a controller restored from old's backup on another server:
// its settings and master key, a data directory without old's identity.
func restoredFrom(t *testing.T, old *Manager, s *s3test.Server) *Manager {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if id, ok, _ := old.st.GetSetting(ctx, settingCluster); ok {
		if err := st.SetSetting(ctx, settingCluster, id); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(st, old.box, dir, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	return m
}

func check(t *testing.T, m *Manager, want OwnerState) {
	t.Helper()
	got, err := m.CheckOwner(context.Background())
	if err != nil || got != want {
		t.Fatalf("owner state %q (%v), want %q", got, err, want)
	}
}

func marker(t *testing.T, m *Manager) Owner {
	t.Helper()
	cfg, err := m.live(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	o, found, err := ReadOwner(context.Background(), cfg)
	if err != nil || !found {
		t.Fatalf("marker: %v %v", found, err)
	}
	return o
}

func TestOneControllerOwnsTheStorage(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	first, _ := newTestManager(t)
	first.Address = func() string { return "203.0.113.1" }
	if err := first.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, first, OwnerOwned)
	o := marker(t, first)
	if o.ClusterID == "" || o.ControllerID == "" || o.Epoch != 1 || o.Address != "203.0.113.1" || o.SeenAt.IsZero() {
		t.Fatalf("marker: %+v", o)
	}
	if _, held := first.Standby(); held {
		t.Fatal("the owner is on standby")
	}
	if _, err := first.RunNow(ctx); err != nil {
		t.Fatal(err)
	}

	// Restored elsewhere by hand, without taking over: it must not write.
	copycat := restoredFrom(t, first, s)
	check(t, copycat, OwnerReplaced)
	before := s.Keys("backups")
	if _, err := copycat.RunNow(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("backup by a controller that does not own the storage: %v", err)
	}
	if after := s.Keys("backups"); !slices.Equal(before, after) {
		t.Errorf("it wrote: %v -> %v", before, after)
	}
	check(t, first, OwnerOwned)

	// A recovery takes over.
	next := restoredFrom(t, first, s)
	if err := WriteClaim(next.dataDir); err != nil {
		t.Fatal(err)
	}
	if _, held := next.Standby(); !held {
		t.Error("writes before the claim is made")
	}
	check(t, next, OwnerClaimed)
	if o := marker(t, next); o.Epoch != 2 {
		t.Errorf("epoch after the takeover: %+v", o)
	}
	check(t, next, OwnerOwned)
	check(t, first, OwnerReplaced)
	reason, held := first.Standby()
	if !held || !strings.Contains(reason, "took over") {
		t.Errorf("standby: %v %q", held, reason)
	}
	before = s.Keys("backups")
	if _, err := first.RunNow(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("backup by the replaced controller: %v", err)
	}
	if after := s.Keys("backups"); !slices.Equal(before, after) {
		t.Errorf("the replaced controller wrote: %v -> %v", before, after)
	}
	// It stays replaced, also after a restart and with another folder.
	again := NewManager(first.st, first.box, first.dataDir, nil, first.log)
	if err := again.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, held := again.Standby(); !held {
		t.Error("a restart forgot that it was replaced")
	}
	if err := again.SetConfig(ctx, s3Config(s, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	check(t, again, OwnerReplaced)
	// ...until a person says otherwise on its server.
	if err := WriteClaim(again.dataDir); err != nil {
		t.Fatal(err)
	}
	check(t, again, OwnerClaimed)
	if _, held := again.Standby(); held {
		t.Error("still on standby after taking ownership")
	}
}

func TestOwnerOfAnotherClusterAndUnreachableStorage(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	a, _ := newTestManager(t)
	b, _ := newTestManager(t)
	if err := a.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	if err := b.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, a, OwnerOwned)
	check(t, b, OwnerForeign)
	if reason, held := b.Standby(); !held || !strings.Contains(reason, "another SynCloud cluster") {
		t.Errorf("foreign: %v %q", held, reason)
	}
	// Another folder ends it.
	if err := b.SetConfig(ctx, s3Config(s, "mine")); err != nil {
		t.Fatal(err)
	}
	check(t, b, OwnerOwned)

	// Unreachable storage changes nothing.
	m := a
	m.mu.Lock()
	m.cfg.Endpoint = "http://127.0.0.1:1"
	m.mu.Unlock()
	if got, err := m.CheckOwner(ctx); got != OwnerUnknown || err == nil {
		t.Errorf("unreachable: %q %v", got, err)
	}
	if _, held := m.Standby(); held {
		t.Error("unreachable storage put the owner on standby")
	}
}

// A marker written late by a controller replaced meanwhile does not undo the
// takeover.
func TestStaleMarkerWriteDoesNotUndoATakeover(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	first, _ := newTestManager(t)
	if err := first.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, first, OwnerOwned)
	old, _ := s.Get("backups", "prod/syncloud-cluster/owner.json")
	next := restoredFrom(t, first, s)
	if err := WriteClaim(next.dataDir); err != nil {
		t.Fatal(err)
	}
	check(t, next, OwnerClaimed)
	s.Put("backups", "prod/syncloud-cluster/owner.json", old, first.now())
	check(t, next, OwnerOwned)
	check(t, first, OwnerReplaced)
}

// A backup made before clusters had an ID takes the marker's when a recovery
// claims it.
func TestClaimAdoptsTheClusterID(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	first, _ := newTestManager(t)
	if err := first.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, first, OwnerOwned)
	next := restoredFrom(t, first, s)
	if err := next.st.DeleteSetting(ctx, settingCluster); err != nil {
		t.Fatal(err)
	}
	if err := WriteClaim(next.dataDir); err != nil {
		t.Fatal(err)
	}
	check(t, next, OwnerClaimed)
	got, _, _ := next.st.GetSetting(ctx, settingCluster)
	if want, _, _ := first.st.GetSetting(ctx, settingCluster); got != want || got == "" {
		t.Errorf("cluster ID %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(next.dataDir, claimFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the claim file stayed: %v", err)
	}
}

// The identity is this server's: it never travels in a backup.
func TestBundleLeavesOutTheControllerIdentity(t *testing.T) {
	for _, name := range []string{idFile, claimFile} {
		if !skipped(name) {
			t.Errorf("%s is put in the backup", name)
		}
	}
}

// A controller elected to lead takes the storage over in the background: the
// vote already proves it leads, so it doesn't wait for the storage.
func TestTakeoverWithoutS3(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	old, _ := newTestManager(t)
	if err := old.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, old, OwnerOwned)

	next := restoredFrom(t, old, s) // a standby's copy: no identity of its own
	if err := WriteElected(next.dataDir); err != nil {
		t.Fatal(err)
	}
	if reason, held := next.Standby(); held {
		t.Fatalf("an elected controller waits for the storage: %s", reason)
	}
	// With the storage away, it stays in charge.
	cfg := s3Config(s, "prod")
	away := cfg
	away.Endpoint = "http://127.0.0.1:1"
	next.mu.Lock()
	next.cfg = &away
	next.mu.Unlock()
	if _, err := next.CheckOwner(ctx); err == nil {
		t.Fatal("the check reached storage that is away")
	}
	if reason, held := next.Standby(); held {
		t.Fatalf("on standby with the storage away: %s", reason)
	}
	// And takes the marker over once it is back.
	next.mu.Lock()
	next.cfg = &cfg
	next.mu.Unlock()
	check(t, next, OwnerClaimed)
	if o := marker(t, next); o.Epoch != 2 {
		t.Fatalf("marker: %+v", o)
	}
	check(t, old, OwnerReplaced)
}

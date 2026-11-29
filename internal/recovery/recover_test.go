package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/s3"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

type cluster struct {
	key    string // recovery key
	dir    string
	st     *store.Store
	box    *secrets.Box
	m      *backup.Manager
	connID string
}

const hostEnv = "# SynCloud controller settings\nSYNCLOUD_DATA_DIR=/var/lib/syncloud\nSYNCLOUD_LISTEN=127.0.0.1:7070\nSYNCLOUD_AGENT_ADVERTISE=198.51.100.1:7443\nSYNCLOUD_PUBLIC_IP=198.51.100.1\nSYNCLOUD_ACME_EMAIL=ops@example.com\n"

// newCluster is a controller whose backups go to prefix of the bucket, with
// one backup made.
func newCluster(t *testing.T, s *s3test.Server, prefix string) cluster {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := cluster{dir: t.TempDir()}
	var err error
	if c.box, c.key, err = secrets.LoadOrCreate(c.dir); err != nil {
		t.Fatal(err)
	}
	if c.st, err = store.Open(ctx, filepath.Join(c.dir, "syncloud.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.st.Close() })
	conns := s3.New(c.st, c.box)
	e, err := conns.Put(ctx, "", s3.EndpointInput{Name: "recovery", URL: s.URL, Region: "us-east-1", AccessKeyID: "OLD", SecretAccessKey: "old-secret", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	c.connID = e.ID
	c.m = backup.NewManager(c.st, c.box, c.dir, nil, log)
	c.m.Connection = func(ctx context.Context, ref string) (backup.Creds, error) {
		a, err := conns.Credentials(ctx, ref)
		return backup.Creds{ID: e.ID, Name: e.Name, URL: a.URL, Region: a.Region, AccessKeyID: a.AccessKeyID, SecretAccessKey: a.SecretAccessKey, PathStyle: a.PathStyle}, err
	}
	envFile := filepath.Join(t.TempDir(), "controller.env")
	if err := os.WriteFile(envFile, []byte(hostEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	c.m.HostFiles = map[string]string{"host/controller.env": envFile}
	if err := c.m.SetConfig(ctx, backup.Config{EndpointID: e.ID, Bucket: "backups", Prefix: prefix}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	return c
}

func source(s *s3test.Server) Source {
	return Source{URL: s.URL, Region: "us-east-1", AccessKeyID: "NEW", SecretAccessKey: "new-secret", PathStyle: true, Bucket: "backups"}
}

// later stores a copy of c's bundle under folder with a later name.
func later(t *testing.T, s *s3test.Server, c cluster, folder string, year string) string {
	t.Helper()
	var b bytes.Buffer
	if err := c.m.WriteBundle(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	name := "syncloud-" + year + "0101T000000Z.synbak"
	s.Put("backups", strings.TrimPrefix(folder+"/"+name, "/"), b.Bytes(), time.Now())
	return name
}

func TestFindPicksTheNewestBackupOfTheCluster(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups", "empty")
	c := newCluster(t, s, "team/prod")
	name := later(t, s, c, "team/prod", "2999")
	// Data folders are not searched.
	s.Put("backups", "team/prod/syncloud-registry/syncloud-30000101T000000Z.synbak", []byte("x"), time.Now())

	got, err := Find(ctx, source(s), c.key)
	if err != nil {
		t.Fatal(err)
	}
	if got.Prefix != "team/prod" || got.Object != name || got.Meta.Version != version.Version || got.CreatedAt.IsZero() || len(got.Bundle) == 0 {
		t.Errorf("found %s/%s %+v", got.Prefix, got.Object, got.Meta)
	}
	if got.Owner == nil || got.Owner.Epoch != 1 {
		t.Errorf("owner: %+v", got.Owner)
	}
	// The same cluster's older folder does not make it a question.
	old := later(t, s, c, "old", "2000")
	if got, err = Find(ctx, source(s), c.key); err != nil || got.Object != name {
		t.Errorf("with an older folder: %s %v", got.Object, err)
	}
	src := source(s)
	src.Prefix = "old"
	if got, err = Find(ctx, src, c.key); err != nil || got.Object != old {
		t.Errorf("a folder asked for: %s %v", got.Object, err)
	}
}

func TestFindSaysWhatIsWrong(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups", "empty")
	a := newCluster(t, s, "a")
	if _, err := Find(ctx, source(s), "SYNRK-AAAA-BBBB"); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a wrong key: %v", err)
	}
	src := source(s)
	src.Bucket = "empty"
	if _, err := Find(ctx, src, a.key); !errors.Is(err, ErrNoBackups) {
		t.Errorf("an empty bucket: %v", err)
	}
	src.Bucket = "missing"
	if _, err := Find(ctx, src, a.key); err == nil || !strings.Contains(err.Error(), "missing") && !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Errorf("no such bucket: %v", err)
	}
	// Another cluster's folder, opened by another key, is left aside.
	newCluster(t, s, "b")
	if got, err := Find(ctx, source(s), a.key); err != nil || got.Prefix != "a" {
		t.Errorf("beside another cluster: %s %v", got.Prefix, err)
	}
	// Two clusters the same key opens: ask.
	twin := newCluster(t, s, "twin")
	if err := twin.box.Rewrap(a.key); err != nil {
		t.Fatal(err)
	}
	var bundle bytes.Buffer
	if err := twin.m.WriteBundle(ctx, &bundle); err != nil {
		t.Fatal(err)
	}
	s.Put("backups", "twin/syncloud-29990101T000000Z.synbak", bundle.Bytes(), time.Now())
	var several *SeveralClustersError
	if _, err := Find(ctx, source(s), a.key); !errors.As(err, &several) || len(several.Prefixes) != 2 {
		t.Errorf("two clusters: %v", err)
	}
}

type target struct{ dir, env string }

func newTarget(t *testing.T) target {
	root := t.TempDir()
	return target{dir: filepath.Join(root, "data"), env: filepath.Join(root, "etc", "controller.env")}
}

func (tg target) options(s *s3test.Server) Options {
	return Options{DataDir: tg.dir, EnvFile: tg.env, Source: source(s), PublicIP: "203.0.113.50", Version: version.Version,
		Rejoin: func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "local-rejoin.token"), []byte("t\n"), 0o600)
		}}
}

func openState(t *testing.T, dir string) (*store.Store, State) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(dir, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	state, ok, err := LoadState(context.Background(), st)
	if err != nil || !ok {
		t.Fatalf("recovery state: %v %v", ok, err)
	}
	return st, state
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestPrepare(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	c := newCluster(t, s, "prod")
	// A removal still pending when the backup was made.
	if err := c.st.AddDatabaseOrphan(ctx, store.DatabaseOrphan{TaskID: "dbm_old", NodeID: "node_2", Volume: "syncloud-db-db_x-m1", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.m.RunNow(ctx); err != nil {
		t.Fatal(err)
	}
	cand, err := Find(ctx, source(s), c.key)
	if err != nil {
		t.Fatal(err)
	}
	tg := newTarget(t)
	if err := os.MkdirAll(tg.dir, 0o700); err != nil { // the installer made it
		t.Fatal(err)
	}
	r, err := Prepare(ctx, cand, c.key, tg.options(s))
	if err != nil || r.Resumed {
		t.Fatal(r, err)
	}
	st, state := openState(t, tg.dir)
	if !state.Active || state.Drill || state.Source != "s3://backups/prod" || state.OldAddress != "198.51.100.1:7443" ||
		state.OldIP != "198.51.100.1" || state.NewIP != "203.0.113.50" || state.Phase != PhaseClaim ||
		state.NewAddress != "203.0.113.50:7443" || state.BackupAt.IsZero() || state.ID == "" || state.StartedAt.IsZero() {
		t.Errorf("state: %+v", state)
	}
	if !exists(filepath.Join(tg.dir, "controller.claim")) || !exists(filepath.Join(tg.dir, "local-rejoin.token")) || !exists(filepath.Join(tg.dir, "master.key")) {
		t.Error("claim, token or key missing")
	}
	if o, err := st.DatabaseOrphanByTask(ctx, "dbm_old"); err != nil || o.Volume != "" {
		t.Errorf("the volume would be removed: %+v %v", o, err)
	}
	// The connection uses what the person gave.
	box, _, err := secrets.LoadOrCreate(tg.dir)
	if err != nil {
		t.Fatal(err)
	}
	conns := s3.New(st, box)
	e, err := conns.Credentials(ctx, c.connID)
	if err != nil || e.AccessKeyID != "NEW" || e.SecretAccessKey != "new-secret" {
		t.Errorf("connection: %+v %v", e, err)
	}
	if view, _ := conns.Get(ctx, c.connID); view.Name != "recovery" {
		t.Errorf("connection name: %+v", view)
	}
	env, err := os.ReadFile(tg.env)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SYNCLOUD_DATA_DIR=" + tg.dir + "\n", "SYNCLOUD_PUBLIC_IP=203.0.113.50\n", "SYNCLOUD_AGENT_ADVERTISE=203.0.113.50:7443\n",
		"SYNCLOUD_ACME_EMAIL=ops@example.com\n", "SYNCLOUD_LISTEN=127.0.0.1:7070\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("env file lacks %q:\n%s", want, env)
		}
	}
	left, _ := filepath.Glob(tg.dir + "*")
	if len(left) != 1 {
		t.Errorf("work folders left: %v", left)
	}

	// Run again, as after a crash: it resumes and keeps the progress.
	state.Phase = "databases"
	if err := SaveState(ctx, st, state); err != nil {
		t.Fatal(err)
	}
	os.Remove(tg.env)
	newer := later(t, s, c, "prod", "2999")
	cand2, err := Find(ctx, source(s), c.key)
	if err != nil || cand2.Object != newer {
		t.Fatal(cand2.Object, err)
	}
	r, err = Prepare(ctx, cand2, c.key, tg.options(s))
	if err != nil || !r.Resumed {
		t.Fatalf("resume: %+v %v", r, err)
	}
	_, again := openState(t, tg.dir)
	if again.ID != state.ID || again.Phase != "databases" || !exists(tg.env) {
		t.Errorf("resumed state: %+v", again)
	}
	// Once finished, the server is a controller like any other.
	again.Active = false
	if err := SaveState(ctx, st, again); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(ctx, cand2, c.key, tg.options(s)); err == nil || !strings.Contains(err.Error(), "already has a controller") {
		t.Errorf("over a finished recovery: %v", err)
	}
}

func TestPrepareRefusesAndLeavesTheServerAlone(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	version.Version = "2.1.0"
	c := newCluster(t, s, "prod")
	cand, err := Find(ctx, source(s), c.key)
	version.Version = "dev"
	if err != nil {
		t.Fatal(err)
	}
	tg := newTarget(t)
	o := tg.options(s)
	o.Version = "2.0.3"
	if _, err := Prepare(ctx, cand, c.key, o); err == nil || !strings.Contains(err.Error(), "2.1.0") {
		t.Errorf("a backup from a newer release: %v", err)
	}
	if exists(tg.dir) || exists(tg.env) {
		t.Error("something was left")
	}
	// A server that already has a database.
	if err := os.MkdirAll(tg.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tg.dir, "syncloud.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o.Version = "2.1.0"
	if _, err := Prepare(ctx, cand, c.key, o); err == nil {
		t.Error("restored over a database")
	}
	entries, _ := os.ReadDir(tg.dir)
	if len(entries) != 1 || exists(tg.env) {
		t.Errorf("changed: %v", entries)
	}
	// A failure half way leaves no database behind.
	tg = newTarget(t)
	o = tg.options(s)
	o.Version = "2.1.0"
	o.Rejoin = func(string) error { return errors.New("disk full") }
	if _, err := Prepare(ctx, cand, c.key, o); err == nil {
		t.Error("a failure was ignored")
	}
	if left, _ := filepath.Glob(tg.dir + "*"); len(left) != 0 || exists(tg.env) {
		t.Errorf("left behind: %v", left)
	}
}

func TestPrepareDrillClaimsNothing(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	c := newCluster(t, s, "prod")
	cand, err := Find(ctx, source(s), c.key)
	if err != nil {
		t.Fatal(err)
	}
	before := s.Keys("backups")
	tg := newTarget(t)
	o := tg.options(s)
	o.Drill = true
	if _, err := Prepare(ctx, cand, c.key, o); err != nil {
		t.Fatal(err)
	}
	_, state := openState(t, tg.dir)
	if !state.Drill || exists(filepath.Join(tg.dir, "controller.claim")) {
		t.Errorf("a drill: %+v", state)
	}
	if after := s.Keys("backups"); len(after) != len(before) {
		t.Errorf("a drill wrote: %v", after)
	}
}

// From a downloaded file the storage access comes from the backup itself.
func TestPrepareFromAFile(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	c := newCluster(t, s, "prod")
	var b bytes.Buffer
	if err := c.m.WriteBundle(ctx, &b); err != nil {
		t.Fatal(err)
	}
	cand, err := FromBundle(b.Bytes(), "file.synbak", c.key)
	if err != nil {
		t.Fatal(err)
	}
	tg := newTarget(t)
	o := tg.options(s)
	o.Source = Source{}
	if _, err := Prepare(ctx, cand, c.key, o); err != nil {
		t.Fatal(err)
	}
	st, state := openState(t, tg.dir)
	box, _, _ := secrets.LoadOrCreate(tg.dir)
	e, err := s3.New(st, box).Credentials(ctx, c.connID)
	if err != nil || e.AccessKeyID != "OLD" || e.SecretAccessKey != "old-secret" || state.Source != "file.synbak" {
		t.Errorf("%+v %v %+v", e, err, state)
	}
	if _, err := FromBundle(b.Bytes(), "file.synbak", "SYNRK-AAAA"); !errors.Is(err, ErrWrongKey) {
		t.Errorf("a wrong key: %v", err)
	}
}

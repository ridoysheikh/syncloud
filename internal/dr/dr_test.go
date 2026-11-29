package dr

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/regstorage"
)

type fakeBackups struct {
	standby string
	rec     bool
	cfg     *backup.Config
	status  backup.Status
}

func (f *fakeBackups) Recovery() (backup.Storage, bool) {
	return backup.Storage{EndpointID: "s3e_1", Bucket: "rec", Prefix: "prod"}, f.rec
}
func (f *fakeBackups) Config() (backup.Config, bool) {
	if f.cfg == nil {
		return backup.Config{}, false
	}
	return *f.cfg, true
}
func (f *fakeBackups) Status() backup.Status   { return f.status }
func (f *fakeBackups) Standby() (string, bool) { return f.standby, f.standby != "" }

type fakeDBs struct {
	items       []Item
	unprotected []string
	protected   []string
	rolling     bool
	broken      string
	tried       []string
}

func (f *fakeDBs) ProtectionItems(context.Context) []Item { return f.items }
func (f *fakeDBs) UnprotectedIDs(context.Context) []string {
	var out []string
	for _, id := range f.unprotected {
		if !contains(f.protected, id) {
			out = append(out, id)
		}
	}
	return out
}
func (f *fakeDBs) Protect(_ context.Context, id string) error {
	f.tried = append(f.tried, id)
	if id == f.broken {
		return errors.New("its node is not allowed")
	}
	f.protected = append(f.protected, id)
	return nil
}
func (f *fakeDBs) Rolling(context.Context) bool { return f.rolling }

type fakeRegistry struct {
	st     regstorage.Status
	starts []regstorage.Target
	fail   error
}

func (f *fakeRegistry) Status(context.Context) regstorage.Status { return f.st }
func (f *fakeRegistry) Start(_ context.Context, to regstorage.Target, _ string) (regstorage.Status, error) {
	f.starts = append(f.starts, to)
	return f.st, f.fail
}

type fakeGit struct {
	on        bool
	at, tried time.Time
	err       error
}

func (f *fakeGit) Status() gitserver.Status                 { return gitserver.Status{Enabled: f.on} }
func (f *fakeGit) DumpState() (time.Time, time.Time, error) { return f.at, f.tried, f.err }

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func newTest(now time.Time) (*Manager, *fakeBackups, *fakeDBs, *fakeRegistry, *fakeGit) {
	b := &fakeBackups{rec: true, cfg: &backup.Config{EndpointID: "s3e_1", Endpoint: "https://s3.example.com", Bucket: "rec", IntervalMinutes: 60}}
	ok := now.Add(-30 * time.Minute)
	b.status.LastSuccessAt = &ok
	d := &fakeDBs{}
	r := &fakeRegistry{st: regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverS3}}}
	g := &fakeGit{}
	m := New(b, d, r, g, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.now = func() time.Time { return now }
	return m, b, d, r, g
}

func byKind(items []Item, kind string) Item {
	for _, it := range items {
		if it.Kind == kind {
			return it
		}
	}
	return Item{}
}

func TestItems(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	m, b, d, r, g := newTest(now)
	d.items = []Item{{Kind: "postgres", ID: "db_1", Name: "orders", State: StateProtected}}
	items := m.Items(ctx)
	if it := byKind(items, "controller"); it.State != StateProtected {
		t.Errorf("controller: %+v", it)
	}
	if it := byKind(items, "registry"); it.State != StateProtected {
		t.Errorf("registry: %+v", it)
	}
	if it := byKind(items, "postgres"); it.Name != "orders" {
		t.Errorf("databases are listed: %+v", items)
	}
	if it := byKind(items, "gitserver"); it.Kind != "" {
		t.Errorf("an off Git server is listed: %+v", it)
	}

	old := now.Add(-3 * time.Hour)
	b.status.LastSuccessAt = &old
	if it := byKind(m.Items(ctx), "controller"); it.State != StateAtRisk {
		t.Errorf("a stale controller backup: %+v", it)
	}
	b.status.LastSuccessAt = nil
	b.cfg.Endpoint = "http://10.91.1.2:9000"
	ok := now.Add(-time.Minute)
	b.status.LastSuccessAt = &ok
	if it := byKind(m.Items(ctx), "controller"); it.State != StateAtRisk {
		t.Errorf("storage inside the cluster: %+v", it)
	}
	b.cfg, b.rec = nil, false
	if it := byKind(m.Items(ctx), "controller"); it.State != StateAtRisk {
		t.Errorf("no backups: %+v", it)
	}

	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverDisk}}
	if it := byKind(m.Items(ctx), "registry"); it.State != StateAtRisk {
		t.Errorf("registry on disk: %+v", it)
	}

	b.rec = true
	g.on, g.at = true, now.Add(-2*time.Hour)
	if it := byKind(m.Items(ctx), "gitserver"); it.State != StateProtected {
		t.Errorf("git dumped 2 h ago: %+v", it)
	}
	g.at = now.Add(-72 * time.Hour)
	if it := byKind(m.Items(ctx), "gitserver"); it.State != StateAtRisk {
		t.Errorf("git dumped 3 days ago: %+v", it)
	}
}

func TestTickProtectsOneAtATime(t *testing.T) {
	ctx := context.Background()
	m, _, d, _, _ := newTest(time.Now())
	d.unprotected = []string{"db_1", "db_2"}
	m.Tick(ctx)
	if len(d.protected) != 1 || d.protected[0] != "db_1" {
		t.Fatalf("first tick: %v", d.protected)
	}
	d.rolling = true
	m.Tick(ctx)
	if len(d.protected) != 1 {
		t.Fatalf("protected while rolling: %v", d.protected)
	}
	d.rolling = false
	m.Tick(ctx)
	if len(d.protected) != 2 {
		t.Fatalf("second tick: %v", d.protected)
	}
}

func TestTickMovesRegistryOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	m, _, _, r, _ := newTest(now)
	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverDisk}}
	r.fail = errors.New("the registry is not running")
	m.Tick(ctx)
	if len(r.starts) != 1 || r.starts[0].Driver != regstorage.DriverS3 || r.starts[0].Endpoint != "s3e_1" ||
		r.starts[0].Bucket != "rec" || r.starts[0].Prefix != "prod/syncloud-registry" {
		t.Fatalf("starts: %+v", r.starts)
	}
	m.Tick(ctx)
	if len(r.starts) != 1 {
		t.Fatalf("retried at once: %+v", r.starts)
	}
	if it := byKind(m.Items(ctx), "registry"); it.State != StateAtRisk || it.Reason == "" {
		t.Errorf("the failure is shown: %+v", it)
	}
	m.now = func() time.Time { return now.Add(7 * time.Hour) }
	m.Tick(ctx)
	if len(r.starts) != 2 {
		t.Fatalf("not retried after 6 h: %+v", r.starts)
	}
	// Moved back to disk by a person: left there.
	r.starts, r.fail = nil, nil
	r.st.Switch = &regstorage.Switch{To: regstorage.Target{Driver: regstorage.DriverDisk}, State: "succeeded", Actor: "usr_1"}
	m.now = func() time.Time { return now.Add(20 * time.Hour) }
	m.Tick(ctx)
	if len(r.starts) != 0 {
		t.Errorf("moved against a person's choice: %+v", r.starts)
	}
}

// A database whose backups cannot be turned on does not hold back the rest.
func TestTickMovesPastAFailingDatabase(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	m, _, d, _, _ := newTest(now)
	d.unprotected, d.broken = []string{"db_1", "db_2"}, "db_1"
	m.Tick(ctx)
	if !slices.Equal(d.tried, []string{"db_1", "db_2"}) || !slices.Equal(d.protected, []string{"db_2"}) {
		t.Fatalf("tried %v, protected %v", d.tried, d.protected)
	}
	m.Tick(ctx)
	if len(d.tried) != 2 {
		t.Fatalf("retried at once: %v", d.tried)
	}
	m.now = func() time.Time { return now.Add(2 * time.Hour) }
	m.Tick(ctx)
	if len(d.tried) != 3 || d.tried[2] != "db_1" {
		t.Errorf("not retried later: %v", d.tried)
	}
}

// Images are not moved into storage that would be lost with the cluster.
func TestRegistryStaysOutOfStorageInsideTheCluster(t *testing.T) {
	ctx := context.Background()
	m, b, _, r, _ := newTest(time.Now())
	b.cfg.Endpoint = "http://minio.production.shop.syncloud.internal:9000"
	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverDisk}}
	m.Tick(ctx)
	if len(r.starts) != 0 {
		t.Fatalf("moved: %+v", r.starts)
	}
	if it := byKind(m.Items(ctx), "registry"); it.State != StateAtRisk || !strings.Contains(it.Reason, "on this cluster") {
		t.Errorf("on disk: %+v", it)
	}
	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverS3, Endpoint: "s3e_1"}}
	if it := byKind(m.Items(ctx), "registry"); it.State != StateAtRisk || !strings.Contains(it.Reason, "on this cluster") {
		t.Errorf("already there: %+v", it)
	}
}

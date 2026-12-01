package nodepool

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

type dbPool struct {
	m       *Manager
	st      *store.Store
	p       store.NodePool
	spec    Spec
	deleted *int
	now     time.Time
}

func newDBPool(t *testing.T, names ...string) *dbPool {
	t.Helper()
	ctx := context.Background()
	deleted := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(r.Method+r.URL.Path+string(body), "delete") || r.Method == http.MethodDelete {
			deleted++
		}
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	reg := nodes.NewRegistry(st, bus, log)
	box, _ := secrets.New(make([]byte, 32))
	m := New(st, box, reg, workload.NewManager(st, nil, reg, nil, bus, log), bus, log)
	f := &dbPool{m: m, st: st, deleted: &deleted, now: time.Now().UTC().Truncate(time.Second)}
	m.now = func() time.Time { return f.now }
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp_1", Name: "hook", Type: "webhook",
		ConfigEnc: m.SealProvider("cp_1", cloud.Config{URL: srv.URL}), CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	f.spec = Spec{Autoscale: true, ScaleInAfter: 30}
	f.spec.defaults()
	f.p = store.NodePool{ID: "pool_1", Name: "auto", Role: "worker", ProviderID: "cp_1", Spec: "{}", Max: 5, CreatedAt: f.now, UpdatedAt: f.now}
	if err := st.PutNodePool(ctx, f.p); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable, pool_id) VALUES (?, ?, ?, '{}', ?, ?, ?, 1, ?)`,
			n, n, store.NodeReady, n, f.now.Unix(), f.now.Unix(), f.p.ID); err != nil {
			t.Fatal(err)
		}
		reg.Added(store.Node{ID: n, Name: n, Status: store.NodeReady, StatusAt: f.now, Schedulable: true, PoolID: f.p.ID})
		reg.Connected(ctx, n, nodes.Info{CPUCores: 4, MemoryBytes: 8 << 30})
		if err := st.PutPoolServer(ctx, store.PoolServer{PoolID: f.p.ID, ServerID: "srv-" + n, Name: n, State: "joined", NodeID: n, CreatedAt: f.now, UpdatedAt: f.now}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// database puts a member of a new database on a node.
func (f *dbPool) database(t *testing.T, node string) {
	t.Helper()
	ctx := context.Background()
	if err := f.st.CreateDatabase(ctx, store.Database{ID: "db_" + node, Name: "orders-" + node, Engine: "postgres", Spec: "{}", State: "{}", Secrets: []byte("x"), CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.CreateDatabaseMember(ctx, store.DatabaseMember{ID: "dbm_" + node, DatabaseID: "db_" + node, Kind: "data", NodeID: node, Desired: "running", State: store.TaskRunning, CreatedAt: f.now}); err != nil {
		t.Fatal(err)
	}
}

// idle runs scale-in until a server has been underused long enough.
func (f *dbPool) idle(t *testing.T) {
	t.Helper()
	for range 2 {
		f.m.maybeScaleIn(context.Background(), f.p, f.spec, f.m.reg.List())
		f.now = f.now.Add(31 * time.Second)
	}
}

// A database's data is on its server's disk, so an underused server that
// holds a database member is not removed.
func TestScaleInKeepsDatabaseServers(t *testing.T) {
	f := newDBPool(t, "auto-a", "auto-b")
	f.database(t, "auto-a")
	f.idle(t)
	if _, ok := f.m.Draining()["auto-a"]; ok {
		t.Fatal("the server holding a database is being removed")
	}
	if _, ok := f.m.Draining()["auto-b"]; !ok {
		t.Errorf("the empty server is not removed: %v", f.m.Draining())
	}
}

func TestScaleInWithOnlyDatabaseServers(t *testing.T) {
	f := newDBPool(t, "auto-a")
	f.database(t, "auto-a")
	f.idle(t)
	if len(f.m.Draining()) != 0 {
		t.Errorf("draining %v", f.m.Draining())
	}
}

// A database member that is on a server already being removed stops the
// removal: the server stays and takes tasks again.
func TestDrainWithADatabaseIsCancelled(t *testing.T) {
	ctx := context.Background()
	f := newDBPool(t, "auto-a")
	f.idle(t)
	if len(f.m.Draining()) != 1 {
		t.Fatalf("not draining: %v", f.m.Draining())
	}
	f.database(t, "auto-a")
	servers, _ := f.st.ListPoolServers(ctx, f.p.ID)
	prov, err := f.m.Provider(ctx, f.p.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	f.m.finishDrains(ctx, f.p, prov, servers)
	if *f.deleted != 0 {
		t.Error("the cloud provider was asked to delete the server")
	}
	if v, ok := f.m.reg.Get("auto-a"); !ok || v.Draining || !v.Schedulable {
		t.Errorf("the server: present %v, %+v", ok, v)
	}
	if left, _ := f.st.ListPoolServers(ctx, f.p.ID); len(left) != 1 {
		t.Errorf("the server's record is gone: %v", left)
	}
	if len(f.m.Draining()) != 0 {
		t.Errorf("still draining: %v", f.m.Draining())
	}
}

// The same removal without a database goes through (the check above can fail).
func TestDrainWithoutADatabaseDeletesTheServer(t *testing.T) {
	ctx := context.Background()
	f := newDBPool(t, "auto-a")
	f.idle(t)
	servers, _ := f.st.ListPoolServers(ctx, f.p.ID)
	prov, err := f.m.Provider(ctx, f.p.ProviderID)
	if err != nil {
		t.Fatal(err)
	}
	f.m.finishDrains(ctx, f.p, prov, servers)
	if *f.deleted != 1 {
		t.Errorf("delete calls: %d", *f.deleted)
	}
	if _, ok := f.m.reg.Get("auto-a"); ok {
		t.Error("the node is still there")
	}
}

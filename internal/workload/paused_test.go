package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A service a move pauses runs no tasks and keeps its desired count, so that
// it comes back as it was.
func TestPausedServiceStops(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	reg := nodes.NewRegistry(st, bus, log)
	reg.Added(store.Node{ID: "node_1", Name: "ctl-0", Status: store.NodeReady, StatusAt: time.Now()})
	reg.Connected(ctx, "node_1", nodes.Info{})
	m := NewManager(st, agentgw.New(st, reg, log), reg, nil, bus, log)
	paused := true
	m.Paused = func(id string) bool { return paused && id == "svc_1" }
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateService(ctx, store.Service{ID: "svc_1", EnvironmentID: "env_1", Name: "web", DesiredCount: 1, CreatedAt: now}, `{"image":"nginx:1.27"}`, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, info, cert_serial, created_at, status_at, schedulable) VALUES ('node_1', 'ctl-0', 'ready', '{}', 'x', 0, 0, 1)`); err != nil {
		t.Fatal(err)
	}
	tk := store.Task{ID: TaskIDPrefix + "a", ServiceID: "svc_1", NodeID: "node_1", Revision: 1, Desired: "running", State: store.TaskRunning, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTask(ctx, tk); err != nil {
		t.Fatal(err)
	}
	m.reconcile(ctx, "svc_1")
	if got, err := st.TaskByID(ctx, tk.ID); err != nil || got.Desired == "running" {
		t.Fatalf("task: %+v %v", got, err)
	}
	if tasks, err := st.ServiceTasks(ctx, "svc_1", 0); err != nil || len(tasks) != 0 {
		t.Fatalf("a task was started: %+v %v", tasks, err)
	}
	sv, _ := st.ServiceByID(ctx, "svc_1")
	if sv.DesiredCount != 1 || !strings.Contains(sv.Status, "moves") {
		t.Errorf("desired %d, status %q", sv.DesiredCount, sv.Status)
	}
	paused = false
	m.reconcile(ctx, "svc_1")
	if sv, _ = st.ServiceByID(ctx, "svc_1"); strings.Contains(sv.Status, "moves") {
		t.Errorf("after the pause: status %q", sv.Status)
	}
}

package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// While most servers are silent their tasks stay theirs: replacing them would
// move everything off healthy servers when only the controller is cut off.
func TestHeldNodeKeepsItsTasks(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	// Both servers were silent already when the controller started.
	for _, id := range []string{"w1", "w2"} {
		if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at, last_seen_at) VALUES (?, ?, 'not_ready', ?, ?, ?, ?)`,
			"node_"+id, id, "s-"+id, now.Unix(), now.Unix(), now.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	reg := nodes.NewRegistry(st, bus, log)
	reg.LocalName = "ctl-0"
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	m := NewManager(st, agentgw.New(st, reg, log), reg, nil, bus, log)
	v, _, err := m.Apply(ctx, env, "web", Spec{Image: "nginx:1.27"}, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Scale(ctx, v.ID, 2, "test"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"w1", "w2"} {
		if err := st.CreateTask(ctx, store.Task{ID: "task_" + id, ServiceID: v.ID, Revision: v.Revision, NodeID: "node_" + id,
			Desired: "running", State: store.TaskRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	m.reconcile(ctx, v.ID)
	tasks, err := st.ServiceTasks(ctx, v.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("%d tasks, want the same 2", len(tasks))
	}
	for _, tk := range tasks {
		if tk.Desired != "running" {
			t.Errorf("%s on a held node: desired %q", tk.ID, tk.Desired)
		}
	}
}

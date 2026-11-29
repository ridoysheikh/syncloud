package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A service held by a recovery starts and stops nothing, and says why;
// containers nobody here knows are left alone.
func TestHeldServiceStartsNoTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	m := NewManager(st, nil, nodes.NewRegistry(st, bus, log), nil, bus, log)
	m.ServiceHeld = func(context.Context, string) (string, bool) { return "waiting for orders to be recovered", true }
	m.Hold = func(string) bool { return true }
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateService(ctx, store.Service{ID: "svc_1", EnvironmentID: "env_1", Name: "web", DesiredCount: 2, CreatedAt: now}, `{"image":"nginx:1.27"}`, "test"); err != nil {
		t.Fatal(err)
	}
	// A task on a node that is gone would normally be replaced.
	tk := store.Task{ID: TaskIDPrefix + "a", ServiceID: "svc_1", Revision: 1, Desired: "running", State: store.TaskRunning, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTask(ctx, tk); err != nil {
		t.Fatal(err)
	}
	m.reconcile(ctx, "svc_1")
	tasks, err := st.ServiceTasks(ctx, "svc_1", 0)
	if err != nil || len(tasks) != 1 || tasks[0].Desired != "running" {
		t.Fatalf("tasks: %+v %v", tasks, err)
	}
	sv, _ := st.ServiceByID(ctx, "svc_1")
	if !strings.Contains(sv.Status, "waiting for orders") {
		t.Errorf("status %q", sv.Status)
	}
	m.onTaskStatus(store.Node{ID: "node_1"}, &agentv1.TaskStatus{TaskId: TaskIDPrefix + "unknown", State: agentv1.TaskState_TASK_STATE_RUNNING})
	m.rebalanceOnce(ctx)
	m.checkImages(ctx)
}

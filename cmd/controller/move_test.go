package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestMoveFacts(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web", "api"} {
		if err := st.CreateService(ctx, store.Service{ID: "svc_" + name, EnvironmentID: "env_1", Name: name, DesiredCount: 1, CreatedAt: now}, `{"image":"nginx:1.27"}`, "test"); err != nil {
			t.Fatal(err)
		}
	}
	c := moveCluster{
		st: st,
		nodes: func() []nodes.View {
			return []nodes.View{
				{ID: "n0", Name: LocalNodeName, Connected: true, Status: store.NodeReady},
				{ID: "n1", Name: "w1", Connected: true, Status: store.NodeReady},
				{ID: "n2", Name: "old", Connected: true, Status: store.NodeReady},
				{ID: "n3", Name: "gone", Status: store.NodeNotReady},
			}
		},
		volumes:   func() map[string]map[string]bool { return map[string]map[string]bool{"n1": {}} },
		databases: func(context.Context) ([]move.Database, error) { return []move.Database{{Name: "orders"}}, nil },
		protection: func(context.Context) []dr.Item {
			return []dr.Item{{Kind: "controller", Name: "Controller", State: dr.StateProtected},
				{Kind: "registry", Name: "Registry", State: dr.StateAtRisk, Reason: "kept on this server"}}
		},
		standby:    func() (string, bool) { return "", false },
		recovering: func() bool { return false },
	}
	f, err := c.Facts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f.Standby != "" || f.Recovering || !slices.Equal(f.Offline, []string{"gone"}) || !slices.Equal(f.Outdated, []string{"old"}) ||
		len(f.AtRisk) != 1 || !strings.Contains(f.AtRisk[0], "kept on this server") || len(f.Busy) != 0 || len(f.Databases) != 1 {
		t.Fatalf("%+v", f)
	}
	if err := st.StartDeployment(ctx, store.Deployment{ID: "dep_1", ServiceID: "svc_web", ToRev: 1, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, store.JobRun{ID: "run_1", EnvironmentID: "env_1", ServiceID: "svc_api", Spec: "{}", Status: store.RunRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	c.standby = func() (string, bool) { return "replaced", true }
	c.recovering = func() bool { return true }
	if f, err = c.Facts(ctx); err != nil {
		t.Fatal(err)
	}
	busy := strings.Join(f.Busy, "; ")
	if f.Standby != "replaced" || !f.Recovering || len(f.Busy) != 2 || !strings.Contains(busy, "web") || !strings.Contains(busy, "api") {
		t.Errorf("%+v", f)
	}
}

// Taking a handed-over controller back ends its move: it carries on.
func TestTakeOwnershipEndsTheMove(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db := filepath.Join(dir, "syncloud.db")
	st, err := store.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, move.SettingState, `{"id":"mov_1","state":"committed"}`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := run([]string{"take-ownership", "--data-dir", dir}); err != nil {
		t.Fatal(err)
	}
	if st, err = store.Open(ctx, db); err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok, _ := st.GetSetting(ctx, move.SettingState); ok {
		t.Error("the controller stays retired")
	}
}

// A controller whose own server has not joined has no database on it: the
// move's checks, which the dashboard asks for, must still answer.
func TestMoveListWithoutOwnNode(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := moveDatabases{st: st, m: dbs.New(st, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler))}
	list, err := a.MoveList(ctx)
	if err != nil || len(list) != 0 {
		t.Fatalf("MoveList = %v, %v; want none and no error", list, err)
	}
}

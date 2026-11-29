package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// The recovery is told which servers run a service, so that it starts none
// before they have found this controller.
func TestRecoveryServicesNameTheirServers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for id, name := range map[string]string{"node_a": "w1", "node_b": "w2"} {
		must(st.CreateJoinToken(ctx, store.JoinToken{ID: "jt_" + id, TokenHash: id, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}))
		must(st.JoinNode(ctx, id, store.Node{ID: id, Name: name, CertSerial: id, CreatedAt: now}, now))
	}
	must(st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}))
	must(st.CreateService(ctx, store.Service{ID: "svc_web", EnvironmentID: "env_1", Name: "web", Revision: 1, DesiredCount: 2, CreatedAt: now, UpdatedAt: now}, `{"image":"nginx:1.27"}`, "test"))
	for id, task := range map[string][2]string{"task_1": {"node_a", "running"}, "task_2": {"node_a", "running"}, "task_3": {"node_b", "stopped"}} {
		must(st.CreateTask(ctx, store.Task{ID: id, ServiceID: "svc_web", Revision: 1, NodeID: task[0], Desired: task[1], State: store.TaskRunning, CreatedAt: now}))
	}
	apps := recoveryApps{st: st, wl: workload.NewManager(st, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))}
	got, err := apps.Services(ctx)
	must(err)
	if len(got) != 1 || !slices.Equal(got[0].Nodes, []recovery.Node{{ID: "node_a", Name: "w1"}}) {
		t.Errorf("%+v", got)
	}
}

func TestImageReference(t *testing.T) {
	for image, want := range map[string][2]string{
		"@registry/shop/api:abc123":             {"shop/api", "abc123"},
		"@registry/shop/api":                    {"shop/api", "latest"},
		"@registry/shop/api@sha256:00ff":        {"shop/api", "sha256:00ff"},
		"@registry/shop/api:abc123@sha256:00ff": {"shop/api", "sha256:00ff"},
		"nginx:1.27":                            {"", ""},
		"@build":                                {"", ""},
	} {
		repo, ref := imageReference(image, "")
		if repo != want[0] || ref != want[1] {
			t.Errorf("%s: %q %q", image, repo, ref)
		}
	}
	// The version pinned at deploy time is what has to be there.
	if repo, ref := imageReference("@registry/shop/api:v1", "sha256:11"); repo != "shop/api" || ref != "sha256:11" {
		t.Errorf("pinned: %q %q", repo, ref)
	}
}

package builds

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/jobs"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// After-build checks run in the image that was just built, although the
// service's current revision is pinned to the digest of the image it runs.
func TestChecksRunInTheNewImage(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	sv := store.Service{ID: "svc_1", EnvironmentID: env.ID, Name: "web", DesiredCount: 1, CreatedAt: now}
	running := `{"image":"@registry/shop/web:old","imageDigest":"sha256:` + strings.Repeat("a", 64) + `"}`
	if err := st.CreateService(ctx, sv, running, "test"); err != nil {
		t.Fatal(err)
	}
	if sv, err = st.ServiceByID(ctx, sv.ID); err != nil {
		t.Fatal(err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	reg := nodes.NewRegistry(st, bus, log)
	wl := workload.NewManager(st, nil, reg, nil, bus, log)
	box, _ := secrets.New(make([]byte, 32))
	m := New(st, box, jobs.NewManager(st, nil, wl, reg, bus, log), wl, nil, bus, log, Config{})

	b := store.Build{ID: "bld_1", ServiceID: sv.ID, SHA: strings.Repeat("b", 40), Ref: "refs/heads/main", Trigger: "manual",
		Status: BuildBuilding, Image: "@registry/shop/web:bbbbbbbbbbbb", CreatedAt: now}
	if err := st.CreateBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	m.startCheck(ctx, b, []string{"./smoke.sh"})

	checking, err := st.BuildsByStatus(ctx, BuildChecking)
	if err != nil || len(checking) != 1 {
		t.Fatalf("builds being checked: %v %v", checking, err)
	}
	run, err := st.RunByID(ctx, checking[0].CheckRunID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := workload.ParseSpec(run.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.ImageRef(); got != b.Image {
		t.Errorf("the checks run in %s, want the new image %s", got, b.Image)
	}
}

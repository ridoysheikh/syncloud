package workload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/imageref"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A tag that moves: revisions pin the digest it points to; config changes
// keep the pin, redeploys and image auto-deploys take the newest push.
func TestImagePinningAndAutoDeploy(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	m := NewManager(st, nil, nodes.NewRegistry(st, bus, log), nil, bus, log)
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	if err := st.SetEnvironmentPolicy(ctx, env.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	registry := map[string]string{"acme/app:latest": "sha256:aaa"}
	var unreachable bool
	m.ResolveDigest = func(_ context.Context, image string) (string, error) {
		if unreachable {
			return "", errors.New("dial tcp: no route to host")
		}
		if d, ok := registry[image]; ok {
			return d, nil
		}
		return "", fmt.Errorf("%w: %s", imageref.ErrNotFound, image)
	}
	current := func() (store.Service, Spec) {
		t.Helper()
		sv, err := st.ServiceByName(ctx, env.ID, "app")
		if err != nil {
			t.Fatal(err)
		}
		s, err := m.SpecFor(ctx, sv.ID, sv.Revision)
		if err != nil {
			t.Fatal(err)
		}
		return sv, s
	}

	if _, _, err := m.Apply(ctx, env, "app", Spec{Image: "acme/app:latest"}, 1, "u"); err != nil {
		t.Fatal(err)
	}
	sv, s := current()
	if s.ImageDigest != "sha256:aaa" || s.ImageRef() != "acme/app:latest@sha256:aaa" {
		t.Fatalf("not pinned: %+v", s)
	}
	if ts := TaskSpec(sv, s, store.Task{ID: "t_1"}); ts.Image != "acme/app:latest@sha256:aaa" {
		t.Errorf("task runs %s", ts.Image)
	}

	// A push of the same tag; a config change does not take it.
	registry["acme/app:latest"] = "sha256:bbb"
	s.Env = map[string]string{"A": "1"}
	if _, _, err := m.Apply(ctx, env, "app", s, -1, "u"); err != nil {
		t.Fatal(err)
	}
	if _, s := current(); s.ImageDigest != "sha256:aaa" {
		t.Errorf("a config change upgraded the image: %s", s.ImageDigest)
	}
	// A redeploy does.
	if _, err := m.Redeploy(ctx, sv.ID, "u", false); err != nil {
		t.Fatal(err)
	}
	if _, s := current(); s.ImageDigest != "sha256:bbb" {
		t.Errorf("redeploy kept %s", s.ImageDigest)
	}

	// Auto-deploy: nothing new, then a push.
	up, err := m.DeployNewImage(ctx, sv.ID, "image-watch")
	if err != nil || up.Deployed {
		t.Fatalf("no new push: %+v %v", up, err)
	}
	registry["acme/app:latest"] = "sha256:ccc"
	if up, err := m.DeployNewImage(ctx, sv.ID, "image-watch"); err != nil || !up.Deployed || up.Digest != "sha256:ccc" {
		t.Fatalf("push: %+v %v", up, err)
	}
	if _, s := current(); s.ImageDigest != "sha256:ccc" {
		t.Errorf("auto-deploy kept %s", s.ImageDigest)
	}
	ds, _ := st.ListDeployments(ctx, sv.ID, 1, "")
	if len(ds) == 0 || ds[0].Trigger != store.TriggerImage {
		t.Errorf("deployment trigger: %+v", ds)
	}

	// The environment's policy applies.
	if err := st.SetEnvironmentPolicy(ctx, env.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	registry["acme/app:latest"] = "sha256:ddd"
	if _, err := m.DeployNewImage(ctx, sv.ID, "image-watch"); err == nil {
		t.Error("deployed to an environment that deploys by hand")
	}

	// A registry that is down never blocks a deploy; a missing tag does.
	unreachable = true
	s.Env = map[string]string{"A": "2"}
	if _, _, err := m.Apply(ctx, env, "app", s, -1, "u"); err != nil {
		t.Errorf("registry down blocked a config change: %v", err)
	}
	unreachable = false
	if _, _, err := m.Apply(ctx, env, "app", Spec{Image: "acme/typo:latest"}, -1, "u"); err == nil {
		t.Error("an image that does not exist was accepted")
	}
	// An image that names its digest is used as it is.
	if _, _, err := m.Apply(ctx, env, "app", Spec{Image: "acme/app@sha256:fff"}, -1, "u"); err != nil {
		t.Fatal(err)
	}
	if _, s := current(); s.ImageDigest != "" || s.ImageRef() != "acme/app@sha256:fff" {
		t.Errorf("digest reference: %+v", s)
	}
	if sv, _ := current(); m.Watchable(ctx, sv) == nil {
		t.Error("a digest reference is watchable")
	}
}

// Images in the built-in registry are followed from the registry_tags table,
// which pushes keep current: the registry (billed S3 requests) is asked only
// as a backstop.
func TestImageWatchFollowsTheRecordedPushes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	m := NewManager(st, nil, nodes.NewRegistry(st, bus, log), nil, bus, log)
	now := time.Now().UTC().Truncate(time.Second)
	m.now = func() time.Time { return now }
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	if err := st.SetEnvironmentPolicy(ctx, env.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	digest, asked, down := "sha256:aaa", 0, false
	m.ResolveDigest = func(context.Context, string) (string, error) {
		asked++
		if down {
			return "", errors.New("dial tcp: no route to host")
		}
		return digest, nil
	}
	// Two services run the same tag.
	names := []string{"api", "worker"}
	for _, n := range names {
		if _, _, err := m.Apply(ctx, env, n, Spec{Image: "@registry/acme/app:latest"}, 1, "u"); err != nil {
			t.Fatal(err)
		}
		sv, err := st.ServiceByName(ctx, env.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.PutImageWatchSettings(ctx, sv.ID, true, DefaultImagePoll, now); err != nil {
			t.Fatal(err)
		}
	}
	event := func(id, action, tag, d string) {
		t.Helper()
		_, err := st.RecordRegistryEvents(ctx, []store.RegistryEvent{{EventID: id, At: now, Action: action, Repository: "acme/app", Tag: tag, Digest: d}})
		if err != nil {
			t.Fatal(err)
		}
	}
	// tick runs the watcher once, after wait; it returns how often the
	// registry was asked.
	tick := func(wait time.Duration) int {
		t.Helper()
		now = now.Add(wait)
		before := asked
		m.checkImages(ctx)
		return asked - before
	}
	runs := func(want string) {
		t.Helper()
		for _, n := range names {
			sv, err := st.ServiceByName(ctx, env.ID, n)
			if err != nil {
				t.Fatal(err)
			}
			s, err := m.SpecFor(ctx, sv.ID, sv.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if s.ImageDigest != want {
				t.Errorf("%s runs %s, want %s", n, s.ImageDigest, want)
			}
		}
	}

	if n := tick(imageWatchTick); n != 0 {
		t.Errorf("the deploy just read the tag: asked %d times", n)
	}

	// A push is recorded; both services take it without asking the registry.
	// The registry reports a push before it has moved the tag, so asking it
	// now would still answer the old digest.
	event("e1", "push", "latest", "sha256:bbb")
	if n := tick(imageWatchTick); n != 0 {
		t.Errorf("a recorded push: asked %d times", n)
	}
	runs("sha256:bbb")

	// A notification can be lost: the tag is read once an hour, once for all
	// the services that run it.
	digest = "sha256:ccc"
	if n := tick(imageSafetyCheck); n != 1 {
		t.Errorf("safety check: asked %d times, want 1", n)
	}
	runs("sha256:ccc")

	// With no record of the tag the registry is asked, and a failure is not
	// retried at every tick.
	event("e2", "delete", "", "sha256:ccc")
	down, digest = true, "sha256:ddd"
	if n := tick(imageRetry); n != 1 {
		t.Errorf("no record: asked %d times, want 1", n)
	}
	if n := tick(imageWatchTick); n != 0 {
		t.Errorf("retried at once: asked %d times", n)
	}
	down = false
	if n := tick(imageRetry); n != 1 {
		t.Errorf("retry: asked %d times, want 1", n)
	}
	runs("sha256:ddd")
}

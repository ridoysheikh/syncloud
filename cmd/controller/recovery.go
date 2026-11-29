package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/builds"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	dockerregistry "github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// What the recovery runner works through (Phase 29c).

// nodeWait is how long a recovery waits for a node that may hold data.
func nodeWait() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("SYNCLOUD_RECOVERY_NODE_WAIT")); err == nil && d >= 0 {
		return d
	}
	return 10 * time.Minute
}

type recoveryApps struct {
	st *store.Store
	wl *workload.Manager
}

func (a recoveryApps) Services(ctx context.Context) ([]recovery.Service, error) {
	all, err := a.st.ListServices(ctx)
	if err != nil {
		return nil, err
	}
	list, err := a.st.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, n := range list {
		names[n.ID] = n.Name
	}
	var out []recovery.Service
	for _, sv := range all {
		if sv.Deleting {
			continue
		}
		spec, err := a.wl.SpecFor(ctx, sv.ID, sv.Revision)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sv.Name, err)
		}
		env := slices.Collect(maps.Values(spec.Env))
		env = append(env, slices.Collect(maps.Values(spec.SharedEnv))...)
		tasks, err := a.st.ServiceTasks(ctx, sv.ID, 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sv.Name, err)
		}
		var runs []recovery.Node
		for _, t := range tasks {
			n := recovery.Node{ID: t.NodeID, Name: names[t.NodeID]}
			// A server that was removed is not waited for.
			if t.Desired == "running" && n.Name != "" && !slices.Contains(runs, n) {
				runs = append(runs, n)
			}
		}
		out = append(out, recovery.Service{ID: sv.ID, Name: sv.Project + "/" + sv.Environment + "/" + sv.Name,
			EnvironmentID: sv.EnvironmentID, Desired: sv.DesiredCount, Env: env, Nodes: runs})
	}
	return out, nil
}

func (a recoveryApps) Serving(ctx context.Context, id string) bool {
	v, err := a.wl.ServiceView(ctx, id)
	return err == nil && v.DesiredCount > 0 && v.Running >= v.DesiredCount
}

func (a recoveryApps) Enqueue(id string) { a.wl.Enqueue(id) }

// imageReference is the repository and tag or digest of an image in the
// built-in registry ("", "" for any other). pinned is the digest the
// revision was deployed with.
func imageReference(image, pinned string) (repo, ref string) {
	path, ok := strings.CutPrefix(image, "@registry/")
	if !ok {
		return "", ""
	}
	if i := strings.IndexByte(path, '@'); i >= 0 {
		path, ref = path[:i], path[i+1:]
	}
	if i := strings.LastIndexByte(path, ':'); i > strings.LastIndexByte(path, '/') {
		if ref == "" {
			ref = path[i+1:]
		}
		path = path[:i]
	}
	if pinned != "" {
		ref = pinned
	}
	if ref == "" {
		ref = "latest"
	}
	return path, ref
}

type recoveryImages struct {
	st      *store.Store
	wl      *workload.Manager
	builds  *builds.Manager
	browser *dockerregistry.Browser // nil without the built-in registry
}

func (i recoveryImages) spec(ctx context.Context, serviceID string) (store.Service, workload.Spec, error) {
	sv, err := i.st.ServiceByID(ctx, serviceID)
	if err != nil {
		return sv, workload.Spec{}, err
	}
	spec, err := i.wl.SpecFor(ctx, sv.ID, sv.Revision)
	return sv, spec, err
}

// Present: images from other registries are taken to be there.
func (i recoveryImages) Present(ctx context.Context, serviceID string) (bool, error) {
	_, spec, err := i.spec(ctx, serviceID)
	if err != nil {
		return false, err
	}
	repo, ref := imageReference(spec.Image, spec.ImageDigest)
	if repo == "" || i.browser == nil {
		return true, nil
	}
	return i.browser.HasImage(ctx, repo, ref)
}

// Rebuild builds the commit the missing image was made from, never another.
func (i recoveryImages) Rebuild(ctx context.Context, serviceID string) (bool, error) {
	sv, spec, err := i.spec(ctx, serviceID)
	if err != nil {
		return false, err
	}
	if _, err := i.st.GitSourceByService(ctx, serviceID); errors.Is(err, store.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	all, err := i.st.ServiceBuilds(ctx, serviceID, 100, "")
	if err != nil {
		return false, err
	}
	image, _, _ := strings.Cut(spec.Image, "@sha256:")
	for _, b := range all {
		if b.Image == image {
			_, err := i.builds.BuildNow(ctx, sv, b.Ref, b.SHA)
			return err == nil, err
		}
	}
	return false, nil
}

type recoveryGit struct{ m *gitserver.Manager }

func (g recoveryGit) Enabled() bool { return g.m.Status().Enabled }
func (g recoveryGit) Answers() bool { return g.m.Status().State == "ready" }
func (g recoveryGit) RestoreDump(ctx context.Context, name string) error {
	return g.m.RestoreDump(ctx, name)
}
func (g recoveryGit) Dump(ctx context.Context) error {
	_, err := g.m.Dump(ctx)
	return err
}

type recoveryPlatform struct {
	backups *backup.Manager
	dbs     *dbs.Manager
	// sys is nil without the system tasks.
	sys *system.Manager
	// publish tells the workers the new address (nil: nothing to do).
	publish func(ctx context.Context) error
}

func (p recoveryPlatform) Claim(ctx context.Context) error {
	if _, err := p.backups.CheckOwner(ctx); err != nil {
		return err
	}
	if reason, held := p.backups.Standby(); held {
		return errors.New(reason)
	}
	return nil
}

func (p recoveryPlatform) Publish(ctx context.Context) error {
	if p.publish == nil {
		return nil
	}
	return p.publish(ctx)
}

func (p recoveryPlatform) Ready(ctx context.Context) error {
	if !p.dbs.EtcdReady(ctx) {
		return errors.New("waiting for the platform etcd")
	}
	if p.sys != nil {
		if t, ok := p.sys.Task("sys-registry"); !ok || t.State != "running" {
			return errors.New("waiting for the registry")
		}
	}
	return nil
}

// keepAddressPublished writes the controller's address to the recovery
// storage soon after a start (or after the storage is set up) and then every
// ten minutes, so that a change of domain or address is there too. A drill
// writes nothing.
func keepAddressPublished(ctx context.Context, gate *recovery.Gate, publish func(context.Context) error, log *slog.Logger) {
	const soon, later = 30 * time.Second, 10 * time.Minute
	wait := soon
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if gate.Drill() {
			wait = later
			continue
		}
		err := publish(ctx)
		switch {
		case err == nil:
			wait = later
		case errors.Is(err, backup.ErrNotConfigured) || errors.Is(err, backup.ErrStandby):
			wait = soon // nothing to write to yet
		default:
			wait = soon
			log.Warn("publish the controller's address", "err", err)
		}
	}
}

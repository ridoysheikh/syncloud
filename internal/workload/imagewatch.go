package workload

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ridoysheikh/syncloud/internal/imageref"
	"github.com/ridoysheikh/syncloud/internal/store"
)

/*
 * Auto-deploy for services that run a ready-made image. A new push of the
 * image's tag (a new digest) becomes a new revision pinned to it. Pushes are
 * recorded as they happen (the built-in registry's notifications, in
 * registry_tags), found by polling other registries every pollSeconds, or
 * reported by CI through the service's deploy webhook.
 */

// Image watch polling bounds (seconds).
const (
	MinImagePoll     = 60
	MaxImagePoll     = 24 * 3600
	DefaultImagePoll = 300
	imageWatchTick   = 15 * time.Second
	// imageSafetyCheck is how long a tag's record is trusted without a push
	// before the built-in registry is asked, in case a notification was lost.
	imageSafetyCheck = time.Hour
	// imageRetry is the least time between two such questions about a tag.
	imageRetry = 5 * time.Minute
)

// ImageUpdate is the outcome of a check for a newer image.
type ImageUpdate struct {
	Deployed bool   `json:"deployed"`
	Digest   string `json:"digest"`
	Revision int    `json:"revision"`
	Message  string `json:"message"`
}

// ErrNotWatchable means the service cannot follow its image's tag.
type ErrNotWatchable struct{ Reason string }

func (e ErrNotWatchable) Error() string { return e.Reason }

// ErrDeploysByHand means the environment takes no automatic deploys.
type ErrDeploysByHand struct{ Environment string }

func (e ErrDeploysByHand) Error() string {
	return e.Environment + " deploys by hand: redeploy the service to take the new image"
}

// Watchable reports whether a service can auto-deploy pushes of its image:
// not one built from Git (its builds deploy it), and not one whose image
// names a fixed digest.
func (m *Manager) Watchable(ctx context.Context, sv store.Service) error {
	if _, err := m.st.GitSourceByService(ctx, sv.ID); err == nil {
		return ErrNotWatchable{"the service is built from Git: its builds deploy it"}
	}
	spec, err := m.SpecFor(ctx, sv.ID, sv.Revision)
	if err != nil {
		return err
	}
	switch {
	case spec.Image == AwaitingBuild:
		return ErrNotWatchable{"the service has no image yet"}
	case HasDigest(spec.Image):
		return ErrNotWatchable{"the image names a fixed digest: there is nothing newer to follow"}
	}
	return nil
}

// DeployNewImage asks the registry what the service's tag points to and
// deploys that when it differs from the running revision's. actor names who
// asked ("check now", the webhook). The environment's policy applies: a locked
// environment, or one that deploys by hand, is not deployed to.
func (m *Manager) DeployNewImage(ctx context.Context, serviceID, actor string) (ImageUpdate, error) {
	sv, spec, err := m.watched(ctx, serviceID)
	if err != nil {
		return ImageUpdate{}, err
	}
	if m.ResolveDigest == nil {
		return ImageUpdate{}, errors.New("image digests cannot be resolved")
	}
	rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	d, err := m.askRegistry(rctx, spec.Image)
	cancel()
	if err != nil {
		return ImageUpdate{}, fmt.Errorf("check %s: %w", spec.Image, err)
	}
	return m.deployDigest(ctx, sv, spec, d, actor)
}

// watched is a service that can follow its image's tag, with its spec.
func (m *Manager) watched(ctx context.Context, serviceID string) (store.Service, Spec, error) {
	sv, err := m.st.ServiceByID(ctx, serviceID)
	if err != nil {
		return sv, Spec{}, err
	}
	if sv.Deleting {
		return sv, Spec{}, ErrInvalid{errors.New("the service is being deleted")}
	}
	if err := m.Watchable(ctx, sv); err != nil {
		return sv, Spec{}, err
	}
	spec, err := m.SpecFor(ctx, sv.ID, sv.Revision)
	return sv, spec, err
}

// deployDigest makes digest, what spec's tag points to, the running revision.
func (m *Manager) deployDigest(ctx context.Context, sv store.Service, spec Spec, d, actor string) (ImageUpdate, error) {
	out := ImageUpdate{Digest: d, Revision: sv.Revision}
	if d == spec.ImageDigest {
		out.Message = "already running the newest push of " + spec.Image
		return out, nil
	}
	e, err := m.st.EnvironmentByID(ctx, sv.EnvironmentID)
	if err != nil {
		return out, err
	}
	switch {
	case e.Lock != nil:
		return out, ErrLocked{Lock: *e.Lock}
	case !e.AutoDeploy:
		return out, ErrDeploysByHand{Environment: e.Name}
	}
	ctx = withImageDigest(WithImageRefresh(WithCause(ctx, Cause{Trigger: store.TriggerImage})), d)
	v, _, err := m.Apply(ctx, store.Environment{ID: sv.EnvironmentID}, sv.Name, spec, -1, actor)
	if err != nil {
		return out, err
	}
	// With release commands the new revision becomes current only after
	// they pass: the deployment has started either way.
	out.Deployed, out.Revision = true, v.Revision
	out.Message = fmt.Sprintf("deploying %s (%s)", spec.Image, shortDigest(d))
	m.log.Info("new image pushed; deploying", "service", sv.Name, "image", spec.Image, "digest", d, "revision", v.Revision, "by", actor)
	return out, nil
}

// askRegistry is what image's tag points to now. An answer of the built-in
// registry is recorded, so watches can follow the tag without asking again.
func (m *Manager) askRegistry(ctx context.Context, image string) (string, error) {
	repo, tag, local := imageref.Local(image)
	at := m.now() // a push while the question is open is newer than the answer
	if local {
		if err := m.st.MarkRegistryTagAsked(ctx, repo, tag, at); err != nil {
			return "", err
		}
	}
	d, err := m.ResolveDigest(ctx, image)
	if err == nil && local {
		if rerr := m.st.RecordRegistryTag(ctx, repo, tag, d, at); rerr != nil {
			m.log.Warn("record registry tag", "image", image, "err", rerr)
		}
	}
	return d, err
}

// followPushes deploys what is recorded for a service's tag in the built-in
// registry. Asking the registry costs storage requests (billed on S3), so it
// is asked only when there is no record, or an old one.
func (m *Manager) followPushes(ctx context.Context, serviceID, repo, tag string) (ImageUpdate, error) {
	sv, spec, err := m.watched(ctx, serviceID)
	if err != nil {
		return ImageUpdate{}, err
	}
	rec, err := m.st.RegistryTag(ctx, repo, tag)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return ImageUpdate{}, err
	}
	now := m.now()
	stale := rec.Digest == "" || now.Sub(rec.SeenAt) >= imageSafetyCheck
	if stale && m.ResolveDigest != nil && now.Sub(rec.AskedAt) >= imageRetry {
		rctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		d, err := m.askRegistry(rctx, spec.Image)
		cancel()
		if err != nil {
			return ImageUpdate{}, fmt.Errorf("check %s: %w", spec.Image, err)
		}
		rec.Digest = d
	}
	if rec.Digest == "" {
		return ImageUpdate{}, fmt.Errorf("check %s: the registry has not answered yet", spec.Image)
	}
	return m.deployDigest(ctx, sv, spec, rec.Digest, "image-watch")
}

// KickImageWatch checks the watched images of the built-in registry now
// (after a push to it).
func (m *Manager) KickImageWatch() {
	select {
	case m.imageKick <- struct{}{}:
	default:
	}
}

// RunImageWatch checks watched images until ctx ends, at every tick and on a
// kick: those in the built-in registry against the recorded pushes, others in
// their registry every pollSeconds.
func (m *Manager) RunImageWatch(ctx context.Context) {
	t := time.NewTicker(imageWatchTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.imageKick:
		}
		m.checkImages(ctx)
	}
}

func (m *Manager) checkImages(ctx context.Context) {
	if m.Hold != nil && m.Hold("imagewatch") {
		return
	}
	watches, err := m.st.AutoDeployWatches(ctx)
	if err != nil {
		m.log.Warn("list image watches", "err", err)
		return
	}
	now := m.now()
	for _, w := range watches {
		sv, err := m.st.ServiceByID(ctx, w.ServiceID)
		if err != nil {
			continue
		}
		spec, err := m.SpecFor(ctx, sv.ID, sv.Revision)
		if err != nil {
			continue
		}
		var up ImageUpdate
		if repo, tag, local := imageref.Local(spec.Image); local {
			up, err = m.followPushes(ctx, sv.ID, repo, tag)
		} else if w.CheckedAt != nil && now.Sub(*w.CheckedAt) < time.Duration(max(w.PollSeconds, MinImagePoll))*time.Second {
			continue
		} else {
			up, err = m.DeployNewImage(ctx, sv.ID, "image-watch")
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if err := m.st.RecordImageCheck(ctx, sv.ID, up.Digest, msg, up.Deployed, now.UTC()); err != nil {
			m.log.Warn("record image check", "service", sv.Name, "err", err)
		}
	}
}

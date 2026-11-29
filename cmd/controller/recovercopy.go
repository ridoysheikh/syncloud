package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/precopy"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/s3"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/sysimage"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// A short-downtime move (Phase 29e): before the old controller stops
// anything, this server builds a copy of each database that has to move and
// keeps it close behind. A copy only shortens the switch: whatever goes wrong
// with one, its database is restored during the switch instead.

const (
	// copyNear: a copy this close to its database has only the last of the
	// archive left to replay.
	copyNear = 16 << 20
	// copyStall is how long a copy may get nowhere.
	copyStall = 10 * time.Minute
	// copyFinal is how long a copy may take to reach the last write.
	copyFinal = 5 * time.Minute
	// copyPoll is how often the copies are looked at.
	copyPoll = 3 * time.Second
	// pullWait bounds the platform images' download before the switch.
	pullWait = 10 * time.Minute
)

// copier builds copies (precopy.Copier).
type copier interface {
	Clear(ctx context.Context) error
	Start(ctx context.Context, s dbs.CopySpec) error
	Progress(ctx context.Context, s dbs.CopySpec) (precopy.State, error)
	Stop(ctx context.Context, s dbs.CopySpec) error
	Discard(ctx context.Context, s dbs.CopySpec) error
}

// copyPlan is what to copy, and which public images the controller will want.
type copyPlan struct {
	Specs []dbs.CopySpec
	Pull  []string
}

// copyTools is what this server copies ahead with.
type copyTools struct {
	copier copier
	// plan reads from a backup what to copy of the databases ids.
	plan func(ctx context.Context, c recovery.Candidate, recoveryKey string, ids []string) (copyPlan, error)
	// image makes a PostgreSQL version's image present; pull a public one.
	image func(ctx context.Context, version string) error
	pull  func(ctx context.Context, ref string) error
}

// oldController is the server being left, as the new one talks to it.
type oldController interface {
	Status(ctx context.Context) (move.Status, error)
	Copy(ctx context.Context, address string) error
	Prepare(ctx context.Context, address string) error
	Report(ctx context.Context, step, problem string) error
}

type oneCopy struct {
	spec     dbs.CopySpec
	mark     string
	moved    time.Time // when it last got somewhere
	phase    string
	upToDate bool
}

// copying is the copies of one move.
type copying struct {
	old                    oldController
	tools                  copyTools
	say                    func(format string, a ...any)
	poll, stall, finalWait time.Duration
	now                    func() time.Time
	active                 map[string]*oneCopy
	// finished are the specs of the copies that reached the last write.
	finished map[string]dbs.CopySpec
}

func newCopying(old oldController, tools copyTools) *copying {
	return &copying{old: old, tools: tools, poll: copyPoll, stall: copyStall, finalWait: copyFinal, now: time.Now,
		say:    func(format string, a ...any) { fmt.Fprintf(os.Stderr, "  "+format+"\n", a...) },
		active: map[string]*oneCopy{}, finished: map[string]dbs.CopySpec{}}
}

func (c *copying) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.poll):
		return nil
	}
}

// look asks the old controller how the move stands until done says so. It
// fails when the move is over there.
func (c *copying) look(ctx context.Context, done func(move.Status) bool) error {
	failed := 0
	for {
		s, err := c.old.Status(ctx)
		switch {
		case err != nil:
			if failed++; failed >= moveRetries {
				return fmt.Errorf("%w (run this again, or cancel the move on the old server)", err)
			}
		case s.Move.State != move.Copying:
			return fmt.Errorf("the move is %s on the old server. It carries on as before", s.Move.State)
		default:
			failed = 0
			if done(s) {
				return nil
			}
		}
		if err := c.sleep(ctx); err != nil {
			return err
		}
	}
}

const restoredInstead = "restored during the switch instead"

// drop gives a copy up.
func (c *copying) drop(ctx context.Context, id, why string) {
	x := c.active[id]
	c.say("could not copy %s ahead: %s. It is %s", x.spec.Name, why, restoredInstead)
	if err := c.tools.copier.Discard(context.WithoutCancel(ctx), x.spec); err != nil {
		c.say("remove the copy of %s: %v", x.spec.Name, err)
	}
	delete(c.active, id)
}

func (c *copying) ids() []string { return slices.Sorted(maps.Keys(c.active)) }

// ahead copies the databases and returns once every copy that works is up to
// date. An error means the move itself cannot go on.
func (c *copying) ahead(ctx context.Context, backup recovery.Candidate, recoveryKey, address string) error {
	if err := c.old.Copy(ctx, address); err != nil {
		return err
	}
	var positions map[string]string
	began := c.now()
	if err := c.look(ctx, func(s move.Status) bool {
		positions = s.Positions
		return positions != nil || c.now().Sub(began) >= c.stall
	}); err != nil {
		return err
	}
	if positions == nil {
		c.say("the old server cannot say how far its databases are. They are %s", restoredInstead)
		return nil
	}
	plan, err := c.tools.plan(ctx, backup, recoveryKey, slices.Sorted(maps.Keys(positions)))
	if err != nil {
		c.say("could not copy the databases ahead: %v. They are %s", err, restoredInstead)
		return nil
	}
	// The controller's own images are fetched meanwhile, so that it starts
	// quickly once the old one has stopped.
	pulled := make(chan []string, 1)
	pctx, stopPulls := context.WithTimeout(ctx, pullWait)
	defer stopPulls()
	go func() {
		var failed []string
		for _, ref := range plan.Pull {
			if err := c.tools.pull(pctx, ref); err != nil {
				failed = append(failed, fmt.Sprintf("%s (%v)", ref, err))
			}
		}
		pulled <- failed
	}()
	if len(plan.Specs) > 0 {
		c.say("Copying the databases while the old server keeps running…")
	}
	for _, s := range plan.Specs {
		c.active[s.ID] = &oneCopy{spec: s}
		if err := c.tools.image(ctx, s.Version); err != nil {
			c.say("could not copy %s ahead: its image: %v. It is %s", s.Name, err, restoredInstead)
			delete(c.active, s.ID)
			continue
		}
		if err := c.tools.copier.Start(ctx, s); err != nil {
			c.drop(ctx, s.ID, err.Error())
			continue
		}
		c.active[s.ID].moved = c.now()
		c.say("copying %s ahead", s.Name)
	}
	if len(c.active) > 0 {
		var positionsNow map[string]string
		if err := c.look(ctx, func(s move.Status) bool {
			positionsNow = s.Positions
			return c.step(ctx, positionsNow)
		}); err != nil {
			return err
		}
	}
	if failed := <-pulled; len(failed) > 0 {
		c.say("not fetched ahead, the controller fetches them itself: %s", strings.Join(failed, ", "))
	}
	return nil
}

// step looks at every copy once and reports whether all are up to date.
func (c *copying) step(ctx context.Context, positions map[string]string) bool {
	var lines []string
	all := true
	for _, id := range c.ids() {
		x := c.active[id]
		want, moves := positions[id]
		if positions != nil && !moves {
			c.drop(ctx, id, "its data no longer moves by way of the storage")
			continue
		}
		p, err := c.tools.copier.Progress(ctx, x.spec)
		switch {
		case err != nil:
			c.drop(ctx, id, err.Error())
			continue
		case !p.Running:
			why := "it stopped"
			if p.Said != "" {
				why += ":\n" + p.Said
			}
			c.drop(ctx, id, why)
			continue
		}
		if p.Mark != x.mark {
			x.mark, x.moved = p.Mark, c.now()
		}
		phase, detail := "fetching the base backup", ""
		if p.LSN != "" {
			phase = "replaying the archive"
		}
		if behind, ok := dbs.LSNBehind(p.LSN, want); ok {
			if behind <= copyNear {
				x.upToDate = true
			} else {
				detail = fmt.Sprintf(", %d MB behind", behind>>20)
			}
		}
		if x.upToDate {
			phase, detail = "the copy is up to date", ""
		} else if c.now().Sub(x.moved) >= c.stall {
			c.drop(ctx, id, "it got nowhere for "+c.stall.String())
			continue
		}
		if phase != x.phase {
			x.phase = phase
			c.say("%s: %s%s", x.spec.Name, phase, detail)
		}
		lines = append(lines, x.spec.Name+": "+phase+detail)
		all = all && x.upToDate
	}
	if len(lines) > 0 {
		_ = c.old.Report(ctx, strings.Join(lines, "; "), "")
	}
	return all
}

// switchOver asks the old controller to stop writes. While something there is
// busy, the copies go on and it is asked again.
func (c *copying) switchOver(ctx context.Context, address string) error {
	said := ""
	for {
		err := c.old.Prepare(ctx, address)
		var checks *move.ChecksError
		if !errors.As(err, &checks) {
			return err
		}
		if msg := err.Error(); msg != said {
			said = msg
			c.say("the old server cannot switch yet: %s. Trying again until it can", msg)
		}
		if s, serr := c.old.Status(ctx); serr == nil && s.Move.State != move.Copying {
			return fmt.Errorf("the move is %s on the old server. It carries on as before", s.Move.State)
		}
		if err := c.sleep(ctx); err != nil {
			return err
		}
	}
}

// finish waits for each copy to reach where its database stopped, and stops
// it there. It returns how far those got that can be used.
func (c *copying) finish(ctx context.Context, finals []move.Final) map[string]string {
	out := map[string]string{}
	for _, id := range c.ids() {
		x := c.active[id]
		i := slices.IndexFunc(finals, func(f move.Final) bool { return f.Kind == move.KindDatabase && f.ID == id })
		if i < 0 {
			c.drop(ctx, id, "its data did not move by way of the storage")
			continue
		}
		began := c.now()
		for {
			p, err := c.tools.copier.Progress(ctx, x.spec)
			if err != nil {
				c.drop(ctx, id, err.Error())
				break
			}
			if behind, ok := dbs.LSNBehind(p.LSN, finals[i].LSN); ok && behind <= 0 {
				if err := c.tools.copier.Stop(ctx, x.spec); err != nil {
					c.drop(ctx, id, err.Error())
					break
				}
				c.say("%s: copied up to the last write", x.spec.Name)
				out[id] = p.LSN
				c.finished[id] = x.spec
				delete(c.active, id)
				break
			}
			if !p.Running || c.now().Sub(began) >= c.finalWait {
				c.drop(ctx, id, "it did not reach the last write")
				break
			}
			if err := c.sleep(ctx); err != nil {
				c.drop(ctx, id, err.Error())
				break
			}
		}
	}
	return out
}

// confirm keeps only the copies the final backup still describes: the same
// volume, and no failover since the copy was planned.
func (c *copying) confirm(ctx context.Context, final recovery.Candidate, recoveryKey string, copied map[string]string) map[string]string {
	if len(copied) == 0 {
		return copied
	}
	plan, err := c.tools.plan(ctx, final, recoveryKey, slices.Sorted(maps.Keys(copied)))
	out := map[string]string{}
	for _, id := range slices.Sorted(maps.Keys(copied)) {
		was := c.finished[id]
		i := slices.IndexFunc(plan.Specs, func(s dbs.CopySpec) bool { return s.ID == id })
		why := ""
		switch {
		case err != nil:
			why = "the final backup could not be checked: " + err.Error()
		case i < 0 || plan.Specs[i].Volume != was.Volume:
			why = "its data is somewhere else now"
		case plan.Specs[i].LastFailover != was.LastFailover:
			why = "it failed over while it was copied"
		}
		if why == "" {
			out[id] = copied[id]
			continue
		}
		c.say("the copy of %s is not used: %s. It is %s", was.Name, why, restoredInstead)
		if derr := c.tools.copier.Discard(context.WithoutCancel(ctx), was); derr != nil {
			c.say("remove the copy of %s: %v", was.Name, derr)
		}
	}
	return out
}

// imageStage holds release archives downloaded before there is a data
// directory.
func imageStage(dataDir string) string { return filepath.Clean(dataDir) + ".images" }

// keepImages moves the downloaded archives where the controller looks, so
// that it does not download them again.
func keepImages(dataDir string) {
	to := filepath.Join(dataDir, "images")
	if _, err := os.Stat(to); errors.Is(err, os.ErrNotExist) {
		_ = os.Rename(imageStage(dataDir), to)
	}
}

// platformImages are the public images the restored controller will start.
func platformImages(ctx context.Context, st *store.Store, box *secrets.Box, log *slog.Logger) []string {
	out := []string{system.ImageTraefik, system.ImageRegistry, system.ImageVictoriaMetrics, system.ImageVictoriaLogs}
	if g := gitserver.New(st, box, nil, log); g.Load(ctx) == nil {
		if _, _, on := g.Credentials(); on {
			out = append(out, system.ImageForgejo)
		}
	}
	all, err := st.ListDatabases(ctx)
	if err != nil {
		return out
	}
	for _, d := range all {
		if img := dbs.Images[d.Version]; d.Engine == dbs.EngineValkey && img != "" && !slices.Contains(out, img) {
			out = append(out, img)
		}
	}
	return out
}

// newCopyTools is this server's Docker, images and backup reader.
var newCopyTools = func(o moveOptions, receiver string) (copyTools, error) {
	images, err := postgresImages(o.postgresImage)
	if err != nil {
		return copyTools{}, err
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := docker.New(docker.DefaultSocket)
	seeder := &sysimage.Seeder{Source: upgrade.Source{Base: o.releaseURL}, Version: version.Version,
		Dir: filepath.Join(o.downloads, "images"), WorkDir: imageStage(o.dataDir)}
	// A release image is loaded without the registry's name.
	local := func(v string) string { return strings.TrimPrefix(images[v], sysimage.RegistryPrefix) }
	pull := func(ctx context.Context, ref string) error {
		if has, err := d.ImageExists(ctx, ref); err != nil || has {
			return err
		}
		return d.Pull(ctx, ref, "")
	}
	return copyTools{
		copier: precopy.Copier{Docker: d, Move: receiver, Image: local},
		pull:   pull,
		image: func(ctx context.Context, v string) error {
			ref := images[v]
			if ref == "" {
				return fmt.Errorf("PostgreSQL %s has no image", v)
			}
			if !strings.HasPrefix(ref, sysimage.RegistryPrefix) {
				return pull(ctx, ref)
			}
			if has, err := d.ImageExists(ctx, local(v)); err != nil || has {
				return err
			}
			dir, done, err := seeder.Fetch(ctx, ref)
			if err != nil {
				return err
			}
			defer done()
			r, w := io.Pipe()
			go func() { w.CloseWithError(registry.DockerArchive(dir, local(v), w)) }()
			defer r.Close()
			return d.LoadImage(ctx, r)
		},
		plan: func(ctx context.Context, c recovery.Candidate, recoveryKey string, ids []string) (copyPlan, error) {
			var out copyPlan
			err := recovery.Inspect(ctx, c, recoveryKey, filepath.Dir(o.dataDir), func(st *store.Store, box *secrets.Box, _ string) error {
				node, err := st.NodeByName(ctx, LocalNodeName)
				if err != nil {
					return fmt.Errorf("find the old server in the backup: %w", err)
				}
				conns := s3.New(st, box)
				m := dbs.New(st, nil, nil, nil, box, nil, log)
				m.S3 = func(ctx context.Context, ref string) (dbs.S3Access, error) {
					a, err := conns.Credentials(ctx, ref)
					return dbs.S3Access{URL: a.URL, Region: a.Region, AccessKeyID: a.AccessKeyID, SecretAccessKey: a.SecretAccessKey, PathStyle: a.PathStyle}, err
				}
				out.Pull = platformImages(ctx, st, box, log)
				out.Specs, err = m.CopySpecs(ctx, node.ID, ids)
				return err
			})
			return out, err
		},
	}, nil
}

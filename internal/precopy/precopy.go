// Package precopy builds copies of databases on a new server while the old
// cluster still runs (Phase 29e), each in the volume its database will use.
// It only ever touches containers and volumes labelled with its move.
package precopy

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	"github.com/ridoysheikh/syncloud/internal/dbs"
)

// Label marks what a move's copy made; its value names the move.
const Label = "syncloud.copy"

const (
	stopWait  = 10 * time.Minute
	tailLines = 200
	saidLines = 8
)

//go:embed copy.sh
var script string

// ErrForeign: the container or volume a copy needs is not this move's.
var ErrForeign = errors.New("it exists already and was not made by this move")

// Docker is what a copy needs of the Docker engine.
type Docker interface {
	VolumeLabels(ctx context.Context, name string) (map[string]string, bool, error)
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
	Create(ctx context.Context, name string, req docker.CreateRequest) (string, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, timeout time.Duration) error
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (docker.ContainerJSON, error)
	Tail(ctx context.Context, id string, n int) ([]docker.LogEntry, error)
	List(ctx context.Context, labels ...string) ([]docker.ContainerSummary, error)
	RemoveVolumes(ctx context.Context, label string) (int, error)
}

// Copier runs a move's copies.
type Copier struct {
	Docker Docker
	// Move names this move on this server: what it made before may be
	// replaced.
	Move string
	// Image is the database image of a PostgreSQL version, present here.
	Image func(version string) string
}

func containerName(s dbs.CopySpec) string { return "syncloud-copy-" + s.ID }

// container says whether the copy's container exists and is this move's.
func (c Copier) container(ctx context.Context, s dbs.CopySpec) (docker.ContainerJSON, bool, error) {
	x, err := c.Docker.Inspect(ctx, containerName(s))
	switch {
	case docker.IsNotFound(err):
		return x, false, nil
	case err != nil:
		return x, false, err
	case x.Config.Labels[Label] != c.Move:
		return x, true, fmt.Errorf("container %s: %w", containerName(s), ErrForeign)
	}
	return x, true, nil
}

func (c Copier) volume(ctx context.Context, s dbs.CopySpec) (bool, error) {
	labels, found, err := c.Docker.VolumeLabels(ctx, s.Volume)
	switch {
	case err != nil || !found:
		return false, err
	case labels[Label] != c.Move:
		return true, fmt.Errorf("volume %s: %w", s.Volume, ErrForeign)
	}
	return true, nil
}

// Clear removes everything this move's copies made before, finished or not.
func (c Copier) Clear(ctx context.Context) error {
	label := Label + "=" + c.Move
	list, err := c.Docker.List(ctx, label)
	if err != nil {
		return err
	}
	for _, x := range list {
		if err := c.Docker.Remove(ctx, x.ID); err != nil {
			return err
		}
	}
	_, err = c.Docker.RemoveVolumes(ctx, label)
	return err
}

// Start begins a copy from nothing, replacing what this move left before.
func (c Copier) Start(ctx context.Context, s dbs.CopySpec) error {
	// Both are checked before either is touched.
	_, hasContainer, err := c.container(ctx, s)
	if err != nil {
		return err
	}
	hasVolume, err := c.volume(ctx, s)
	if err != nil {
		return err
	}
	if hasContainer {
		if err := c.Docker.Remove(ctx, containerName(s)); err != nil {
			return err
		}
	}
	if hasVolume {
		if err := c.Docker.RemoveVolume(ctx, s.Volume); err != nil {
			return err
		}
	}
	labels := map[string]string{Label: c.Move}
	if err := c.Docker.CreateVolume(ctx, s.Volume, labels); err != nil {
		return err
	}
	var env []string
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		env = append(env, k+"="+s.Env[k])
	}
	id, err := c.Docker.Create(ctx, containerName(s), docker.CreateRequest{
		Image: c.Image(s.Version), Cmd: []string{"sh", "-c", script}, Env: env, Labels: labels,
		HostConfig: docker.HostConfig{
			// It listens on no address; it only reaches the storage.
			NetworkMode:   "host",
			RestartPolicy: docker.RestartPolicy{Name: "no"},
			Mounts:        []docker.Mount{{Type: "volume", Source: s.Volume, Target: "/data"}},
			LogConfig:     docker.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
		},
	})
	if err != nil {
		return err
	}
	return c.Docker.Start(ctx, id)
}

// State is how far a copy got.
type State struct {
	// LSN is how far it replayed; "" while the base backup is fetched.
	LSN string
	// Mark changes as long as the copy gets anywhere.
	Mark    string
	Running bool
	// Said are its last other lines, for a failure.
	Said string
}

// Progress reads a copy's state.
func (c Copier) Progress(ctx context.Context, s dbs.CopySpec) (State, error) {
	var out State
	x, found, err := c.container(ctx, s)
	if err != nil {
		return out, err
	} else if !found {
		return out, fmt.Errorf("the copy of %s is gone", s.Name)
	}
	out.Running = x.State.Running
	lines, err := c.Docker.Tail(ctx, containerName(s), tailLines)
	if err != nil {
		return out, err
	}
	var said []string
	for _, l := range lines {
		line := strings.TrimSpace(l.Line)
		if at, ok := strings.CutPrefix(line, "replayed "); ok {
			out.LSN, out.Mark = at, line
		} else if strings.HasPrefix(line, "copied ") {
			out.Mark = line
		} else if line != "" {
			said = append(said, line)
		}
	}
	out.Said = strings.Join(said[max(0, len(said)-saidLines):], "\n")
	return out, nil
}

// Stop ends a copy cleanly and removes its container; the volume stays. An
// error means the volume is not to be used.
func (c Copier) Stop(ctx context.Context, s dbs.CopySpec) error {
	if _, found, err := c.container(ctx, s); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("the copy of %s is gone", s.Name)
	}
	if err := c.Docker.Stop(ctx, containerName(s), stopWait); err != nil {
		return err
	}
	x, err := c.Docker.Inspect(ctx, containerName(s))
	if err != nil {
		return err
	}
	if x.State.Running || x.State.ExitCode != 0 {
		return fmt.Errorf("the copy of %s did not stop cleanly (exit %d)", s.Name, x.State.ExitCode)
	}
	return c.Docker.Remove(ctx, containerName(s))
}

// Discard removes this move's container and volume of a copy. Anything else
// is left.
func (c Copier) Discard(ctx context.Context, s dbs.CopySpec) error {
	_, found, err := c.container(ctx, s)
	switch {
	case errors.Is(err, ErrForeign):
	case err != nil:
		return err
	case found:
		if err := c.Docker.Remove(ctx, containerName(s)); err != nil {
			return err
		}
	}
	found, err = c.volume(ctx, s)
	switch {
	case errors.Is(err, ErrForeign):
	case err != nil:
		return err
	case found:
		return c.Docker.RemoveVolume(ctx, s.Volume)
	}
	return nil
}

package precopy

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	"github.com/ridoysheikh/syncloud/internal/dbs"
)

// daemon is a Docker engine of volumes and containers.
type daemon struct {
	volumes    map[string]map[string]string
	containers map[string]*container
	calls      []string
}

type container struct {
	req     docker.CreateRequest
	running bool
	exit    int
	lines   []string
	stopped int // the exit code a stop leaves
}

func newDaemon() *daemon {
	return &daemon{volumes: map[string]map[string]string{}, containers: map[string]*container{}}
}

var missing = &docker.Error{Status: http.StatusNotFound, Message: "no such thing"}

func (d *daemon) VolumeLabels(_ context.Context, name string) (map[string]string, bool, error) {
	l, ok := d.volumes[name]
	return l, ok, nil
}
func (d *daemon) CreateVolume(_ context.Context, name string, labels map[string]string) error {
	d.calls = append(d.calls, "create volume "+name)
	d.volumes[name] = labels
	return nil
}
func (d *daemon) RemoveVolume(_ context.Context, name string) error {
	for _, c := range d.containers {
		if len(c.req.HostConfig.Mounts) > 0 && c.req.HostConfig.Mounts[0].Source == name {
			return errors.New("volume is in use")
		}
	}
	d.calls = append(d.calls, "remove volume "+name)
	delete(d.volumes, name)
	return nil
}
func (d *daemon) Create(_ context.Context, name string, req docker.CreateRequest) (string, error) {
	if d.containers[name] != nil {
		return "", errors.New("name in use")
	}
	d.calls = append(d.calls, "create "+name)
	d.containers[name] = &container{req: req}
	return name, nil
}
func (d *daemon) Start(_ context.Context, id string) error {
	d.calls = append(d.calls, "start "+id)
	d.containers[id].running = true
	return nil
}
func (d *daemon) Stop(_ context.Context, id string, _ time.Duration) error {
	d.calls = append(d.calls, "stop "+id)
	if c := d.containers[id]; c != nil && c.running {
		c.running, c.exit = false, c.stopped
	}
	return nil
}
func (d *daemon) List(_ context.Context, labels ...string) ([]docker.ContainerSummary, error) {
	var out []docker.ContainerSummary
	for name, c := range d.containers {
		if k, v, _ := strings.Cut(labels[0], "="); c.req.Labels[k] == v {
			out = append(out, docker.ContainerSummary{ID: name})
		}
	}
	return out, nil
}
func (d *daemon) RemoveVolumes(ctx context.Context, label string) (int, error) {
	k, v, _ := strings.Cut(label, "=")
	n := 0
	for name, l := range d.volumes {
		if l[k] == v {
			if err := d.RemoveVolume(ctx, name); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}
func (d *daemon) Remove(_ context.Context, id string) error {
	d.calls = append(d.calls, "remove "+id)
	delete(d.containers, id)
	return nil
}
func (d *daemon) Inspect(_ context.Context, id string) (docker.ContainerJSON, error) {
	var out docker.ContainerJSON
	c := d.containers[id]
	if c == nil {
		return out, missing
	}
	out.State.Running, out.State.ExitCode = c.running, c.exit
	out.Config.Labels = c.req.Labels
	return out, nil
}
func (d *daemon) Tail(_ context.Context, id string, _ int) ([]docker.LogEntry, error) {
	var out []docker.LogEntry
	for _, l := range d.containers[id].lines {
		out = append(out, docker.LogEntry{Line: l})
	}
	return out, nil
}

var spec = dbs.CopySpec{ID: "db_1", Name: "orders", Version: "18", Volume: "syncloud-db-db_1-m0", Env: map[string]string{"WALG_RESTORE_BACKUP": "LATEST", "A": "1"}}

const name = "syncloud-copy-db_1"

func copier(d *daemon) Copier {
	return Copier{Docker: d, Move: "srv_1", Image: func(v string) string { return "pg:" + v }}
}

func TestStart(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	if err := copier(d).Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	want := []string{"create volume " + spec.Volume, "create " + name, "start " + name}
	if !slices.Equal(d.calls, want) {
		t.Errorf("calls %v", d.calls)
	}
	if d.volumes[spec.Volume][Label] != "srv_1" {
		t.Errorf("volume labels %v", d.volumes[spec.Volume])
	}
	r := d.containers[name].req
	if r.Image != "pg:18" || r.Labels[Label] != "srv_1" || r.Labels["syncloud.managed"] != "" || !slices.Equal(r.Env, []string{"A=1", "WALG_RESTORE_BACKUP=LATEST"}) {
		t.Errorf("%+v", r)
	}
	if len(r.Cmd) != 3 || r.Cmd[0] != "sh" || r.Cmd[1] != "-c" || r.Cmd[2] != script {
		t.Errorf("command %q", r.Cmd)
	}
	h := r.HostConfig
	if h.RestartPolicy.Name != "no" || h.NetworkMode != "host" || len(h.Mounts) != 1 || h.Mounts[0] != (docker.Mount{Type: "volume", Source: spec.Volume, Target: "/data"}) {
		t.Errorf("host config %+v", h)
	}
}

// The command run again starts its copies over.
func TestStartReplacesItsOwnLeftovers(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	c := copier(d)
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	d.calls = nil
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	want := []string{"remove " + name, "remove volume " + spec.Volume, "create volume " + spec.Volume, "create " + name, "start " + name}
	if !slices.Equal(d.calls, want) {
		t.Errorf("calls %v", d.calls)
	}
}

func TestForeignThingsAreLeftAlone(t *testing.T) {
	ctx := context.Background()
	for what, labels := range map[string]map[string]string{"a volume with data": nil, "another move's volume": {Label: "srv_other"}} {
		d := newDaemon()
		d.volumes[spec.Volume] = labels
		c := copier(d)
		if err := c.Start(ctx, spec); !errors.Is(err, ErrForeign) {
			t.Errorf("%s: %v", what, err)
		}
		if err := c.Discard(ctx, spec); err != nil {
			t.Errorf("%s: discard: %v", what, err)
		}
		if _, ok := d.volumes[spec.Volume]; !ok || len(d.calls) != 0 {
			t.Errorf("%s was touched: %v", what, d.calls)
		}
	}
	d := newDaemon()
	d.containers[name] = &container{req: docker.CreateRequest{}, running: true}
	c := copier(d)
	if err := c.Start(ctx, spec); !errors.Is(err, ErrForeign) {
		t.Errorf("a foreign container: %v", err)
	}
	if err := c.Discard(ctx, spec); err != nil || d.containers[name] == nil {
		t.Errorf("a foreign container was removed: %v %v", err, d.calls)
	}
}

func TestProgress(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	c := copier(d)
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	x := d.containers[name]
	if s, err := c.Progress(ctx, spec); err != nil || !s.Running || s.LSN != "" || s.Mark != "" {
		t.Errorf("nothing said yet: %+v %v", s, err)
	}
	x.lines = []string{"INFO: fetching", "copied 1000", "copied 2000"}
	if s, _ := c.Progress(ctx, spec); s.Mark != "copied 2000" || s.LSN != "" {
		t.Errorf("fetching: %+v", s)
	}
	x.lines = append(x.lines, "LOG:  database system is ready", "replayed 0/3000000", "replayed 0/4000028", "LOG:  restored log file")
	if s, _ := c.Progress(ctx, spec); s.Mark != "replayed 0/4000028" || s.LSN != "0/4000028" {
		t.Errorf("replaying: %+v", s)
	}
	x.running, x.lines = false, append(x.lines, "FATAL:  disk full", "PostgreSQL stopped: the copy failed")
	if s, _ := c.Progress(ctx, spec); s.Running || !strings.Contains(s.Said, "disk full") || !strings.Contains(s.Said, "copy failed") {
		t.Errorf("failed: %+v", s)
	}
}

func TestStop(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	c := copier(d)
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	d.calls = nil
	if err := c.Stop(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.calls, []string{"stop " + name, "remove " + name}) || d.volumes[spec.Volume] == nil {
		t.Errorf("calls %v", d.calls)
	}
	// One that did not stop cleanly is not a copy to run a database on.
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	d.containers[name].stopped = 137
	if err := c.Stop(ctx, spec); err == nil || !strings.Contains(err.Error(), "137") {
		t.Errorf("an unclean stop: %v", err)
	}
	// Nor one that had already stopped by itself with an error.
	d.containers[name].running, d.containers[name].exit = false, 1
	if err := c.Stop(ctx, spec); err == nil {
		t.Error("a failed copy was stopped without complaint")
	}
}

func TestDiscard(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	c := copier(d)
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if len(d.containers) != 0 || len(d.volumes) != 0 {
		t.Errorf("left: %v %v", d.containers, d.volumes)
	}
	if err := c.Discard(ctx, spec); err != nil {
		t.Errorf("again: %v", err)
	}
}

func TestScript(t *testing.T) {
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// It reads the archive and never writes it.
	for _, forbidden := range []string{"wal-push", "backup-push", "delete"} {
		if strings.Contains(script, forbidden) {
			t.Errorf("the script says %q", forbidden)
		}
	}
	for _, needed := range []string{"standby.signal", "archive_mode=off", "listen_addresses=''", "walg-restore-wal", "backup-fetch"} {
		if !strings.Contains(script, needed) {
			t.Errorf("the script lacks %q", needed)
		}
	}
}

// A command run again removes what it copied before, also what finished.
func TestClear(t *testing.T) {
	ctx := context.Background()
	d := newDaemon()
	c := copier(d)
	if err := c.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	d.volumes["finished"] = map[string]string{Label: "srv_1"}
	d.volumes["other"] = map[string]string{Label: "srv_2"}
	d.volumes["data"] = nil
	d.containers["theirs"] = &container{req: docker.CreateRequest{}}
	if err := c.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if len(d.containers) != 1 || d.containers["theirs"] == nil || len(d.volumes) != 2 || d.volumes["finished"] != nil {
		t.Errorf("containers %v, volumes %v", d.containers, d.volumes)
	}
}

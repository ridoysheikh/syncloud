package agent

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

const testImage = "busybox:1.37"

// dockerOrSkip returns a client for the local Docker Engine, or skips.
func dockerOrSkip(t *testing.T) *docker.Client {
	t.Helper()
	if os.Getenv("SYNCLOUD_SKIP_DOCKER_TESTS") != "" {
		t.Skip("SYNCLOUD_SKIP_DOCKER_TESTS set")
	}
	if _, err := os.Stat(docker.DefaultSocket); err != nil {
		t.Skip("no Docker socket")
	}
	d := docker.New(docker.DefaultSocket)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := d.Version(ctx); err != nil {
		t.Skipf("Docker not reachable: %v", err)
	}
	return d
}

// waitStatus reads runner statuses until one for taskID reaches want.
func waitStatus(t *testing.T, r *Runner, taskID string, want agentv1.TaskState) *agentv1.TaskStatus {
	t.Helper()
	return waitStatusWhere(t, r, taskID, want, func(*agentv1.TaskStatus) bool { return true })
}

// waitStatusWhere also requires ok(status); earlier statuses (e.g. Docker
// events for a replaced container) are skipped.
func waitStatusWhere(t *testing.T, r *Runner, taskID string, want agentv1.TaskState, ok func(*agentv1.TaskStatus) bool) *agentv1.TaskStatus {
	t.Helper()
	deadline := time.After(90 * time.Second)
	for {
		select {
		case s := <-r.out:
			if s.TaskId == taskID && s.State == want && ok(s) {
				return s
			}
			if s.TaskId == taskID && s.State == agentv1.TaskState_TASK_STATE_FAILED {
				t.Fatalf("task failed: %s", s.Error)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s to be %s", taskID, want)
		}
	}
}

func TestRunnerLifecycle(t *testing.T) {
	d := dockerOrSkip(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := NewRunner(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	go r.Watch(ctx)

	taskID := "test-" + time.Now().Format("150405.000000")
	spec := &agentv1.TaskSpec{
		TaskId: taskID, Name: "syncloud-" + taskID, Image: testImage,
		Command: []string{"sleep", "300"}, Env: map[string]string{"A": "1"},
		Restart: agentv1.RestartPolicy_RESTART_POLICY_NO,
	}
	t.Cleanup(func() { r.Stop(context.Background(), taskID, time.Second, true) })

	r.Run(ctx, spec)
	first := waitStatus(t, r, taskID, agentv1.TaskState_TASK_STATE_RUNNING)

	// Same spec: the container is kept.
	r.Run(ctx, spec)
	again := waitStatus(t, r, taskID, agentv1.TaskState_TASK_STATE_RUNNING)
	if again.ContainerId != first.ContainerId {
		t.Fatalf("unchanged spec recreated the container: %s -> %s", first.ContainerId, again.ContainerId)
	}

	// Changed spec: the container is replaced.
	spec.Env["A"] = "2"
	r.Run(ctx, spec)
	newHash := SpecHash(spec)
	replaced := waitStatusWhere(t, r, taskID, agentv1.TaskState_TASK_STATE_RUNNING,
		func(s *agentv1.TaskStatus) bool { return s.SpecHash == newHash })
	if replaced.ContainerId == first.ContainerId {
		t.Fatal("changed spec did not replace the container")
	}

	// It shows up in the snapshot sent on reconnect.
	found := false
	for _, s := range r.Snapshot(ctx) {
		if s.TaskId == taskID && s.State == agentv1.TaskState_TASK_STATE_RUNNING {
			found = true
		}
	}
	if !found {
		t.Fatal("running task missing from snapshot")
	}

	r.Stop(ctx, taskID, time.Second, true)
	waitStatus(t, r, taskID, agentv1.TaskState_TASK_STATE_REMOVED)
	if list, _ := d.List(ctx, LabelTaskID+"="+taskID); len(list) != 0 {
		t.Fatalf("%d containers left after remove", len(list))
	}
}

func TestRunnerReportsBadImage(t *testing.T) {
	d := dockerOrSkip(t)
	r := NewRunner(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	taskID := "test-bad-" + time.Now().Format("150405.000000")
	go r.Run(context.Background(), &agentv1.TaskSpec{TaskId: taskID, Name: "syncloud-" + taskID, Image: "syncloud.invalid/nope:1"})
	for {
		select {
		case s := <-r.out:
			if s.State == agentv1.TaskState_TASK_STATE_FAILED {
				if s.Error == "" {
					t.Fatal("failure without an error message")
				}
				return
			}
		case <-time.After(60 * time.Second):
			t.Fatal("no failure reported for an unpullable image")
		}
	}
}

// A new image that cannot be downloaded must not cost the running container:
// images come over the internet, so a pull can fail.
func TestRunnerKeepsTheContainerWhenTheNewImageCannotBePulled(t *testing.T) {
	d := dockerOrSkip(t)
	ctx := context.Background()
	r := NewRunner(d, slog.New(slog.NewTextHandler(io.Discard, nil)))
	taskID := "test-keep-" + time.Now().Format("150405.000000")
	spec := &agentv1.TaskSpec{
		TaskId: taskID, Name: "syncloud-" + taskID, Image: testImage,
		Command: []string{"sleep", "300"}, Restart: agentv1.RestartPolicy_RESTART_POLICY_NO,
	}
	t.Cleanup(func() { r.Stop(context.Background(), taskID, time.Second, true) })
	r.Run(ctx, spec)
	first := waitStatus(t, r, taskID, agentv1.TaskState_TASK_STATE_RUNNING)

	spec.Image = "syncloud.invalid/nope:1"
	go r.Run(ctx, spec)
	for failed := false; !failed; {
		select {
		case s := <-r.out:
			failed = s.TaskId == taskID && s.State == agentv1.TaskState_TASK_STATE_FAILED
		case <-time.After(60 * time.Second):
			t.Fatal("no failure reported for an unpullable image")
		}
	}
	list, err := d.List(ctx, LabelTaskID+"="+taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != first.ContainerId || list[0].State != "running" {
		t.Fatalf("containers after the failed pull: %+v, want %s still running", list, first.ContainerId)
	}
}

func TestTrustRegistry(t *testing.T) {
	DockerCertsDir = t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	trustRegistry(log, "registry.10-77-0-11.sslip.io/shop/hello:v1", "PEM")
	b, err := os.ReadFile(filepath.Join(DockerCertsDir, "registry.10-77-0-11.sslip.io", "ca.crt"))
	if err != nil || string(b) != "PEM" {
		t.Fatalf("ca.crt: %q %v", b, err)
	}
	for _, image := range []string{"busybox:1.37", "../etc/x/y:1", "library/nginx"} {
		trustRegistry(log, image, "PEM")
	}
	entries, _ := os.ReadDir(DockerCertsDir)
	if len(entries) != 1 {
		t.Fatalf("wrote certificates for images without a registry host: %v", entries)
	}
	a := &agentv1.TaskSpec{TaskId: "t", Image: "x"}
	b2 := &agentv1.TaskSpec{TaskId: "t", Image: "x", RegistryCa: "PEM", RegistryAuth: "tok"}
	if SpecHash(a) != SpecHash(b2) {
		t.Fatal("the registry certificate changes the spec hash (would recreate containers)")
	}
}

func TestRemovableVolume(t *testing.T) {
	for name, want := range map[string]bool{
		"syncloud-db-abc-m0": true, "syncloud-etcd-e0": true,
		"syncloud-registry": false, "syncloud-git": false, "pgdata": false,
	} {
		if got := removableVolume(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

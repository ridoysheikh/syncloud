package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func exitCode(err error) int {
	var c interface{ ExitCode() int }
	if errors.As(err, &c) {
		return c.ExitCode()
	}
	return 1
}

func TestRecoverCommand(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	src := t.TempDir()
	box, rk, err := secrets.LoadOrCreate(src)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(src, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := backup.NewManager(st, box, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := m.SetConfig(ctx, backup.Config{Endpoint: s.URL, Region: "us-east-1", Bucket: "backups", Prefix: "prod",
		AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunNow(ctx); err != nil { // also marks the owner as active now
		t.Fatal(err)
	}
	// Nobody at a keyboard.
	old := ask
	ask = func(string, bool) (string, error) { return "", errNoTerminal }
	defer func() { ask = old }()

	root := t.TempDir()
	write := func(name, v string) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dir, env := filepath.Join(root, "data"), filepath.Join(root, "controller.env")
	args := func(extra ...string) []string {
		return append([]string{"recover", "--data-dir", dir, "--env-file", env, "--public-ip", "203.0.113.50",
			"--s3-endpoint", s.URL, "--s3-bucket", "backups", "--s3-access-key-id", "AK",
			"--s3-secret-key-file", write("secret", "SK"), "--recovery-key-file", write("rk", rk),
			"--agent-data-dir", filepath.Join(root, "no-agent")}, extra...)
	}
	if err := run(args()); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("without a person or --yes: %v", err)
	}
	err = run(args("--yes"))
	if exitCode(err) != 3 || !strings.Contains(err.Error(), "--take-over") {
		t.Errorf("the old controller is active: %d %v", exitCode(err), err)
	}
	if _, serr := os.Stat(dir); serr == nil {
		t.Fatal("restored without permission to take over")
	}
	if err := run(args("--yes", "--take-over")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "syncloud.db"), filepath.Join(dir, "controller.claim"), filepath.Join(dir, "master.key"), env} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	// Run again once this server's controller owns the storage: its own
	// activity is not another controller's.
	mine := backup.NewManager(st, box, src, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := mine.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mine.CheckOwner(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := os.ReadFile(filepath.Join(src, "controller.id"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "controller.id"), id, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(args("--yes")); err != nil {
		t.Errorf("run again: %v", err)
	}
	// A server with an agent already joined to a cluster is refused.
	agent := filepath.Join(root, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "agent.json"), []byte(`{"name":"worker-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := append(args("--yes", "--take-over", "--agent-data-dir", agent), "--data-dir", filepath.Join(root, "fresh"))
	if err := run(fresh); err == nil || !strings.Contains(err.Error(), "worker-1") {
		t.Errorf("onto a worker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "fresh")); err == nil {
		t.Error("restored onto a worker")
	}
	// Flags that make no sense together.
	if err := run(args("--yes", "--restore-file", "x.synbak")); err == nil {
		t.Error("--restore-file with --s3-endpoint was accepted")
	}
	if err := run([]string{"recover", "--data-dir", filepath.Join(root, "other"), "--yes"}); err == nil || !strings.Contains(err.Error(), "--s3-endpoint") {
		t.Errorf("without a source: %v", err)
	}
}

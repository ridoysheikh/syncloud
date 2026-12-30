package upgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// With standbys, they are upgraded first; after a hand-over this server is a
// standby and upgrades as one, so nothing is restarted here.
func TestStandbysAreUpgradedFirst(t *testing.T) {
	var asked []string
	s := &Service{DataDir: t.TempDir(), Current: "1.4.0", Standbys: func(_ context.Context, v string) (bool, error) {
		asked = append(asked, v)
		return true, nil
	}}
	st, err := s.Begin(context.Background(), "1.5.0")
	if err != nil || st.Phase != PhaseDone || len(asked) != 1 || asked[0] != "1.5.0" {
		t.Fatalf("%+v %v %v", st, err, asked)
	}
	if got, ok := s.State(); !ok || got.To != "1.5.0" || got.Phase != PhaseDone {
		t.Fatalf("recorded: %+v", got)
	}
	s.Standbys = func(context.Context, string) (bool, error) { return false, errors.New("w-01 did not upgrade") }
	st, err = s.Begin(context.Background(), "1.6.0")
	if err == nil || st.Phase != PhaseFailed {
		t.Fatalf("an upgrade went on without its standby: %+v %v", st, err)
	}
}

// The guard of a standby's upgrade installs the new controller and keeps it
// only if it follows the leader; otherwise the old one comes back.
func TestStandbyGuard(t *testing.T) {
	script := func(path, body string) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		body string // of the new controller; $1 is the data directory
		kept bool
	}{
		"a release that follows": {`rm "$1/upgrade/standby-pending.json"; sleep 2`, true},
		"one that dies":          {`exit 1`, false},
		"one that never follows": {`sleep 30`, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir, data := t.TempDir(), t.TempDir()
			exe, next := filepath.Join(dir, "syncloud-controller"), filepath.Join(dir, "new")
			script(exe, "sleep 30")
			script(next, c.body)
			old := exec.Command("sleep", "30")
			if err := old.Start(); err != nil {
				t.Fatal(err)
			}
			go func() { _ = old.Wait() }()
			t.Cleanup(func() { _ = old.Process.Kill() })
			p := StandbyPending{Version: "1.5.0", From: "1.4.0", New: next, Downloads: filepath.Join(dir, "downloads"),
				Run: RunInfo{PID: old.Process.Pid, Exe: exe, Argv: []string{exe, data}, Env: os.Environ(), Dir: dir}}
			if err := prepareStandby(data, p); err != nil {
				t.Fatal(err)
			}
			if !StandbyUpgrading(data) {
				t.Fatal("not recorded as upgrading")
			}
			err := StandbyGuard(context.Background(), data, 1500*time.Millisecond)
			installed, _ := os.ReadFile(exe)
			isNew := strings.Contains(string(installed), c.body)
			if c.kept != (err == nil && isNew) || StandbyUpgrading(data) {
				t.Fatalf("kept=%v err=%v new binary installed=%v", c.kept, err, isNew)
			}
		})
	}
}

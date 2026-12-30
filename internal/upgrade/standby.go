package upgrade

// A standby controller upgrades itself when the leader asks. Its service is
// sandboxed, so, as for the leader, a detached guard replaces the binary and
// puts the old one back if the new one does not follow the leader.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// standbyTimeout is how long a new standby has to follow the leader.
const standbyTimeout = 3 * time.Minute

// StandbyPending is a standby's upgrade that is not confirmed yet.
type StandbyPending struct {
	Version   string    `json:"version"`
	From      string    `json:"from"`
	New       string    `json:"new"`  // the verified new controller
	Prev      string    `json:"prev"` // the running one, kept
	Downloads string    `json:"downloads,omitempty"`
	Files     Files     `json:"files,omitempty"`
	Run       RunInfo   `json:"run"`
	At        time.Time `json:"at"`
}

func standbyPendingFile(dataDir string) string {
	return filepath.Join(dataDir, "upgrade", "standby-pending.json")
}

// StandbyUpgrading reports whether an upgrade is under way.
func StandbyUpgrading(dataDir string) bool {
	var p StandbyPending
	return readJSON(standbyPendingFile(dataDir), &p) == nil && time.Since(p.At) < 2*standbyTimeout
}

// ConfirmStandby is called by a standby that follows the leader: a pending
// upgrade to the release it runs succeeded.
func ConfirmStandby(dataDir, running string) {
	var p StandbyPending
	if readJSON(standbyPendingFile(dataDir), &p) == nil && p.Version == running {
		_ = os.Remove(standbyPendingFile(dataDir))
	}
}

// BeginStandby downloads and checks the release, then starts the guard that
// installs it. This process is stopped by the guard.
func BeginStandby(ctx context.Context, dataDir string, src Source, release, current, downloads string) error {
	if !ValidVersion(release) {
		return fmt.Errorf("invalid version %q", release)
	}
	if StandbyUpgrading(dataDir) {
		return nil
	}
	run, err := CurrentRunInfo()
	if err != nil {
		return err
	}
	dir := filepath.Join(dataDir, "upgrade", "standby-"+release)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	files, err := src.Fetch(ctx, release, filepath.Join(dir, "release"))
	if err != nil {
		return err
	}
	p := StandbyPending{Version: release, From: current, Run: run, Downloads: downloads, Files: files}
	for name, path := range files {
		if strings.HasPrefix(name, "syncloud-controller-") {
			p.New = path
		}
	}
	if got, err := binaryVersion(ctx, p.New); err != nil {
		return fmt.Errorf("new controller does not run: %w", err)
	} else if got != release {
		return fmt.Errorf("new controller reports version %q, not %q", got, release)
	}
	if err := prepareStandby(dataDir, p); err != nil {
		return err
	}
	argv := []string{filepath.Join(dir, "syncloud-controller.prev"), "standby-guard", "--data-dir", dataDir}
	if err := Spawn(fmt.Sprintf("syncloud-standby-upgrade-%d", time.Now().Unix()), filepath.Join(dir, "guard.log"), run.Unit != "", argv...); err != nil {
		_ = os.Remove(standbyPendingFile(dataDir))
		return fmt.Errorf("start guard: %w", err)
	}
	return nil
}

// prepareStandby keeps the running binary and records the upgrade.
func prepareStandby(dataDir string, p StandbyPending) error {
	dir := filepath.Join(dataDir, "upgrade", "standby-"+p.Version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p.Prev, p.At = filepath.Join(dir, "syncloud-controller.prev"), time.Now().UTC()
	if err := copyFile(p.Run.Exe, p.Prev, 0o755); err != nil {
		return fmt.Errorf("keep current binary: %w", err)
	}
	return writeJSON(standbyPendingFile(dataDir), p)
}

// StandbyGuard installs the new controller and waits for it to follow the
// leader (it removes the pending file); otherwise the old one is restored.
func StandbyGuard(ctx context.Context, dataDir string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = standbyTimeout
	}
	var p StandbyPending
	if err := readJSON(standbyPendingFile(dataDir), &p); err != nil {
		return errors.New("no standby upgrade pending")
	}
	restore := func(reason string) error {
		_ = Stop(p.Run, 30*time.Second)
		if err := Install(p.Prev, p.Run.Exe); err != nil {
			return fmt.Errorf("restore %s: %w", p.Run.Exe, err)
		}
		_ = os.Remove(standbyPendingFile(dataDir))
		if _, err := Start(p.Run, filepath.Join(dataDir, "upgrade", "standby.log")); err != nil {
			return err
		}
		return fmt.Errorf("upgrade to %s: %s; rolled back to %s", p.Version, reason, p.From)
	}
	if err := Stop(p.Run, 30*time.Second); err != nil {
		_ = os.Remove(standbyPendingFile(dataDir))
		return err
	}
	if err := installDownloads(p.Downloads, p.Files); err != nil {
		fmt.Fprintln(os.Stderr, "worker downloads:", err)
	}
	if err := Install(p.New, p.Run.Exe); err != nil {
		return restore(err.Error())
	}
	pid, err := Start(p.Run, filepath.Join(dataDir, "upgrade", "standby.log"))
	if err != nil {
		return restore(err.Error())
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(standbyPendingFile(dataDir)); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		switch {
		case p.Run.Unit == "" && !alive(pid):
			p.Run.PID = pid
			return restore("the new controller exited")
		case time.Now().After(deadline):
			p.Run.PID = pid
			return restore("the new controller did not follow the leader")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

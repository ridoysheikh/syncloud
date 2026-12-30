package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/ha"
)

func TestCommandsRefuseOnAStandby(t *testing.T) {
	dir := t.TempDir()
	if err := ha.WriteLocal(dir, ha.Local{Self: "node_b", Leads: false}); err != nil {
		t.Fatal(err)
	}
	if err := ha.WriteCluster(dir, ha.Cluster{Leader: "ctl-0"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"restore", "--data-dir", dir, "--file", filepath.Join(dir, "x.synbak")},
		{"recover", "--data-dir", dir},
		{"recovery-key", "verify", "--data-dir", dir},
		{"recovery-key", "rotate", "--data-dir", dir, "--yes"},
		{"take-ownership", "--data-dir", dir},
		{"upgrade", "--data-dir", dir},
		{"doctor", "--data-dir", dir},
	} {
		err := run(args)
		if err == nil || !strings.Contains(err.Error(), "standby") || !strings.Contains(err.Error(), "ctl-0") {
			t.Errorf("%s: %v, want a refusal naming ctl-0", strings.Join(args[:2], " "), err)
		}
	}
	// Nothing was created where the copy of the database goes.
	if _, err := os.Stat(filepath.Join(dir, "syncloud.db")); !os.IsNotExist(err) {
		t.Errorf("a command touched the database: %v", err)
	}
}

func TestTheLeaderRunsCommands(t *testing.T) {
	dir := t.TempDir()
	if err := refuseOnStandby(dir); err != nil {
		t.Errorf("a single controller: %v", err)
	}
	if err := ha.WriteLocal(dir, ha.Local{Self: "node_a", Leads: true}); err != nil {
		t.Fatal(err)
	}
	if err := refuseOnStandby(dir); err != nil {
		t.Errorf("the leader: %v", err)
	}
}

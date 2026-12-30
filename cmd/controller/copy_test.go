package main

import (
	"testing"

	"github.com/ridoysheikh/syncloud/internal/replica"
)

// Metrics and logs go to one standby and stay with it: switching to whichever
// is ahead at the moment would leave each with a patchwork.
func TestCopyStaysWithOneStandby(t *testing.T) {
	p := map[string]replica.Progress{"s1": {Copy: true, Behind: 10}, "s2": {Copy: true}}
	if got := pickStandby("", p); got != "s2" {
		t.Errorf("first choice %q, want the most up to date", got)
	}
	if got := pickStandby("s1", p); got != "s1" {
		t.Errorf("switched to %q although s1 is usable", got)
	}
	p["s1"] = replica.Progress{}
	if got := pickStandby("s1", p); got != "s2" {
		t.Errorf("s1 has no copy: %q", got)
	}
	if got := pickStandby("s2", nil); got != "" {
		t.Errorf("no standby connected: %q", got)
	}
}

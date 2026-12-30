package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The watchdog is installed on a machine of its own: it carries what sends a
// message, not the platform with its database and storage.
func TestCarriesNoPlatform(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		for _, no := range []string{"/internal/store", "/internal/backup", "/internal/alerts", "modernc.org/sqlite"} {
			if strings.HasSuffix(dep, no) {
				t.Errorf("it carries %s", dep)
			}
		}
	}
}

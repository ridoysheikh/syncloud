package backup

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStateFilesAreTheBundlePlusTheMasterKey(t *testing.T) {
	dir := t.TempDir()
	host := filepath.Join(t.TempDir(), "controller.env")
	for _, f := range []string{
		"syncloud.db", "syncloud.db-wal", "master.key", "master.key.wrapped", "ca.key", "registry/registry-token.key",
		"recovery-key", "setup-token", "local-join.token", "controller.id", "ha.json", "ha/1a2b/raft.json", "geodb/table.bin", "controllers.json", "images/a.tar", "upgrade/state.json", ".copy-1", "x.tmp",
	} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(host, []byte("x"), 0o600)
	files, err := StateFiles(dir, map[string]string{"host/controller.env": host, "host/absent": host + ".gone"})
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Sorted(maps.Keys(files))
	want := []string{"ca.key", "controllers.json", "host/controller.env", "master.key", "master.key.wrapped", "registry/registry-token.key"}
	if !slices.Equal(got, want) {
		t.Fatalf("files = %v, want %v", got, want)
	}
	for _, name := range want {
		if !StateName(name) {
			t.Errorf("StateName(%q) = false", name)
		}
	}
	for _, name := range []string{"syncloud.db", "syncloud.db-wal", "recovery-key", "../x", "/etc/passwd", "a/../../x", "", "controller.claim"} {
		if StateName(name) {
			t.Errorf("StateName(%q) = true", name)
		}
	}
}

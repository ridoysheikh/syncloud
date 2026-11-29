package dbs

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A database restored in a drill reads the archive and writes nothing: no
// archiving, no archive of its own.
func TestDrillDatabaseArchivesNothing(t *testing.T) {
	ctx := context.Background()
	f := bootstrapped(t)
	fakeEtcd(t, f)
	s := fakeArchive(t, f.m)
	base := "syncloud-pg/" + f.d.ID
	putBackup(s, base, "base_1", f.now.Add(-time.Hour))
	f.m.Drill = func() bool { return true }
	if err := f.m.StartRebuild(ctx, f.d.ID, f.now, nil); err != nil {
		t.Fatal(err)
	}
	cfg, env := patroniOf(t, f, f.mb)
	if env["WALG_S3_PREFIX"] != "" || env["WALG_LIBSODIUM_KEY"] != "" || env["WALG_RESTORE_S3_PREFIX"] != "s3://pg-backups/"+base {
		t.Errorf("env %v", env)
	}
	params := cfg["postgresql"].(map[string]any)["parameters"].(map[string]any)
	if params["archive_command"] != "/bin/true" || strings.Contains(encode(cfg["postgresql"]), "wal-g") {
		t.Errorf("archiving: %v %s", params["archive_command"], encode(cfg["postgresql"]))
	}
	if bs := cfg["bootstrap"].(map[string]any); bs["method"] != "walg" {
		t.Errorf("bootstrap %v", bs["method"])
	}
}

package dbs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A database's first base backup is often started while it restarts to turn
// backups on, so a database that has never had one tries again soon. After
// that, and once it keeps failing, a failure waits an hour.
func TestFirstBackupIsRetriedSoon(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.markHasData(t)
	f.m.setLive(f.mb.ID, &Live{Role: "master"})
	d, err := f.m.st.DatabaseByID(ctx, f.d.ID)
	if err != nil {
		t.Fatal(err)
	}
	latest := func() string {
		t.Helper()
		runs, err := f.m.st.DatabaseBackups(ctx, d.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) == 0 {
			return ""
		}
		return runs[0].ID
	}
	// started reports whether a tick after the wait starts a run. The node of
	// the test takes no tasks, so a started run has failed at once.
	started := func(after time.Duration) bool {
		t.Helper()
		f.later(after)
		before := latest()
		f.m.backupTick(ctx, d)
		return latest() != before
	}
	if !started(0) {
		t.Fatal("no first run")
	}
	if started(10 * time.Second) {
		t.Error("tried again at once")
	}
	for i := 2; i <= 5; i++ {
		if !started(2 * time.Minute) {
			t.Fatalf("a database without a backup waited too long for attempt %d", i)
		}
	}
	if started(2 * time.Minute) {
		t.Error("one that keeps failing is tried every minute for ever")
	}
	if !started(time.Hour) {
		t.Fatal("not tried after an hour")
	}
	f.later(time.Hour)
	ok := store.DatabaseBackup{ID: fmt.Sprintf("%s_ok", backupTaskID(d)), DatabaseID: d.ID, NodeID: "node_1", Member: "m0", Trigger: "manual", StartedAt: f.m.now().UTC()}
	if err := f.m.st.AddDatabaseBackup(ctx, ok); err != nil {
		t.Fatal(err)
	}
	f.m.finishBackup(ctx, d, ok.ID, "ok", "")
	if !started(25 * time.Hour) {
		t.Fatal("no daily run")
	}
	if started(2 * time.Minute) {
		t.Error("a database with a backup waits an hour after a failure")
	}
}

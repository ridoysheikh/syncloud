package dbs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A database held by a recovery is sent to no node and backed up nowhere.
func TestHeldDatabaseSendsNothing(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.m.DatabaseHeld = func(string) bool { return true }
	f.m.BackupHeld = func(string) bool { return true }
	v, err := f.m.Create(ctx, CreateRequest{Name: "later", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	f.m.reconcile(ctx, v.ID)
	members, err := f.m.st.DatabaseMembers(ctx, v.ID)
	if err != nil || len(members) != 0 {
		t.Errorf("members placed: %+v %v", members, err)
	}
	if d := mustDB(t, f.m, v.ID); !strings.Contains(d.Status, "recovery") {
		t.Errorf("status %q", d.Status)
	}
	if _, err := f.m.StartBackup(ctx, f.d); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("base backup: %v", err)
	}
	withRecovery(f.m)
	if _, err := f.m.TakeSnapshot(ctx, mustDB(t, f.m, v.ID)); !errors.Is(err, backup.ErrRecovering) {
		t.Errorf("snapshot: %v", err)
	}
	f.m.autoscale(ctx, v.ID)
	// Deleting still works.
	if err := f.m.Delete(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	f.m.reconcile(ctx, v.ID)
	if _, err := f.m.st.DatabaseByID(ctx, v.ID); err == nil {
		t.Error("a held database cannot be deleted")
	}
}

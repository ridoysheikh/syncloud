package dbs

import (
	"context"
	"errors"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby takes no base backup (which also removes old ones)
// and no snapshot.
func TestStandbyBacksUpNothing(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.m.Standby = func() (string, bool) { return "replaced", true }
	if _, err := f.m.StartBackup(ctx, f.d); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("base backup: %v", err)
	}
	withRecovery(f.m)
	kv, err := f.m.Create(ctx, CreateRequest{Name: "kv", Engine: EngineValkey, Actor: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.TakeSnapshot(ctx, mustDB(t, f.m, kv.ID)); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("snapshot: %v", err)
	}
}

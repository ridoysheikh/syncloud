package recovery

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

func gateStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

var holdKinds = []string{HoldJobs, HoldAutoscale, HoldRebalance, HoldImageWatch, HoldPools, HoldRegMaint, HoldProtect, HoldPrune, HoldCleanup}

func TestGateHoldsUntilRecovered(t *testing.T) {
	ctx := context.Background()
	st := gateStore(t)
	var none *Gate
	if none.Active() || none.Held(HoldJobs) || none.DatabaseHeld("db_1") || none.BackupHeld("database", "db_1") {
		t.Error("no gate holds something")
	}
	g, err := NewGate(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if g.Active() || g.Held(HoldJobs) || g.DatabaseHeld("db_1") {
		t.Error("no recovery, yet held")
	}
	if err := SaveState(ctx, st, State{ID: "rec_1", Active: true, Phase: "claim"}); err != nil {
		t.Fatal(err)
	}
	// What a restart finds.
	if g, err = NewGate(ctx, st); err != nil {
		t.Fatal(err)
	}
	for _, k := range holdKinds {
		if !g.Held(k) {
			t.Errorf("%s is free during a recovery", k)
		}
	}
	if g.Held(HoldBuilds) {
		t.Error("builds are needed to recover images")
	}
	if g.Held(HoldNotify) {
		t.Error("the person is not told what a recovery needs from them")
	}
	if !g.DatabaseHeld("db_1") || !g.BackupHeld("database", "db_1") || !g.BackupHeld("gitserver", "") {
		t.Error("an item not yet reached is free")
	}
	if reason, held := g.ServiceHeld(ctx, "svc_1"); !held || reason == "" {
		t.Error("services start during a recovery")
	}
	for state, want := range map[string]struct{ db, backup, service bool }{
		ItemWaiting:    {true, true, true},
		ItemRecovering: {false, true, false},
		ItemVerifying:  {false, false, false},
		ItemDone:       {false, false, false},
		ItemFailed:     {true, true, true},
		ItemLost:       {false, false, false},
	} {
		if err := g.Update(ctx, func(s *State) {
			s.Items = []Item{{Kind: "database", ID: "db_1", State: state}, {Kind: "service", ID: "svc_1", State: state, Detail: "its database failed"}}
		}); err != nil {
			t.Fatal(err)
		}
		_, svc := g.ServiceHeld(ctx, "svc_1")
		if g.DatabaseHeld("db_1") != want.db || g.BackupHeld("database", "db_1") != want.backup || svc != want.service {
			t.Errorf("%s: database %v backup %v service %v", state, g.DatabaseHeld("db_1"), g.BackupHeld("database", "db_1"), svc)
		}
	}
	if again, _ := NewGate(ctx, st); len(again.State().Items) != 2 {
		t.Error("progress lost at a restart")
	}
	if err := g.Update(ctx, func(s *State) { s.Active = false }); err != nil {
		t.Fatal(err)
	}
	for _, k := range holdKinds {
		if g.Held(k) {
			t.Errorf("%s still held after the recovery", k)
		}
	}
	if _, held := g.ServiceHeld(ctx, "svc_2"); held || g.DatabaseHeld("db_2") {
		t.Error("held after the recovery")
	}
}

// A drill restores data but never lets anything else go.
func TestGateInADrill(t *testing.T) {
	ctx := context.Background()
	st := gateStore(t)
	if err := SaveState(ctx, st, State{ID: "rec_1", Active: true, Drill: true,
		Items: []Item{{Kind: "database", ID: "db_1", State: ItemDone}, {Kind: "service", ID: "svc_1", State: ItemDone}}}); err != nil {
		t.Fatal(err)
	}
	g, err := NewGate(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	_, svc := g.ServiceHeld(ctx, "svc_1")
	if !g.Drill() || g.DatabaseHeld("db_1") || !g.BackupHeld("database", "db_1") || !svc || !g.Held(HoldBuilds) || !g.Held(HoldNotify) {
		t.Error("a drill let something go (or holds the restore itself)")
	}
}

// What a restored controller must forget: removals that could delete a volume
// holding newer data, and cloud servers it was still waiting for.
func TestSanitize(t *testing.T) {
	ctx := context.Background()
	st := gateStore(t)
	now := time.Now().UTC()
	for _, o := range []store.DatabaseOrphan{
		{TaskID: "dbm_1", NodeID: "node_2", Volume: "syncloud-db-db_x-m1", CreatedAt: now},
		{TaskID: "dbe_1", NodeID: "node_2", Volume: "syncloud-etcd-e0", CreatedAt: now},
	} {
		if err := st.AddDatabaseOrphan(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp_1", Name: "c", Type: "webhook", ConfigEnc: []byte("x"), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutNodePool(ctx, store.NodePool{ID: "pool_1", Name: "workers", Role: "worker", ProviderID: "cp_1", Spec: "{}", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []store.PoolServer{{PoolID: "pool_1", ServerID: "1", Name: "w-1", State: "creating", CreatedAt: now, UpdatedAt: now},
		{PoolID: "pool_1", ServerID: "2", Name: "w-2", State: "joined", CreatedAt: now, UpdatedAt: now}} {
		if err := st.PutPoolServer(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := Sanitize(ctx, st); err != nil {
		t.Fatal(err)
	}
	if o, err := st.DatabaseOrphanByTask(ctx, "dbm_1"); err != nil || o.Volume != "" {
		t.Errorf("database orphan: %+v %v", o, err)
	}
	if o, _ := st.DatabaseOrphanByTask(ctx, "dbe_1"); o.Volume == "" {
		t.Error("etcd's old volume is of no use and goes")
	}
	servers, _ := st.ListPoolServers(ctx, "pool_1")
	for _, s := range servers {
		if (s.ServerID == "1" && (s.State != "failed" || s.Message == "")) || (s.ServerID == "2" && s.State != "joined") {
			t.Errorf("%+v", s)
		}
	}
}

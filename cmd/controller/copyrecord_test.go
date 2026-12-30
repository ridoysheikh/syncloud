package main

import (
	"os"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/replica"
)

// What a controller tells the voters about its data comes from where that data
// is from, not from the voter list, which arrives ahead of the database.
func TestStatusComesFromTheCopy(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Controller{DataDir: dir}
	if err := os.WriteFile(cfg.DBPath(), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ha.WriteCluster(dir, ha.Cluster{Epoch: 9}); err != nil {
		t.Fatal(err)
	}
	h := &standbys{cfg: cfg, record: openCopyRecord(dir)}
	if st := h.status(); st.Complete {
		t.Errorf("a standby that never had a whole copy: %+v", st)
	}
	at := ha.Position{Generation: 2, Offset: 4096}
	h.record.note(ha.Copy{Epoch: 7, Position: at, Synced: time.Now().Add(-time.Hour)})
	if st := h.status(); !st.Complete || !st.Stale || st.Epoch != 7 || st.Position != at {
		t.Errorf("an hour-old copy: %+v", st)
	}
	// It survives a restart of the controller.
	again := &standbys{cfg: cfg, record: openCopyRecord(dir)}
	if st := again.status(); !st.Stale || st.Epoch != 7 || st.Position != at {
		t.Errorf("after a restart: %+v", st)
	}
	h.record.note(ha.Copy{Epoch: 7, Position: at, Synced: time.Now()})
	if st := h.status(); st.Stale {
		t.Errorf("a copy in step: %+v", st)
	}
	h.record.note(ha.Copy{Partial: true})
	if st := h.status(); st.Complete {
		t.Errorf("while the database is replaced: %+v", st)
	}
	// The data of the controller that led is the data itself, however long ago,
	// and keeps its epoch though a newer voter list has arrived.
	h.record.note(ha.Copy{Epoch: 8, Position: at, Synced: time.Now().Add(-time.Hour), Led: true})
	h.local.Leads = true
	if st := h.status(); !st.Complete || st.Stale || st.Epoch != 8 || st.Position != at {
		t.Errorf("the old leader: %+v", st)
	}
	// A controller that has not written a record yet, but leads.
	fresh := &standbys{cfg: cfg, record: openCopyRecord(t.TempDir()), local: ha.Local{Leads: true}}
	if st := fresh.status(); !st.Complete || st.Stale || st.Epoch != 9 {
		t.Errorf("a leader without a record: %+v", st)
	}
}

// Where an election decides, a person can still order a copy that fell behind
// to lead, when nothing better is left.
func TestTakeOverAnOldCopy(t *testing.T) {
	standby := func(synced time.Time) string {
		dir := t.TempDir()
		c := ha.Cluster{Leader: "ctl-0"}
		for _, id := range []string{"node_a", "node_b", "node_c"} {
			c.Voters = append(c.Voters, ha.Voter{ID: id, Role: ha.Standby})
		}
		if err := ha.WriteCluster(dir, c); err != nil {
			t.Fatal(err)
		}
		if err := ha.WriteLocal(dir, ha.Local{Self: "node_b", AgentDir: "/agent"}); err != nil {
			t.Fatal(err)
		}
		openCopyRecord(dir).note(ha.Copy{Epoch: 7, Synced: synced})
		return dir
	}
	if err := run([]string{"take-over", "--data-dir", standby(time.Now()), "--yes"}); err == nil {
		t.Error("a copy in step was ordered past the election")
	}
	old := standby(time.Now().Add(-time.Hour))
	if err := run([]string{"take-over", "--data-dir", old, "--yes"}); err != nil {
		t.Fatal(err)
	}
	if l, err := ha.ReadLocal(old); err != nil || !l.Takeover {
		t.Errorf("not recorded: %+v %v", l, err)
	}
}

// The settings are backed up every few minutes while no standby holds them,
// whatever the voter list says.
func TestAloneUntilAStandbyHoldsACopy(t *testing.T) {
	dir := t.TempDir()
	list := ha.Cluster{Leader: "ctl-0", Voters: []ha.Voter{{ID: "node_a", Name: "ctl-0", Role: ha.Standby}, {ID: "node_w", Name: "w", Role: ha.Witness}}}
	if err := ha.WriteCluster(dir, list); err != nil {
		t.Fatal(err)
	}
	h := &standbys{cfg: config.Controller{DataDir: dir}, cluster: list}
	if !h.alone() {
		t.Error("the leader and a witness count as a copy elsewhere")
	}
	h.copier.Store(&replica.Service{})
	if !h.alone() {
		t.Error("a standby that is not connected counts")
	}
}

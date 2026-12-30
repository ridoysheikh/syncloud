package dbs

import (
	"context"
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Just after a failover the old primary can come back still saying it leads.
// The one on the newer timeline is the one that was promoted.
func TestTheNewerTimelineLeads(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	members := []store.DatabaseMember{f.mb, f.addMember(t, MemberPrefix+"2", 1)}
	bodies := []string{"", ""}
	claim := func(i, timeline int) {
		bodies[i] = `{"role":"primary","state":"running","timeline":` + string(rune('0'+timeline)) + `,"xlog":{"location":9000}}`
	}
	for i := range members {
		members[i].IP = []string{"127.83.0.71", "127.83.0.72"}[i]
		members[i].State = store.TaskRunning
		if err := f.m.st.UpdateDatabaseMember(ctx, members[i], f.now); err != nil {
			t.Fatal(err)
		}
		fakePatroni(t, members[i].IP, &bodies[i])
	}
	probe := func(current int) (primary, failovers int) {
		t.Helper()
		before := len(failoverEvents(t, f))
		st := f.st
		st.Bootstrapped, st.Primary = true, current
		f.m.probePostgres(ctx, f.d, st, f.sec, members)
		d, err := f.m.st.DatabaseByID(ctx, f.d.ID)
		if err != nil {
			t.Fatal(err)
		}
		primary = current
		events := failoverEvents(t, f)
		if len(events) > before {
			primary = parseState(d.State).Primary
		}
		return primary, len(events) - before
	}
	claim(0, 5)
	claim(1, 4) // just unfrozen, not demoted yet
	if p, n := probe(0); p != 0 || n != 0 {
		t.Errorf("followed the old primary: m%d, %d failovers", p, n)
	}
	claim(0, 4)
	claim(1, 5)
	if p, n := probe(0); p != 1 || n != 1 {
		t.Errorf("the promoted one: m%d, %d failovers", p, n)
	}
	claim(0, 5)
	claim(1, 5)
	for _, current := range []int{0, 1} {
		if p, n := probe(current); p != current || n != 0 {
			t.Errorf("nothing to choose by: m%d became m%d", current, p)
		}
	}
}

// The first leader of a new database takes over from nobody.
func TestTheFirstLeaderIsNotAFailover(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	mb := f.addMember(t, MemberPrefix+"2", 1)
	mb.IP, mb.State = "127.83.0.73", store.TaskRunning
	if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	body := `{"role":"primary","state":"running","timeline":1}`
	fakePatroni(t, mb.IP, &body)
	f.m.probePostgres(ctx, f.d, f.st, f.sec, []store.DatabaseMember{mb})
	if events := failoverEvents(t, f); len(events) != 0 {
		t.Errorf("recorded as a failover: %+v", events)
	}
	d, err := f.m.st.DatabaseByID(ctx, f.d.ID)
	if err != nil || parseState(d.State).Primary != 1 {
		t.Errorf("primary: %d %v", parseState(d.State).Primary, err)
	}
}

func failoverEvents(t *testing.T, f pgFixture) (out []store.DatabaseEvent) {
	t.Helper()
	all, err := f.m.st.DatabaseEvents(context.Background(), f.d.ID, 100, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Kind == "failover" {
			out = append(out, e)
		}
	}
	return out
}

// A change that restarts every member switches over once: the primary last.
func TestThePrimaryRestartsLast(t *testing.T) {
	members := []store.DatabaseMember{{Ordinal: 0}, {Ordinal: 1}, {Ordinal: 2}}
	var got []int
	for _, m := range primaryLast(members, 0) {
		got = append(got, m.Ordinal)
	}
	if !slices.Equal(got, []int{1, 2, 0}) || members[0].Ordinal != 0 {
		t.Errorf("order %v (input %v)", got, members)
	}
}

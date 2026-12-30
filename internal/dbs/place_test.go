package dbs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

func TestNoRegionsNoTags(t *testing.T) {
	for name, c := range map[string]struct {
		region, home string
		all          []string
	}{
		"nothing labelled":   {"", "", []string{"", ""}},
		"everything at home": {"eu", "eu", []string{"eu", "eu"}},
		"one not labelled":   {"", "eu", []string{"eu", ""}},
		"no home region":     {"us", "", []string{"eu", "us"}},
	} {
		if tags := pgTags(c.region, c.home, c.all, true); tags != nil {
			t.Errorf("%s: %v", name, tags)
		}
	}
}

func TestDistantMemberIsNeverSynchronous(t *testing.T) {
	for _, across := range []bool{true, false} {
		tags := pgTags("us", "eu", []string{"eu", "eu", "us"}, across)
		if tags["nosync"] != true {
			t.Errorf("across %v: %v", across, tags)
		}
	}
	if tags := pgTags("eu", "eu", []string{"eu", "us"}, true); tags["nosync"] == true {
		t.Errorf("a local member: %v", tags)
	}
}

func TestLocalReplicaIsPromotedFirst(t *testing.T) {
	all := []string{"eu", "eu", "us"}
	local, distant := pgTags("eu", "eu", all, true), pgTags("us", "eu", all, true)
	if l, d := local["failover_priority"].(int), distant["failover_priority"].(int); l <= d || d < 1 || distant["nofailover"] == true {
		t.Errorf("local %v, distant %v", local, distant)
	}
}

func TestSwitchOffForbidsDistantPromotion(t *testing.T) {
	tags := pgTags("us", "eu", []string{"eu", "us"}, false)
	if tags["nofailover"] != true || tags["failover_priority"].(int) != 0 {
		t.Errorf("%v", tags)
	}
}

func TestReplicaInAnotherZone(t *testing.T) {
	view := func(name, region, zone string) nodes.View {
		v := nodes.View{Name: name}
		v.Region, v.Zone = region, zone
		return v
	}
	all := []nodes.View{view("eu1", "eu", "a"), view("eu2", "eu", "a"), view("eu3", "eu", "b"), view("us1", "us", "a")}
	// The best choice leaves eu3 alone: home region, another zone.
	left := func(avoid []string) (out []string) {
		for _, n := range all {
			if !slices.Contains(avoid, n.Name) {
				out = append(out, n.Name)
			}
		}
		return out
	}
	tiers := memberAvoid(all, []string{"eu1"}, "eu")
	want := [][]string{{"eu3"}, {"eu2", "eu3"}, {"eu2", "eu3", "us1"}}
	if len(tiers) != len(want) {
		t.Fatalf("%v", tiers)
	}
	for i := range want {
		if got := left(tiers[i]); !slices.Equal(got, want[i]) {
			t.Errorf("choice %d leaves %v, want %v", i, got, want[i])
		}
	}
	// Without regions: as before, anywhere but beside another member.
	if tiers := memberAvoid(all, []string{"eu1"}, ""); !slices.Equal(left(tiers[len(tiers)-1]), []string{"eu2", "eu3", "us1"}) {
		t.Errorf("no home region: %v", tiers)
	}
}

func TestMemberRegion(t *testing.T) {
	for _, c := range []struct {
		others   []string
		taken    []string // where the other data members are
		homeFree bool
		want     string
	}{
		{[]string{"us"}, nil, true, "eu"},                  // the primary
		{[]string{"us"}, []string{"eu"}, true, "eu"},       // the first replica
		{[]string{"us"}, []string{"eu", "eu"}, true, "us"}, // further ones where asked
		{[]string{"ap", "us"}, []string{"eu", "eu", "us"}, true, "ap"},
		{nil, []string{"eu", "eu"}, true, "eu"},
		{[]string{"us"}, []string{"eu"}, false, "us"}, // no second server at home
	} {
		if got := memberRegion("eu", c.others, c.taken, c.homeFree); got != c.want {
			t.Errorf("%v beside %v: %q, want %q", c.others, c.taken, got, c.want)
		}
	}
	// Two equally good choices: a member already in one of them stays.
	if got := memberRegions("eu", []string{"ap", "us"}, []string{"eu", "eu"}, true); !slices.Equal(got, []string{"ap", "us"}) {
		t.Errorf("%v", got)
	}
}

// Regions added to a running cluster move nothing: the view says which
// copies are elsewhere than asked, and one is moved on request.
func TestMisplacedMembersAreOfferedAMove(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	second := f.addMember(t, MemberPrefix+"2", 1)
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.Added(store.Node{ID: "node_3", Name: "w3", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "us"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_3", topology.Place{Region: "eu"})
	set := func(home string) store.Database {
		f.spec.HomeRegion = home
		raw, err := json.Marshal(f.spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, string(raw), f.now); err != nil {
			t.Fatal(err)
		}
		return mustDB(t, f.m, f.d.ID)
	}
	moves := func(d store.Database) map[string]string {
		out := map[string]string{}
		for _, x := range f.m.View(ctx, d).Members {
			if x.MoveTo != "" {
				out[x.Name] = x.MoveTo
			}
		}
		return out
	}
	if got := moves(set("")); len(got) != 0 {
		t.Fatalf("no home region: %v", got)
	}
	// Both stand in us; the primary is never offered a move.
	d := set("eu")
	if got := moves(d); len(got) != 1 || got[memberName(second)] != "eu" {
		t.Fatalf("moves: %v", got)
	}
	for _, x := range f.m.View(ctx, d).Members {
		if x.Region != "us" {
			t.Errorf("%s: region %q", x.Name, x.Region)
		}
	}
	if err := f.m.ReplaceMember(ctx, d.ID, memberName(f.mb), "test"); err == nil {
		t.Fatal("the primary was removed")
	}
	f.m.setLive(f.mb.ID, &Live{Role: "slave"})
	if err := f.m.ReplaceMember(ctx, d.ID, memberName(second), "test"); err == nil {
		t.Fatal("removed with no primary to copy from")
	}
	f.m.setLive(f.mb.ID, &Live{Role: "master"})
	if err := f.m.ReplaceMember(ctx, d.ID, memberName(second), "test"); err != nil {
		t.Fatal(err)
	}
	members, err := f.m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(members, func(x store.DatabaseMember) bool { return x.ID == second.ID }) {
		t.Fatal("still there")
	}
}

func TestTagsDoNotChangeTheSpecHash(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	mb := f.addMember(t, MemberPrefix+"2", 1)
	mb.NodeID = "node_2"
	if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	_, before, err := f.m.memberSpec(f.d, f.spec, f.st, f.sec, mb)
	if err != nil {
		t.Fatal(err)
	}
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	f.spec.HomeRegion = "eu"
	_, after, err := f.m.memberSpec(f.d, f.spec, f.st, f.sec, mb)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("a region label restarts the member")
	}
	raw, err := json.Marshal(f.spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, string(raw), f.now); err != nil {
		t.Fatal(err)
	}
	cfg, _ := patroniOf(t, f, mb)
	tags := cfg["tags"].(map[string]any)
	if tags["nosync"] != true {
		t.Fatalf("the member in the other region: %v", tags)
	}
}

// Tags reach a running member through Patroni's reload, not a restart.
func TestTagsReloadARunningMember(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	mb := f.addMember(t, MemberPrefix+"2", 1)
	mb.NodeID = "node_2"
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	f.spec.HomeRegion = "eu"
	if err := f.m.st.UpdateDatabaseMember(ctx, mb, f.now); err != nil {
		t.Fatal(err)
	}
	var sent []string
	f.m.Exec = func(_ context.Context, node, task string, command []string) error {
		sent = append(sent, node+" "+task+" "+strings.Join(command, " "))
		return nil
	}
	now := f.now
	f.m.now = func() time.Time { return now }
	asItWas := map[string]any{"nofailover": false, "noloadbalance": false, "clonefrom": true}
	f.m.retag(ctx, f.d, f.spec, f.st, f.sec, mb, asItWas)
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "node_2 "+mb.ID+" sh -c ") || !strings.Contains(sent[0], "kill -HUP 1") {
		t.Fatalf("not reloaded: %v", sent)
	}
	enc := sent[0][strings.LastIndex(sent[0], " ")+1:]
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || !strings.Contains(string(raw), `"nosync": true`) {
		t.Fatalf("the settings written: %v %s", err, raw)
	}
	// Not again at once, and not at all once Patroni reports them.
	f.m.retag(ctx, f.d, f.spec, f.st, f.sec, mb, asItWas)
	now = now.Add(2 * time.Minute)
	f.m.retag(ctx, f.d, f.spec, f.st, f.sec, mb, map[string]any{"nosync": true, "failover_priority": float64(1)})
	if len(sent) != 1 {
		t.Fatalf("reloaded again: %d", len(sent))
	}
}

// From a probe only a member that runs its current settings is written to,
// and none of a database a recovery holds.
func TestRetagFromProbe(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	mb := f.addMember(t, MemberPrefix+"2", 1)
	mb.NodeID = "node_2"
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	f.spec.HomeRegion = "eu"
	raw, err := json.Marshal(f.spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.m.st.SetDatabaseSpec(ctx, f.d.ID, string(raw), f.now); err != nil {
		t.Fatal(err)
	}
	d := mustDB(t, f.m, f.d.ID)
	st := f.st
	st.Bootstrapped = true
	sent := 0
	f.m.Exec = func(context.Context, string, string, []string) error { sent++; return nil }
	status := map[string]patroniStatus{mb.ID: {Tags: map[string]any{"clonefrom": true}}}
	run := func() {
		f.m.retagMembers(ctx, d, st, f.sec, []store.DatabaseMember{mb}, status)
	}

	mb.SpecHash = "old"
	run()
	if sent != 0 {
		t.Fatal("written to a member about to be sent again")
	}
	spec, _ := parseSpec(d.Spec)
	spec.ForEngine(d.Engine)
	if _, mb.SpecHash, err = f.m.memberSpec(d, spec, st, f.sec, mb); err != nil {
		t.Fatal(err)
	}
	f.m.DatabaseHeld = func(string) bool { return true }
	run()
	if sent != 0 {
		t.Fatal("written to a held database")
	}
	f.m.DatabaseHeld = nil
	run()
	if sent != 1 {
		t.Fatalf("not written: %d", sent)
	}
}

// With no home region set anywhere, where the primary first was stays home:
// a takeover from another region does not turn everything around.
func TestHomeStaysAfterADistantTakeover(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	f.spec.Replicas = Range{Min: 1, Max: 1}
	second := f.addMember(t, MemberPrefix+"2", 1)
	second.NodeID = "node_2"
	f.m.nodes.Added(store.Node{ID: "node_2", Name: "w2", Status: store.NodeReady, StatusAt: f.now})
	f.m.nodes.SetPlace(ctx, "node_1", topology.Place{Region: "eu"})
	f.m.nodes.SetPlace(ctx, "node_2", topology.Place{Region: "us"})
	f.m.reconcile(ctx, f.d.ID)
	d := mustDB(t, f.m, f.d.ID)
	st := parseState(d.State)
	st.Primary = 1
	if home := f.m.homeRegion(ctx, d, f.spec, st, []store.DatabaseMember{f.mb, second}); home != "eu" {
		t.Fatalf("home after the takeover: %q", home)
	}
}

// Saving something else does not turn takeover back on, or drop the regions.
func TestUpdateKeepsRegionSettings(t *testing.T) {
	ctx := context.Background()
	f := newPgFixture(t)
	spec := f.spec
	off := false
	spec.HomeRegion, spec.Regions, spec.FailoverAcrossRegions = "eu", []string{"us"}, &off
	if _, err := f.m.Update(ctx, f.d.ID, spec, "test"); err != nil {
		t.Fatal(err)
	}
	spec.Regions, spec.FailoverAcrossRegions = nil, nil
	v, err := f.m.Update(ctx, f.d.ID, spec, "test")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Spec.Regions, []string{"us"}) || v.Spec.FailoverAcrossRegions == nil || *v.Spec.FailoverAcrossRegions {
		t.Fatalf("regions %v, across %v", v.Spec.Regions, v.Spec.FailoverAcrossRegions)
	}
	spec.Regions = []string{}
	if v, err = f.m.Update(ctx, f.d.ID, spec, "test"); err != nil || len(v.Spec.Regions) != 0 {
		t.Fatalf("not cleared: %v %v", v.Spec.Regions, err)
	}
}

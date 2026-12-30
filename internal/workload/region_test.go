package workload

// Home region and spreading over zones (Phase 30b).

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

var small = Resources{CPU: 0.1, Memory: 64}

func at(id, region, zone string) Candidate {
	return Candidate{ID: id, Name: id, Region: region, Zone: zone, CPU: 4, MemoryMiB: 4096, UsedMemory: 512, Eligible: true}
}

func TestSpreadPrefersEmptyZone(t *testing.T) {
	a, b, c := at("a", "eu", "z1"), at("b", "eu", "z1"), at("c", "eu", "z2")
	a.ServiceRuns, a.ZoneRuns, b.ZoneRuns = 1, 1, 1
	c.TotalRuns = 5 // busier with others, but its zone has none of this service
	if id, why := Place([]Candidate{a, b, c}, small, "spread"); id != "c" {
		t.Fatalf("picked %s %s", id, why)
	}
}

func TestHomeRegionFirst(t *testing.T) {
	eu, us := at("eu1", "eu", "z1"), at("us1", "us", "z9")
	eu.TotalRuns = 9
	home := Wanted{Home: "eu"}
	if id, why := PlaceIn([]Candidate{us, eu}, small, "spread", home); id != "eu1" {
		t.Fatalf("first task: %s %s", id, why)
	}
	// The second stays at home too, rather than spread to another region.
	eu.ServiceRuns, eu.RegionRuns, eu.ZoneRuns = 1, 1, 1
	if id, why := PlaceIn([]Candidate{us, eu}, small, "spread", home); id != "eu1" {
		t.Fatalf("second task: %s %s", id, why)
	}
	// binpack packs inside the home region.
	us.UsedMemory = 3000
	if id, _ := PlaceIn([]Candidate{us, eu}, small, "binpack", home); id != "eu1" {
		t.Fatalf("binpack left home: %s", id)
	}
}

func TestEachTickedRegionGetsATask(t *testing.T) {
	eu1, eu2, us := at("eu1", "eu", "z1"), at("eu2", "eu", "z2"), at("us1", "us", "z9")
	ap := at("ap1", "ap", "z5")
	want := Wanted{Regions: []string{"us", "eu"}, Home: "eu"}
	cands := []Candidate{ap, us, eu1, eu2}
	if id, _ := PlaceIn(cands, small, "spread", want); id != "eu1" {
		t.Fatalf("home first: %s", id)
	}
	cands[2].ServiceRuns, cands[2].ZoneRuns, cands[2].RegionRuns, cands[3].RegionRuns = 1, 1, 1, 1
	if id, _ := PlaceIn(cands, small, "spread", want); id != "us1" {
		t.Fatalf("the other ticked region: %s", id)
	}
	// Then the emptiest zone of the ticked regions, never an unticked one.
	cands[1].ServiceRuns, cands[1].ZoneRuns, cands[1].RegionRuns = 1, 1, 1
	if id, _ := PlaceIn(cands, small, "spread", want); id != "eu2" {
		t.Fatalf("third task: %s", id)
	}
}

func TestHomeRegionGoneUsesAnother(t *testing.T) {
	eu1, eu2, us := at("eu1", "eu", "z1"), at("eu2", "eu", "z2"), at("us1", "us", "z9")
	eu1.Eligible, eu1.Why = false, "not ready"
	eu2.UsedMemory = 4090
	cands := []Candidate{eu1, eu2, us}
	want := Wanted{Home: "eu"}
	id, why := PlaceIn(cands, small, "spread", want)
	if id != "us1" {
		t.Fatalf("%s %s", id, why)
	}
	if got := noRoom(cands, small, want); got != "no room in region eu (1 not enough memory, 1 not ready)" {
		t.Errorf("reason %q", got)
	}
	cands[1].UsedMemory = 512
	if got := noRoom(cands, small, want); got != "" {
		t.Errorf("a region with room: %q", got)
	}
}

func TestPinnedNodesWin(t *testing.T) {
	s := Spec{Placement: Placement{Nodes: []string{"us1"}}}.WithHomeRegion("eu")
	if w := s.Wanted(); w.Home != "" || len(w.Regions) != 0 {
		t.Errorf("a pinned service wants %+v", w)
	}
	one := Spec{Placement: Placement{Node: "us1"}}.WithHomeRegion("eu")
	if w := one.Wanted(); w.Home != "" {
		t.Errorf("a service pinned to one node wants %+v", w)
	}
	if w := (Spec{}).WithHomeRegion("eu").Wanted(); w.Home != "eu" {
		t.Errorf("home %+v", w)
	}
	ticked := Spec{Placement: Placement{Regions: []string{"us"}}}.WithHomeRegion("eu")
	if w := ticked.Wanted(); w.allows("eu") || !w.allows("us") {
		t.Errorf("ticked regions replace the home region: %+v", w)
	}
}

// Without labels and without a home region nothing is different: the cases
// of scheduler_test.go all run with empty labels, and counting one unnamed
// zone does not change the order.
func TestNoLabelsPlacesAsBefore(t *testing.T) {
	a, b := at("a", "", ""), at("b", "", "")
	a.ServiceRuns, a.ZoneRuns, a.RegionRuns = 1, 1, 1
	b.ZoneRuns, b.RegionRuns = 1, 1
	if id, _ := PlaceIn([]Candidate{a, b}, small, "spread", Wanted{}); id != "b" {
		t.Fatalf("picked %s", id)
	}
	// A home region no server is labelled with still places.
	if id, why := PlaceIn([]Candidate{a, b}, small, "spread", Wanted{Home: "eu"}); id != "b" {
		t.Fatalf("%s %s", id, why)
	}
}

func TestRebalanceReturnsHome(t *testing.T) {
	away, home := at("a", "us", "z9"), at("b", "eu", "z1")
	away.TotalRuns, away.ServiceRuns = 1, 1
	home.TotalRuns, home.ServiceRuns = 1, 1
	mt := moveTask{ID: "t", ServiceID: "s", Node: "a", Memory: 64, Fits: map[string]bool{"a": true, "b": true},
		SvcRuns: map[string]int{"a": 1, "b": 1}, Want: Wanted{Home: "eu"}}
	mv, ok := planMove([]Candidate{away, home}, nil, []moveTask{mt})
	if !ok || mv.To != "b" || !strings.Contains(mv.Why, "eu") {
		t.Fatalf("no return home: %+v %v", mv, ok)
	}
	full := home
	full.UsedMemory = 4000
	if mv, ok := planMove([]Candidate{away, full}, nil, []moveTask{mt}); ok {
		t.Fatalf("moved to a full home: %+v", mv)
	}
	// Balancing never pushes a task out of its region.
	home.TotalRuns, away.TotalRuns = 6, 0
	mt.Node, mt.SvcRuns = "b", map[string]int{"b": 1}
	if mv, ok := planMove([]Candidate{away, home}, map[string]bool{"b": true}, []moveTask{mt}); ok {
		t.Fatalf("moved away from home: %+v", mv)
	}
	// A ticked region without a task takes one from a region that has two.
	both := moveTask{ID: "t", ServiceID: "s", Node: "b", Memory: 64, Fits: map[string]bool{"a": true, "b": true},
		SvcRuns: map[string]int{"b": 2}, Want: Wanted{Regions: []string{"eu", "us"}, Home: "eu"}}
	if mv, ok := planMove([]Candidate{away, home}, nil, []moveTask{both}); !ok || mv.To != "a" {
		t.Fatalf("the empty ticked region: %+v %v", mv, ok)
	}
	// And does not take it back.
	both.Node, both.SvcRuns = "a", map[string]int{"a": 1, "b": 1}
	home.TotalRuns, away.TotalRuns = 0, 6
	if mv, ok := planMove([]Candidate{away, home}, nil, []moveTask{both}); ok {
		t.Fatalf("emptied a ticked region: %+v", mv)
	}
}

// Through the manager: tasks go to the project's home region, over its
// zones, and the service says so while they cannot.
func TestPlacementUsesTheHomeRegion(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", HomeRegion: "eu", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	reg := nodes.NewRegistry(st, bus, log)
	add := func(name, region, zone string) {
		t.Helper()
		if _, err := st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at, schedulable) VALUES (?, ?, 'ready', ?, 0, 0, 1)`,
			"node_"+name, name, "s-"+name); err != nil {
			t.Fatal(err)
		}
		reg.Added(store.Node{ID: "node_" + name, Name: name, Status: store.NodeReady, StatusAt: now, Schedulable: true})
		reg.Connected(ctx, "node_"+name, nodes.Info{CPUCores: 4, MemoryBytes: 8 << 30, DockerVersion: "28.0"})
		reg.SetPlace(ctx, "node_"+name, topology.Place{Region: region, Zone: zone})
	}
	add("eu1", "eu", "z1")
	add("us1", "us", "z9")
	add("eu2", "eu", "z2")
	m := NewManager(st, agentgw.New(st, reg, log), reg, nil, bus, log)
	v, _, err := m.Apply(ctx, env, "web", Spec{Image: "nginx:1.27"}, 0, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Scale(ctx, v.ID, 2, "test"); err != nil {
		t.Fatal(err)
	}
	m.reconcile(ctx, v.ID)
	on := func() map[string]int {
		t.Helper()
		tasks, err := st.ServiceTasks(ctx, v.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, tk := range tasks {
			if tk.Desired == "running" {
				out[strings.TrimPrefix(tk.NodeID, "node_")]++
			}
		}
		return out
	}
	if got := on(); got["eu1"] != 1 || got["eu2"] != 1 {
		t.Fatalf("placed %v, want one in each zone of eu", got)
	}
	// eu takes no more tasks: a third goes to us, and the status says why.
	for _, id := range []string{"node_eu1", "node_eu2"} {
		reg.SetSchedulable(ctx, id, false, false)
	}
	if _, err := m.Scale(ctx, v.ID, 3, "test"); err != nil {
		t.Fatal(err)
	}
	m.reconcile(ctx, v.ID)
	m.reconcile(ctx, v.ID) // the reason stays while the task is away
	sv, err := st.ServiceByID(ctx, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := on(); got["us1"] != 1 {
		t.Fatalf("placed %v, want the third in us", got)
	}
	if !strings.Contains(sv.Status, "outside region eu") || !strings.Contains(sv.Status, "not schedulable") {
		t.Errorf("status %q", sv.Status)
	}
	// eu takes tasks again but is nearly full: the rebalancer moves nothing
	// onto it, and the status must not promise that it will.
	full := func(used uint64) {
		t.Helper()
		for _, id := range []string{"node_eu1", "node_eu2"} {
			reg.SetSchedulable(ctx, id, true, false)
			reg.Heartbeat(ctx, id, nodes.Metrics{MemoryUsedBytes: used, MemoryTotalBytes: 8 << 30})
		}
		m.reconcile(ctx, v.ID)
		if sv, err = st.ServiceByID(ctx, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	full(8 << 30 * 8 / 10) // 80%
	if strings.Contains(sv.Status, "moves a task back") || !strings.Contains(sv.Status, "too full") {
		t.Errorf("status with eu at 80%%: %q", sv.Status)
	}
	full(2 << 30)
	if !strings.Contains(sv.Status, "moves a task back") {
		t.Errorf("status with room in eu: %q", sv.Status)
	}
}

package addresses

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/lbhealth"
)

var ip = netip.MustParseAddr

// fakeCloud is one floating IP and some servers.
type fakeCloud struct {
	holder  string
	servers []cloud.CloudServer
	moves   []string
	err     error
}

func (f *fakeCloud) Addresses(context.Context) ([]cloud.MovableAddress, error) {
	return []cloud.MovableAddress{{ID: "7", IP: ip("198.51.100.7"), ServerID: f.holder, Scope: "eu", Configure: true}}, f.err
}
func (f *fakeCloud) Servers(context.Context) ([]cloud.CloudServer, error) { return f.servers, f.err }
func (f *fakeCloud) Move(_ context.Context, _, server string) error {
	if f.err != nil {
		return f.err
	}
	f.holder = server
	f.moves = append(f.moves, server)
	return nil
}

type fakeLinks struct{ list []Floating }

func (f *fakeLinks) Floating(context.Context) ([]Floating, error) { return slices.Clone(f.list), nil }
func (f *fakeLinks) Held(_ context.Context, id, node string, moved time.Time) error {
	for i := range f.list {
		if f.list[i].ID == id {
			f.list[i].Holder = node
			if !moved.IsZero() {
				f.list[i].MovedAt = moved
			}
		}
	}
	return nil
}

type rig struct {
	m     *Mover
	cloud *fakeCloud
	links *fakeLinks
	now   time.Time
	nodes []Node
	// changed counts the holder changes pushed to the agents.
	changed int
}

// newRig is balancers a, b (scope eu) and c (scope us); a holds the address.
func newRig() *rig {
	r := &rig{now: time.Unix(1_000_000, 0)}
	server := func(id, name, scope, addr string) cloud.CloudServer {
		return cloud.CloudServer{ID: id, Name: name, Scope: scope, IPs: []netip.Addr{ip(addr)}}
	}
	r.cloud = &fakeCloud{holder: "1", servers: []cloud.CloudServer{server("1", "a", "eu", "203.0.113.1"), server("2", "b", "eu", "203.0.113.2"), server("3", "c", "us", "203.0.113.3")}}
	node := func(name, addr string) Node {
		return Node{ID: "node_" + name, Name: name, Ready: true, Main: ip(addr), IPs: []netip.Addr{ip(addr)}}
	}
	r.nodes = []Node{node("a", "203.0.113.1"), node("b", "203.0.113.2"), node("c", "203.0.113.3")}
	r.links = &fakeLinks{list: []Floating{{ID: "f1", ProviderID: "cp", AddressID: "7", IP: ip("198.51.100.7")}}}
	r.m = &Mover{
		Links:     r.links,
		Provider:  func(context.Context, string) (cloud.AddressProvider, error) { return r.cloud, nil },
		Balancers: func(string) []Node { return r.nodes },
		Now:       func() time.Time { return r.now },
		Changed:   func() { r.changed++ },
	}
	return r
}

func down(addrs ...string) []lbhealth.State {
	var out []lbhealth.State
	for _, a := range []string{"203.0.113.1", "203.0.113.2", "203.0.113.3", "198.51.100.7"} {
		out = append(out, lbhealth.State{IP: ip(a), Healthy: !slices.Contains(addrs, a)})
	}
	return out
}

func (r *rig) sync(t *testing.T, states []lbhealth.State) {
	t.Helper()
	r.m.Sync(context.Background(), states)
}

func TestHealthyHolderKeepsIt(t *testing.T) {
	r := newRig()
	r.sync(t, down())
	if len(r.cloud.moves) != 0 || r.links.list[0].Holder != "node_a" {
		t.Fatalf("%v %+v", r.cloud.moves, r.links.list[0])
	}
	if h := r.m.Holders(context.Background()); !slices.Equal(h["node_a"], []netip.Addr{ip("198.51.100.7")}) {
		t.Fatalf("the holder's agent sets it: %v", h)
	}
}

func TestMoveStaysInScope(t *testing.T) {
	r := newRig()
	r.sync(t, down())
	r.now = r.now.Add(time.Hour)
	r.sync(t, down("203.0.113.1", "198.51.100.7"))
	if !slices.Equal(r.cloud.moves, []string{"2"}) || r.links.list[0].Holder != "node_b" || r.changed == 0 {
		t.Fatalf("%v %+v", r.cloud.moves, r.links.list[0])
	}
	if p := r.m.Problems(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
}

func TestNoTargetInScopeAlerts(t *testing.T) {
	r := newRig()
	r.sync(t, down("203.0.113.1", "203.0.113.2", "198.51.100.7"))
	if len(r.cloud.moves) != 0 {
		t.Fatalf("moved out of scope: %v", r.cloud.moves)
	}
	p := r.m.Problems()
	if len(p) != 1 || p[0].Name != "198.51.100.7" || !strings.Contains(p[0].Error, "eu") {
		t.Fatalf("%+v", p)
	}
	r.sync(t, down())
	if p := r.m.Problems(); len(p) != 0 {
		t.Fatalf("closed once the holder answers again: %+v", p)
	}
}

func TestMoveOnlyOncePerFiveMinutes(t *testing.T) {
	r := newRig()
	r.sync(t, down("203.0.113.1", "198.51.100.7"))
	r.now = r.now.Add(time.Minute)
	r.sync(t, down("203.0.113.2", "198.51.100.7"))
	if !slices.Equal(r.cloud.moves, []string{"2"}) {
		t.Fatalf("moved again too soon: %v", r.cloud.moves)
	}
	r.now = r.now.Add(4*time.Minute + time.Second)
	r.sync(t, down("203.0.113.2", "198.51.100.7"))
	if !slices.Equal(r.cloud.moves, []string{"2", "1"}) {
		t.Fatalf("after five minutes: %v", r.cloud.moves)
	}
}

// An address nobody holds, or one held by a server that is no balancer of
// its group, is given to a healthy balancer.
func TestUnheldIsGivenOut(t *testing.T) {
	r := newRig()
	r.cloud.holder = ""
	r.sync(t, down())
	if !slices.Equal(r.cloud.moves, []string{"1"}) {
		t.Fatalf("%v", r.cloud.moves)
	}
}

// Servers are found by the ID the node reports, its address, or its name.
func TestNodeIsMatchedToItsServer(t *testing.T) {
	r := newRig()
	r.cloud.holder = ""
	r.nodes = []Node{{ID: "node_x", Name: "x", Ready: true, ServerID: "2"}}
	r.sync(t, down())
	if !slices.Equal(r.cloud.moves, []string{"2"}) {
		t.Fatalf("by reported ID: %v", r.cloud.moves)
	}
	r = newRig()
	r.cloud.holder = ""
	r.nodes = []Node{{ID: "node_y", Name: "b", Ready: true}}
	r.sync(t, down())
	if !slices.Equal(r.cloud.moves, []string{"2"}) {
		t.Fatalf("by name: %v", r.cloud.moves)
	}
}

func TestProviderErrorIsAProblem(t *testing.T) {
	r := newRig()
	r.cloud.err = errors.New("401 unauthorised")
	r.sync(t, down())
	if p := r.m.Problems(); len(p) != 1 || !strings.Contains(p[0].Error, "401") {
		t.Fatalf("%+v", p)
	}
}

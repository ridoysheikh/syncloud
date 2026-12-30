package main

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/alerts"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/readiness"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// What the controller knows ends up in the snapshot the checks read.
func TestReadinessSnapshot(t *testing.T) {
	ctx := context.Background()
	src := testSources(t)
	s, err := src.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Servers) != 2 || s.Servers[1] != (readiness.Server{Name: "w1", Zone: "z2", Ready: true, Schedulable: true, Memory: 100, MemoryUsed: 40, TaskMemory: 7}) {
		t.Errorf("servers: %+v", s.Servers)
	}
	if len(s.Databases) != 1 || !slices.Equal(s.Databases[0].Servers, []string{"w1"}) {
		t.Errorf("only the members with data count: %+v", s.Databases)
	}
	if len(s.Balancers) != 1 || !slices.Equal(s.Balancers[0].Servers, []string{"ctl-0", "w1"}) || !slices.Contains(s.Balancers[0].Projects, "shop") || !slices.Contains(s.Balancers[0].Projects, "") {
		t.Errorf("balancers: %+v", s.Balancers)
	}
	var domains []string
	for _, d := range s.Domains {
		domains = append(domains, d.Host+" "+d.Project+" "+map[bool]string{true: "switches", false: "fixed"}[d.Switches])
	}
	slices.Sort(domains)
	if want := []string{"*.example.com  switches", "cloud.example.com  switches", "shop.example.org shop fixed"}; !slices.Equal(domains, want) {
		t.Errorf("domains: %q", domains)
	}
	if len(s.Unprotected) != 1 || s.Unprotected[0] != (readiness.Unprotected{Kind: "postgres", Name: "db", Project: "shop", Environment: "production", Reason: "no storage"}) {
		t.Errorf("unprotected: %+v", s.Unprotected)
	}
	if s.Standbys != 1 || s.Voters != 3 || !s.Watched || s.Dashboard != "cloud.example.com" {
		t.Errorf("%+v", s)
	}
}

func testSources(t *testing.T) readinessSources {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	server := func(id, zone string) nodes.View {
		return nodes.View{ID: id, Name: strings.TrimPrefix(id, "node_"), Status: store.NodeReady, Schedulable: true, Zone: zone,
			Info: nodes.Info{MemoryBytes: 100}, Metrics: &nodes.Metrics{MemoryUsedBytes: 40}}
	}
	return readinessSources{
		st:      st,
		servers: func() []nodes.View { return []nodes.View{server("node_ctl-0", "z1"), server("node_w1", "z2")} },
		databases: func(context.Context) ([]dbs.View, error) {
			return []dbs.View{{Project: "shop", Environment: "production", Name: "db", Members: []dbs.Member{
				{Kind: dbs.KindData, Node: "w1"}, {Kind: dbs.KindSentinel, Node: "ctl-0"}}}}, nil
		},
		routes: func(context.Context) []workload.Route {
			return []workload.Route{{Host: "web.example.com", Project: "shop", Generated: true}, {Host: "shop.example.org", Project: "shop"},
				{Host: "shop.example.org", Project: "shop", Path: "/api"}}
		},
		leader:       "ctl-0",
		defaultNodes: func() []string { return []string{"w1"} },
		ownNodes:     func(string) []string { return nil },
		extra:        func(context.Context, string) []string { return nil },
		base:         func() string { return "example.com" },
		projectBase:  func(_, base string) string { return base },
		followed:     func(context.Context) ([]string, error) { return []string{"*.example.com"}, nil },
		globalZone:   func() string { return "" },
		lookup: func(context.Context, string) (string, []string, error) {
			return "", []string{"203.0.113.1"}, nil
		},
		controllers: func() (int, int) { return 1, 3 },
		watched:     func(context.Context) bool { return true },
		unprotected: func(context.Context) []dr.Item {
			return []dr.Item{{Kind: "postgres", Name: "db", Owner: "shop/production", State: dr.StateAtRisk, Reason: "no storage"},
				{Kind: "controller", Name: "controller", State: dr.StateProtected}}
		},
		dashboard:  func() string { return "https://cloud.example.com" },
		taskMemory: func(context.Context) map[string]uint64 { return map[string]uint64{"w1": 7} },
	}
}

// The alerts hear of what would cause an outage, and of nothing when not
// everything could be looked at: what was not seen is not resolved.
func TestOutageRisks(t *testing.T) {
	ctx := context.Background()
	src := testSources(t)
	accepted := readiness.NewAcceptances(src.st)
	risks, err := src.risks(ctx, accepted)
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]alerts.Risk{}
	for _, r := range risks {
		byKey[r.Key] = r
	}
	data, ok := byKey["data-at-risk:postgres:shop/production/db"]
	if !ok || data.Label != "db is not backed up" || !strings.HasPrefix(data.Message, "no storage ") || data.Accepted {
		t.Fatalf("data at risk: %+v in %v", data, risks)
	}
	if _, ok := byKey["few-servers"]; ok {
		t.Error("advice is not an outage")
	}
	if err := accepted.Accept(ctx, readiness.Finding{Key: data.Key, Severity: readiness.Outage}, "usr_1"); err != nil {
		t.Fatal(err)
	}
	risks, _ = src.risks(ctx, accepted)
	if i := slices.IndexFunc(risks, func(r alerts.Risk) bool { return r.Key == data.Key }); i < 0 || !risks[i].Accepted {
		t.Errorf("the accepted one: %+v", risks)
	}

	broken := src
	broken.databases = func(context.Context) ([]dbs.View, error) { return nil, errors.New("database is locked") }
	if _, err := broken.risks(ctx, accepted); err == nil {
		t.Error("half a look counts as a whole one")
	}
	blind := src
	blind.followed = func(context.Context) ([]string, error) { return nil, errors.New("database is locked") }
	if _, err := blind.risks(ctx, accepted); err == nil {
		t.Error("not knowing what is followed would call every name fixed")
	}
}

// A name that does not resolve is not serving anybody; a resolver that fails
// for a moment does not change what is known.
func TestReadinessLookups(t *testing.T) {
	ctx := context.Background()
	src := testSources(t)
	src.lookup = func(context.Context, string) (string, []string, error) {
		return "", nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	}
	if s, err := src.snapshot(ctx); err != nil || len(s.Domains) != 0 {
		t.Errorf("unresolved names: %v %+v", err, s.Domains)
	}

	var fail error
	look := remembering(func(context.Context, string) (string, []string, error) {
		if fail != nil {
			return "", nil, fail
		}
		return "a.example.com.", []string{"203.0.113.1"}, nil
	})
	look(ctx, "x.example.com")
	fail = &net.DNSError{Err: "timeout", IsTimeout: true}
	if cname, addrs, err := look(ctx, "x.example.com"); err != nil || cname != "a.example.com." || len(addrs) != 1 {
		t.Errorf("a passing failure: %q %v %v", cname, addrs, err)
	}
	if _, _, err := look(ctx, "never.example.com"); err == nil {
		t.Error("answered for a name it never looked up")
	}
	fail = &net.DNSError{Err: "no such host", IsNotFound: true}
	if _, _, err := look(ctx, "x.example.com"); err == nil {
		t.Error("a removed name still resolves")
	}
	fail = &net.DNSError{Err: "timeout", IsTimeout: true}
	if _, _, err := look(ctx, "x.example.com"); err == nil {
		t.Error("the removed name came back")
	}
}

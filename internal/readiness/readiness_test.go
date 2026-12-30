package readiness

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const gib = 1 << 30

// sound is a cluster with nothing to say about it: three servers in three
// zones, a standby and a witness, and everything doubled.
func sound() Snapshot {
	server := func(name, zone string) Server {
		return Server{Name: name, Region: "eu", Zone: zone, Ready: true, Schedulable: true, Memory: 8 * gib, MemoryUsed: 2 * gib, TaskMemory: gib}
	}
	return Snapshot{
		Servers:   []Server{server("a", "z1"), server("b", "z2"), server("c", "z3")},
		Services:  []Service{{Project: "shop", Environment: "production", Name: "web", Desired: 2, Servers: []string{"a", "b"}}},
		Databases: []Database{{Project: "shop", Environment: "production", Name: "db", Servers: []string{"a", "c"}}},
		Balancers: []Balancer{{Projects: []string{"shop"}, Servers: []string{"a", "b"}}},
		Domains:   []Domain{{Host: "shop.example.com", Project: "shop", Switches: true}},
		Projects:  []Project{{Name: "shop", HomeRegion: "eu", Services: 1}},
		Standbys:  1, Voters: 3, Watched: true, Dashboard: "cloud.example.com",
	}
}

func keys(f []Finding) []string {
	var out []string
	for _, x := range f {
		out = append(out, x.Severity+" "+x.Key)
	}
	slices.Sort(out)
	return out
}

func TestSoundClusterHasNoFindings(t *testing.T) {
	if got := Evaluate(context.Background(), sound()); len(got) != 0 {
		t.Fatalf("%v", keys(got))
	}
}

// One test per check: the sound cluster with one weakness.
func TestChecks(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Snapshot)
		want   []string
		says   string // part of the finding's text
	}{
		"one task": {
			func(s *Snapshot) { s.Services[0].Desired, s.Services[0].Servers = 1, []string{"a"} },
			[]string{"outage service-one-task:shop/production/web"}, "one task",
		},
		"all tasks on one server": {
			func(s *Snapshot) { s.Services[0].Servers = []string{"a", "a"} },
			[]string{"outage service-one-zone:shop/production/web"}, "server a",
		},
		"all tasks in one zone": {
			func(s *Snapshot) { s.Servers[1].Zone = "z1" },
			[]string{"outage service-one-zone:shop/production/web"}, "zone z1",
		},
		"a stopped service is not at risk": {
			func(s *Snapshot) { s.Services[0].Desired, s.Services[0].Servers = 0, nil }, nil, "",
		},
		"a database without a replica": {
			func(s *Snapshot) { s.Databases[0].Servers = []string{"a"} },
			[]string{"outage database-no-replica:shop/production/db"}, "replica",
		},
		"a database in one zone": {
			func(s *Snapshot) { s.Servers[2].Zone = "z1" },
			[]string{"outage database-one-zone:shop/production/db"}, "zone z1",
		},
		"one load balancer": {
			func(s *Snapshot) { s.Balancers[0].Servers = []string{"a"} },
			[]string{"outage one-balancer:a"}, "shop",
		},
		"a provider load balancer is a second way in": {
			func(s *Snapshot) { s.Balancers[0].Servers, s.Balancers[0].Provider = []string{"a"}, true }, nil, "",
		},
		"a name that cannot switch": {
			func(s *Snapshot) { s.Domains[0].Switches = false },
			[]string{"outage domain-fixed:shop.example.com"}, "follow",
		},
		"a fixed name with one balancer says nothing more": {
			func(s *Snapshot) { s.Balancers[0].Servers, s.Domains[0].Switches = []string{"a"}, false },
			[]string{"outage one-balancer:a"}, "",
		},
		"no standby": {
			func(s *Snapshot) { s.Standbys, s.Voters = 0, 1 },
			[]string{"outage no-standby"}, "standby",
		},
		"no third vote": {
			func(s *Snapshot) { s.Voters = 2 },
			[]string{"outage no-third-vote"}, "witness",
		},
		"two servers": {
			func(s *Snapshot) {
				s.Servers = s.Servers[:2]
				s.Databases[0].Servers = []string{"a", "b"}
			},
			[]string{"advice few-servers"}, "third",
		},
		"nobody watches": {
			func(s *Snapshot) { s.Watched = false },
			[]string{"advice not-watched"}, "Watchdog",
		},
		"data at risk": {
			func(s *Snapshot) {
				s.Unprotected = []Unprotected{{Kind: "postgres", Name: "db", Project: "shop", Environment: "production", Reason: "no backup storage"}}
			},
			[]string{"outage data-at-risk:postgres:shop/production/db"}, "no backup storage",
		},
		"sslip.io dashboard": {
			func(s *Snapshot) { s.Dashboard = "cloud.203.0.113.7.sslip.io" },
			[]string{"advice sslip-dashboard"}, "sslip.io",
		},
		"no room to take over": {
			func(s *Snapshot) {
				for i := range s.Servers {
					s.Servers[i].MemoryUsed, s.Servers[i].TaskMemory = 7*gib, 3*gib
				}
			},
			[]string{"degraded no-room"}, "memory",
		},
		"a project without a home region, with two regions": {
			func(s *Snapshot) { s.Servers[2].Region, s.Projects[0].HomeRegion = "us", "" },
			[]string{"advice no-region:shop"}, "region",
		},
		"a project without a home region, with one": {
			func(s *Snapshot) { s.Projects[0].HomeRegion = "" }, nil, "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := sound()
			c.change(&s)
			got := Evaluate(context.Background(), s)
			if !slices.Equal(keys(got), c.want) {
				t.Fatalf("got %v, want %v", keys(got), c.want)
			}
			for _, f := range got {
				if f.Title == "" || f.Why == "" || f.Fix == "" || f.Link == "" || f.Action == "" || f.Resource == "" {
					t.Errorf("incomplete: %+v", f)
				}
				if c.says != "" && !strings.Contains(f.Title+" "+f.Why+" "+f.Fix, c.says) {
					t.Errorf("does not say %q: %+v", c.says, f)
				}
			}
		})
	}
}

func TestOneServerIsOneFinding(t *testing.T) {
	s := Snapshot{
		Servers:   []Server{{Name: "a", Ready: true, Schedulable: true, Memory: 4 * gib, MemoryUsed: 3 * gib, TaskMemory: gib}},
		Services:  []Service{{Project: "shop", Environment: "production", Name: "web", Desired: 1, Servers: []string{"a"}}},
		Databases: []Database{{Project: "shop", Environment: "production", Name: "db", Servers: []string{"a"}}},
		Balancers: []Balancer{{Projects: []string{"shop"}, Servers: []string{"a"}}},
		Domains:   []Domain{{Host: "shop.example.com", Project: "shop"}},
		Voters:    1, Dashboard: "cloud.example.com",
	}
	got := Evaluate(context.Background(), s)
	if !slices.Equal(keys(got), []string{"advice one-server"}) {
		t.Fatalf("%v", keys(got))
	}
	f := got[0]
	if f.Title != "Everything runs on this server" || !strings.Contains(f.Fix, "second") || !strings.Contains(f.Fix, "third") || !strings.Contains(f.Fix, "Watchdog") {
		t.Errorf("%+v", f)
	}
	// Data that is not backed up is a risk with any number of servers.
	s.Unprotected = []Unprotected{{Kind: "controller", Name: "controller", Reason: "no backup storage"}}
	if got := keys(Evaluate(context.Background(), s)); !slices.Equal(got, []string{"advice one-server", "outage data-at-risk:controller:controller"}) {
		t.Errorf("%v", got)
	}
}

// The worst come first, so the page and the summary lead with them.
func TestFindingsAreOrderedBySeverity(t *testing.T) {
	s := sound()
	s.Watched, s.Standbys = false, 0
	got := Evaluate(context.Background(), s)
	if len(got) != 2 || got[0].Severity != Outage || got[1].Severity != Advice {
		t.Fatalf("%v", got)
	}
}

// Package readiness lists what would fail badly: the weak points of a cluster,
// before one of them fails.
package readiness

import (
	"cmp"
	"context"
	"slices"
)

// Severities: what a fault would do.
const (
	Outage   = "outage"   // something stops being served, or data is lost
	Degraded = "degraded" // things go on, worse
	Advice   = "advice"
)

var rank = map[string]int{Outage: 0, Degraded: 1, Advice: 2}

// Higher reports whether severity a is worse than b.
func Higher(a, b string) bool { return rank[a] < rank[b] }

// Finding is one weak point.
type Finding struct {
	Key      string `json:"key"` // stable, such as "service-one-task:shop/production/web"
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Why      string `json:"why"`
	Fix      string `json:"fix"`
	Link     string `json:"link"` // the page that fixes it
	Project  string `json:"project,omitempty"`
	// Accepted: somebody said to leave it as it is.
	Accepted bool `json:"accepted,omitempty"`
	// Action on Resource is what somebody needs to be shown this finding.
	Action   string `json:"-"`
	Resource string `json:"-"`
}

// Server is one machine of the cluster.
type Server struct {
	Name, Region, Zone string
	Ready, Schedulable bool
	// Bytes: in all, in use, and in use by tasks.
	Memory, MemoryUsed, TaskMemory uint64
}

// Service is a service and where its running tasks are (a server per task).
type Service struct {
	Project, Environment, Name string
	Desired                    int
	Servers                    []string
}

// Database is a managed database and the server of each member.
type Database struct {
	Project, Environment, Name string // Project "" = standalone
	Servers                    []string
}

// Balancer is a set of load balancer servers and the projects behind it that
// serve something public.
type Balancer struct {
	Projects []string
	Servers  []string
	// Provider: a provider's load balancer or a floating IP stands before it.
	Provider bool
}

// Domain is a public name. Switches: it moves to another load balancer by
// itself.
type Domain struct {
	Host, Project string // Project "" = the dashboard's
	Switches      bool
}

// Project is a project's home region and size.
type Project struct {
	Name, HomeRegion string
	Services         int
}

// Unprotected is data with no usable backup.
type Unprotected struct {
	Kind, Name, Project, Environment, Reason string
}

// Snapshot is what the checks look at.
type Snapshot struct {
	Servers   []Server
	Services  []Service
	Databases []Database
	Balancers []Balancer
	Domains   []Domain
	Projects  []Project
	// Standbys are the standby controllers; Voters counts the leader,
	// standbys and witnesses.
	Standbys, Voters int
	// Watched: a heartbeat is set, or a watchdog asked lately.
	Watched     bool
	Unprotected []Unprotected
	Dashboard   string // its host name
}

// Check looks for one kind of weak point.
type Check func(ctx context.Context, s Snapshot) []Finding

// checks apply to clusters of two servers and more.
var checks = []Check{
	services, databases, balancers, domains, controllers, fewServers, watched, unprotected, dashboard, room, regions,
}

// Evaluate runs every check, worst first. A cluster of one server is one
// finding about that, not a wall of them.
func Evaluate(ctx context.Context, s Snapshot) []Finding {
	run := checks
	if len(s.Servers) == 1 {
		run = []Check{oneServer, unprotected}
	}
	out := []Finding{}
	for _, c := range run {
		out = append(out, c(ctx, s)...)
	}
	slices.SortStableFunc(out, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(rank[a.Severity], rank[b.Severity]), cmp.Compare(a.Key, b.Key))
	})
	return out
}

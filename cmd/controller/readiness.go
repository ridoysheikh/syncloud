package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/alerts"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/readiness"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// readinessSources is what the readiness checks learn the cluster from.
type readinessSources struct {
	st        *store.Store
	log       *slog.Logger
	servers   func() []nodes.View
	databases func(context.Context) ([]dbs.View, error)
	routes    func(context.Context) []workload.Route
	leader    string // the leader's server
	ownNodes  func(project string) []string
	// defaultNodes serve the default load balancer besides the leader.
	defaultNodes func() []string
	extra        func(ctx context.Context, project string) []string // floating IPs, provider load balancers
	base         func() string
	projectBase  func(project, base string) string
	followed     func(context.Context) ([]string, error)
	globalZone   func() string
	lookup       lookupFunc
	controllers  func() (standbys, voters int)
	watched      func(context.Context) bool
	unprotected  func(context.Context) []dr.Item
	dashboard    func() string // its URL
	taskMemory   func(context.Context) map[string]uint64
}

// lookupFunc is the alias and addresses of a public name.
type lookupFunc = func(ctx context.Context, host string) (cname string, addrs []string, err error)

// risks are the findings that would cause an outage, for the alerts. An
// incomplete look is an error: what was not seen is not resolved.
func (r readinessSources) risks(ctx context.Context, accepted *readiness.Acceptances) ([]alerts.Risk, error) {
	s, err := r.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	found := readiness.Evaluate(ctx, s)
	// The look was complete: acceptances of what is gone run out.
	if err := accepted.Seen(ctx, found, time.Now()); err != nil {
		return nil, err
	}
	findings, err := accepted.Mark(ctx, found)
	if err != nil {
		return nil, err
	}
	var out []alerts.Risk
	for _, f := range findings {
		if f.Severity == readiness.Outage {
			out = append(out, alerts.Risk{Key: f.Key, Label: f.Title, Message: f.Why + " " + f.Fix, Accepted: f.Accepted})
		}
	}
	return out, nil
}

// snapshot gathers what there is now. A source that fails leaves its part
// empty, is logged and returned: the other checks still run.
func (r readinessSources) snapshot(ctx context.Context) (readiness.Snapshot, error) {
	var s readiness.Snapshot
	var failed []error
	warn := func(what string, err error) {
		failed = append(failed, fmt.Errorf("%s: %w", what, err))
		if r.log != nil {
			r.log.Warn("readiness: "+what, "err", err)
		}
	}
	views := r.servers()
	memory := r.taskMemory(ctx)
	names := map[string]string{} // node ID -> name
	for _, v := range views {
		names[v.ID] = v.Name
		sv := readiness.Server{Name: v.Name, Region: v.Region, Zone: v.Zone, Ready: v.Status == store.NodeReady,
			Schedulable: v.Schedulable && !v.Draining, Memory: v.Info.MemoryBytes, TaskMemory: memory[v.Name]}
		if v.Metrics != nil {
			sv.MemoryUsed = v.Metrics.MemoryUsedBytes
		}
		s.Servers = append(s.Servers, sv)
	}
	s.Standbys, s.Voters = r.controllers()
	s.Watched = r.watched(ctx)

	services, err := r.st.ListServices(ctx)
	if err != nil {
		warn("list services", err)
	}
	tasks, err := r.st.ActiveTasks(ctx)
	if err != nil {
		warn("list tasks", err)
	}
	running := map[string][]string{} // service ID -> a server per running task
	for _, t := range tasks {
		if t.Desired == "running" && t.State == "running" {
			running[t.ServiceID] = append(running[t.ServiceID], names[t.NodeID])
		}
	}
	perProject := map[string]int{}
	for _, sv := range services {
		if sv.Deleting {
			continue
		}
		perProject[sv.Project]++
		s.Services = append(s.Services, readiness.Service{Project: sv.Project, Environment: sv.Environment, Name: sv.Name,
			Desired: sv.DesiredCount, Servers: running[sv.ID]})
	}
	projects, err := r.st.ListProjects(ctx)
	if err != nil {
		warn("list projects", err)
	}
	for _, p := range projects {
		if !p.Deleting {
			s.Projects = append(s.Projects, readiness.Project{Name: p.Name, HomeRegion: p.HomeRegion, Services: perProject[p.Name]})
		}
	}
	dbList, err := r.databases(ctx)
	if err != nil {
		warn("list databases", err)
	}
	for _, d := range dbList {
		if d.Deleting {
			continue
		}
		db := readiness.Database{Project: d.Project, Environment: d.Environment, Name: d.Name}
		for _, m := range d.Members {
			if m.Kind == dbs.KindData {
				db.Servers = append(db.Servers, m.Node)
			}
		}
		s.Databases = append(s.Databases, db)
	}
	for _, it := range r.unprotected(ctx) {
		if it.State != dr.StateAtRisk {
			continue
		}
		project, env, _ := strings.Cut(it.Owner, "/")
		s.Unprotected = append(s.Unprotected, readiness.Unprotected{Kind: it.Kind, Name: it.Name, Project: project, Environment: env, Reason: it.Reason})
	}
	if err := r.public(ctx, &s); err != nil {
		warn("followed names", err)
	}
	return s, errors.Join(failed...)
}

// public adds the load balancers and the public names.
func (r readinessSources) public(ctx context.Context, s *readiness.Snapshot) error {
	routes := r.routes(ctx)
	// The default load balancer also takes the dashboard's visitors ("").
	def := []string{r.leader}
	for _, n := range r.defaultNodes() {
		if !slices.Contains(def, n) {
			def = append(def, n)
		}
	}
	balancers := map[string]*readiness.Balancer{"": {Servers: def, Projects: []string{""}, Provider: len(r.extra(ctx, "")) > 0}}
	of := func(project string) (string, *readiness.Balancer) {
		group := ""
		if len(r.ownNodes(project)) > 0 {
			group = project
		}
		b := balancers[group]
		if b == nil {
			b = &readiness.Balancer{Servers: r.ownNodes(project), Provider: len(r.extra(ctx, project)) > 0}
			balancers[group] = b
		}
		if !slices.Contains(b.Projects, project) {
			b.Projects = append(b.Projects, project)
		}
		return group, b
	}
	base := r.base()
	hosts := map[string]string{} // public name -> project ("" = the dashboard's)
	for _, rt := range routes {
		of(rt.Project)
		switch {
		case !rt.Generated:
			hosts[rt.Host] = rt.Project
		case base != "":
			// Generated addresses stand or fall with the wildcard above them.
			if pb := r.projectBase(rt.Project, base); pb != base {
				hosts["*."+pb] = rt.Project
			} else {
				hosts["*."+base] = ""
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(balancers)) {
		s.Balancers = append(s.Balancers, *balancers[key])
	}
	if u, err := url.Parse(r.dashboard()); err == nil {
		s.Dashboard = u.Hostname()
	}
	if s.Dashboard != "" {
		hosts[s.Dashboard] = ""
	}
	followed, followedErr := r.followed(ctx)
	names := readiness.Names{Followed: followed, GlobalZone: r.globalZone()}
	for project := range balancers {
		names.Moving = append(names.Moving, r.extra(ctx, project)...)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for host, project := range hosts {
		// An address or an sslip.io name is one server's by its nature: the
		// dashboard's own finding covers it.
		if net.ParseIP(host) != nil || strings.HasSuffix(host, "sslip.io") || host == "localhost" {
			continue
		}
		wg.Go(func() {
			// A wildcard is looked up with a name nobody has made below it.
			probe := host
			if rest, ok := strings.CutPrefix(host, "*."); ok {
				probe = "syn-check-readiness." + rest
			}
			cname, addrs, err := r.lookup(ctx, probe)
			if err != nil {
				return // it does not resolve: nobody is served by it
			}
			if probe != host && cname == probe {
				cname = ""
			}
			d := readiness.Domain{Host: host, Project: project, Switches: names.Switches(host, cname, addrs)}
			mu.Lock()
			defer mu.Unlock()
			s.Domains = append(s.Domains, d)
		})
	}
	wg.Wait()
	slices.SortFunc(s.Domains, func(a, b readiness.Domain) int { return strings.Compare(a.Host, b.Host) })
	return followedErr
}

func lookupName(ctx context.Context, host string) (string, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cname, _ := net.DefaultResolver.LookupCNAME(ctx, host)
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil {
		return "", nil, err
	}
	return cname, addrs, nil
}

// remembering answers with what a name last resolved to while the resolver
// fails for a moment.
func remembering(look lookupFunc) lookupFunc {
	type answer struct {
		cname string
		addrs []string
	}
	var mu sync.Mutex
	known := map[string]answer{}
	return func(ctx context.Context, host string) (string, []string, error) {
		cname, addrs, err := look(ctx, host)
		mu.Lock()
		defer mu.Unlock()
		var dnsErr *net.DNSError
		switch {
		case err == nil:
			known[host] = answer{cname, addrs}
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
			delete(known, host)
		default:
			if a, ok := known[host]; ok {
				return a.cname, a.addrs, nil
			}
		}
		return cname, addrs, err
	}
}

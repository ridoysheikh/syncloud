package readiness

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Who may see a finding: the right to read what it is about.
const (
	readProject    = "project:ListProjects"
	readService    = "service:GetService"
	readDatabase   = "database:GetDatabase"
	readNodes      = "node:ListNodes"
	readController = "controller:ListControllers"
	readBackups    = "backup:GetDataProtection"

	anything = "srn:syncloud:*"
)

func projectSRN(p string) string { return "srn:syncloud:project/" + p }

func databaseSRN(project, env, name string) string {
	if project == "" {
		return "srn:syncloud:database/" + name
	}
	return projectSRN(project) + "/env/" + env + "/database/" + name
}

// platform marks a finding about the whole cluster.
func platform(f Finding, action string) Finding {
	f.Action, f.Resource = action, anything
	return f
}

// place is where a server is: its zone, or itself when zones are not set.
func place(s Snapshot, server string) string {
	for _, sv := range s.Servers {
		if sv.Name == server && sv.Zone != "" {
			return "zone " + sv.Zone
		}
	}
	return "server " + server
}

// onlyPlace is the one place all of servers are in ("" = there are several).
func onlyPlace(s Snapshot, servers []string) string {
	if len(servers) > 0 && !slices.ContainsFunc(servers, func(sv string) bool { return sv != servers[0] }) {
		return "server " + servers[0]
	}
	out := ""
	for _, sv := range servers {
		p := place(s, sv)
		if out != "" && p != out {
			return ""
		}
		out = p
	}
	return out
}

func services(_ context.Context, s Snapshot) []Finding {
	var out []Finding
	for _, sv := range s.Services {
		path := sv.Project + "/" + sv.Environment + "/" + sv.Name
		f := Finding{Severity: Outage, Project: sv.Project, Link: "/projects/" + sv.Project + "/" + sv.Environment + "/services/" + sv.Name,
			Action: readService, Resource: projectSRN(sv.Project) + "/env/" + sv.Environment + "/service/" + sv.Name}
		switch {
		case sv.Desired == 0:
			continue
		case sv.Desired == 1:
			f.Key, f.Title = "service-one-task:"+path, sv.Name+" runs one task"
			f.Why = "When its server fails, or the task does, nothing answers until another one has started."
			f.Fix = "Run at least 2 tasks."
		case len(sv.Servers) >= 2 && onlyPlace(s, sv.Servers) != "":
			p := onlyPlace(s, sv.Servers)
			f.Key, f.Title = "service-one-zone:"+path, "Every task of "+sv.Name+" is in "+p
			f.Why = "Losing " + p + " stops all of them at once."
			f.Fix = "Add servers in another zone, or widen the service's placement to them."
		default:
			continue
		}
		out = append(out, f)
	}
	return out
}

func databases(_ context.Context, s Snapshot) []Finding {
	var out []Finding
	for _, d := range s.Databases {
		path := d.Name
		if d.Project != "" {
			path = d.Project + "/" + d.Environment + "/" + d.Name
		}
		f := Finding{Severity: Outage, Project: d.Project, Link: "/databases/" + d.Name, Action: readDatabase, Resource: databaseSRN(d.Project, d.Environment, d.Name)}
		switch {
		case len(d.Servers) < 2:
			f.Key, f.Title = "database-no-replica:"+path, d.Name+" has no replica"
			f.Why = "When its server fails it is down until it is restored, and the newest changes are lost."
			f.Fix = "Add a replica on another server."
		case onlyPlace(s, d.Servers) != "":
			p := onlyPlace(s, d.Servers)
			f.Key, f.Title = "database-one-zone:"+path, "Every member of "+d.Name+" is in "+p
			f.Why = "Losing " + p + " loses the database and its replicas together."
			f.Fix = "Move a replica to a server in another zone."
		default:
			continue
		}
		out = append(out, f)
	}
	return out
}

func balancers(_ context.Context, s Snapshot) []Finding {
	behind := map[string][]string{} // the only balancer -> the projects behind it
	for _, b := range s.Balancers {
		if len(b.Servers) == 1 && !b.Provider {
			behind[b.Servers[0]] = append(behind[b.Servers[0]], b.Projects...)
		}
	}
	var out []Finding
	for server, projects := range behind {
		names := slices.DeleteFunc(slices.Clone(projects), func(p string) bool { return p == "" })
		slices.Sort(names)
		what := "Every public service"
		if len(names) > 0 {
			what = strings.Join(slices.Compact(names), ", ")
		}
		out = append(out, platform(Finding{Key: "one-balancer:" + server, Severity: Outage, Title: "One load balancer, " + server + ", takes all visitors",
			Why: what + " cannot be reached while " + server + " is down.", Fix: "Add a second load balancer server, in another zone.",
			Link: "/compute/node-pools"}, readNodes))
	}
	return out
}

// single reports whether project's visitors have one way in only: then a
// name that cannot switch adds nothing.
func single(s Snapshot, project string) bool {
	for _, b := range s.Balancers {
		if slices.Contains(b.Projects, project) {
			return len(b.Servers) < 2 && !b.Provider
		}
	}
	return false
}

func domains(_ context.Context, s Snapshot) []Finding {
	var out []Finding
	for _, d := range s.Domains {
		if d.Switches || single(s, d.Project) {
			continue
		}
		f := Finding{Key: "domain-fixed:" + d.Host, Severity: Outage, Project: d.Project, Title: d.Host + " cannot move by itself",
			Why:  "It points at fixed addresses: when that load balancer dies, visitors keep being sent to it until somebody changes the record.",
			Fix:  "Point it under Domains and keep it following the load balancers, use a global DNS name, or a floating IP.",
			Link: "/domains"}
		if d.Project == "" {
			out = append(out, platform(f, readController))
			continue
		}
		f.Action, f.Resource = readProject, projectSRN(d.Project)
		out = append(out, f)
	}
	return out
}

func controllers(_ context.Context, s Snapshot) []Finding {
	f := Finding{Severity: Outage, Link: "/settings/controllers"}
	switch {
	case s.Standbys == 0:
		f.Key, f.Title = "no-standby", "No standby controller"
		f.Why = "When the controller's server is lost, nothing is managed until it is restored from backup."
		f.Fix = "Add a standby controller, and a third vote (a second standby, or a witness)."
	case s.Voters < 3:
		f.Key, f.Title = "no-third-vote", "No third vote: take-over is not automatic"
		f.Why = "With two controllers neither can tell a dead partner from a cut cable, so somebody has to take over by hand."
		f.Fix = "Add a witness or a second standby."
	default:
		return nil
	}
	return []Finding{platform(f, readController)}
}

func oneServer(_ context.Context, s Snapshot) []Finding {
	fix := "A second server lets a service survive the loss of one and keeps a standby controller. A third makes the take-over automatic."
	if !s.Watched {
		fix += " Until then, set up a heartbeat (Settings → Watchdog) so that you hear when it is down."
	}
	return []Finding{platform(Finding{Key: "one-server", Severity: Advice, Title: "Everything runs on this server",
		Why: "If it fails, everything is down until it is back or restored.", Fix: fix, Link: "/compute/nodes"}, readNodes)}
}

func fewServers(_ context.Context, s Snapshot) []Finding {
	if len(s.Servers) != 2 {
		return nil
	}
	return []Finding{platform(Finding{Key: "few-servers", Severity: Advice, Title: "Two servers",
		Why: "Two survive a lost worker, but cannot decide alone who leads when one is gone.", Fix: "Add a third server.", Link: "/compute/nodes"}, readNodes)}
}

func watched(_ context.Context, s Snapshot) []Finding {
	if s.Watched {
		return nil
	}
	return []Finding{platform(Finding{Key: "not-watched", Severity: Advice, Title: "Nobody hears when the platform dies",
		Why: "Alerts come from the controller: a dead cluster sends none.", Fix: "Set a heartbeat or install the watchdog under Settings → Watchdog.",
		Link: "/settings/watchdog"}, readController)}
}

func unprotected(_ context.Context, s Snapshot) []Finding {
	var out []Finding
	for _, u := range s.Unprotected {
		path := u.Name
		if u.Project != "" {
			path = u.Project + "/" + u.Environment + "/" + u.Name
		}
		f := Finding{Key: "data-at-risk:" + u.Kind + ":" + path, Severity: Outage, Project: u.Project, Title: u.Name + " is not backed up",
			Why: u.Reason, Fix: "Settings → Disaster recovery shows what to set.", Link: "/settings/disaster-recovery"}
		if f.Why == "" {
			f.Why = "There is no usable backup."
		}
		if u.Project == "" {
			out = append(out, platform(f, readBackups))
			continue
		}
		f.Action, f.Resource = readDatabase, databaseSRN(u.Project, u.Environment, u.Name)
		out = append(out, f)
	}
	return out
}

func dashboard(_ context.Context, s Snapshot) []Finding {
	if !strings.HasSuffix(s.Dashboard, "sslip.io") {
		return nil
	}
	return []Finding{platform(Finding{Key: "sslip-dashboard", Severity: Advice, Title: "The dashboard is on an sslip.io name",
		Why: "Such a name is one server's address: it cannot follow a take-over, and it depends on a free service.", Fix: "Set a domain of your own.",
		Link: "/settings/platform"}, readController)}
}

// room checks that the tasks of the fullest server would fit on the others.
func room(_ context.Context, s Snapshot) []Finding {
	worst := -1
	for i, sv := range s.Servers {
		if sv.Ready && (worst < 0 || sv.TaskMemory > s.Servers[worst].TaskMemory) {
			worst = i
		}
	}
	if worst < 0 || s.Servers[worst].TaskMemory == 0 {
		return nil
	}
	var free uint64
	others := 0
	for i, sv := range s.Servers {
		if i == worst || !sv.Ready || !sv.Schedulable {
			continue
		}
		others++
		// A tenth of each server stays for the system.
		if usable := sv.Memory / 10 * 9; usable > sv.MemoryUsed {
			free += usable - sv.MemoryUsed
		}
	}
	need := s.Servers[worst].TaskMemory
	if others == 0 || free >= need {
		return nil
	}
	gib := func(b uint64) string { return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30)) }
	return []Finding{platform(Finding{Key: "no-room", Severity: Degraded, Title: "Not enough free memory to replace " + s.Servers[worst].Name,
		Why:  fmt.Sprintf("Its tasks use %s of memory, the other servers have %s free: after losing it, some would not start.", gib(need), gib(free)),
		Fix:  "Add a server, or larger ones.",
		Link: "/compute/nodes"}, readNodes)}
}

// regions suggests a home region once there is a choice.
func regions(_ context.Context, s Snapshot) []Finding {
	seen := map[string]bool{}
	for _, sv := range s.Servers {
		if sv.Region != "" {
			seen[sv.Region] = true
		}
	}
	if len(seen) < 2 {
		return nil
	}
	var out []Finding
	for _, p := range s.Projects {
		if p.HomeRegion != "" || p.Services == 0 {
			continue
		}
		out = append(out, Finding{Key: "no-region:" + p.Name, Severity: Advice, Project: p.Name, Title: p.Name + " has no home region",
			Why: "Its tasks may be placed far from each other and from their databases.", Fix: "Choose a home region on the project's page.",
			Link: "/projects/" + p.Name, Action: readProject, Resource: projectSRN(p.Name)})
	}
	return out
}

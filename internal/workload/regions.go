package workload

// Where a service wants to be (Phase 30b): the regions it ticked, else its
// project's home region, else anywhere.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Wanted is the regions a service's tasks should be in.
type Wanted struct {
	Regions []string // ticked on the service; each gets a task
	Home    string   // the project's home region
}

// regions is the regions wanted; nil means no preference.
func (w Wanted) regions() []string {
	switch {
	case len(w.Regions) > 0:
		return w.Regions
	case w.Home != "":
		return []string{w.Home}
	}
	return nil
}

func (w Wanted) allows(region string) bool {
	rs := w.regions()
	return rs == nil || slices.Contains(rs, region)
}

// rank orders nodes by region, the lower the better: a wanted region without
// a task yet (the home region first), then any wanted one, then the others.
func (w Wanted) rank(c Candidate) int {
	switch {
	case w.regions() == nil:
		return 0
	case !w.allows(c.Region):
		return 3
	case c.RegionRuns > 0:
		return 2
	case c.Region == w.Home:
		return 0
	}
	return 1
}

// Wanted is where the spec's tasks should be. A service pinned to named
// nodes goes to them, whatever its project's home region.
func (s Spec) Wanted() Wanted {
	w := Wanted{Regions: s.Placement.Regions, Home: s.Placement.home}
	if s.Placement.Node != "" || len(s.Placement.Nodes) > 0 {
		w.Home = ""
	}
	return w
}

// WithHomeRegion returns spec with its project's home region. Like the
// project's nodes it is applied at placement and not stored.
func (s Spec) WithHomeRegion(region string) Spec {
	s.Placement.home = region
	return s
}

// noRoom says why no node of the wanted regions can take a task of r, or ""
// when one can.
func noRoom(cands []Candidate, r Resources, want Wanted) string {
	rs := want.regions()
	if rs == nil {
		return ""
	}
	reasons := map[string]int{}
	for _, c := range cands {
		if !slices.Contains(rs, c.Region) {
			continue
		}
		why := c.fit(r)
		if why == "" {
			return ""
		}
		reasons[why]++
	}
	why := "no servers"
	if len(reasons) > 0 {
		why = summarize(reasons)
	}
	return fmt.Sprintf("no room in region %s (%s)", strings.Join(rs, " or "), why)
}

// regionStatus is the service's status while its tasks are not where it
// wants them: outside its regions, or a ticked region without one.
func (m *Manager) regionStatus(ctx context.Context, sv store.Service, spec Spec, current []store.Task) string {
	want := spec.Wanted()
	rs := want.regions()
	if rs == nil || len(current) == 0 {
		return ""
	}
	has, outside := map[string]bool{}, 0
	for _, t := range current {
		n, _ := m.nodes.Get(t.NodeID)
		has[n.Region] = true
		if !want.allows(n.Region) {
			outside++
		}
	}
	var what string
	var lacking []string
	if outside > 0 {
		what = fmt.Sprintf("%d %s outside region %s", outside, plural(outside, "task"), strings.Join(rs, " or "))
		lacking = rs
	} else {
		if len(current) < len(rs) {
			return ""
		}
		for _, r := range rs {
			if !has[r] {
				lacking = append(lacking, r)
			}
		}
		if len(lacking) == 0 {
			return ""
		}
		what = "no task in region " + strings.Join(lacking, " or ")
	}
	cands, err := m.candidates(ctx, spec, sv.ID, sv.Revision, false)
	if err != nil {
		return what
	}
	if why := noRoom(cands, spec.Resources, Wanted{Regions: lacking}); why != "" {
		return what + ": " + why
	}
	memory := max(spec.Resources.Memory, spec.Resources.ReservedMemory())
	room := slices.ContainsFunc(cands, func(c Candidate) bool {
		return slices.Contains(lacking, c.Region) && takesMove(c, spec.Resources.CPU, memory)
	})
	if !room {
		return fmt.Sprintf("%s; waiting for room: the servers in region %s are too full to move a task onto", what, strings.Join(lacking, " or "))
	}
	return what + "; the rebalancer moves a task back"
}

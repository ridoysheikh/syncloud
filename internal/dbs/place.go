package dbs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Places (Phase 30f): the primary and a replica live in the home region, in
// different zones; further replicas where asked. A copy in another region is
// never synchronous and takes over only when the home region has none left.

const retagEvery = time.Minute

// homeRegion is where a database belongs: the one set, else its project's,
// else where its primary is.
func (m *Manager) homeRegion(ctx context.Context, d store.Database, spec Spec, st State, data []store.DatabaseMember) string {
	if spec.HomeRegion != "" {
		return spec.HomeRegion
	}
	if d.EnvironmentID != "" {
		if e, err := m.st.EnvironmentByID(ctx, d.EnvironmentID); err == nil {
			if p, err := m.st.ProjectByID(ctx, e.ProjectID); err == nil && p.HomeRegion != "" {
				return p.HomeRegion
			}
		}
	}
	if st.Home != "" {
		return st.Home
	}
	for _, mb := range data {
		if mb.Ordinal == st.Primary {
			return m.regionOf(mb.NodeID)
		}
	}
	return ""
}

func (m *Manager) regionOf(nodeID string) string {
	n, _ := m.nodes.Get(nodeID)
	return n.Region
}

// fewest are the regions holding the fewest of taken, in the order given.
func fewest(regions, taken []string) []string {
	count := func(r string) (n int) {
		for _, t := range taken {
			if t == r {
				n++
			}
		}
		return n
	}
	var best []string
	for _, r := range regions {
		switch {
		case len(best) == 0 || count(r) < count(best[0]):
			best = []string{r}
		case count(r) == count(best[0]):
			best = append(best, r)
		}
	}
	return best
}

// memberRegions are the equally good regions for one more data member beside
// those in taken: the home region until it holds two (while it has a server
// to spare), then the chosen regions with the fewest.
func memberRegions(home string, others, taken []string, homeFree bool) []string {
	atHome := 0
	for _, t := range taken {
		if t == home {
			atHome++
		}
	}
	if len(others) == 0 || (homeFree && atHome < 2) {
		return []string{home}
	}
	return fewest(others, taken)
}

func memberRegion(home string, others, taken []string, homeFree bool) string {
	return memberRegions(home, others, taken, homeFree)[0]
}

// freeIn reports a ready server in region that no member in used is on.
func freeIn(all []nodes.View, region string, used []string) bool {
	return slices.ContainsFunc(all, func(n nodes.View) bool {
		return n.Region == region && n.Status == store.NodeReady && !slices.Contains(used, n.Name)
	})
}

// moveTo is the region a member should be moved to, "" when it is where it
// was asked to be or nothing better is free. The primary stays.
func (m *Manager) moveTo(spec Spec, st State, home string, members []store.DatabaseMember, mb store.DatabaseMember) string {
	if home == "" || (mb.Kind == KindData && mb.Ordinal == st.Primary) {
		return ""
	}
	var taken, used []string
	for _, x := range members {
		if x.ID == mb.ID || x.Kind != mb.Kind {
			continue
		}
		taken = append(taken, m.regionOf(x.NodeID))
		if n, ok := m.nodes.Get(x.NodeID); ok {
			used = append(used, n.Name)
		}
	}
	all := m.nodes.List()
	var want []string
	if mb.Kind == KindData {
		want = memberRegions(home, spec.Regions, taken, freeIn(all, home, used))
	} else {
		want = fewest(sentinelRegions(home, spec.Regions, m.readyRegions(), across(spec)), taken)
	}
	if slices.Contains(want, m.regionOf(mb.NodeID)) || !freeIn(all, want[0], used) {
		return ""
	}
	return want[0]
}

// ReplaceMember removes a replica or sentinel so that it is placed afresh,
// where the settings say (place.go). A replica is copied from the primary.
func (m *Manager) ReplaceMember(ctx context.Context, id, member, actor string) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	if m.DatabaseHeld != nil && m.DatabaseHeld(id) {
		return ErrInvalid{errors.New("the database is waiting for a recovery")}
	}
	st := parseState(d.State)
	members, err := m.st.DatabaseMembers(ctx, id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(members, func(x store.DatabaseMember) bool { return x.ID == member || memberName(x) == member })
	if i < 0 {
		return store.ErrNotFound
	}
	mb := members[i]
	if mb.Kind == KindData {
		if mb.Ordinal == st.Primary {
			return ErrInvalid{errors.New("this is the primary: fail over first")}
		}
		p, ok := primaryMember(st, members)
		if l := m.liveOf(p.ID); !ok || l == nil || l.Role != "master" || l.Error != "" {
			return ErrInvalid{errors.New("the primary is not answering, so a new copy could not be made")}
		}
	}
	m.event(ctx, id, "member", memberName(mb), "", "placed again", actor)
	m.remove(ctx, d, mb)
	m.Enqueue(id)
	return nil
}

// memberAvoid lists, the best choice first, which nodes to keep a new member
// off (used hold the others): outside the region or in a zone that has one,
// then outside the region, then only beside another member.
func memberAvoid(all []nodes.View, used []string, region string) [][]string {
	zones := map[string]bool{}
	for _, n := range all {
		if n.Zone != "" && slices.Contains(used, n.Name) {
			zones[n.Region+"/"+n.Zone] = true
		}
	}
	avoid := func(taken func(nodes.View) bool) []string {
		var out []string
		for _, n := range all {
			if slices.Contains(used, n.Name) || taken(n) {
				out = append(out, n.Name)
			}
		}
		return out
	}
	outside := func(n nodes.View) bool { return region != "" && n.Region != region }
	out := [][]string{avoid(func(n nodes.View) bool { return outside(n) || zones[n.Region+"/"+n.Zone] })}
	if region != "" {
		out = append(out, avoid(outside))
	}
	return append(out, slices.Clone(used))
}

// defaultTags are what every member had before places were known.
func defaultTags() map[string]any {
	return map[string]any{"nofailover": false, "noloadbalance": false, "clonefrom": true}
}

// pgTags are Patroni's tags for a member in region, of a database at home
// with members in these regions; nil while none is elsewhere.
func pgTags(region, home string, members []string, across bool) map[string]any {
	elsewhere := func(r string) bool { return home != "" && r != "" && r != home }
	if !slices.ContainsFunc(members, elsewhere) {
		return nil
	}
	tags := defaultTags()
	if !elsewhere(region) {
		tags["failover_priority"] = 2
		return tags
	}
	tags["nosync"] = true
	tags["failover_priority"] = 1
	if !across {
		tags["nofailover"], tags["failover_priority"] = true, 0
	}
	return tags
}

func dataMembers(members []store.DatabaseMember) []store.DatabaseMember {
	return slices.DeleteFunc(slices.Clone(members), func(x store.DatabaseMember) bool { return x.Kind != KindData })
}

// firstPrimaryWait is how long a new cluster's members elsewhere wait for the
// home region to have a primary.
const firstPrimaryWait = 10 * time.Minute

// waitsForHome holds a PostgreSQL member outside the home region back while
// the cluster has never had a primary: whichever member starts first becomes
// it, and the priorities in the tags only count at later takeovers.
func (m *Manager) waitsForHome(ctx context.Context, d store.Database, spec Spec, st State, mb store.DatabaseMember) bool {
	if d.Engine != EnginePostgres || mb.Kind != KindData || st.HasData() || m.now().Sub(mb.CreatedAt) >= firstPrimaryWait {
		return false
	}
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return false
	}
	data := dataMembers(members)
	home := m.homeRegion(ctx, d, spec, st, data)
	return home != "" && m.regionOf(mb.NodeID) != home &&
		slices.ContainsFunc(data, func(x store.DatabaseMember) bool { return m.regionOf(x.NodeID) == home })
}

// memberTags are the tags a member should run with (nil: the default).
func (m *Manager) memberTags(ctx context.Context, d store.Database, spec Spec, st State, mb store.DatabaseMember) map[string]any {
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return nil
	}
	// The member asked about stands where it says, stored or not.
	data := slices.DeleteFunc(members, func(x store.DatabaseMember) bool { return x.Kind != KindData || x.ID == mb.ID })
	data = append(data, mb)
	var regions []string
	for _, x := range data {
		regions = append(regions, m.regionOf(x.NodeID))
	}
	return pgTags(m.regionOf(mb.NodeID), m.homeRegion(ctx, d, spec, st, data), regions, across(spec))
}

// setTags writes tags into a Patroni member's settings. It runs after the
// spec hash is taken: a label on a server restarts nothing.
func setTags(ts *agentv1.TaskSpec, tags map[string]any) error {
	enc := ts.Env["PATRONI_CONFIG_B64"]
	if enc == "" || tags == nil {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return fmt.Errorf("patroni config: %w", err)
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("patroni config: %w", err)
	}
	if cfg["tags"], err = json.Marshal(tags); err != nil {
		return err
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	ts.Env["PATRONI_CONFIG_B64"] = base64.StdEncoding.EncodeToString(out)
	return nil
}

// tagState is what of the tags decides who may take over.
func tagState(tags map[string]any) (nosync bool, priority int) {
	nosync, _ = tags["nosync"].(bool)
	priority = 1
	switch v := tags["failover_priority"].(type) {
	case int:
		priority = v
	case float64:
		priority = int(v)
	}
	if off, _ := tags["nofailover"].(bool); off {
		priority = 0
	}
	return nosync, priority
}

// retagMembers follows a probe: members that answered and run their current
// settings get the tags of where everyone is now.
func (m *Manager) retagMembers(ctx context.Context, d store.Database, st State, sec Secrets, members []store.DatabaseMember, status map[string]patroniStatus) {
	if m.Exec == nil || !st.Bootstrapped || (m.DatabaseHeld != nil && m.DatabaseHeld(d.ID)) {
		return
	}
	spec, _ := parseSpec(d.Spec)
	spec.ForEngine(d.Engine)
	for _, mb := range members {
		s, ok := status[mb.ID]
		if !ok || mb.Kind != KindData {
			continue
		}
		if _, hash, err := m.memberSpec(d, spec, st, sec, mb); err == nil && hash == mb.SpecHash {
			m.retag(ctx, d, spec, st, sec, mb, s.Tags)
		}
	}
}

// retag brings a running member's tags up to date: its settings file is
// written again and Patroni told to read it.
func (m *Manager) retag(ctx context.Context, d store.Database, spec Spec, st State, sec Secrets, mb store.DatabaseMember, reported map[string]any) {
	if m.Exec == nil {
		return
	}
	want := m.memberTags(ctx, d, spec, st, mb)
	if want == nil {
		want = defaultTags()
	}
	wantSync, wantPriority := tagState(want)
	haveSync, havePriority := tagState(reported)
	if wantSync == haveSync && wantPriority == havePriority {
		return
	}
	now := m.now()
	m.mu.Lock()
	if m.retagged == nil {
		m.retagged = map[string]time.Time{}
	}
	maps.DeleteFunc(m.retagged, func(_ string, at time.Time) bool { return now.Sub(at) > retagEvery })
	_, lately := m.retagged[mb.ID]
	if !lately {
		m.retagged[mb.ID] = now
	}
	m.mu.Unlock()
	if lately {
		return
	}
	ts, _, err := m.memberSpec(d, spec, st, sec, mb)
	if err == nil {
		// Without a difference from the default the tags are not set above.
		err = setTags(ts, want)
	}
	if err != nil {
		m.log.Warn("database tags", "database", d.Name, "err", err)
		return
	}
	cfg := ts.Env["PATRONI_CONFIG_B64"]
	if err := m.Exec(ctx, mb.NodeID, mb.ID, []string{"sh", "-c",
		`printf %s "$1" | base64 -d > /etc/syncloud/patroni.yml && kill -HUP 1`, "sh", cfg}); err != nil {
		m.log.Warn("database tags", "database", d.Name, "member", memberName(mb), "err", err)
		return
	}
	m.log.Info("database member's failover tags changed", "database", d.Name, "member", memberName(mb), "priority", wantPriority, "synchronous", !wantSync)
}

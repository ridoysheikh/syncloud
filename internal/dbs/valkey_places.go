package dbs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Valkey across regions (Phase 30f): Sentinel prefers a replica by its
// priority, and waits longer the farther apart the members are.

// Replica priorities: the lowest is promoted first, 0 never.
const (
	priorityNear = 100
	priorityFar  = 200
)

const sentinelDown = 5 * time.Second // what a sentinel starts with

func valkeyPriority(region, home string, across bool) int {
	switch {
	case home == "" || region == "" || region == home:
		return priorityNear
	case across:
		return priorityFar
	}
	return 0
}

// sentinelDownAfter is how long a silence means down: at least twenty round
// trips, in whole seconds.
func sentinelDownAfter(far time.Duration) time.Duration {
	d := (20*far + time.Second - 1).Truncate(time.Second)
	return max(d, sentinelDown)
}

// sentinelRegions are where the three sentinels go. A majority survives a
// lost region only with one in each of three; with fewer they stay at home,
// where losing one server leaves a majority.
func sentinelRegions(home string, others, available []string, across bool) []string {
	out := []string{home}
	if home == "" || !across || len(others) == 0 {
		return out
	}
	for _, r := range append(slices.Clone(others), available...) {
		if r != "" && len(out) < Sentinels && !slices.Contains(out, r) && slices.Contains(available, r) {
			out = append(out, r)
		}
	}
	if len(out) < Sentinels {
		return out[:1]
	}
	return out
}

// readyRegions are the regions with a server that is up.
func (m *Manager) readyRegions() []string {
	var out []string
	for _, n := range m.nodes.List() {
		if n.Status == store.NodeReady && n.Region != "" {
			out = append(out, n.Region)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func across(spec Spec) bool {
	return spec.FailoverAcrossRegions == nil || *spec.FailoverAcrossRegions
}

// farthest is the longest measured round trip between the members' servers.
func (m *Manager) farthest(ctx context.Context, members []store.DatabaseMember) time.Duration {
	if m.Distances == nil {
		return 0
	}
	all := m.Distances(ctx)
	var far time.Duration
	for _, a := range members {
		for _, b := range members {
			far = max(far, all[[2]string{a.NodeID, b.NodeID}])
		}
	}
	return far
}

// regionNote says why a distant copy could never take over, "" when it can or
// was not asked to: whatever decides a takeover (Sentinel, or etcd for
// PostgreSQL) needs a majority outside the region that is lost.
func (m *Manager) regionNote(ctx context.Context, d store.Database, spec Spec, st State, members []store.DatabaseMember) string {
	data := dataMembers(members)
	home := m.homeRegion(ctx, d, spec, st, data)
	if home == "" || !across(spec) || !slices.ContainsFunc(data, func(x store.DatabaseMember) bool {
		r := m.regionOf(x.NodeID)
		return r != "" && r != home
	}) {
		return ""
	}
	atHome, who := 0, "sentinels"
	if d.Engine == EnginePostgres {
		who = "etcd members"
		etcd, err := m.st.EtcdMembers(ctx)
		if err != nil {
			return ""
		}
		for _, e := range etcd {
			if m.regionOf(e.NodeID) == home {
				atHome++
			}
		}
	} else {
		for _, x := range members {
			if x.Kind == KindSentinel && m.regionOf(x.NodeID) == home {
				atHome++
			}
		}
	}
	if atHome < 2 {
		return ""
	}
	return fmt.Sprintf("A copy elsewhere cannot take over if all of %s is lost: %d of the 3 %s are there. They need one in each of three regions.", home, atHome, who)
}

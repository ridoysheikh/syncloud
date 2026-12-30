package dbs

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// etcd over long distances (Phase 30f). Its defaults are for one network;
// members on different continents need more, or they keep electing anew.

const (
	// etcdBeatKey holds the heartbeat in use, in milliseconds.
	etcdBeatKey  = "etcd.heartbeat_ms"
	etcdMinBeat  = 100 * time.Millisecond // etcd's own
	etcdMaxBeat  = 500 * time.Millisecond
	etcdElection = 10 // heartbeats in an election timeout
	// etcdRetuneAfter is how long a different need must last before members
	// are restarted for it: one slow measurement is not a distance.
	etcdRetuneAfter = 10 * time.Minute
)

// etcdTimings are the heartbeat and election timeout for a largest round
// trip between members; zeros keep etcd's own.
func etcdTimings(maxRTT time.Duration) (heartbeat, election time.Duration) {
	beat := min(maxRTT, etcdMaxBeat)
	if beat <= etcdMinBeat {
		return 0, 0
	}
	return beat, etcdElection * beat
}

// loadEtcdBeat reads the heartbeat in use.
func (m *Manager) loadEtcdBeat(ctx context.Context) (chosen bool) {
	v, ok, err := m.st.GetSetting(ctx, etcdBeatKey)
	if err != nil || !ok {
		return false
	}
	ms, _ := strconv.Atoi(v)
	m.etcdBeat.Store(int64(time.Duration(ms) * time.Millisecond))
	return true
}

// retuneEtcd changes the timings when the distance between members calls for
// more than twice, or less than half, of what they run with. The members then
// restart one at a time, like for any change. Only a whole, healthy etcd is
// considered.
func (m *Manager) retuneEtcd(ctx context.Context, members []store.EtcdMember, now time.Time) {
	if m.Distances == nil || len(members) != etcdSize || !m.etcdAllRunning(members) {
		m.etcdWantSince = time.Time{}
		return
	}
	all := m.Distances(ctx)
	var far time.Duration
	for i, a := range members {
		for _, b := range members[i+1:] {
			d := max(all[[2]string{a.NodeID, b.NodeID}], all[[2]string{b.NodeID, a.NodeID}])
			if d == 0 {
				return // not measured: nothing to go by
			}
			far = max(far, d)
		}
	}
	beat, _ := etcdTimings(far)
	need, have := max(beat, etcdMinBeat), max(time.Duration(m.etcdBeat.Load()), etcdMinBeat)
	if need <= 2*have && have <= 2*need {
		m.etcdWantSince = time.Time{}
		return
	}
	if m.etcdWantSince.IsZero() {
		m.etcdWantSince = now
		return
	}
	if now.Sub(m.etcdWantSince) < etcdRetuneAfter {
		return
	}
	if err := m.st.SetSetting(ctx, etcdBeatKey, strconv.Itoa(int(beat/time.Millisecond))); err != nil {
		m.log.Warn("etcd timings", "err", err)
		return
	}
	m.log.Info("etcd members are far apart: changing their timings, one member at a time", "roundTrip", far, "heartbeat", need)
	m.etcdBeat.Store(int64(beat))
	m.etcdWantSince = time.Time{}
}

// etcdAvoid lists, the best choice first, which nodes to keep a new member
// off: those in a region that has one, else those in a zone that has one,
// else only the nodes that have one. A region lost then takes one vote.
func etcdAvoid(all []nodes.View, used []string) [][]string {
	regions, zones := map[string]bool{}, map[string]bool{}
	for _, n := range all {
		if !slices.Contains(used, n.Name) {
			continue
		}
		if n.Region != "" {
			regions[n.Region] = true
		}
		if n.Zone != "" {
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
	return [][]string{
		avoid(func(n nodes.View) bool { return regions[n.Region] }),
		avoid(func(n nodes.View) bool { return zones[n.Region+"/"+n.Zone] }),
		slices.Clone(used),
	}
}

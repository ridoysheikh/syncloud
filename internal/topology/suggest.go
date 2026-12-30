package topology

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Round trips that put two nodes in one zone, and in one region.
const (
	zoneRTT   = 5 * time.Millisecond
	regionRTT = 30 * time.Millisecond
)

// Suggest groups nodes by round-trip time. A pair that was not measured says
// nothing. A group takes a name one of its members already has; a node keeps
// the names it has.
func Suggest(rtt map[[2]string]time.Duration, known map[string]Place) map[string]Place {
	measured := map[string]bool{}
	for pair, d := range rtt {
		if d > 0 {
			measured[pair[0]], measured[pair[1]] = true, true
		}
	}
	nodes := slices.Sorted(maps.Keys(measured))
	used := map[string]bool{}
	for _, p := range known {
		used[p.Region], used[p.Zone] = true, true
	}
	out := map[string]Place{}
	regions := 0
	for _, region := range groups(nodes, rtt, regionRTT) {
		name := common(region, func(n string) string { return known[n].Region })
		for name == "" {
			regions++
			if c := fmt.Sprintf("region-%d", regions); !used[c] {
				name = c
			}
		}
		used[name] = true
		letter := 'a'
		for _, zone := range groups(region, rtt, zoneRTT) {
			z := common(zone, func(n string) string { return known[n].Zone })
			for ; z == ""; letter++ {
				if c := fmt.Sprintf("%s-%c", name, letter); !used[c] {
					z = c
				}
			}
			used[z] = true
			for _, n := range zone {
				out[n] = Place{Region: cmp.Or(known[n].Region, name), Zone: cmp.Or(known[n].Zone, z)}
			}
		}
	}
	return out
}

// groups joins nodes closer than limit, directly or through others, ordered by
// their first node.
func groups(nodes []string, rtt map[[2]string]time.Duration, limit time.Duration) [][]string {
	near := func(a, b string) bool {
		for _, d := range []time.Duration{rtt[[2]string{a, b}], rtt[[2]string{b, a}]} {
			if d > 0 && d < limit {
				return true
			}
		}
		return false
	}
	var out [][]string
	placed := map[string]bool{}
	for _, start := range nodes {
		if placed[start] {
			continue
		}
		group := []string{start}
		placed[start] = true
		for i := 0; i < len(group); i++ {
			for _, n := range nodes {
				if !placed[n] && near(group[i], n) {
					group, placed[n] = append(group, n), true
				}
			}
		}
		slices.Sort(group)
		out = append(out, group)
	}
	return out
}

// common is the most frequent non-empty name among the nodes.
func common(nodes []string, name func(string) string) string {
	count := map[string]int{}
	for _, n := range nodes {
		if v := name(n); v != "" {
			count[v]++
		}
	}
	best := ""
	for _, v := range slices.Sorted(maps.Keys(count)) {
		if count[v] > count[best] {
			best = v
		}
	}
	return best
}

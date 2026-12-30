package geodns

import (
	"cmp"
	"math"
	"net/netip"
	"slices"
)

const (
	// exploreShare of answers name the second-best region, so an area keeps
	// being measured from both.
	exploreShare = 0.02
	// closeMs: a second region this little slower is given too, so the
	// browser has somewhere else to go at once.
	closeMs = 30
)

// choose keeps the load balancers of one region: the one measured fastest
// for the visitor's area, else the nearest by distance. Without knowing
// either, the home region answers, and everybody when it has none up.
func choose(targets []Target, visitor Location, known bool, home string, ms map[string]uint32, explore bool) []Target {
	// The regions and how far each is by its closest load balancer.
	var groups []string
	far := map[string]float64{}
	for _, t := range targets {
		g := GroupOf(t.Region, t.IP)
		d := math.Inf(1)
		if known && (t.Lat != 0 || t.Lon != 0) {
			d = distance(visitor, Location{t.Lat, t.Lon})
		}
		if have, ok := far[g]; !ok {
			groups, far[g] = append(groups, g), d
		} else {
			far[g] = min(have, d)
		}
	}
	measured := 0
	for _, g := range groups {
		if _, ok := ms[g]; ok {
			measured++
		}
	}
	// Times count once two of these regions have them.
	timeOf := func(g string) uint32 {
		if v, ok := ms[g]; ok && measured >= 2 {
			return v
		}
		return math.MaxUint32
	}
	slices.SortStableFunc(groups, func(a, b string) int {
		return cmp.Or(cmp.Compare(timeOf(a), timeOf(b)), cmp.Compare(far[a], far[b]))
	})
	if len(groups) == 0 {
		return targets
	}
	// Nothing tells the regions apart: the home region goes first.
	if measured < 2 && math.IsInf(far[groups[0]], 1) {
		i := slices.Index(groups, home)
		if home == "" || i < 0 {
			return targets
		}
		groups[0], groups[i] = groups[i], groups[0]
	}
	chosen := groups[:1]
	switch {
	case len(groups) < 2:
	case measured >= 2 && timeOf(groups[1]) != math.MaxUint32 && timeOf(groups[1])-timeOf(groups[0]) < closeMs:
		chosen = groups[:2]
	case explore:
		chosen = groups[1:2]
	}
	var out []Target
	for _, g := range chosen {
		for _, t := range targets {
			if GroupOf(t.Region, t.IP) == g {
				out = append(out, t)
			}
		}
	}
	return out
}

// distance is the great-circle distance in kilometres.
func distance(a, b Location) float64 {
	const rad = math.Pi / 180
	dLat, dLon := (b.Lat-a.Lat)*rad, (b.Lon-a.Lon)*rad
	h := math.Pow(math.Sin(dLat/2), 2) + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*math.Pow(math.Sin(dLon/2), 2)
	return 2 * 6371 * math.Asin(math.Sqrt(h))
}

// visitorOf is the address the answer is for: the visitor's network when the
// resolver says it, the resolver otherwise.
func visitorOf(subnet netip.Addr, resolver netip.Addr) netip.Addr {
	if subnet.IsValid() && !subnet.IsUnspecified() {
		return subnet
	}
	return resolver
}

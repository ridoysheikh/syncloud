package geodns

import (
	"cmp"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// Measured times (Phase 30e): load balancers read the round-trip times of
// their visitors' connections, grouped by area. No single visitor's address
// is kept. With enough of them for an area, they replace the distance.

const (
	// minSamples is how many connections each of two regions must have seen
	// from an area within a day before its times count.
	minSamples = 20
	// windowHours is that day, kept in one bucket an hour.
	windowHours = 24
	// maxAreas bounds the memory: beyond it new areas are not recorded.
	maxAreas = 100_000
	// maxMeasured bounds what is sent to name servers, the busiest areas
	// first.
	maxMeasured = 60_000
)

// Area is what a visitor's address is measured under: its /24, or /48.
func Area(a netip.Addr) netip.Prefix {
	a = a.Unmap()
	bits := 24
	if a.Is6() {
		bits = 48
	}
	p, _ := a.Prefix(bits)
	return p
}

// Measured is the round-trip time of one area from one region.
type Measured struct {
	Area   netip.Prefix
	Region string // as a Target's: its region, or its address without one
	Ms     uint32
}

// GroupOf is the region a load balancer counts in: its own, or itself when
// it has none.
func GroupOf(region string, ip netip.Addr) string {
	if region != "" {
		return region
	}
	return ip.String()
}

// Times are the areas that have measured times.
type Times struct {
	areas map[netip.Prefix]map[string]uint32
}

// NewTimes indexes measured times.
func NewTimes(m []Measured) *Times {
	t := &Times{areas: map[netip.Prefix]map[string]uint32{}}
	for _, v := range m {
		if t.areas[v.Area] == nil {
			t.areas[v.Area] = map[string]uint32{}
		}
		t.areas[v.Area][v.Region] = v.Ms
	}
	return t
}

// of is the times of the area an address is in, per region.
func (t *Times) of(a netip.Addr) map[string]uint32 {
	if t == nil || !a.IsValid() {
		return nil
	}
	return t.areas[Area(a)]
}

type hourly struct {
	hour  int64 // hours since the epoch
	count uint32
	sum   uint64 // of median × count
}

type measureKey struct {
	area   netip.Prefix
	region string
}

// Recorder collects what the load balancers measured over the last day.
type Recorder struct {
	Now func() time.Time

	mu      sync.Mutex
	samples map[measureKey]*[windowHours]hourly
	areas   map[netip.Prefix]int // regions recorded for each
}

// NewRecorder makes an empty one.
func NewRecorder() *Recorder {
	return &Recorder{Now: time.Now, samples: map[measureKey]*[windowHours]hourly{}, areas: map[netip.Prefix]int{}}
}

// Add records count connections from an area with this median time.
func (r *Recorder) Add(region string, area netip.Prefix, ms, count uint32) {
	if count == 0 || !area.IsValid() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := measureKey{area, region}
	buckets := r.samples[key]
	if buckets == nil {
		if r.areas[area] == 0 && len(r.areas) >= maxAreas {
			return
		}
		buckets = &[windowHours]hourly{}
		r.samples[key] = buckets
		r.areas[area]++
	}
	hour := r.Now().Unix() / 3600
	b := &buckets[hour%windowHours]
	if b.hour != hour {
		*b = hourly{hour: hour}
	}
	b.count += count
	b.sum += uint64(ms) * uint64(count)
}

// Measured is the areas with enough samples from two regions, and forgets
// what is older than a day.
func (r *Recorder) Measured() []Measured {
	r.mu.Lock()
	defer r.mu.Unlock()
	hour := r.Now().Unix() / 3600
	enough := map[netip.Prefix][]Measured{}
	seen := map[netip.Prefix]uint64{}
	for key, buckets := range r.samples {
		var recent []hourly
		total := uint32(0)
		for _, b := range buckets {
			if b.count > 0 && hour-b.hour < windowHours {
				recent = append(recent, b)
				total += b.count
			}
		}
		if total == 0 {
			delete(r.samples, key)
			if r.areas[key.area]--; r.areas[key.area] == 0 {
				delete(r.areas, key.area)
			}
			continue
		}
		if total >= minSamples {
			seen[key.area] += uint64(total)
			enough[key.area] = append(enough[key.area], Measured{Area: key.area, Region: key.region, Ms: median(recent, total)})
		}
	}
	var areas []netip.Prefix
	for area, m := range enough {
		if len(m) >= 2 {
			areas = append(areas, area)
		}
	}
	slices.SortFunc(areas, func(a, b netip.Prefix) int {
		return cmp.Or(cmp.Compare(seen[b], seen[a]), a.Addr().Compare(b.Addr()))
	})
	var out []Measured
	for _, area := range areas {
		if len(out)+len(enough[area]) <= maxMeasured {
			out = append(out, enough[area]...)
		}
	}
	slices.SortFunc(out, func(a, b Measured) int {
		return cmp.Or(a.Area.Addr().Compare(b.Area.Addr()), cmp.Compare(a.Region, b.Region))
	})
	return out
}

// median of the hours' averages, each counting as often as it was sampled.
func median(hours []hourly, total uint32) uint32 {
	slices.SortFunc(hours, func(a, b hourly) int { return cmp.Compare(a.sum/uint64(a.count), b.sum/uint64(b.count)) })
	seen := uint32(0)
	for _, h := range hours {
		if seen += h.count; seen*2 >= total {
			return uint32(h.sum / uint64(h.count))
		}
	}
	return 0
}

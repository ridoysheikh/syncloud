package topology

// Nearest copy first (Phase 30b): the zone's, else the region's, else any.

// Backend is one copy of a service and where it runs.
type Backend struct {
	Addr  string
	Place Place
}

// Share is the least part of all copies a zone or region must hold to take
// its callers' traffic alone: half of an even split over the regions, so one
// lonely local copy doesn't take all of a region's requests.
func Share(all []Backend) float64 {
	regions := map[string]bool{}
	for _, b := range all {
		regions[b.Place.Region] = true
	}
	if len(regions) == 0 {
		return 1
	}
	return 1 / float64(2*len(regions))
}

// Nearest returns the copies in the caller's zone, or its region, or all.
// It widens to the next level when the level holds under share of them.
func Nearest(from Place, all []Backend, share float64) []Backend {
	if from.Region == "" {
		return all
	}
	within := func(zone bool) []Backend {
		var out []Backend
		for _, b := range all {
			if b.Place.Region == from.Region && (!zone || b.Place.Zone == from.Zone) {
				out = append(out, b)
			}
		}
		if len(out) == 0 || float64(len(out)) < share*float64(len(all)) {
			return nil
		}
		return out
	}
	if from.Zone != "" {
		if out := within(true); out != nil {
			return out
		}
	}
	if out := within(false); out != nil {
		return out
	}
	return all
}

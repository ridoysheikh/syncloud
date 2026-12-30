// Package topology says where servers are: a region, and a zone inside it
// (Phase 30b). Copies of a service are spread over zones, and callers use the
// nearest healthy copy. A server without labels is in the unnamed place, so a
// cluster without any behaves as before.
package topology

import "regexp"

// Place is where a node is. Both fields are "" when unknown.
type Place struct {
	Region string `json:"region"`
	Zone   string `json:"zone"`
}

// Effective picks, for each of region and zone, the first of: set by hand, the
// node pool's, the provider's metadata. A zone of another region than the one
// picked is left out: it would name a place that does not exist.
func Effective(manual, pool, detected Place) Place {
	sources := []Place{manual, pool, detected}
	var out Place
	for _, s := range sources {
		if out.Region == "" {
			out.Region = s.Region
		}
	}
	for _, s := range sources {
		if s.Zone != "" && (s.Region == "" || s.Region == out.Region) {
			out.Zone = s.Zone
			break
		}
	}
	return out
}

var labelRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9_.-]{0,62})?$`)

// ValidLabel reports whether s can name a region or zone ("" = unknown).
func ValidLabel(s string) bool { return labelRE.MatchString(s) }

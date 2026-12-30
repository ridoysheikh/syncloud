package topology

import (
	"testing"
	"time"
)

func TestEffectiveOrder(t *testing.T) {
	manual, pool, detected := Place{Region: "m-r"}, Place{Region: "p-r", Zone: "p-z"}, Place{Region: "d-r", Zone: "d-z"}
	for name, c := range map[string]struct{ got, want Place }{
		"by hand wins":                 {Effective(Place{"m-r", "m-z"}, pool, detected), Place{"m-r", "m-z"}},
		"then the pool's":              {Effective(Place{}, pool, detected), pool},
		"then the provider's":          {Effective(Place{}, Place{}, detected), detected},
		"nothing known":                {Effective(Place{}, Place{}, Place{}), Place{}},
		"a zone of another region":     {Effective(manual, pool, detected), Place{Region: "m-r"}},
		"a zone of the same region":    {Effective(Place{Region: "d-r"}, Place{}, detected), detected},
		"a zone added to the detected": {Effective(Place{Zone: "rack-1"}, Place{}, detected), Place{"d-r", "rack-1"}},
	} {
		if c.got != c.want {
			t.Errorf("%s: %+v, want %+v", name, c.got, c.want)
		}
	}
}

// net gives the round trip between every pair: near within a site, far between.
func net(sites ...[]string) map[[2]string]time.Duration {
	site := map[string]int{}
	var all []string
	for i, s := range sites {
		for _, n := range s {
			site[n] = i
			all = append(all, n)
		}
	}
	out := map[[2]string]time.Duration{}
	for i, a := range all {
		for _, b := range all[i+1:] {
			d := 2 * time.Millisecond
			if site[a] != site[b] {
				d = 110 * time.Millisecond
			}
			out[[2]string{a, b}] = d
		}
	}
	return out
}

func TestSuggestTwoRegions(t *testing.T) {
	got := Suggest(net([]string{"a", "b", "c"}, []string{"d", "e"}), nil)
	if len(got) != 5 {
		t.Fatalf("%v", got)
	}
	for _, same := range [][2]string{{"a", "b"}, {"b", "c"}, {"d", "e"}} {
		if got[same[0]] != got[same[1]] {
			t.Errorf("%v: %+v and %+v", same, got[same[0]], got[same[1]])
		}
	}
	if a, d := got["a"], got["d"]; a.Region == d.Region || a.Zone == d.Zone || a.Region == "" || a.Zone == "" {
		t.Errorf("far apart: %+v and %+v", a, d)
	}
}

// Under 30 ms is one region, under 5 ms one zone.
func TestSuggestZonesWithinARegion(t *testing.T) {
	rtt := map[[2]string]time.Duration{{"a", "b"}: time.Millisecond, {"a", "c"}: 12 * time.Millisecond, {"b", "c"}: 12 * time.Millisecond}
	got := Suggest(rtt, nil)
	if got["a"].Region != got["c"].Region || got["a"].Zone == got["c"].Zone || got["a"].Zone != got["b"].Zone {
		t.Errorf("%v", got)
	}
}

func TestSuggestIgnoresMissingPairs(t *testing.T) {
	// a and c were never measured: a chain through b still joins them, and a
	// node with no measurement at all is left out.
	got := Suggest(map[[2]string]time.Duration{{"a", "b"}: time.Millisecond, {"b", "c"}: time.Millisecond, {"c", "d"}: 0}, nil)
	if got["a"] != got["c"] {
		t.Errorf("%v", got)
	}
	if _, ok := got["d"]; ok {
		t.Errorf("d was never measured: %v", got["d"])
	}
}

func TestSuggestKeepsKnownNames(t *testing.T) {
	known := map[string]Place{"b": {Region: "eu-central", Zone: "fsn1"}, "d": {Region: "region-1"}}
	got := Suggest(net([]string{"a", "b"}, []string{"c"}, []string{"d"}), known)
	if got["a"] != known["b"] || got["b"] != known["b"] {
		t.Errorf("a's group takes b's names: %v", got)
	}
	if got["d"].Region != "region-1" {
		t.Errorf("d keeps its name: %+v", got["d"])
	}
	if got["c"].Region == "region-1" || got["c"].Region == "eu-central" || got["c"].Region == "" {
		t.Errorf("c gets an unused name: %+v", got["c"])
	}
}

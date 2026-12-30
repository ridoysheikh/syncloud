package topology

import (
	"slices"
	"testing"
)

func addrs(bs []Backend) (out []string) {
	for _, b := range bs {
		out = append(out, b.Addr)
	}
	return out
}

var far = []Backend{
	{"a", Place{"eu", "z1"}},
	{"b", Place{"eu", "z2"}},
	{"c", Place{"us", "z9"}},
	{"d", Place{"us", "z9"}},
}

func TestNearestZoneThenRegionThenAll(t *testing.T) {
	for _, c := range []struct {
		from Place
		want []string
	}{
		{Place{"eu", "z1"}, []string{"a"}},
		{Place{"eu", "z3"}, []string{"a", "b"}},           // no copy in the zone
		{Place{"ap", "z5"}, []string{"a", "b", "c", "d"}}, // none in the region
		{Place{"us", "z9"}, []string{"c", "d"}},
		{Place{"eu", ""}, []string{"a", "b"}},
	} {
		if got := addrs(Nearest(c.from, far, Share(far))); !slices.Equal(got, c.want) {
			t.Errorf("%+v: %v, want %v", c.from, got, c.want)
		}
	}
}

// One lonely local copy does not take all of a region's traffic.
func TestNearestWidensWhenFewLocal(t *testing.T) {
	all := []Backend{{"a", Place{"eu", "z1"}}}
	for _, a := range []string{"b", "c", "d", "e", "f", "g", "h", "i"} {
		all = append(all, Backend{a, Place{"us", "z9"}})
	}
	// Two regions: a level needs a quarter of the copies.
	if got := Share(all); got != 0.25 {
		t.Fatalf("share %v", got)
	}
	if got := Nearest(Place{"eu", "z1"}, all, Share(all)); len(got) != len(all) {
		t.Errorf("one of nine took all of eu's traffic: %v", addrs(got))
	}
	if got := Nearest(Place{"us", "z9"}, all, Share(all)); len(got) != 8 {
		t.Errorf("us: %v", addrs(got))
	}
}

func TestNoPlacesReturnsAll(t *testing.T) {
	if got := Nearest(Place{}, far, Share(far)); len(got) != 4 {
		t.Errorf("a caller without a place: %v", addrs(got))
	}
	none := []Backend{{"a", Place{}}, {"b", Place{}}}
	if got := Nearest(Place{"eu", "z1"}, none, Share(none)); len(got) != 2 {
		t.Errorf("copies without places: %v", addrs(got))
	}
	if got := Nearest(Place{"eu", "z1"}, nil, Share(nil)); len(got) != 0 {
		t.Errorf("no copies: %v", got)
	}
}

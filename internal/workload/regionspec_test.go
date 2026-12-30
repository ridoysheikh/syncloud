package workload

import (
	"slices"
	"testing"
)

func TestPlacementRegionsAreChecked(t *testing.T) {
	s := Spec{Image: "nginx", Placement: Placement{Regions: []string{"us", "eu", "us"}}}
	if err := s.Normalize(); err != nil || !slices.Equal(s.Placement.Regions, []string{"eu", "us"}) {
		t.Fatalf("%v %v", s.Placement.Regions, err)
	}
	for _, bad := range []string{"", "has space"} {
		s := Spec{Image: "nginx", Placement: Placement{Regions: []string{bad}}}
		if err := s.Normalize(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

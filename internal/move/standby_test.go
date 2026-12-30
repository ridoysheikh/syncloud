package move

import (
	"strings"
	"testing"
)

// A move takes the cluster to one new server: the standbys end first.
func TestStandbysStopAMove(t *testing.T) {
	r := Evaluate(Facts{Controllers: []string{"w-01", "w-02"}})
	if len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "w-01, w-02") || !strings.Contains(r.Problems[0], "Controllers") {
		t.Fatalf("problems: %v", r.Problems)
	}
}

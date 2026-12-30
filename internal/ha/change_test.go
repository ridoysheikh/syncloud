package ha

import (
	"slices"
	"strings"
	"testing"
)

// list is a voter list from names such as "lead s1 w*" (a * marks a witness);
// "lead" is the leader.
func list(names string) Cluster {
	c := Cluster{Leader: "lead"}
	for _, n := range strings.Fields(names) {
		v := Voter{ID: n, Name: strings.TrimSuffix(n, "*"), Role: Standby}
		if strings.HasSuffix(n, "*") {
			v.Role = Witness
		}
		c.Voters = append(c.Voters, v)
	}
	return c
}

func names(c Cluster) string {
	var out []string
	for _, v := range c.Voters {
		out = append(out, v.ID)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// Voter lists elect separately, so two of them may differ by one voter only:
// more at once, and both could find a majority.
func TestOneVoterAtATime(t *testing.T) {
	for _, c := range []struct{ have, want, step string }{
		{"lead", "lead s1 w*", "lead s1"},       // the standby before the witness
		{"lead s1", "lead s1 w*", "lead s1 w*"}, // one addition
		{"lead s1", "lead s1 s2 s3", "lead s1 s2"},
		{"lead s1 s2", "lead", "lead s2"}, // one removal
		{"lead s1", "lead s2", "lead"},    // swapped: out first
		{"lead s1 s2", "lead s1 s2", "lead s1 s2"},
	} {
		want := list(c.want)
		want.Epoch = 9
		got := Step(list(c.have), want)
		if names(got) != c.step || got.Epoch != 9 || got.Leader != "lead" {
			t.Errorf("from %q to %q: %q (epoch %d), want %q", c.have, c.want, names(got), got.Epoch, c.step)
		}
	}
}

// The leader restarts on a new list only when enough voters have it: of the
// old list, so that it cannot elect any more, and of the new one, so that it
// can.
func TestAChangeWaitsForTheVoters(t *testing.T) {
	for _, c := range []struct {
		old, new, holding string
		ready             bool
	}{
		{"lead s1", "lead s1 w*", "", false},        // the leader alone is no majority of three
		{"lead s1", "lead s1 w*", "w", true},        // the standby can learn it from the leader
		{"lead s1 w*", "lead s1 s2 w*", "w", false}, // two of four
		{"lead s1 w*", "lead s1 s2 w*", "s2 w", true},
		{"lead s1 w*", "lead w*", "", false}, // the old list could still elect
		{"lead s1 w*", "lead w*", "w", true}, // removing a dead standby
		{"lead s1 w*", "lead s1", "", false},
		{"lead s1", "lead", "", true}, // two never elect
		{"lead s1", "lead", "s1", true},
	} {
		holding := strings.Fields(c.holding)
		got := Ready(list(c.old), list(c.new), func(v Voter) bool { return slices.Contains(holding, v.Name) })
		if got != c.ready {
			t.Errorf("from %q to %q held by %q: ready %v", c.old, c.new, c.holding, got)
		}
	}
}

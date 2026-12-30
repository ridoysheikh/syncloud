package ha

import (
	"cmp"
	"slices"
	"strings"
)

// Step is want with at most one voter added or removed from have. Each voter
// list elects on its own, so only lists that differ by one cannot both find a
// majority. Removals go first, then standbys before witnesses.
func Step(have, want Cluster) Cluster {
	out := want
	out.Voters = nil
	var added []Voter
	removing := ""
	for _, v := range have.Voters {
		if _, ok := want.Voter(v.ID); !ok {
			removing = v.ID
			break
		}
	}
	for _, v := range want.Voters {
		if _, ok := have.Voter(v.ID); ok {
			out.Voters = append(out.Voters, v)
		} else {
			added = append(added, v)
		}
	}
	for _, v := range have.Voters {
		if _, ok := want.Voter(v.ID); !ok && v.ID != removing {
			out.Voters = append(out.Voters, v) // goes in a later step
		}
	}
	if removing == "" && len(added) > 0 {
		slices.SortStableFunc(added, func(a, b Voter) int { return cmp.Compare(rank(a.Role), rank(b.Role)) })
		out.Voters = append(out.Voters, added[0])
	}
	slices.SortFunc(out.Voters, func(a, b Voter) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func rank(r Role) int {
	if r == Standby {
		return 0
	}
	return 1
}

// Ready reports whether the leader can restart on the list new: a majority of
// old has it, which then cannot elect any more, and a majority of new, which
// then can. Lists of fewer than three never elect. has says whether a voter
// other than the leader holds new.
func Ready(old, new Cluster, has func(Voter) bool) bool {
	majority := func(c Cluster) bool {
		if len(c.Voters) < 3 {
			return true
		}
		n := 0
		for _, v := range c.Voters {
			if v.Name == new.Leader || has(v) {
				n++
			}
		}
		return n*2 > len(c.Voters)
	}
	return majority(old) && majority(new)
}

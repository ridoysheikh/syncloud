package move

import (
	"strings"
	"testing"
)

func TestEvaluate(t *testing.T) {
	healthy := Database{ID: "a", Name: "orders", Health: "healthy", Here: true, BackedUp: true}
	if r := Evaluate(Facts{Databases: []Database{healthy}}); len(r.Problems) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("a healthy cluster: %+v", r)
	}
	for want, f := range map[string]Facts{
		"standby: replaced":        {Standby: "replaced"},
		"recovery":                 {Recovering: true},
		"w1 is not connected":      {Offline: []string{"w1"}},
		"agent on w2":              {Outdated: []string{"w2"}},
		"database logs: no backup": {AtRisk: []string{"database logs: no backup"}},
		"deployment of web":        {Busy: []string{"a deployment of web"}},
		"orders is degraded":       {Databases: []Database{{Name: "orders", Health: "degraded"}}},
		"logs has no backups":      {Databases: []Database{{Name: "logs", Health: "healthy", Here: true}}},
	} {
		r := Evaluate(f)
		if len(r.Problems) != 1 || !strings.Contains(r.Problems[0], want) {
			t.Errorf("%q: %+v", want, r)
		}
	}
	// One that only switches away, or lives elsewhere, moves no data.
	if r := Evaluate(Facts{Databases: []Database{{Name: "a", Health: "healthy", Here: true, CanSwitch: true}, {Name: "b", Health: "healthy"}}}); len(r.Problems) != 0 {
		t.Errorf("nothing of theirs moves: %+v", r)
	}
	r := Evaluate(Facts{Databases: []Database{{Name: "sessions", Health: "down", Here: true, Cache: true}}})
	if len(r.Problems) != 0 || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "sessions") || !strings.Contains(r.Warnings[0], "empty") {
		t.Errorf("a cache on this server: %+v", r)
	}
}

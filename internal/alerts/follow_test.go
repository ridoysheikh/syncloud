package alerts

import (
	"context"
	"slices"
	"testing"
)

// A provider that refuses is one alert per name, closed when it works again.
func TestFollowedNameAlertsOnce(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	problems := []FailoverProblem{{Name: "app.example.com", Message: "its records could not be updated: 401 unauthorised"}}
	m.Sources.Failover = func() []FailoverProblem { return problems }
	if _, err := m.PutRule(ctx, Rule{Name: "DNS", Type: "lb_failover", Severity: "critical", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	firing := func() (out []string) {
		m.Evaluate(ctx)
		active, err := m.Active(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range active {
			if a.State == "firing" {
				out = append(out, a.Label+": "+a.Message)
			}
		}
		return out
	}
	want := []string{"app.example.com: its records could not be updated: 401 unauthorised"}
	for range 3 {
		if got := firing(); !slices.Equal(got, want) {
			t.Fatalf("firing: %v", got)
		}
	}
	problems = nil
	if got := firing(); len(got) != 0 {
		t.Fatalf("after it worked: %v", got)
	}
}

// An install that already has an earlier batch of new rules gets the later
// ones only.
func TestEnsureDefaultsAddsFollowRuleOnly(t *testing.T) {
	ctx := context.Background()
	m, st := newTestManager(t)
	for _, k := range []string{settingDefaults, "alerts.defaults_v2"} {
		if err := st.SetSetting(ctx, k, "2026-01-01T00:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.EnsureDefaults(ctx, "root@example.com"); err != nil {
		t.Fatal(err)
	}
	rules, err := m.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, r := range rules {
		types = append(types, r.Type)
	}
	if !slices.Equal(types, []string{"availability", "lb_failover", "standby"}) {
		t.Fatalf("rules after the upgrade: %v", types)
	}
}

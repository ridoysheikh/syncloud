package version

import "testing"

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.5.0", "1.4.2", true}, {"1.4.2", "1.5.0", false}, {"1.10.0", "1.9.9", true}, {"v2.0.0", "1.9.0", true},
		{"1.5.0", "1.5.0", false}, {"1.5.0", "1.5.0-rc.1", true}, {"1.5.0-rc.1", "1.5.0", false},
		{"1.5.0-rc.2", "1.5.0-rc.1", true}, {"0.0.0-dev", "0.0.0-dev", false}, {"nonsense", "1.0.0", false}, {"1.0.0", "", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

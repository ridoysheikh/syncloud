package addresses

import "testing"

// A node's addresses are those on its interfaces and the one the controller
// sees it from; one of them is used in DNS.
func TestExtraAddressAppears(t *testing.T) {
	for _, c := range []struct {
		name  string
		iface []string
		seen  string
		all   int
		main  string
	}{
		{"one address", []string{"203.0.113.5"}, "203.0.113.5", 1, "203.0.113.5"},
		{"an extra one", []string{"203.0.113.9", "203.0.113.5"}, "203.0.113.5", 2, "203.0.113.5"},
		{"behind the provider's NAT", nil, "198.51.100.7", 1, "198.51.100.7"},
		{"elastic IP beside an interface one", []string{"203.0.113.5"}, "198.51.100.7", 2, "198.51.100.7"},
		{"reached over a private network", []string{"203.0.113.5"}, "10.0.0.5", 2, "203.0.113.5"},
		{"a cluster in a LAN", nil, "10.0.0.5", 1, "10.0.0.5"},
		{"not connected yet", []string{"203.0.113.5"}, "", 1, "203.0.113.5"},
		{"nothing known", nil, "", 0, ""},
		{"a name for an endpoint", []string{"203.0.113.5"}, "node.example.com", 2, "node.example.com"},
	} {
		got := List("node_1", c.iface, c.seen)
		if len(got) != c.all {
			t.Errorf("%s: %+v", c.name, got)
		}
		if main := Main(got); main != c.main {
			t.Errorf("%s: main %q, want %q", c.name, main, c.main)
		}
	}
}

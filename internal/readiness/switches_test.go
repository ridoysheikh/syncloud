package readiness

import "testing"

func TestSwitches(t *testing.T) {
	n := Names{Followed: []string{"app.example.com", "*.apps.example.com", "lb.example.com"}, GlobalZone: "g.example.com", Moving: []string{"203.0.113.9"}}
	for _, c := range []struct {
		host, cname string
		addrs       []string
		want        bool
	}{
		{host: "app.example.com", want: true},
		{host: "App.Example.com.", want: true},
		{host: "web.apps.example.com", want: true},
		{host: "a.web.apps.example.com", want: false}, // a wildcard covers one label
		{host: "*.apps.example.com", want: true},
		{host: "shop.g.example.com", want: true},
		{host: "shop.example.org", cname: "shop.g.example.com.", want: true},
		{host: "shop.example.org", cname: "lb.example.com.", want: true},
		{host: "shop.example.org", addrs: []string{"203.0.113.9"}, want: true},
		{host: "shop.example.org", addrs: []string{"203.0.113.9", "203.0.113.1"}, want: false},
		{host: "shop.example.org", addrs: []string{"203.0.113.1"}, want: false},
		{host: "shop.example.org", want: false},
		{host: "other.example.com", want: false},
	} {
		if got := n.Switches(c.host, c.cname, c.addrs); got != c.want {
			t.Errorf("%s (cname %q, %v): %v", c.host, c.cname, c.addrs, got)
		}
	}
}

package traefik

import (
	"slices"
	"strings"
	"testing"
)

func flags(args []string, part string) (out []string) {
	for _, a := range args {
		if strings.HasPrefix(a, "--entrypoints.websecure.") && strings.Contains(a, part) {
			_, v, _ := strings.Cut(a, "=")
			out = append(out, v)
		}
	}
	return out
}

// A provider load balancer may send the PROXY protocol; nobody else gains
// that, also not the proxies whose headers are trusted.
func TestProxyProtocolOnlyFromTheLoadBalancer(t *testing.T) {
	e := &Extras{settings: DefaultSettings()}
	e.settings.TrustedIPs = []string{"173.245.48.0/20"}
	e.SetTrust([]string{"192.0.2.50", "10.0.0.9"}, nil)
	args := e.Settings().StaticArgs()
	if got := flags(args, "proxyProtocol"); !slices.Equal(got, []string{"192.0.2.50,10.0.0.9"}) {
		t.Errorf("PROXY protocol from %q", got)
	}
	if got := flags(args, "forwardedHeaders"); !slices.Equal(got, []string{"173.245.48.0/20"}) {
		t.Errorf("headers from %q", got)
	}
	// With the setting on, both may; an http balancer's headers are kept.
	e.settings.ProxyProtocol = true
	e.SetTrust([]string{"192.0.2.50"}, []string{"192.0.2.70"})
	args = e.Settings().StaticArgs()
	if got := flags(args, "proxyProtocol"); !slices.Equal(got, []string{"173.245.48.0/20,192.0.2.50"}) {
		t.Errorf("PROXY protocol from %q", got)
	}
	if got := flags(args, "forwardedHeaders"); !slices.Equal(got, []string{"173.245.48.0/20,192.0.2.70"}) {
		t.Errorf("headers from %q", got)
	}
	// Without balancers nothing is added.
	e.SetTrust(nil, nil)
	if got := flags(e.Settings().StaticArgs(), "proxyProtocol"); !slices.Equal(got, []string{"173.245.48.0/20"}) {
		t.Errorf("PROXY protocol from %q", got)
	}
}

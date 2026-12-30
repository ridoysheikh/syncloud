package readiness

import (
	"slices"
	"strings"
)

// Names says which public names move to another load balancer by themselves.
type Names struct {
	Followed   []string // names kept on the healthy load balancers
	GlobalZone string   // the delegated subdomain ("" = none)
	Moving     []string // floating IPs and provider load balancers
}

func fqdn(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

func (n Names) followed(host string) bool {
	_, parent, _ := strings.Cut(host, ".")
	return slices.ContainsFunc(n.Followed, func(f string) bool {
		f = fqdn(f)
		return f == host || f == "*."+parent
	})
}

func (n Names) global(host string) bool {
	zone := fqdn(n.GlobalZone)
	return zone != "" && strings.HasSuffix(host, "."+zone)
}

// Switches reports whether host, which is an alias of cname ("" = of nothing)
// and resolves to addrs, follows a failed load balancer by itself.
func (n Names) Switches(host, cname string, addrs []string) bool {
	host, cname = fqdn(host), fqdn(cname)
	switch {
	case n.followed(host), n.global(host):
		return true
	case cname != "" && cname != host && (n.followed(cname) || n.global(cname)):
		return true
	}
	return len(addrs) > 0 && !slices.ContainsFunc(addrs, func(a string) bool { return !slices.Contains(n.Moving, a) })
}

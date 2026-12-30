package discovery

// Each node gets the directory of its own zone (Phase 30b): a service's
// address leads to the nearest copies. DNS names, security groups and
// database addresses are the same everywhere.

import (
	"net"
	"strings"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/topology"
)

// directory is the full service directory and where its tasks are.
type directory struct {
	d  *agentv1.Discovery
	at map[string]topology.Place // task IP -> its node's place
}

// addrs keeps the addresses ("ip:port" or a URL) nearest to from. A list
// with anything that is not a task is left as it is.
func (x directory) addrs(from topology.Place, list []string) []string {
	if from.Region == "" || len(list) < 2 {
		return list
	}
	backends := make([]topology.Backend, 0, len(list))
	for _, a := range list {
		host, _, err := net.SplitHostPort(strings.TrimPrefix(a, "http://"))
		p, ok := x.at[host]
		if err != nil || !ok {
			return list
		}
		backends = append(backends, topology.Backend{Addr: a, Place: p})
	}
	near := topology.Nearest(from, backends, topology.Share(backends))
	out := make([]string, len(near))
	for i, b := range near {
		out[i] = b.Addr
	}
	return out
}

// near is the directory for a node in the given place.
func (x directory) near(from topology.Place) *agentv1.Discovery {
	if from.Region == "" || x.d == nil {
		return x.d
	}
	d := proto.Clone(x.d).(*agentv1.Discovery)
	for _, s := range d.Services {
		for _, p := range s.Ports {
			near := x.addrs(from, p.Backends)
			if len(near) < len(p.Backends) {
				p.Backends, p.AllBackends = near, p.Backends
			}
		}
	}
	return d
}

// NearFrom keeps the task addresses nearest to a place, for a load balancer
// standing there.
func (m *Manager) NearFrom(from topology.Place, list []string) []string {
	m.mu.Lock()
	x := directory{at: m.at}
	m.mu.Unlock()
	return x.addrs(from, list)
}

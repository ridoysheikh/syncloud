package workload

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// NetworkHost runs a service's tasks on their node's own network: nothing
// translates or proxies the traffic, so the app is reached at the node's IP
// on whatever ports it opens. The service's ports say which of them the
// node's firewall lets in. Only one task per node can hold a port.
const NetworkHost = "host"

// MaxRange is the most ports one range may open.
const MaxRange = 20000

// hostReserved are ports every SynCloud node already uses.
var hostReserved = map[string]map[int]string{
	"tcp": {22: "SSH", 53: "DNS", 80: "the load balancer", 443: "the load balancer", 7443: "the agent gateway", 7444: "the agent gateway", 8082: "the load balancer"},
	"udp": {53: "DNS", 443: "the load balancer", 51820: "WireGuard"},
}

// last is the port's last number (itself when it is not a range).
func (p Port) last() int { return max(p.End, p.Container) }

// Range is the port as the firewall writes it: "3478" or "49160-49200".
func (p Port) Range() string {
	if p.End > p.Container {
		return strconv.Itoa(p.Container) + "-" + strconv.Itoa(p.End)
	}
	return strconv.Itoa(p.Container)
}

// PortsOverlap reports two specs asking for a node's same port.
func PortsOverlap(a, b []Port) bool {
	for _, x := range a {
		for _, y := range b {
			if x.Protocol == y.Protocol && x.Container <= y.last() && y.Container <= x.last() {
				return true
			}
		}
	}
	return false
}

func (s Spec) checkHostNetwork() error {
	switch s.Network {
	case "":
		for _, p := range s.Ports {
			if p.End != 0 {
				return fmt.Errorf("port %s: ranges need the host network (network: host)", p.Name)
			}
		}
		return nil
	case NetworkHost:
	default:
		return errors.New(`network must be empty or "host"`)
	}
	for i, p := range s.Ports {
		if p.Protocol == "http" {
			return fmt.Errorf("port %s: on the host network ports are tcp or udp; for HTTPS addresses and domains use the private network", p.Name)
		}
		if p.End != 0 && (p.End <= p.Container || p.End > 65535 || p.End-p.Container >= MaxRange) {
			return fmt.Errorf("port %s: a range ends above its start, at most %d ports", p.Name, MaxRange)
		}
		for n, who := range hostReserved[p.Protocol] {
			if n >= p.Container && n <= p.last() {
				return fmt.Errorf("port %s: %s %d is used by %s on every node", p.Name, p.Protocol, n, who)
			}
		}
		if PortsOverlap(s.Ports[:i], []Port{p}) {
			return fmt.Errorf("port %s overlaps another of the service's ports", p.Name)
		}
	}
	return nil
}

// portClaimed reports a load balancer port on a node inside one of ports.
func portClaimed(c store.PortClaim, ports []Port) bool {
	for _, p := range ports {
		if p.Protocol == c.Protocol && c.Port >= p.Container && c.Port <= p.last() {
			return true
		}
	}
	return false
}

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

// MaxRange is the most ports one range may open on the host network.
const MaxRange = 20000

// MaxPublished is the most ports a task on the private network may publish on
// its node: Docker runs a small proxy process for each.
const MaxPublished = 500

// hostReserved are ports every SynCloud node already uses.
var hostReserved = map[string]map[int]string{
	"tcp": {22: "SSH", 53: "DNS", 80: "the load balancer", 443: "the load balancer", 7443: "the agent gateway", 7444: "the agent gateway", 7445: "the controllers", 8082: "the load balancer"},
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

// onNode is the port as the node sees it: its numbers are the node's.
func (p Port) onNode() Port {
	if p.HostPort != 0 {
		if p.End != 0 {
			p.End += p.HostPort - p.Container
		}
		p.Container, p.HostPort = p.HostPort, 0
	}
	return p
}

// NodePorts are the ports reached on the node's own IP, numbered as they are
// there: every port on the host network, else those marked NodeIP.
func (s Spec) NodePorts() []Port {
	if s.Network == NetworkHost {
		return s.Ports
	}
	var out []Port
	for _, p := range s.Ports {
		if p.NodeIP {
			out = append(out, p.onNode())
		}
	}
	return out
}

// HostReserved names what every node already uses a port in lo–hi for ("" if
// nothing does).
func HostReserved(protocol string, lo, hi int) (port int, use string) {
	for n, who := range hostReserved[protocol] {
		if n >= lo && n <= hi && (port == 0 || n < port) {
			port, use = n, who
		}
	}
	return port, use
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
		published := 0
		for i, p := range s.Ports {
			if p.HostPort == p.Container {
				p.HostPort, s.Ports[i].HostPort = 0, 0
			}
			if !p.NodeIP {
				if p.HostPort != 0 {
					return fmt.Errorf("port %s: a different number on the server is for ports on the node's IP (nodeIP)", p.Name)
				}
				if p.End != 0 {
					return fmt.Errorf("port %s: ranges are for ports on the node's IP (nodeIP)", p.Name)
				}
				continue
			}
			if p.Protocol == "http" {
				return fmt.Errorf("port %s: on the node's IP ports are tcp or udp; http ports go through the load balancer", p.Name)
			}
			if p.HostPort < 0 || p.HostPort > 65535 || p.onNode().last() > 65535 {
				return fmt.Errorf("port %s: ports on the server are 1–65535", p.Name)
			}
			if p.End != 0 && (p.End <= p.Container || p.End > 65535) {
				return fmt.Errorf("port %s: a range ends above its start", p.Name)
			}
			if err := checkNodePort(Spec{Ports: s.Ports[:i]}.NodePorts(), p.onNode()); err != nil {
				return err
			}
			if published += p.last() - p.Container + 1; published > MaxPublished {
				return fmt.Errorf("port %s: at most %d ports can be published on the node's IP; for more use network: host", p.Name, MaxPublished)
			}
		}
		return nil
	case NetworkHost:
	default:
		return errors.New(`network must be empty or "host"`)
	}
	for i := range s.Ports {
		s.Ports[i].NodeIP = false
		if h := s.Ports[i].HostPort; h != 0 && h != s.Ports[i].Container {
			return fmt.Errorf("port %s: on the host network the app opens the server's ports itself; there is nothing to map", s.Ports[i].Name)
		}
		s.Ports[i].HostPort = 0
		p := s.Ports[i]
		if p.Protocol == "http" {
			return fmt.Errorf("port %s: on the host network ports are tcp or udp; for HTTPS addresses and domains use the private network", p.Name)
		}
		if err := checkNodePort(s.Ports[:i], p); err != nil {
			return err
		}
	}
	return nil
}

// checkNodePort validates a port opened on the node, beside those before it.
func checkNodePort(before []Port, p Port) error {
	if p.End != 0 && (p.End <= p.Container || p.End > 65535 || p.End-p.Container >= MaxRange) {
		return fmt.Errorf("port %s: a range ends above its start, at most %d ports", p.Name, MaxRange)
	}
	for n, who := range hostReserved[p.Protocol] {
		if n >= p.Container && n <= p.last() {
			return fmt.Errorf("port %s: %s %d is used by %s on every node", p.Name, p.Protocol, n, who)
		}
	}
	if PortsOverlap(before, []Port{p}) {
		return fmt.Errorf("port %s overlaps another of the service's ports", p.Name)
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

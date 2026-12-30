// Package addresses is what SynCloud knows of each node's public addresses
// (Phase 30c): those on its interfaces and the one the controller sees it
// from.
package addresses

import (
	"net/netip"
	"slices"
)

// Sources of an address.
const (
	SourceInterface = "interface"
	SourceSeen      = "seen"
)

// Address is one address of a node.
type Address struct {
	IP     string `json:"ip"`
	NodeID string `json:"nodeId"`
	Source string `json:"source"`
	Main   bool   `json:"main"` // the address used in DNS
}

// List merges a node's interface addresses with the one it is seen at, and
// marks the one DNS uses: the seen one, unless it is private and the node has
// a public address (the controller reaches it over a private network).
func List(nodeID string, iface []string, seen string) []Address {
	var out []Address
	for _, ip := range iface {
		out = append(out, Address{IP: ip, NodeID: nodeID, Source: SourceInterface})
	}
	if seen != "" && !slices.Contains(iface, seen) {
		out = append(out, Address{IP: seen, NodeID: nodeID, Source: SourceSeen})
	}
	main := seen
	if a, err := netip.ParseAddr(seen); seen == "" || err == nil && a.IsPrivate() {
		if len(iface) > 0 {
			main = iface[0]
		}
	}
	for i := range out {
		out[i].Main = out[i].IP == main
	}
	return out
}

// Main is the address used in DNS ("" when none is known).
func Main(list []Address) string {
	for _, a := range list {
		if a.Main {
			return a.IP
		}
	}
	return ""
}

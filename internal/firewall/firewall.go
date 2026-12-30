// Package firewall validates host firewall rules and renders the agent's
// nftables table (§8.3). The controller uses the same rendering to show the
// effective rules of any node.
package firewall

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Names the rendered table refers to (kept in sync with the agent).
const (
	Interface = "wg-syncloud"
	Bridge    = "syncloud0"
	// SourceCluster matches the addresses of all cluster nodes.
	SourceCluster = "cluster"
	// Counter names of the DHCP client rules.
	RuleDHCP   = "builtin:dhcp"
	RuleDHCPv6 = "builtin:dhcpv6"
)

var (
	portsRE = regexp.MustCompile(`^(\d{1,5})(-(\d{1,5}))?$`)
	idRE    = regexp.MustCompile(`^[a-z0-9_:.-]{1,64}$`)
)

// ValidateRule checks one rule. Everything in a rule ends up in nftables
// syntax, so only strictly parsed values are accepted.
func ValidateRule(protocol, ports string, sources []string) error {
	switch protocol {
	case "tcp", "udp":
	case "icmp", "any":
		if ports != "" {
			return fmt.Errorf("ports only apply to tcp and udp")
		}
	default:
		return fmt.Errorf("protocol must be tcp, udp, icmp or any")
	}
	if ports != "" {
		m := portsRE.FindStringSubmatch(ports)
		if m == nil {
			return fmt.Errorf("ports must be a number or a range like 8000-8100")
		}
		lo, _ := strconv.Atoi(m[1])
		hi := lo
		if m[3] != "" {
			hi, _ = strconv.Atoi(m[3])
		}
		if lo < 1 || hi > 65535 || lo > hi {
			return fmt.Errorf("ports must be between 1 and 65535")
		}
	}
	for _, s := range sources {
		if s == SourceCluster {
			continue
		}
		if _, err := parseSource(s); err != nil {
			return fmt.Errorf("source %q: use an IP, a CIDR or %q", s, SourceCluster)
		}
	}
	return nil
}

func parseSource(s string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

// hairpinMark marks connections a task makes to itself through a VIP; they
// are masqueraded so replies come back through the host (§8.6).
const hairpinMark = "0x4000"

var chainIDRE = regexp.MustCompile(`^[a-z0-9]{1,40}$`)

// Render returns the complete "inet syncloud" table for cfg. It replaces the
// table atomically when fed to `nft -f`. fw may differ from cfg.Firewall
// (after a rollback the agent renders the last confirmed firewall). svcs are
// the service VIPs to load-balance (§8.6).
func Render(cfg *agentv1.NetworkConfig, fw *agentv1.Firewall, svcs []*agentv1.VirtualService) (string, error) {
	return RenderWith(cfg, fw, svcs, nil)
}

// RenderWith also enforces security groups when sec is set (§8.3).
func RenderWith(cfg *agentv1.NetworkConfig, fw *agentv1.Firewall, svcs []*agentv1.VirtualService, sec *Security) (string, error) {
	var b strings.Builder
	internal := strings.Join([]string{cfg.GetMeshCidr(), cfg.GetContainerCidr(), cfg.GetServiceCidr()}, ", ")
	// "ip syncloud" was the table name before the host firewall existed.
	b.WriteString("table ip syncloud\ndelete table ip syncloud\ntable inet syncloud\ndelete table inet syncloud\n")
	b.WriteString("table inet syncloud {\n")

	var sets strings.Builder // guard sets, written after the input chain
	seal := ""
	if fw != nil {
		var v4, v6 []string
		for _, s := range fw.GetClusterSources() {
			if a, err := netip.ParseAddr(s); err == nil {
				if a.Is4() || a.Is4In6() {
					v4 = append(v4, a.Unmap().String())
				} else {
					v6 = append(v6, a.String())
				}
			}
		}
		fmt.Fprintf(&b, "\tset cluster4 {\n\t\ttype ipv4_addr\n%s\t}\n", elements(v4))
		fmt.Fprintf(&b, "\tset cluster6 {\n\t\ttype ipv6_addr\n%s\t}\n", elements(v6))
		b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter - 10; policy accept;\n")
		b.WriteString("\t\tct state established,related accept\n")
		b.WriteString("\t\tct state invalid drop\n")
		b.WriteString("\t\tiifname \"lo\" accept\n")
		fmt.Fprintf(&b, "\t\tiifname { \"%s\", \"%s\", \"docker0\" } accept comment \"mesh and local containers\"\n", Interface, Bridge)
		b.WriteString("\t\tiifname \"br-*\" accept comment \"other Docker networks\"\n")
		// Pings are answered, but at most 10 per second per source.
		b.WriteString("\t\ticmp type echo-request add @icmp_r4 { ip saddr limit rate over 10/second burst 20 packets } counter drop comment \"builtin:icmp-limit\"\n")
		b.WriteString("\t\ticmpv6 type echo-request add @icmp_r6 { ip6 saddr limit rate over 10/second burst 20 packets } counter drop comment \"builtin:icmp-limit\"\n")
		sets.WriteString("\tset icmp_r4 {\n\t\ttype ipv4_addr\n\t\tsize 65535\n\t\tflags dynamic,timeout\n\t\ttimeout 10s\n\t}\n")
		sets.WriteString("\tset icmp_r6 {\n\t\ttype ipv6_addr\n\t\tsize 65535\n\t\tflags dynamic,timeout\n\t\ttimeout 10s\n\t}\n")
		b.WriteString("\t\tip protocol icmp icmp type { echo-request, destination-unreachable, time-exceeded, parameter-problem } accept\n")
		b.WriteString("\t\tmeta l4proto ipv6-icmp accept comment \"neighbor discovery and path MTU\"\n")
		port := cfg.GetListenPort()
		fmt.Fprintf(&b, "\t\tudp dport %d ip saddr @cluster4 accept comment \"builtin:wireguard\"\n", port)
		fmt.Fprintf(&b, "\t\tudp dport %d ip6 saddr @cluster6 accept comment \"builtin:wireguard\"\n", port)
		// A DHCP offer or a rebind reply is a new flow to the client port, so
		// conntrack does not match it; without these a node cannot get or
		// renew its address.
		fmt.Fprintf(&b, "\t\tudp sport 67 udp dport 68 counter accept comment %q\n", RuleDHCP)
		fmt.Fprintf(&b, "\t\tip6 saddr fe80::/10 udp sport 547 udp dport 546 counter accept comment %q\n", RuleDHCPv6)
		// Limits come before the accept rules: a source over them is dropped
		// whatever rule would let it in.
		if err := renderGuards(&b, &sets, fw.GetGuards()); err != nil {
			return "", err
		}
		for _, r := range fw.GetRules() {
			lines, err := renderRule(r)
			if err != nil {
				return "", fmt.Errorf("rule %s: %w", r.GetId(), err)
			}
			for _, l := range lines {
				b.WriteString("\t\t" + l + "\n")
			}
		}
		fmt.Fprintf(&b, "\t\tmeta l4proto { tcp, udp } update @%s { ip saddr . meta l4proto . th dport }\n", SetHostDrops)
		fmt.Fprintf(&b, "\t\tmeta l4proto { tcp, udp } update @%s { ip6 saddr . meta l4proto . th dport }\n", SetHostDrops6)
		b.WriteString("\t\tcounter drop comment \"default deny\"\n\t}\n")
		writeDropSet(&b, SetHostDrops, "ipv4_addr . inet_proto . inet_service")
		writeDropSet(&b, SetHostDrops6, "ipv6_addr . inet_proto . inet_service")
		writeDropSet(&b, SetLimitDrops, "ipv4_addr . inet_proto . inet_service")
		writeDropSet(&b, SetLimitDrops6, "ipv6_addr . inet_proto . inet_service")
		b.WriteString(sets.String())
		if err := renderBlocks(&b, fw.GetBlocks()); err != nil {
			return "", err
		}
		if fw.GetSealForward() {
			// Nothing reaches the node's containers or routes through it from
			// a public interface except what SynCloud forwards itself.
			fmt.Fprintf(&b, "\tchain sealed {\n"+
				"\t\tmeta l4proto { tcp, udp } update @%s { ip saddr . meta l4proto . th dport }\n"+
				"\t\tmeta l4proto { tcp, udp } update @%s { ip6 saddr . meta l4proto . th dport }\n"+
				"\t\tcounter drop comment %q\n\t}\n", SetHostDrops, SetHostDrops6, RuleForwardSeal)
			seal = fmt.Sprintf("\t\tct state new iifname != { %s } iifname != \"br-*\" jump sealed\n", internalIfaces)
		}
	}
	secForward := ""
	if sec != nil && sec.Policy != nil {
		var err error
		if secForward, err = renderSecurity(&b, cfg, sec); err != nil {
			return "", err
		}
	}

	published, err := renderPublished(cfg, fw.GetRules())
	if err != nil {
		return "", err
	}

	if err := renderServices(&b, cfg.GetServiceCidr(), svcs); err != nil {
		return "", err
	}
	fmt.Fprintf(&b, `	chain forward {
		type filter hook forward priority filter - 10; policy accept;
%[10]s%[9]s		# Container IPs are only reachable from the mesh and the local bridge.
		ip daddr %[1]s iifname != { "%[2]s", "%[3]s" } ct state new drop
		# A VIP still addressed here has no running backend: fail fast.
		ip daddr %[6]s meta l4proto tcp reject with tcp reset
		ip daddr %[6]s reject
%[8]s	}
	chain postrouting {
		type nat hook postrouting priority srcnat + 10; policy accept;
		meta mark & %[7]s == %[7]s masquerade comment "VIP hairpin"
		# A service address called by the host itself (the proxy on a public
		# port) carries the server's public address, which the mesh would drop.
		ct original ip daddr %[6]s ip saddr != { %[11]s, %[1]s } oifname "%[2]s" masquerade comment "VIP from the host"
		# No NAT inside the private network; masquerade to the internet.
		ip saddr %[4]s ip daddr != { %[5]s } oifname != "%[3]s" masquerade
	}
}
`, cfg.GetContainerCidr(), Interface, Bridge, cfg.GetContainerSubnet(), internal, cfg.GetServiceCidr(), hairpinMark, secForward, seal, published, cfg.GetMeshCidr())
	return b.String(), nil
}

// nodeRulePrefix marks the rules of ports services open on a node's IP.
const nodeRulePrefix = "builtin:node-"

// renderPublished writes the forward rules of the ports tasks publish on
// their node's own IP. Docker DNATs those to the container, so the input
// chain never sees them: each is accepted here, from its allowed clients and
// from outside only (VIPs are not such a destination). A published port
// without a rule falls to the drops below.
func renderPublished(cfg *agentv1.NetworkConfig, rules []*agentv1.FirewallRule) (string, error) {
	var b strings.Builder
	for _, r := range rules {
		if !strings.HasPrefix(r.GetId(), nodeRulePrefix) {
			continue
		}
		if err := ValidateRule(r.GetProtocol(), r.GetPorts(), r.GetSources()); err != nil {
			return "", fmt.Errorf("rule %s: %w", r.GetId(), err)
		}
		proto := r.GetProtocol()
		if !idRE.MatchString(r.GetId()) || r.GetPorts() == "" || proto != "tcp" && proto != "udp" {
			return "", fmt.Errorf("rule %s: not a published port", r.GetId())
		}
		// Container traffic is IPv4 here; IPv6 clients reach Docker's proxy,
		// which the input chain filters.
		var sources []string
		var v4 []string
		cluster := false
		for _, s := range r.GetSources() {
			if s == SourceCluster {
				cluster = true
			} else if p, _ := parseSource(s); p.Addr().Is4() {
				v4 = append(v4, p.String())
			}
		}
		if cluster {
			sources = append(sources, "ip saddr @cluster4 ")
		}
		if len(v4) > 0 {
			sources = append(sources, "ip saddr { "+strings.Join(v4, ", ")+" } ")
		}
		if len(r.GetSources()) == 0 {
			sources = []string{""}
		}
		for _, src := range sources {
			fmt.Fprintf(&b, "\t\tip daddr %s iifname != { \"%s\", \"%s\" } iifname != \"br-*\" ct status dnat ct original ip daddr != %s %smeta l4proto %s ct original proto-dst %s counter accept comment %q\n",
				cfg.GetContainerCidr(), Interface, Bridge, cfg.GetServiceCidr(), src, proto, r.GetPorts(), r.GetId())
		}
	}
	return b.String(), nil
}

func elements(xs []string) string {
	if len(xs) == 0 {
		return ""
	}
	return "\t\telements = { " + strings.Join(xs, ", ") + " }\n"
}

// renderRule turns one rule into nftables rules (one per address family when
// sources mix IPv4 and IPv6).
func renderRule(r *agentv1.FirewallRule) ([]string, error) {
	if err := ValidateRule(r.GetProtocol(), r.GetPorts(), r.GetSources()); err != nil {
		return nil, err
	}
	if !idRE.MatchString(r.GetId()) {
		return nil, errors.New("invalid rule id")
	}
	var match string
	switch p := r.GetProtocol(); p {
	case "tcp", "udp":
		if r.GetPorts() != "" {
			match = p + " dport " + r.GetPorts()
		} else {
			match = "meta l4proto " + p
		}
	case "icmp":
		match = "meta l4proto { icmp, ipv6-icmp }"
	}
	suffix := fmt.Sprintf(" counter accept comment %q", r.GetId())
	join := func(parts ...string) string {
		var out []string
		for _, p := range parts {
			if p != "" {
				out = append(out, p)
			}
		}
		return strings.Join(out, " ") + suffix
	}
	if len(r.GetSources()) == 0 {
		return []string{join(match)}, nil
	}
	var v4, v6 []string
	var lines []string
	for _, s := range r.GetSources() {
		if s == SourceCluster {
			lines = append(lines, join("ip saddr @cluster4", match), join("ip6 saddr @cluster6", match))
			continue
		}
		p, _ := parseSource(s)
		if p.Addr().Is4() {
			v4 = append(v4, p.String())
		} else {
			v6 = append(v6, p.String())
		}
	}
	if len(v4) > 0 {
		lines = append(lines, join("ip saddr { "+strings.Join(v4, ", ")+" }", match))
	}
	if len(v6) > 0 {
		lines = append(lines, join("ip6 saddr { "+strings.Join(v6, ", ")+" }", match))
	}
	return lines, nil
}

// renderServices writes the VIP load balancer: DNAT to a random running
// backend, one chain per service port and per backend (as kube-proxy's
// nftables mode does).
func renderServices(b *strings.Builder, serviceCIDR string, svcs []*agentv1.VirtualService) error {
	if serviceCIDR == "" {
		return nil
	}
	var dispatch, chains strings.Builder
	for _, vs := range svcs {
		vip, err := netip.ParseAddr(vs.GetVip())
		if err != nil || !vip.Is4() || !chainIDRE.MatchString(vs.GetId()) {
			return fmt.Errorf("invalid virtual service %q", vs.GetId())
		}
		for _, p := range vs.GetPorts() {
			proto := p.GetProtocol()
			if (proto != "tcp" && proto != "udp") || p.GetPort() == 0 || p.GetPort() > 65535 {
				return fmt.Errorf("invalid port on service %s", vs.GetId())
			}
			if len(p.GetBackends()) == 0 {
				continue // falls through to the reject in forward
			}
			svcChain := fmt.Sprintf("s-%s-%s-%d", vs.GetId(), proto, p.GetPort())
			fmt.Fprintf(&dispatch, "\t\tip daddr %s %s dport %d goto %s\n", vip, proto, p.GetPort(), svcChain)
			var arms []string
			for i, be := range p.GetBackends() {
				ap, err := netip.ParseAddrPort(be)
				if err != nil || !ap.Addr().Is4() {
					return fmt.Errorf("invalid backend %q", be)
				}
				epChain := fmt.Sprintf("%s-%d", svcChain, i)
				arms = append(arms, fmt.Sprintf("%d : goto %s", i, epChain))
				fmt.Fprintf(&chains, "\tchain %s {\n\t\tip saddr %s meta mark set meta mark | %s\n\t\tmeta l4proto %s dnat ip to %s\n\t}\n",
					epChain, ap.Addr(), hairpinMark, proto, ap)
			}
			fmt.Fprintf(&chains, "\tchain %s {\n\t\tnumgen random mod %d vmap { %s }\n\t}\n", svcChain, len(arms), strings.Join(arms, ", "))
		}
	}
	fmt.Fprintf(b, "\tchain services {\n%s\t}\n%s", dispatch.String(), chains.String())
	fmt.Fprintf(b, "\tchain vip_prerouting {\n\t\ttype nat hook prerouting priority dstnat - 10; policy accept;\n\t\tip daddr %s jump services\n\t}\n", serviceCIDR)
	fmt.Fprintf(b, "\tchain vip_output {\n\t\ttype nat hook output priority dstnat - 10; policy accept;\n\t\tip daddr %s jump services\n\t}\n", serviceCIDR)
	return nil
}

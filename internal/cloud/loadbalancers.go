package cloud

// A provider's own load balancers (Phase 30c). A person picks one that
// exists; SynCloud keeps its server targets equal to the healthy load
// balancers and never creates or deletes one, because they cost money.

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
)

// LoadBalancer is one of a provider's load balancers.
type LoadBalancer struct {
	ID, Name string
	IPs      []netip.Addr // what names point at
	// Sources are the addresses it connects to its targets from, where
	// they are fixed. Only those may send the PROXY protocol.
	Sources []netip.Addr
	Servers []string // server targets, by the provider's server ID
	// ProxyProtocol: it sends the client's address that way. Forwards: it
	// sends it in X-Forwarded-For.
	ProxyProtocol, Forwards bool
	// Untrusted says why its PROXY protocol cannot be trusted by itself.
	Untrusted string
}

// BalancerProvider keeps the targets of a provider's load balancers.
type BalancerProvider interface {
	Balancers(ctx context.Context) ([]LoadBalancer, error)
	Servers(ctx context.Context) ([]CloudServer, error)
	// SyncTargets makes the server targets equal to servers, adding before
	// removing. Targets of other kinds are left alone.
	SyncTargets(ctx context.Context, id string, servers []string) error
}

// NewBalancers returns the load balancer client of a provider.
func NewBalancers(typ string, c Config) (BalancerProvider, error) {
	switch typ {
	case "hetzner", "digitalocean":
		p, err := New(typ, c)
		if err != nil {
			return nil, err
		}
		return p.(BalancerProvider), nil
	}
	return nil, fmt.Errorf("%s load balancers cannot be connected: only Hetzner and DigitalOcean ones", typ)
}

// changes are the targets to add and to remove.
func changes(have, want []string) (add, remove []string) {
	for _, s := range want {
		if !slices.Contains(have, s) {
			add = append(add, s)
		}
	}
	for _, s := range have {
		if !slices.Contains(want, s) {
			remove = append(remove, s)
		}
	}
	return add, remove
}

// ── Hetzner Cloud ───────────────────────────────────────────────────────────

type hetznerBalancer struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	PublicNet struct {
		IPv4 struct {
			IP string `json:"ip"`
		} `json:"ipv4"`
		IPv6 struct {
			IP string `json:"ip"`
		} `json:"ipv6"`
	} `json:"public_net"`
	PrivateNet []struct {
		IP string `json:"ip"`
	} `json:"private_net"`
	Targets []struct {
		Type   string `json:"type"`
		Server struct {
			ID int64 `json:"id"`
		} `json:"server"`
		UsePrivateIP bool `json:"use_private_ip"`
	} `json:"targets"`
	Services []struct {
		Protocol      string `json:"protocol"`
		ProxyProtocol bool   `json:"proxyprotocol"`
	} `json:"services"`
}

func (p *hetzner) balancers(ctx context.Context) ([]hetznerBalancer, error) {
	var out []hetznerBalancer
	for page := 1; ; {
		var got struct {
			Balancers []hetznerBalancer `json:"load_balancers"`
			Meta      hetznerPage       `json:"meta"`
		}
		if err := p.do(ctx, "GET", "/load_balancers?per_page=50&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		out = append(out, got.Balancers...)
		if got.Meta.Pagination.Next == nil {
			return out, nil
		}
		page = *got.Meta.Pagination.Next
	}
}

func (b hetznerBalancer) servers() (out []string) {
	for _, t := range b.Targets {
		if t.Type == "server" {
			out = append(out, strconv.FormatInt(t.Server.ID, 10))
		}
	}
	return out
}

func (p *hetzner) Balancers(ctx context.Context) ([]LoadBalancer, error) {
	list, err := p.balancers(ctx)
	if err != nil {
		return nil, err
	}
	var out []LoadBalancer
	for _, b := range list {
		l := LoadBalancer{ID: strconv.FormatInt(b.ID, 10), Name: b.Name, IPs: addrs(b.PublicNet.IPv4.IP, b.PublicNet.IPv6.IP), Servers: b.servers()}
		l.Sources = slices.Clone(l.IPs)
		for _, n := range b.PrivateNet {
			l.Sources = append(l.Sources, addrs(n.IP)...)
		}
		for _, s := range b.Services {
			l.ProxyProtocol = l.ProxyProtocol || s.ProxyProtocol
			l.Forwards = l.Forwards || s.Protocol == "http" || s.Protocol == "https"
		}
		out = append(out, l)
	}
	return out, nil
}

func (p *hetzner) SyncTargets(ctx context.Context, id string, servers []string) error {
	list, err := p.balancers(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(b hetznerBalancer) bool { return strconv.FormatInt(b.ID, 10) == id })
	if i < 0 {
		return fmt.Errorf("the provider no longer has this load balancer")
	}
	// New targets are reached the way the others are.
	private := false
	for _, t := range list[i].Targets {
		private = private || t.Type == "server" && t.UsePrivateIP
	}
	add, remove := changes(list[i].servers(), servers)
	target := func(action, server string) error {
		n, err := strconv.ParseInt(server, 10, 64)
		if err != nil {
			return fmt.Errorf("not a Hetzner server ID: %q", server)
		}
		body := map[string]any{"type": "server", "server": map[string]any{"id": n}}
		if action == "add_target" && private {
			body["use_private_ip"] = true
		}
		return p.action(ctx, "/load_balancers/"+url.PathEscape(id)+"/actions/"+action, body)
	}
	for _, s := range add {
		if err := target("add_target", s); err != nil {
			return fmt.Errorf("add server %s: %w", s, err)
		}
	}
	for _, s := range remove {
		if err := target("remove_target", s); err != nil {
			return fmt.Errorf("remove server %s: %w", s, err)
		}
	}
	return nil
}

// ── DigitalOcean ────────────────────────────────────────────────────────────

type doBalancer struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	IP            string `json:"ip"`
	IPv6          string `json:"ipv6"`
	DropletIDs    []int  `json:"droplet_ids"`
	Tag           string `json:"tag"`
	ProxyProtocol bool   `json:"enable_proxy_protocol"`
	VPC           string `json:"vpc_uuid"`
}

func (p *digitalOcean) balancers(ctx context.Context) ([]doBalancer, error) {
	var out []doBalancer
	for page := 1; ; page++ {
		var got struct {
			Balancers []doBalancer `json:"load_balancers"`
			Links     struct {
				Pages struct {
					Next string `json:"next"`
				} `json:"pages"`
			} `json:"links"`
		}
		if err := p.do(ctx, "GET", "/load_balancers?per_page=200&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		out = append(out, got.Balancers...)
		if got.Links.Pages.Next == "" {
			return out, nil
		}
	}
}

func dropletIDs(list []int) (out []string) {
	for _, id := range list {
		out = append(out, strconv.Itoa(id))
	}
	return out
}

func (p *digitalOcean) Balancers(ctx context.Context) ([]LoadBalancer, error) {
	list, err := p.balancers(ctx)
	if err != nil {
		return nil, err
	}
	var out []LoadBalancer
	for _, b := range list {
		l := LoadBalancer{ID: b.ID, Name: b.Name, IPs: addrs(b.IP, b.IPv6), Servers: dropletIDs(b.DropletIDs), ProxyProtocol: b.ProxyProtocol}
		if b.ProxyProtocol {
			network := "its VPC"
			var got struct {
				VPC struct {
					Range string `json:"ip_range"`
				} `json:"vpc"`
			}
			if b.VPC != "" && p.do(ctx, "GET", "/vpcs/"+url.PathEscape(b.VPC), nil, &got) == nil && got.VPC.Range != "" {
				network = "the VPC range " + got.VPC.Range
			}
			l.Untrusted = "DigitalOcean connects from changing addresses, so SynCloud cannot trust this load balancer alone: trust " +
				network + " under Network → Traefik (with PROXY protocol), or turn PROXY protocol off at DigitalOcean"
		}
		out = append(out, l)
	}
	return out, nil
}

func (p *digitalOcean) SyncTargets(ctx context.Context, id string, servers []string) error {
	list, err := p.balancers(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(list, func(b doBalancer) bool { return b.ID == id })
	if i < 0 {
		return fmt.Errorf("the provider no longer has this load balancer")
	}
	if list[i].Tag != "" {
		return fmt.Errorf("this load balancer picks its droplets by the tag %q: change it to a list of droplets", list[i].Tag)
	}
	add, remove := changes(dropletIDs(list[i].DropletIDs), servers)
	targets := func(method string, servers []string) error {
		if len(servers) == 0 {
			return nil
		}
		var ids []int
		for _, s := range servers {
			n, err := strconv.Atoi(s)
			if err != nil {
				return fmt.Errorf("not a droplet ID: %q", s)
			}
			ids = append(ids, n)
		}
		return p.do(ctx, method, "/load_balancers/"+url.PathEscape(id)+"/droplets", map[string]any{"droplet_ids": ids}, nil)
	}
	if err := targets("POST", add); err != nil {
		return fmt.Errorf("add droplets: %w", err)
	}
	if err := targets("DELETE", remove); err != nil {
		return fmt.Errorf("remove droplets: %w", err)
	}
	return nil
}

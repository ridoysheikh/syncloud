package cloud

// Floating IPs (Phase 30c): addresses a provider can move from one server to
// another. SynCloud moves only the ones a person linked to a load balancer.

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// MovableAddress is one address the provider can move.
type MovableAddress struct {
	ID       string     `json:"id"`
	IP       netip.Addr `json:"ip"`
	Name     string     `json:"name,omitempty"`
	ServerID string     `json:"serverId"` // who holds it ("" = nobody)
	Scope    string     `json:"scope"`    // where it can move: servers of the same scope
	// Configure means the server has to set the address on its interface;
	// providers that translate it on their network do not need that.
	Configure bool `json:"configure"`
}

// CloudServer is a server that could hold an address.
type CloudServer struct {
	ID    string       `json:"id"`
	Name  string       `json:"name"`
	Scope string       `json:"scope"`
	IPs   []netip.Addr `json:"ips"` // its own public addresses
}

// AddressProvider moves addresses between a provider's servers.
type AddressProvider interface {
	Addresses(ctx context.Context) ([]MovableAddress, error)
	Servers(ctx context.Context) ([]CloudServer, error)
	// Move gives the address to the server, taking it from whoever has it.
	Move(ctx context.Context, addressID, serverID string) error
}

// NewAddresses returns the floating IP client of a provider.
func NewAddresses(typ string, c Config) (AddressProvider, error) {
	switch typ {
	case "hetzner", "digitalocean", "webhook":
		p, err := New(typ, c)
		if err != nil {
			return nil, err
		}
		return p.(AddressProvider), nil
	case "aws":
		return newAWS(c), nil
	case "contabo":
		return newContabo(c), nil
	}
	return nil, fmt.Errorf("unknown provider type %q", typ)
}

// pollEvery is the wait between looks at a running action.
var pollEvery = 500 * time.Millisecond

// poll looks until done says so, the action fails or ctx ends.
func poll(ctx context.Context, look func() (done bool, err error)) error {
	for i := 0; i < 60; i++ {
		done, err := look()
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
	return errors.New("the provider did not finish the change in time")
}

func addrs(ips ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ips {
		if ip, err := netip.ParseAddr(s); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

// address reads an address, or the first one of a network (Hetzner's IPv6
// floating IPs are a /64).
func address(s string) netip.Addr {
	if p, err := netip.ParsePrefix(s); err == nil {
		if p.Bits() == p.Addr().BitLen() {
			return p.Addr()
		}
		return p.Masked().Addr().Next()
	}
	a, _ := netip.ParseAddr(s)
	return a
}

// ── Hetzner Cloud ───────────────────────────────────────────────────────────

type hetznerLocation struct {
	NetworkZone string `json:"network_zone"`
}

type hetznerPage struct {
	Pagination struct {
		Next *int `json:"next_page"`
	} `json:"pagination"`
}

func (p *hetzner) Servers(ctx context.Context) ([]CloudServer, error) {
	var out []CloudServer
	for page := 1; ; {
		var got struct {
			Servers []struct {
				hetznerServer
				Location   hetznerLocation `json:"location"`
				Datacenter struct {
					Location hetznerLocation `json:"location"`
				} `json:"datacenter"`
			} `json:"servers"`
			Meta hetznerPage `json:"meta"`
		}
		if err := p.do(ctx, "GET", "/servers?per_page=50&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, s := range got.Servers {
			zone := s.Location.NetworkZone
			if zone == "" {
				zone = s.Datacenter.Location.NetworkZone
			}
			out = append(out, CloudServer{ID: strconv.FormatInt(s.ID, 10), Name: s.Name, Scope: zone, IPs: addrs(s.PublicNet.IPv4.IP)})
		}
		if got.Meta.Pagination.Next == nil {
			return out, nil
		}
		page = *got.Meta.Pagination.Next
	}
}

func (p *hetzner) Addresses(ctx context.Context) ([]MovableAddress, error) {
	var out []MovableAddress
	for page := 1; ; {
		var got struct {
			IPs []struct {
				ID     int64           `json:"id"`
				Name   string          `json:"name"`
				IP     string          `json:"ip"`
				Server *int64          `json:"server"`
				Home   hetznerLocation `json:"home_location"`
			} `json:"floating_ips"`
			Meta hetznerPage `json:"meta"`
		}
		if err := p.do(ctx, "GET", "/floating_ips?per_page=50&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, f := range got.IPs {
			a := MovableAddress{ID: strconv.FormatInt(f.ID, 10), IP: address(f.IP), Name: f.Name, Scope: f.Home.NetworkZone, Configure: true}
			if f.Server != nil {
				a.ServerID = strconv.FormatInt(*f.Server, 10)
			}
			out = append(out, a)
		}
		if got.Meta.Pagination.Next == nil {
			return out, nil
		}
		page = *got.Meta.Pagination.Next
	}
}

func (p *hetzner) Move(ctx context.Context, id, serverID string) error {
	server, err := strconv.ParseInt(serverID, 10, 64)
	if err != nil {
		return fmt.Errorf("not a Hetzner server ID: %q", serverID)
	}
	return p.action(ctx, "/floating_ips/"+url.PathEscape(id)+"/actions/assign", map[string]any{"server": server})
}

// action starts an action and waits until it has finished.
func (p *hetzner) action(ctx context.Context, path string, body any) error {
	type action struct {
		Action struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"action"`
	}
	var a action
	if err := p.do(ctx, "POST", path, body, &a); err != nil {
		return err
	}
	return poll(ctx, func() (bool, error) {
		if a.Action.Status == "running" {
			if err := p.do(ctx, "GET", "/actions/"+strconv.FormatInt(a.Action.ID, 10), nil, &a); err != nil {
				return false, err
			}
		}
		if a.Action.Status == "error" {
			msg := "the provider refused the change"
			if a.Action.Error != nil {
				msg = a.Action.Error.Message
			}
			return false, errors.New(msg)
		}
		return a.Action.Status != "running", nil
	})
}

// ── DigitalOcean ────────────────────────────────────────────────────────────

type doLinks struct {
	Pages struct {
		Next string `json:"next"`
	} `json:"pages"`
}

// next is the number of the following page, 0 at the end. Only the number is
// used: the token never goes to an address from an answer.
func (l doLinks) next() int {
	u, err := url.Parse(l.Pages.Next)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(u.Query().Get("page"))
	return n
}

func (p *digitalOcean) Servers(ctx context.Context) ([]CloudServer, error) {
	var out []CloudServer
	for page := 1; page > 0; {
		var got struct {
			Droplets []struct {
				doDroplet
				Region struct {
					Slug string `json:"slug"`
				} `json:"region"`
			} `json:"droplets"`
			Links doLinks `json:"links"`
		}
		if err := p.do(ctx, "GET", "/droplets?per_page=200&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, d := range got.Droplets {
			out = append(out, CloudServer{ID: strconv.FormatInt(d.ID, 10), Name: d.Name, Scope: d.Region.Slug, IPs: addrs(d.server().IP)})
		}
		page = got.Links.next()
	}
	return out, nil
}

func (p *digitalOcean) Addresses(ctx context.Context) ([]MovableAddress, error) {
	var out []MovableAddress
	for page := 1; page > 0; {
		var got struct {
			IPs []struct {
				IP     string `json:"ip"`
				Region struct {
					Slug string `json:"slug"`
				} `json:"region"`
				Droplet *struct {
					ID int64 `json:"id"`
				} `json:"droplet"`
			} `json:"reserved_ips"`
			Links doLinks `json:"links"`
		}
		if err := p.do(ctx, "GET", "/reserved_ips?per_page=200&page="+strconv.Itoa(page), nil, &got); err != nil {
			return nil, err
		}
		for _, f := range got.IPs {
			// DigitalOcean translates the address on its network.
			a := MovableAddress{ID: f.IP, IP: address(f.IP), Scope: f.Region.Slug}
			if f.Droplet != nil {
				a.ServerID = strconv.FormatInt(f.Droplet.ID, 10)
			}
			out = append(out, a)
		}
		page = got.Links.next()
	}
	return out, nil
}

func (p *digitalOcean) Move(ctx context.Context, id, serverID string) error {
	droplet, err := strconv.ParseInt(serverID, 10, 64)
	if err != nil {
		return fmt.Errorf("not a droplet ID: %q", serverID)
	}
	var a struct {
		Action struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"action"`
	}
	path := "/reserved_ips/" + url.PathEscape(id) + "/actions"
	if err := p.do(ctx, "POST", path, map[string]any{"type": "assign", "droplet_id": droplet}, &a); err != nil {
		return err
	}
	return poll(ctx, func() (bool, error) {
		if a.Action.Status == "in-progress" {
			if err := p.do(ctx, "GET", path+"/"+strconv.FormatInt(a.Action.ID, 10), nil, &a); err != nil {
				return false, err
			}
		}
		if a.Action.Status == "errored" {
			return false, errors.New("the move failed at DigitalOcean")
		}
		return a.Action.Status != "in-progress", nil
	})
}

// ── webhook ─────────────────────────────────────────────────────────────────

// The floating IP calls of a webhook:
//
//	POST {"action":"addresses"}                       -> [MovableAddress]
//	POST {"action":"servers"}                         -> [CloudServer]
//	POST {"action":"move", "id":"…", "serverId":"…"}  -> 2xx

func (p *webhook) Addresses(ctx context.Context) ([]MovableAddress, error) {
	var out []MovableAddress
	return out, p.do(ctx, "POST", "", map[string]any{"action": "addresses"}, &out)
}

func (p *webhook) Servers(ctx context.Context) ([]CloudServer, error) {
	var out []CloudServer
	return out, p.do(ctx, "POST", "", map[string]any{"action": "servers"}, &out)
}

func (p *webhook) Move(ctx context.Context, id, serverID string) error {
	if strings.TrimSpace(serverID) == "" {
		return errors.New("no server")
	}
	return p.do(ctx, "POST", "", map[string]any{"action": "move", "id": id, "serverId": serverID}, nil)
}

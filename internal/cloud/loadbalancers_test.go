package cloud

// Provider load balancers, against a fake of each API (Phase 30c).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func ips(list ...string) (out []netip.Addr) {
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// only returns the one balancer a fake has.
func only(t *testing.T, p BalancerProvider) LoadBalancer {
	t.Helper()
	list, err := p.Balancers(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("balancers: %+v %v", list, err)
	}
	return list[0]
}

func TestHetznerLoadBalancer(t *testing.T) {
	targets := []int{101}
	var calls []string
	f := &fakeHolder{}
	url := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == "GET" && r.URL.Path == "/load_balancers":
			var ts []any
			for _, id := range targets {
				ts = append(ts, map[string]any{"type": "server", "server": map[string]any{"id": id}, "use_private_ip": true})
			}
			// A target SynCloud does not manage.
			ts = append(ts, map[string]any{"type": "ip", "ip": map[string]any{"ip": "198.51.100.99"}})
			reply(w, map[string]any{"load_balancers": []any{map[string]any{
				"id": 7, "name": "front", "targets": ts,
				"public_net":  map[string]any{"ipv4": map[string]any{"ip": "192.0.2.50"}, "ipv6": map[string]any{"ip": "2001:db8::50"}},
				"private_net": []any{map[string]any{"ip": "10.0.0.9"}},
				"services":    []any{map[string]any{"protocol": "tcp", "listen_port": 443, "proxyprotocol": true}},
			}}, "meta": map[string]any{"pagination": map[string]any{}}})
		case strings.HasPrefix(r.URL.Path, "/load_balancers/7/actions/"):
			var in struct {
				Type       string
				Server     struct{ ID int }
				UsePrivate *bool `json:"use_private_ip"`
			}
			_ = json.Unmarshal(body, &in)
			verb := strings.TrimPrefix(r.URL.Path, "/load_balancers/7/actions/")
			call := verb + " " + in.Type + " " + strconv.Itoa(in.Server.ID)
			if in.UsePrivate != nil && *in.UsePrivate {
				call += " private"
			}
			calls = append(calls, call)
			if verb == "add_target" {
				targets = append(targets, in.Server.ID)
			} else {
				targets = slices.DeleteFunc(targets, func(x int) bool { return x == in.Server.ID })
			}
			reply(w, map[string]any{"action": map[string]any{"id": 1, "status": "success"}})
		default:
			w.WriteHeader(404)
		}
	})
	p, err := NewBalancers("hetzner", Config{Token: "t", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	lb := only(t, p)
	if lb.ID != "7" || lb.Name != "front" || !slices.Equal(lb.IPs, ips("192.0.2.50", "2001:db8::50")) ||
		!slices.Equal(lb.Sources, ips("192.0.2.50", "2001:db8::50", "10.0.0.9")) || !slices.Equal(lb.Servers, []string{"101"}) ||
		!lb.ProxyProtocol || lb.Forwards || lb.Untrusted != "" {
		t.Fatalf("balancer: %+v", lb)
	}
	// Added before removed, so it is never empty; private like the others.
	if err := p.SyncTargets(context.Background(), "7", []string{"102"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"add_target server 102 private", "remove_target server 101"}) {
		t.Errorf("calls: %q", calls)
	}
	calls = nil
	if err := p.SyncTargets(context.Background(), "7", []string{"102"}); err != nil || len(calls) != 0 {
		t.Errorf("unchanged targets: %q %v", calls, err)
	}
}

func TestDigitalOceanLoadBalancer(t *testing.T) {
	droplets, tag := []int{101}, ""
	var calls []string
	f := &fakeHolder{}
	url := f.serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == "GET" && r.URL.Path == "/load_balancers":
			reply(w, map[string]any{"load_balancers": []any{map[string]any{
				"id": "lb-1", "name": "front", "ip": "192.0.2.60", "droplet_ids": droplets, "tag": tag,
				"enable_proxy_protocol": true, "vpc_uuid": "v1",
				"forwarding_rules": []any{map[string]any{"entry_protocol": "https"}},
			}}, "links": map[string]any{}})
		case r.Method == "GET" && r.URL.Path == "/vpcs/v1":
			reply(w, map[string]any{"vpc": map[string]any{"ip_range": "10.10.0.0/20"}})
		case r.URL.Path == "/load_balancers/lb-1/droplets":
			var in struct {
				IDs []int `json:"droplet_ids"`
			}
			_ = json.Unmarshal(body, &in)
			calls = append(calls, r.Method+" "+strconv.Itoa(in.IDs[0]))
			if r.Method == "POST" {
				droplets = append(droplets, in.IDs...)
			} else {
				droplets = slices.DeleteFunc(droplets, func(x int) bool { return slices.Contains(in.IDs, x) })
			}
			w.WriteHeader(204)
		default:
			w.WriteHeader(404)
		}
	})
	p, err := NewBalancers("digitalocean", Config{Token: "t", URL: url})
	if err != nil {
		t.Fatal(err)
	}
	lb := only(t, p)
	// Its backend addresses change, so none can be trusted by name.
	if lb.ID != "lb-1" || !slices.Equal(lb.IPs, ips("192.0.2.60")) || len(lb.Sources) != 0 || !lb.ProxyProtocol ||
		!strings.Contains(lb.Untrusted, "10.10.0.0/20") || !slices.Equal(lb.Servers, []string{"101"}) {
		t.Fatalf("balancer: %+v", lb)
	}
	if err := p.SyncTargets(context.Background(), "lb-1", []string{"102"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(calls, []string{"POST 102", "DELETE 101"}) {
		t.Errorf("calls: %q", calls)
	}
	tag = "web"
	if err := p.SyncTargets(context.Background(), "lb-1", []string{"101"}); err == nil || !strings.Contains(err.Error(), "tag") {
		t.Errorf("a balancer that picks by tag: %v", err)
	}
}

func TestOnlyTwoProvidersHaveLoadBalancers(t *testing.T) {
	for _, typ := range []string{"aws", "contabo", "webhook"} {
		if _, err := NewBalancers(typ, Config{}); err == nil {
			t.Errorf("%s: no error", typ)
		}
	}
}

package api

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/globaldns"
)

func TestGlobalDNS(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, func(o *Options) {
		m := globaldns.New(o.Store, slog.New(slog.NewTextHandler(io.Discard, nil)))
		m.Nodes = func(context.Context) []globaldns.Node {
			return []globaldns.Node{
				{ID: "n1", Name: "lb1", Region: "eu", IP: netip.MustParseAddr("192.0.2.1"), LoadBalancer: true},
				{ID: "n2", Name: "lb2", Region: "eu", IP: netip.MustParseAddr("192.0.2.2"), LoadBalancer: true},
				{ID: "n3", Name: "lb3", Region: "asia", IP: netip.MustParseAddr("192.0.2.3"), LoadBalancer: true},
				{ID: "n4", Name: "w1", Region: "us", IP: netip.MustParseAddr("192.0.2.4")},
			}
		}
		m.Pools = func(context.Context) []globaldns.Pool { return []globaldns.Pool{{Name: ""}, {Name: "shop"}} }
		o.GlobalDNS = m
	})
	_ = ctx
	e.setupRoot(t)
	do := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		resp, out := e.do(t, method, path, body, nil)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, resp.StatusCode, out, want)
		}
		return out
	}
	names := func(v any, key string) (out []string) {
		for _, x := range v.([]any) {
			out = append(out, x.(map[string]any)[key].(string))
		}
		return out
	}

	got := do("GET", "/api/v1/global-dns", nil, 200)
	if got["zone"] != "" || !slices.Equal(got["suggested"].([]any), []any{"lb1", "lb3"}) {
		t.Fatalf("off: one suggestion per region: %v", got)
	}
	do("PUT", "/api/v1/global-dns", map[string]any{"zone": "example.com", "nameServers": []string{"lb1"}}, 400)

	provider := do("POST", "/api/v1/dns/providers", map[string]string{"name": "cf", "token": "secret-token"}, 201)
	do("POST", "/api/v1/domains", map[string]any{"name": "example.com", "provider": provider["id"]}, 201)

	got = do("PUT", "/api/v1/global-dns", map[string]any{"zone": "lb.example.com", "nameServers": []string{"lb1", "lb3"}, "createRecords": true}, 200)
	if got["challengeZone"] != "acme.lb.example.com" || got["provider"] != true || len(got["recordErrors"].([]any)) != 0 {
		t.Fatalf("on: %v", got)
	}
	if want := []string{"shop.lb.example.com"}; !slices.Equal(names(got["projects"], "name"), want) {
		t.Fatalf("projects: %v", got["projects"])
	}
	if len(got["records"].([]any)) != 4 || len(got["nameServers"].([]any)) != 2 {
		t.Fatalf("records: %v", got["records"])
	}
	made := do("GET", "/api/v1/domains/example.com/records", nil, 200)
	have := names(made["items"], "content")
	for _, want := range []string{"192.0.2.1", "192.0.2.3", "lb-ns1.example.com", "lb-ns2.example.com"} {
		if !slices.Contains(have, want) {
			t.Fatalf("record %s was not created: %v", want, have)
		}
	}
	// Asked again, the records that exist are not an error.
	got = do("PUT", "/api/v1/global-dns", map[string]any{"zone": "lb.example.com", "nameServers": []string{"lb1", "lb3"}, "createRecords": true}, 200)
	if len(got["recordErrors"].([]any)) != 0 {
		t.Fatalf("again: %v", got["recordErrors"])
	}

	do("DELETE", "/api/v1/global-dns", nil, 204)
	if got := do("GET", "/api/v1/global-dns", nil, 200); got["zone"] != "" {
		t.Fatalf("after turning it off: %v", got)
	}
}

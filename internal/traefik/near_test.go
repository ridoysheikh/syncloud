package traefik

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// An edge's Traefik gets the copies nearest to it, over HTTP and TCP alike.
func TestEdgeUsesItsRegion(t *testing.T) {
	p := &Provider{ControllerURL: "http://127.0.0.1:7070", BaseDomain: func() string { return "" }}
	p.ServiceRoutes = func() []ServiceRoute {
		return []ServiceRoute{{Name: "svc-1-http", Host: "web.example.com", Servers: []string{"http://10.91.1.2:8080", "http://10.91.2.2:8080"}}}
	}
	p.EdgePool = func(string) bool { return true }
	p.Near = func(node string, addrs []string) []string {
		if node != "edge-us" {
			return addrs
		}
		return slices.DeleteFunc(slices.Clone(addrs), func(a string) bool { return a == "http://10.91.1.2:8080" })
	}
	urls := func(node string) (out []string) {
		lb := p.EdgeConfig(node)["http"].(map[string]any)["services"].(map[string]any)["svc-1-http"].(map[string]any)["loadBalancer"].(map[string]any)
		for _, s := range lb["servers"].([]any) {
			out = append(out, s.(map[string]any)["url"].(string))
		}
		return out
	}
	if got := urls("edge-us"); !slices.Equal(got, []string{"http://10.91.2.2:8080"}) {
		t.Errorf("edge in us: %v", got)
	}
	if got := urls("edge-eu"); len(got) != 2 {
		t.Errorf("edge in eu: %v", got)
	}
	// The answer says it was narrowed, so the node can keep the full one for
	// when the controller is away. The controller's own Traefik has no such
	// copy and keeps every server.
	get := func(query string) (string, string) {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("GET", "/internal/traefik/config"+query, nil))
		return rec.Header().Get(NarrowedHeader), rec.Body.String()
	}
	for _, c := range []struct {
		query, narrowed string
		near            bool
	}{{"?edge=edge-us", "1", true}, {"?edge=edge-us&full=1", "", false}, {"?edge=edge-eu", "", false}, {"", "", false}} {
		h, body := get(c.query)
		if h != c.narrowed || strings.Contains(body, "10.91.1.2") == c.near {
			t.Errorf("%q: narrowed %q, %s", c.query, h, body)
		}
	}
	// Sticky sessions keep the full list: a visitor would change task when
	// the list widens.
	out := map[string]any{"http": map[string]any{"services": map[string]any{"s": map[string]any{"loadBalancer": map[string]any{
		"sticky": map[string]any{"cookie": map[string]any{}}, "servers": []any{map[string]any{"url": "http://10.91.1.2:8080"}, map[string]any{"url": "http://10.91.2.2:8080"}}}}}}}
	p.nearest(out, "edge-us")
	if n := len(out["http"].(map[string]any)["services"].(map[string]any)["s"].(map[string]any)["loadBalancer"].(map[string]any)["servers"].([]any)); n != 2 {
		t.Errorf("sticky service: %d servers", n)
	}
}

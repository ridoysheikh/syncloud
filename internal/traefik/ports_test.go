package traefik

import "testing"

func TestSplitPorts(t *testing.T) {
	cfg := func() map[string]any {
		return map[string]any{
			"http": map[string]any{},
			"tcp": map[string]any{
				"routers": map[string]any{
					"agent": map[string]any{"entryPoints": []any{"websecure"}, "service": "agent"},
					"pub":   map[string]any{"entryPoints": []any{"tcp-20000"}, "service": "pub"},
				},
				"services": map[string]any{"agent": map[string]any{}, "pub": map[string]any{}},
			},
		}
	}
	main := splitPorts(cfg(), false)["tcp"].(map[string]any)
	if r := main["routers"].(map[string]any); len(r) != 1 || r["agent"] == nil {
		t.Fatalf("main routers: %v", r)
	}
	ports := splitPorts(cfg(), true)
	if ports["http"] != nil {
		t.Fatal("the port proxy got HTTP routes")
	}
	if r := ports["tcp"].(map[string]any)["routers"].(map[string]any); len(r) != 1 || r["pub"] == nil {
		t.Fatalf("port routers: %v", r)
	}
}

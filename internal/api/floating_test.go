package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodepool"
	"github.com/ridoysheikh/syncloud/internal/secrets"
)

func TestFloatingIPs(t *testing.T) {
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Action string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Action == "addresses" {
			io.WriteString(w, `[{"id":"7","ip":"192.0.2.10","name":"vip","serverId":"a","scope":"eu","configure":true}]`)
			return
		}
		io.WriteString(w, `[]`)
	}))
	defer cloudSrv.Close()
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(o *Options) {
		o.Pools = nodepool.New(o.Store, box, nil, nil, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
	e.setupRoot(t)
	do := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		resp, out := e.do(t, method, path, body, nil)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, resp.StatusCode, out, want)
		}
		return out
	}

	p := do("POST", "/api/v1/cloud-providers", map[string]any{"name": "hook", "type": "webhook", "config": map[string]string{"url": cloudSrv.URL}}, 201)
	id := p["id"].(string)
	// An account that only moves floating IPs cannot back a pool.
	do("POST", "/api/v1/cloud-providers", map[string]any{"name": "aws", "type": "aws", "config": map[string]string{"accessKeyId": "AKIAEXAMPLEEXAMPLE00", "secretKey": "secretsecretsecretsecret", "region": "eu-central-1"}}, 201)
	out := do("POST", "/api/v1/node-pools", map[string]any{"name": "w", "provider": "aws", "spec": map[string]any{"type": "t3.small", "image": "ami-1", "region": "eu-central-1", "nodeCpu": 2, "nodeMemoryMiB": 2048}, "min": 1, "max": 1}, 400)
	if msg := out["error"].(map[string]any)["message"].(string); msg != "aws only moves floating IPs: it cannot back a node pool" {
		t.Errorf("pool on aws: %q", msg)
	}

	list := do("GET", "/api/v1/cloud-providers/"+id+"/addresses", nil, 200)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["ip"] != "192.0.2.10" || list[0].(map[string]any)["linked"] != false {
		t.Fatalf("addresses: %v", list)
	}
	do("POST", "/api/v1/floating-ips", map[string]any{"provider": "hook", "address": "nope"}, 400)
	do("POST", "/api/v1/floating-ips", map[string]any{"provider": "nope", "address": "7"}, 400)
	do("POST", "/api/v1/floating-ips", map[string]any{"provider": "hook", "address": "7", "project": "nope"}, 400)
	made := do("POST", "/api/v1/floating-ips", map[string]any{"provider": "hook", "address": "192.0.2.10"}, 201)
	if made["ip"] != "192.0.2.10" || made["provider"] != "hook" || made["configure"] != true || made["project"] != "" {
		t.Fatalf("linked: %v", made)
	}
	do("POST", "/api/v1/floating-ips", map[string]any{"provider": "hook", "address": "7"}, 409)
	items := do("GET", "/api/v1/floating-ips", nil, 200)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list: %v", items)
	}
	if got := do("GET", "/api/v1/cloud-providers/"+id+"/addresses", nil, 200)["items"].([]any)[0].(map[string]any)["linked"]; got != true {
		t.Errorf("linked: %v", got)
	}
	do("DELETE", "/api/v1/cloud-providers/"+id, nil, 409)
	do("DELETE", "/api/v1/floating-ips/"+made["id"].(string), nil, 204)
	do("DELETE", "/api/v1/floating-ips/"+made["id"].(string), nil, 404)
	do("DELETE", "/api/v1/cloud-providers/"+id, nil, 204)
}

func TestProviderBalancers(t *testing.T) {
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"load_balancers":[{"id":"lb-1","name":"front","ip":"192.0.2.60","droplet_ids":[1],"enable_proxy_protocol":false}],"links":{}}`)
	}))
	defer cloudSrv.Close()
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, func(o *Options) {
		o.Pools = nodepool.New(o.Store, box, nil, nil, events.NewBus(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	})
	e.setupRoot(t)
	do := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		resp, out := e.do(t, method, path, body, nil)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, resp.StatusCode, out, want)
		}
		return out
	}
	id := do("POST", "/api/v1/cloud-providers", map[string]any{"name": "do", "type": "digitalocean",
		"config": map[string]string{"token": "0123456789abcdef", "url": cloudSrv.URL}}, 201)["id"].(string)
	do("POST", "/api/v1/cloud-providers", map[string]any{"name": "hook", "type": "webhook", "config": map[string]string{"url": cloudSrv.URL}}, 201)

	list := do("GET", "/api/v1/cloud-providers/do/load-balancers", nil, 200)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["name"] != "front" || list[0].(map[string]any)["linked"] != false {
		t.Fatalf("balancers: %v", list)
	}
	do("GET", "/api/v1/cloud-providers/hook/load-balancers", nil, 400)
	do("POST", "/api/v1/provider-balancers", map[string]any{"provider": "do", "balancer": "nope"}, 400)
	do("POST", "/api/v1/provider-balancers", map[string]any{"provider": "do", "balancer": "front", "project": "nope"}, 400)
	made := do("POST", "/api/v1/provider-balancers", map[string]any{"provider": "do", "balancer": "front"}, 201)
	if made["name"] != "front" || made["provider"] != "do" || made["balancerId"] != "lb-1" {
		t.Fatalf("linked: %v", made)
	}
	do("POST", "/api/v1/provider-balancers", map[string]any{"provider": "do", "balancer": "lb-1"}, 409)
	if items := do("GET", "/api/v1/provider-balancers", nil, 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("list: %v", items)
	}
	do("DELETE", "/api/v1/cloud-providers/"+id, nil, 409)
	do("DELETE", "/api/v1/provider-balancers/"+made["id"].(string), nil, 204)
	do("DELETE", "/api/v1/provider-balancers/"+made["id"].(string), nil, 404)
}

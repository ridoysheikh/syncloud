package api

import (
	"context"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/nodes"
)

// A new project lives in the region with the most Ready servers; its owner
// can move it or clear it. A cluster without labels gives it none.
func TestProjectHomeRegion(t *testing.T) {
	var reg *nodes.Registry
	e := newEnv(t, func(o *Options) { reg = nodes.NewRegistry(o.Store, o.Bus, o.Log); o.Nodes = reg })
	signIn(t, e)
	ctx := context.Background()
	if resp, body := e.do(t, "POST", "/api/v1/projects", map[string]string{"name": "plain"}, nil); resp.StatusCode != 201 || body["homeRegion"] != "" {
		t.Fatalf("unlabelled cluster: %d %v", resp.StatusCode, body)
	}
	for _, n := range [][3]string{{"a", "eu", "ready"}, {"b", "us", "ready"}, {"c", "us", "ready"}, {"d", "ap", "not_ready"}, {"e", "ap", "not_ready"}, {"f", "ap", "not_ready"}} {
		if _, err := e.st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, region, cert_serial, created_at, status_at) VALUES (?, ?, ?, ?, ?, 0, 0)`,
			"node_"+n[0], n[0], n[2], n[1], "s-"+n[0]); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	resp, body := e.do(t, "POST", "/api/v1/projects", map[string]string{"name": "shop"}, nil)
	if resp.StatusCode != 201 || body["homeRegion"] != "us" {
		t.Fatalf("new project: %d %v", resp.StatusCode, body)
	}
	for _, region := range []string{"eu", ""} {
		if resp, body := e.do(t, "PUT", "/api/v1/projects/shop", map[string]string{"homeRegion": region}, nil); resp.StatusCode != 200 || body["homeRegion"] != region {
			t.Errorf("set %q: %d %v", region, resp.StatusCode, body)
		}
		if p, err := e.st.ProjectByName(ctx, "shop"); err != nil || p.HomeRegion != region {
			t.Errorf("stored %q: %q %v", region, p.HomeRegion, err)
		}
	}
	if resp, _ := e.do(t, "PUT", "/api/v1/projects/shop", map[string]string{"homeRegion": "not a region"}, nil); resp.StatusCode != 400 {
		t.Errorf("bad region: %d", resp.StatusCode)
	}
}

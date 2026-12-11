package workload

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// An HTTP port can be reached on the load balancer's IP and a port of its
// own, as well as (or instead of) through its URL.
func TestHTTPPortOnTheLoadBalancerIP(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := events.NewBus()
	m := NewManager(st, nil, nodes.NewRegistry(st, bus, log), nil, bus, log)
	now := time.Now().UTC().Truncate(time.Second)
	env := store.Environment{ID: "env_1", ProjectID: "prj_1", Name: "production", CreatedAt: now}
	if err := st.CreateProject(ctx, store.Project{ID: "prj_1", Name: "shop", CreatedAt: now}, env); err != nil {
		t.Fatal(err)
	}
	v, _, err := m.Apply(ctx, env, "web", Spec{Image: "app:1", Ports: []Port{{Name: "http", Container: 8080}}}, 1, "test")
	if err != nil {
		t.Fatal(err)
	}
	num, off := 8080, false
	rs, err := m.SetRouting(ctx, v.ID, map[string]RoutingInput{"http": {PublicPort: &num, Generated: &off}}, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if r := rs[0]; !r.Public || r.PublicPort != 8080 || r.Address != "example.com:8080" || r.Generated || r.Host != "" {
		t.Fatalf("routing %+v", r)
	}
	routes := m.PublicRoutes(ctx)
	if len(routes) != 1 || routes[0].Protocol != "tcp" || routes[0].Port != 8080 {
		t.Fatalf("the load balancer forwards it as TCP: %+v", routes)
	}
	claims, err := st.ListPortClaims(ctx)
	if err != nil || len(claims) == 0 || claims[0].Protocol != "tcp" || claims[0].Port != 8080 {
		t.Fatalf("claims %+v %v", claims, err)
	}
	// The URL comes back without losing the IP port.
	on := true
	if rs, err = m.SetRouting(ctx, v.ID, map[string]RoutingInput{"http": {Generated: &on}}, "example.com"); err != nil {
		t.Fatal(err)
	}
	if r := rs[0]; !r.Public || r.Host == "" {
		t.Fatalf("both ways: %+v", r)
	}
	// And the IP port closes without touching the URL.
	if rs, err = m.SetRouting(ctx, v.ID, map[string]RoutingInput{"http": {Public: &off}}, "example.com"); err != nil {
		t.Fatal(err)
	}
	if r := rs[0]; r.Public || r.Host == "" || len(m.PublicRoutes(ctx)) != 0 {
		t.Fatalf("closed: %+v %+v", r, m.PublicRoutes(ctx))
	}
}

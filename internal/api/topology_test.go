package api

import (
	"context"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestNodeLabels(t *testing.T) {
	var reg *nodes.Registry
	e := newEnv(t, func(o *Options) { reg = nodes.NewRegistry(o.Store, o.Bus, o.Log); o.Nodes = reg })
	signIn(t, e)
	ctx := context.Background()
	if _, err := e.st.W.ExecContext(ctx, `INSERT INTO nodes (id, name, status, cert_serial, created_at, status_at) VALUES ('node_1', 'w1', 'ready', 's', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	resp, body := e.do(t, "PUT", "/api/v1/nodes/node_1/labels", map[string]string{"region": "eu-central", "zone": "nbg1"}, nil)
	if resp.StatusCode != 200 || body["region"] != "eu-central" || body["zone"] != "nbg1" {
		t.Fatalf("label: %d %v", resp.StatusCode, body)
	}
	if n, err := e.st.NodeByID(ctx, "node_1"); err != nil || n.Region != "eu-central" || n.Zone != "nbg1" {
		t.Errorf("stored: %+v %v", n, err)
	}
	for _, bad := range []map[string]string{{"region": "has space"}, {"zone": "a/b"}, {"region": "-x"}} {
		if resp, body := e.do(t, "PUT", "/api/v1/nodes/node_1/labels", bad, nil); resp.StatusCode != 400 {
			t.Errorf("%v accepted: %d %v", bad, resp.StatusCode, body)
		}
	}
	resp, body = e.do(t, "PUT", "/api/v1/nodes/node_1/labels", map[string]string{}, nil)
	if resp.StatusCode != 200 || body["region"] != "" {
		t.Errorf("clear: %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, "PUT", "/api/v1/nodes/node_9/labels", map[string]string{}, nil); resp.StatusCode != 404 {
		t.Errorf("unknown node: %d", resp.StatusCode)
	}
	resp, body = e.do(t, "GET", "/api/v1/nodes/place-suggestions", nil, nil)
	if resp.StatusCode != 200 || len(body["items"].([]any)) != 0 {
		t.Errorf("no mesh, no suggestions: %d %v", resp.StatusCode, body)
	}
}

func TestPlaceSuggestions(t *testing.T) {
	peer := func(id string, ms float64) mesh.PeerView { return mesh.PeerView{NodeID: id, RTTMillis: ms} }
	views := []mesh.NodeView{
		{NodeID: "a", Peers: []mesh.PeerView{peer("b", 1.5), peer("c", 120)}},
		{NodeID: "b", Peers: []mesh.PeerView{peer("a", 1.7), peer("c", 118)}},
		{NodeID: "c", Peers: []mesh.PeerView{peer("a", 121)}},
	}
	list := []nodes.View{
		{ID: "a", Name: "w1", Region: "eu", Zone: "nbg"},
		{ID: "b", Name: "w2"},
		{ID: "c", Name: "w3"},
		{ID: "d", Name: "w4", Status: store.NodeNotReady},
	}
	got := placeSuggestions(views, list)
	// a is labelled already: only the others get a suggestion.
	if len(got) != 2 || got[0].Name != "w2" || got[0].Region != "eu" || got[0].Zone != "nbg" || got[1].Name != "w3" || got[1].Region == "eu" || got[1].Region == "" {
		t.Errorf("%+v", got)
	}
}

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A cluster with no way to the internet must still replace dead servers, so a
// failing check only counts from a controller that has once passed it.
func TestOnlineCheck(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	up := false
	check := onlineCheck(st, func(context.Context) bool { return up })
	if !check(ctx) {
		t.Error("never been online: want online")
	}
	up = true
	if !check(ctx) {
		t.Error("reachable: want online")
	}
	up = false
	if check(ctx) {
		t.Error("was online, now unreachable: want offline")
	}
	// Remembered over a restart, which is when an outage is judged again.
	if onlineCheck(st, func(context.Context) bool { return false })(ctx) {
		t.Error("after a restart: want offline")
	}
}
func TestAnswersOnTheMesh(t *testing.T) {
	now := time.Now()
	fresh, old, handshake := now.Add(-10*time.Second), now.Add(-2*time.Minute), now.Add(-5*time.Second)
	views := func(statusAt *time.Time, peer mesh.PeerView) []mesh.NodeView {
		peer.NodeID = "node_w1"
		return []mesh.NodeView{{NodeID: "node_w1", Name: "w1"}, {NodeID: "node_ctl", Name: LocalNodeName, StatusUpdatedAt: statusAt, Peers: []mesh.PeerView{peer}}}
	}
	for name, c := range map[string]struct {
		views []mesh.NodeView
		want  bool
	}{
		"probe answered":       {views(&fresh, mesh.PeerView{RTTMillis: 12}), true},
		"recent handshake":     {views(&fresh, mesh.PeerView{LastHandshake: &handshake}), true},
		"silent":               {views(&fresh, mesh.PeerView{LastHandshake: &old}), false},
		"stale report":         {views(&old, mesh.PeerView{RTTMillis: 12}), false},
		"no report from ctl-0": {views(nil, mesh.PeerView{RTTMillis: 12}), false},
		"no mesh":              {nil, false},
	} {
		if got := answersOnMesh(c.views, "node_w1", now); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

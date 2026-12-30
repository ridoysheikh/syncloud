package lbhealth

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type agents func(nodeID string, msg *agentv1.ConnectResponse) error

func (a agents) Send(nodeID string, msg *agentv1.ConnectResponse) error { return a(nodeID, msg) }

// The controller asks a node to test an address; a node that cannot be asked
// or does not answer has no vote.
func TestRelayAsksTheNode(t *testing.T) {
	var r *Relay
	r = NewRelay(agents(func(nodeID string, msg *agentv1.ConnectResponse) error {
		req := msg.GetProbeRequest()
		if nodeID == "node_silent" {
			return nil
		}
		if req.GetAddress() != "203.0.113.1" || req.GetPort() != 443 || req.GetServerName() != "example.com" {
			t.Errorf("asked %v", req)
		}
		reply := &agentv1.ProbeReply{RequestId: req.GetRequestId()}
		if nodeID == "node_bad" {
			reply.Error = "connection refused"
		}
		go r.Hooks().OnProbeReply(store.Node{ID: nodeID}, reply)
		return nil
	}))
	r.Timeout = 50 * time.Millisecond
	for _, id := range []string{"node_ok", "node_bad", "node_silent"} {
		r.note(id, true)
	}
	target := Target{IP: netip.MustParseAddr("203.0.113.1"), Name: "example.com"}
	ctx := context.Background()
	if err := r.Probe(ctx, "node_ok", target); err != nil {
		t.Errorf("reachable: %v", err)
	}
	if err := r.Probe(ctx, "node_bad", target); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Errorf("unreachable: %v", err)
	}
	for _, id := range []string{"node_silent", "node_old"} {
		if err := r.Probe(ctx, id, target); !errors.Is(err, ErrNoAnswer) {
			t.Errorf("%s: %v", id, err)
		}
	}
	if !r.Can("node_ok") || r.Can("node_old") {
		t.Error("who can test")
	}
}

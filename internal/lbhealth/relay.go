package lbhealth

// Asking the nodes to test addresses, over the channel their agents hold.

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/probe"
	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/auth"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Port is where a load balancer serves TLS.
const Port = 443

type sender interface {
	Send(nodeID string, msg *agentv1.ConnectResponse) error
}

// Relay is the controller's side of the tests.
type Relay struct {
	gw      sender
	Timeout time.Duration // how long an answer may take

	mu      sync.Mutex
	can     map[string]bool // node ID -> its agent tests addresses
	pending map[string]chan *agentv1.ProbeReply
}

func NewRelay(gw sender) *Relay {
	return &Relay{gw: gw, Timeout: 4 * time.Second, can: map[string]bool{}, pending: map[string]chan *agentv1.ProbeReply{}}
}

func (r *Relay) Hooks() agentgw.Hooks {
	return agentgw.Hooks{
		OnConnect:    func(c agentgw.Conn) { r.note(c.Node.ID, slices.Contains(c.Hello.GetFeatures(), probe.Feature)) },
		OnProbeReply: r.reply,
	}
}

func (r *Relay) note(nodeID string, can bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.can[nodeID] = can
}

// Can reports whether the node's agent tests addresses.
func (r *Relay) Can(nodeID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.can[nodeID]
}

func (r *Relay) reply(_ store.Node, rep *agentv1.ProbeReply) {
	r.mu.Lock()
	ch := r.pending[rep.GetRequestId()]
	delete(r.pending, rep.GetRequestId())
	r.mu.Unlock()
	if ch != nil {
		ch <- rep
	}
}

// Probe has the node open TLS to the target. ErrNoAnswer means the node
// could not say.
func (r *Relay) Probe(ctx context.Context, nodeID string, t Target) error {
	if !r.Can(nodeID) {
		return ErrNoAnswer
	}
	id := auth.NewID("prb_")
	ch := make(chan *agentv1.ProbeReply, 1)
	r.mu.Lock()
	r.pending[id] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, id)
		r.mu.Unlock()
	}()
	err := r.gw.Send(nodeID, &agentv1.ConnectResponse{Msg: &agentv1.ConnectResponse_ProbeRequest{ProbeRequest: &agentv1.ProbeRequest{
		RequestId: id, Address: t.IP.String(), Port: Port, ServerName: t.Name}}})
	if err != nil {
		return ErrNoAnswer
	}
	timeout := time.NewTimer(r.Timeout)
	defer timeout.Stop()
	select {
	case rep := <-ch:
		if rep.GetError() != "" {
			return errors.New(rep.GetError())
		}
		return nil
	case <-timeout.C:
		return ErrNoAnswer
	case <-ctx.Done():
		return ErrNoAnswer
	}
}

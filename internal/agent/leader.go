package agent

import (
	"context"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

const (
	// askTimeout is how long a control server has to say whether it leads.
	askTimeout = 3 * time.Second
	// preferFor is how long an address earlier on the list is waited for when
	// a later one has already answered.
	preferFor = 500 * time.Millisecond
)

// findLeader asks every control server at once and returns the one to use. skip is an address that just refused a session; it is chosen only
// when no other leads.
func (a *agentLink) findLeader(ctx context.Context, eps []Endpoint, skip int, conns map[Endpoint]*grpc.ClientConn,
	clientFor func(Endpoint) (agentv1.AgentGatewayServiceClient, error)) (int, bool) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	a.mu.Lock()
	seen := a.state.Epoch
	a.mu.Unlock()
	type answer struct {
		i     int
		leads bool
	}
	answers := make(chan answer, len(eps))
	for i, e := range eps {
		gw, err := clientFor(e)
		if err != nil {
			answers <- answer{i, false}
			continue
		}
		conns[e].ResetConnectBackoff() // it may have only now started to lead
		go func() {
			res, err := gw.Leader(ctx, &agentv1.LeaderRequest{}, grpc.WaitForReady(true))
			// A controller from before this question existed is the only one.
			leads := status.Code(err) == codes.Unimplemented ||
				err == nil && res.GetLeading() && res.GetEpoch() >= seen
			answers <- answer{i, leads}
		}()
	}
	// The list is in the controller's order of preference: the earliest
	// that leads wins, and an earlier one is not waited for long.
	answered := make([]bool, len(eps))
	best, refused := -1, false
	var waited <-chan time.Time
	for left := len(eps); left > 0; {
		select {
		case r := <-answers:
			left--
			answered[r.i] = true
			switch {
			case r.i == skip:
				refused = r.leads
			case r.leads && (best < 0 || r.i < best):
				if best < 0 {
					waited = time.After(preferFor)
				}
				best = r.i
			}
			if best >= 0 && allAnswered(answered[:best], skip) {
				return best, true
			}
		case <-waited:
			return best, true
		}
	}
	if best >= 0 {
		return best, true
	}
	return skip, refused
}

func allAnswered(answered []bool, skip int) bool {
	for i, ok := range answered {
		if !ok && i != skip {
			return false
		}
	}
	return true
}

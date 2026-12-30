package nodes

import (
	"context"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Most servers going silent together usually means the controller is cut off,
// not that they all died. Their tasks, database members and etcd members are
// then held: nothing is replaced until the controller knows better.
const (
	// silentTogether is how close two nodes must fall silent to count as one
	// event.
	silentTogether = time.Minute
	// goneAfter is how long a held node must stay unreachable from a controller
	// that does reach the internet before its tasks are replaced.
	goneAfter = time.Minute
	// onlineEvery limits how often Online is asked during an outage.
	onlineEvery = 10 * time.Second
)

// Reasons of an Outage.
const (
	ReasonChecking          = "checking"
	ReasonControllerOffline = "controller-offline"
	ReasonAgentsCannotReach = "agents-cannot-connect"
)

// Outage is a time when most nodes went silent together.
type Outage struct {
	Since  time.Time `json:"since"`
	Reason string    `json:"reason"` // checking | controller-offline | agents-cannot-connect
	Nodes  []string  `json:"nodes"`  // names of the held nodes
}

// Held reports that a node is Not ready but its tasks must be left alone.
func (r *Registry) Held(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.nodes[id]
	return ok && l.held
}

// Outage returns the current outage, if any node is held.
func (r *Registry) Outage() (Outage, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for _, l := range r.nodes {
		if l.held {
			names = append(names, l.view.Name)
		}
	}
	if len(names) == 0 {
		return Outage{}, false
	}
	slices.Sort(names)
	return Outage{Since: r.outageSince, Reason: r.outageReason, Nodes: names}, true
}

// holdSilent holds the nodes that fell silent together, if they outnumber the
// ones still Ready. r.mu must be held.
func (r *Registry) holdSilent(now time.Time) {
	var newest time.Time
	for _, l := range r.nodes {
		if l.view.Name != r.LocalName && l.silentAt.After(newest) {
			newest = l.silentAt
		}
	}
	var group []*live
	ready, held := 0, 0
	for _, l := range r.nodes {
		if l.view.Name == r.LocalName {
			continue
		}
		if l.held {
			held++
		}
		switch {
		case l.view.Status == store.NodeReady:
			ready++
		case !l.silentAt.IsZero() && newest.Sub(l.silentAt) <= silentTogether:
			group = append(group, l)
		}
	}
	if len(group) <= ready {
		return
	}
	for _, l := range group {
		if l.held || l.released {
			continue
		}
		if held == 0 {
			r.outageSince, r.outageReason, r.onlineAt = now, ReasonChecking, time.Time{}
			r.log.Warn("most servers went silent together; keeping their tasks until the cause is known", "silent", len(group), "ready", ready)
		}
		l.held, l.goneSince = true, time.Time{}
		held++
	}
}

// judge decides what to do with the held nodes: keep them all while the
// controller itself is cut off, keep those that answer on the private network,
// and release the others a minute after they are confirmed gone. It calls
// Online and Answers without holding r.mu.
func (r *Registry) judge(ctx context.Context) {
	now := r.now()
	r.mu.Lock()
	var ids []string
	for id, l := range r.nodes {
		if l.held {
			ids = append(ids, id)
		}
	}
	ask := len(ids) > 0 && (r.onlineAt.IsZero() || now.Sub(r.onlineAt) >= onlineEvery)
	online := r.online
	r.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	if ask && r.Online != nil {
		online = r.Online(ctx)
	} else if r.Online == nil {
		online = true
	}
	answers := map[string]bool{}
	if online && r.Answers != nil {
		for _, id := range ids {
			answers[id] = r.Answers(id)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if ask {
		r.online, r.onlineAt = online, now
	}
	reason := ReasonChecking
	for _, id := range ids {
		l, ok := r.nodes[id]
		if !ok || !l.held { // removed, or back since
			continue
		}
		switch {
		case !online:
			reason, l.goneSince = ReasonControllerOffline, time.Time{}
		case answers[id]:
			reason, l.goneSince = ReasonAgentsCannotReach, time.Time{}
		case l.goneSince.IsZero():
			l.goneSince = now
		case now.Sub(l.goneSince) >= goneAfter:
			l.held, l.released = false, true
			r.log.Warn("server confirmed gone; its tasks are replaced", "node", l.view.Name)
		}
	}
	r.outageReason = reason
}

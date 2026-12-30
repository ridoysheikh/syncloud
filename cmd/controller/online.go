package main

// What the node registry asks when most servers go silent together (Phase 30a):
// is it the controller that is cut off, or are they really gone?

import (
	"context"
	"net"
	"time"

	"github.com/ridoysheikh/syncloud/internal/mesh"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	settingSeenInternet = "network.seen-internet"
	// meshFresh is how recent a sign of a node on the private network counts.
	meshFresh = 30 * time.Second
)

// onlineCheck makes a failing reach count only once it has succeeded: a
// cluster without internet access must still replace dead servers.
func onlineCheck(st *store.Store, reach func(context.Context) bool) func(context.Context) bool {
	return func(ctx context.Context) bool {
		_, seen, err := st.GetSetting(ctx, settingSeenInternet)
		if err != nil {
			seen = true // when unsure, do not move anything
		}
		if reach(ctx) {
			if !seen {
				_ = st.SetSetting(ctx, settingSeenInternet, "true")
			}
			return true
		}
		return !seen
	}
}

// internetAnswers asks public resolvers for the root zone.
func internetAnswers(ctx context.Context) bool {
	for _, server := range []string{"1.1.1.1:53", "8.8.8.8:53"} {
		r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server)
		}}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := r.LookupNS(c, ".")
		cancel()
		if err == nil {
			return true
		}
	}
	return false
}

// answersOnMesh reports whether the controller's node reached nodeID over
// WireGuard just now, by its probe or a handshake.
func answersOnMesh(views []mesh.NodeView, nodeID string, now time.Time) bool {
	for _, v := range views {
		if v.Name != leaderNode || v.StatusUpdatedAt == nil || now.Sub(*v.StatusUpdatedAt) > meshFresh {
			continue
		}
		for _, p := range v.Peers {
			if p.NodeID == nodeID {
				return p.RTTMillis > 0 || (p.LastHandshake != nil && now.Sub(*p.LastHandshake) <= meshFresh)
			}
		}
	}
	return false
}

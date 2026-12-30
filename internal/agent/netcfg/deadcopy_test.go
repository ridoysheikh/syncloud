package netcfg

import (
	"context"
	"net"
	"slices"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// copies listens on two loopback addresses and gives a third that nothing
// listens on.
func copies(t *testing.T) (live, other string, liveLn net.Listener, dead string) {
	t.Helper()
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				c.Close()
			}
		}()
		return ln
	}
	a, b, gone := listen(), listen(), listen()
	gone.Close()
	return a.Addr().String(), b.Addr().String(), b, gone.Addr().String()
}

// While the controller is away nobody takes a dead server's copies out of a
// service's address: the node leaves out those it cannot connect to.
func TestDeadCopiesLeaveTheAddressWhileAway(t *testing.T) {
	ctx := context.Background()
	live, other, otherLn, gone := copies(t)
	_, _, _, goneToo := copies(t)
	d := &agentv1.Discovery{Services: []*agentv1.VirtualService{
		{Id: "web", Vip: "10.92.0.1", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 80, Backends: []string{live}, AllBackends: []string{live, other, gone}}}},
		{Id: "down", Vip: "10.92.0.2", Ports: []*agentv1.VirtualPort{{Protocol: "tcp", Port: 80, Backends: []string{gone, goneToo}}}},
		{Id: "dns", Vip: "10.92.0.3", Ports: []*agentv1.VirtualPort{{Protocol: "udp", Port: 53, Backends: []string{live, gone}}}},
	}}
	m := away(t, d)
	m.checkLeaders(ctx)
	if got := backends(m, 0); !slices.Equal(got, []string{live, other, gone}) {
		t.Fatalf("after one failed try: %v", got)
	}
	m.checkLeaders(ctx)
	if got := backends(m, 0); !slices.Equal(got, []string{live, other}) {
		t.Errorf("after two: %v", got)
	}
	if got := backends(m, 1); !slices.Equal(got, []string{gone, goneToo}) {
		t.Errorf("a service with no copy answering keeps its list: %v", got)
	}
	if got := backends(m, 2); !slices.Equal(got, []string{live, gone}) {
		t.Errorf("UDP cannot be tried this way: %v", got)
	}
	// One that stops is left out too, and the controller's word wins again.
	otherLn.Close()
	m.checkLeaders(ctx)
	m.checkLeaders(ctx)
	if got := backends(m, 0); !slices.Equal(got, []string{live}) {
		t.Errorf("after a second copy stopped: %v", got)
	}
	m.SetConnected(true)
	if got := backends(m, 0); !slices.Equal(got, []string{live}) {
		t.Errorf("connected, the nearest copies as sent: %v", got)
	}
	if got := backends(m, 2); !slices.Equal(got, []string{live, gone}) {
		t.Errorf("connected: %v", got)
	}
	m.SetConnected(false)
	if len(m.dead()) != 0 {
		t.Errorf("what was found while away is forgotten: %v", m.dead())
	}
}

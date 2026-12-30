package main

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/acmedns"
	"github.com/ridoysheikh/syncloud/internal/globaldns"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Port 53 is opened on whoever is a name server now, also when one is swapped
// for another and their number stays.
func TestFirewallFollowsTheNameServers(t *testing.T) {
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	acme := acmedns.New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "127.0.0.1:0")
	opened := 0
	apply := delegateChallenges(acme, "ctl-0", netip.MustParseAddr("127.0.0.1"), func(string) bool { return false }, func() { opened++ })
	c := globaldns.Config{Zone: "lb.example.com", NameServers: []string{"a", "b"}}
	apply(c)
	apply(c)
	if opened != 1 {
		t.Fatalf("%d firewall updates for one configuration", opened)
	}
	apply(globaldns.Config{Zone: c.Zone, NameServers: []string{"a", "c"}})
	if opened != 2 {
		t.Error("b swapped for c: c's port 53 stays closed")
	}
}

package mesh

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// After a take-over agents reach the new leader over the private network. The
// address they connect from then is inside the tunnel: it is no place to send
// the tunnel's packets to, so the outside address known before is kept.
func TestPrivateAddressIsNotAnEndpoint(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := NewManager(st, agentgw.New(st, nil, log), nil, log, nil, Options{})
	connect := func(id, from, want string) {
		t.Helper()
		if _, err := st.W.ExecContext(ctx, `INSERT OR IGNORE INTO nodes (id, name, status, cert_serial, created_at, status_at) VALUES (?, ?, 'pending', 'x', 0, 0)`, id, id); err != nil {
			t.Fatal(err)
		}
		m.onConnect(agentgw.Conn{Node: store.Node{ID: id, Name: id}, Remote: from,
			Hello: &agentv1.Hello{Info: &agentv1.NodeInfo{WireguardPublicKey: "KEY-" + id}}})
		nn, err := st.NodeNetwork(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if nn.Endpoint != want || nn.PublicKey != "KEY-"+id {
			t.Fatalf("%s connected from %s: endpoint %q key %q, want %q", id, from, nn.Endpoint, nn.PublicKey, want)
		}
	}
	connect("w1", "198.51.100.1", "198.51.100.1:51820")
	connect("w1", "10.90.0.2", "198.51.100.1:51820")
	connect("w1", "::ffff:10.90.0.2", "198.51.100.1:51820")
	// A new outside address is still learned.
	connect("w1", "203.0.113.7", "203.0.113.7:51820")
	// Nothing known yet: nothing is better than an address inside the tunnel.
	connect("w2", "10.90.0.3", "")
}

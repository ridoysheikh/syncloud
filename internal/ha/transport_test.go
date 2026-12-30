package ha

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/pki"
)

func nodeCert(t *testing.T, ca *pki.CA, id string) *tls.Certificate {
	t.Helper()
	key, csr, err := pki.NewNodeKey(id)
	if err != nil {
		t.Fatal(err)
	}
	cert, _, err := ca.SignNodeCSR(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return &pair
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func listen(t *testing.T, ca *pki.CA, id string, peers []Peer, status Status) *Transport {
	t.Helper()
	var addr string
	for _, p := range peers {
		if p.ID == id {
			addr = p.Addr
		}
	}
	if addr == "" {
		addr = freeAddr(t)
	}
	cert := nodeCert(t, ca, id)
	tr, err := Listen(TransportConfig{
		ID: id, Listen: addr, Peers: peers, Roots: ca.Pool(), Status: func() Status { return status },
		Cert: func() (*tls.Certificate, error) { return cert, nil },
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	return tr
}

func TestElectionOverTLS(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peers := []Peer{{"node_a", freeAddr(t), Standby}, {"node_b", freeAddr(t), Standby}, {"node_c", freeAddr(t), Witness}}
	var nodes []*Node
	for _, p := range peers {
		want := Status{Complete: p.Role == Standby, Epoch: 1, Position: Position{Generation: 3, Offset: 9}}
		tr := listen(t, ca, p.ID, peers, want)
		n, err := Start(context.Background(), Config{
			ID: p.ID, Witness: p.Role == Witness, Peers: peers, Dir: t.TempDir(), Bootstrap: p.ID == "node_a",
			Transport: tr.Raft(), Query: tr.Query, Timeout: 500 * time.Millisecond,
			Status: func() Status { return want }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(n.Stop)
		nodes = append(nodes, n)
		if p.ID == "node_b" {
			got, err := tr.Query(context.Background(), peers[0])
			if err != nil || got.Position.Offset != 9 || !got.Complete {
				t.Fatalf("Query = %+v, %v", got, err)
			}
		}
	}
	select {
	case <-nodes[0].Lead():
	case <-nodes[1].Lead():
	case <-time.After(15 * time.Second):
		t.Fatal("nobody leads")
	}
}

func TestOnlyVotersConnect(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peers := []Peer{{"node_a", freeAddr(t), Standby}, {"node_b", freeAddr(t), Standby}, {"node_c", freeAddr(t), Witness}}
	listen(t, ca, "node_a", peers, Status{Complete: true})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := listen(t, ca, "node_b", peers, Status{}).Query(ctx, peers[0]); err != nil {
		t.Fatalf("a voter is refused: %v", err)
	}
	// A worker's certificate is from the same authority.
	if _, err := listen(t, ca, "node_w", peers, Status{}).Query(ctx, peers[0]); err == nil {
		t.Error("a worker was answered")
	}
	// Another cluster's node with the right name.
	stranger := append([]Peer(nil), peers...)
	stranger[1].Addr = freeAddr(t)
	if _, err := listen(t, other, "node_b", stranger, Status{}).Query(ctx, peers[0]); err == nil {
		t.Error("a stranger was answered")
	}
	// And the caller checks who answers: node_a's address is not node_c.
	b := listen(t, ca, "node_d", append(peers, Peer{"node_d", freeAddr(t), Standby}), Status{})
	if _, err := b.Query(ctx, Peer{ID: "node_c", Addr: peers[0].Addr, Role: Witness}); err == nil {
		t.Error("an answer from the wrong node was accepted")
	}
}

// Controllers with different voter lists answer each other's questions but
// exchange no votes: an old list must not elect beside the new one.
func TestVotesStayWithinOneMembership(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peers := []Peer{{"node_a", freeAddr(t), Standby}, {"node_b", freeAddr(t), Standby}}
	a := listen(t, ca, "node_a", peers, Status{Complete: true})
	a.cfg.Membership = "one"
	b := listen(t, ca, "node_b", peers, Status{})
	b.cfg.Membership = "two"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := b.Query(ctx, peers[0]); err != nil {
		t.Fatalf("Query: %v", err)
	}
	refused, err := b.dial(ctx, peers[0].Addr, "node_a", forRaft)
	if err != nil {
		return
	}
	defer refused.Close()
	_ = refused.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := refused.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the connection stays open: %v", err)
	}
}

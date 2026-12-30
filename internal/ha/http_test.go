package ha

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/pki"
)

// The leader writes to a standby over the voters' own port: a standby takes
// requests from another controller that holds the data, and from no one else.
func TestHTTPBetweenControllers(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	peers := []Peer{{"node_a", freeAddr(t), Standby}, {"node_b", freeAddr(t), Standby}, {"node_c", freeAddr(t), Witness}}
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.URL.Path+" "+string(b))
	})
	// node_b serves; a and c ask.
	pair := nodeCert(t, ca, "node_b")
	b, err := Listen(TransportConfig{ID: "node_b", Listen: peers[1].Addr, Peers: peers, Roots: ca.Pool(), HTTP: echo,
		Status: func() Status { return Status{} }, Cert: func() (*tls.Certificate, error) { return pair, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	ask := func(from *Transport) (string, error) {
		res, err := from.Client(peers[1]).Post("http://node_b/metrics/x", "text/plain", strings.NewReader("up 1"))
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		return string(got), err
	}
	a := listen(t, ca, "node_a", peers, Status{})
	for range 2 { // the connection is kept
		if got, err := ask(a); err != nil || got != "/metrics/x up 1" {
			t.Fatalf("from the other controller: %q, %v", got, err)
		}
	}
	if got, err := ask(listen(t, ca, "node_c", peers, Status{})); err == nil {
		t.Fatalf("a witness wrote: %q", got)
	}
	// Votes and questions still arrive beside it.
	if _, err := a.Query(context.Background(), peers[1]); err != nil {
		t.Fatal(err)
	}
}

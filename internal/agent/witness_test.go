package agent

import (
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/pki"
)

// joined writes what a node with the given ID has after joining.
func joined(t *testing.T, ca *pki.CA, id string) string {
	t.Helper()
	dir := t.TempDir()
	key, csr, err := pki.NewNodeKey(id)
	if err != nil {
		t.Fatal(err)
	}
	cert, _, err := ca.SignNodeCSR(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{keyFile: key, certFile: cert, caFile: ca.CertPEM,
		stateFile: []byte(`{"nodeId":"` + id + `","name":"` + id + `","gateway":"127.0.0.1:7443"}`)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func port(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func TestWitnessVotesWhileListed(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := joined(t, ca, "node_w")
	list := ha.Cluster{Voters: []ha.Voter{
		{ID: "node_a", Addr: port(t), Role: ha.Standby},
		{ID: "node_b", Addr: port(t), Role: ha.Standby},
		{ID: "node_w", Addr: port(t), Role: ha.Witness},
	}}
	// node_a asks the witness.
	asker, err := ReadIdentity(joined(t, ca, "node_a"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := ha.Listen(ha.TransportConfig{
		ID: "node_a", Listen: list.Voters[0].Addr, Peers: list.Peers(), Membership: list.Membership(),
		Roots: asker.Roots(), Cert: func() (*tls.Certificate, error) { return asker.Certificate() },
		Status: func() ha.Status { return ha.Status{} }, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	answers := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := a.Query(ctx, list.Peers()[2])
		return err == nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w := newWitness(dir, log)
	if w.apply(ctx, list); !answers() {
		t.Fatal("the witness does not answer")
	}
	// The same list again changes nothing, and it survives a restart of the
	// agent without the controller.
	w.apply(ctx, list)
	w.close()
	if answers() {
		t.Fatal("a closed witness answers")
	}
	again := newWitness(dir, log)
	if again.load(ctx); !answers() {
		t.Fatal("the witness is gone after a restart")
	}
	// No longer listed: it stops, and stays stopped.
	again.apply(ctx, ha.Cluster{})
	if answers() {
		t.Fatal("a removed witness still votes")
	}
	last := newWitness(dir, log)
	defer last.close()
	if last.load(ctx); answers() {
		t.Fatal("a removed witness came back")
	}
}

// After a reboot the private network may come up after the witness reads its
// list: it keeps trying, as no leader may be there to send the list again.
func TestWitnessTriesAgainWhenItCannotListen(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := joined(t, ca, "node_w")
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	list := ha.Cluster{Voters: []ha.Voter{
		{ID: "node_a", Addr: port(t), Role: ha.Standby},
		{ID: "node_w", Addr: taken.Addr().String(), Role: ha.Witness},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newWitness(dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.retry = 20 * time.Millisecond
	defer w.close()
	voting := func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.node != nil
	}
	w.apply(ctx, list)
	if voting() {
		t.Fatal("votes on an address it could not take")
	}
	taken.Close()
	for end := time.Now().Add(5 * time.Second); !voting(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never tried again")
		}
	}
}

package ha

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/hashicorp/raft"
)

// The first byte of a connection says what it is for.
const (
	forRaft   = 'R'
	forStatus = 'S'
	forHTTP   = 'H'
)

const handshakeTimeout = 10 * time.Second

const membershipLen = 16

func (t *Transport) membership() (out [membershipLen]byte) {
	copy(out[:], t.cfg.Membership)
	return out
}

type TransportConfig struct {
	// ID is this node's; Listen is its address among the peers.
	ID, Listen string
	Peers      []Peer
	// Membership names the voter list: votes are only exchanged between
	// controllers that have the same one.
	Membership string
	// Roots is the cluster's certificate authority.
	Roots *x509.CertPool
	// Cert is this node's certificate, asked for at every connection.
	Cert   func() (*tls.Certificate, error)
	Status func() Status
	// HTTP serves the requests of other controllers that hold the data (nil:
	// none are taken).
	HTTP http.Handler
	Log  *slog.Logger
}

// Transport carries the votes between controllers, over mutual TLS with node
// certificates. Only the listed voters are accepted.
type Transport struct {
	cfg   TransportConfig
	ln    net.Listener
	raft  *raft.NetworkTransport
	conns chan net.Conn
	done  chan struct{}

	web     chan net.Conn // connections for HTTP
	server  *http.Server
	mu      sync.Mutex
	clients map[Peer]*http.Client
}

func Listen(c TransportConfig) (*Transport, error) {
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return nil, err
	}
	t := &Transport{cfg: c, ln: ln, conns: make(chan net.Conn), done: make(chan struct{}), web: make(chan net.Conn), clients: map[Peer]*http.Client{}}
	t.raft = raft.NewNetworkTransportWithConfig(&raft.NetworkTransportConfig{
		Stream: (*stream)(t), MaxPool: 3, Timeout: handshakeTimeout,
		Logger: quiet(c.Log),
	})
	if c.HTTP != nil {
		t.server = &http.Server{Handler: c.HTTP, ReadHeaderTimeout: handshakeTimeout, IdleTimeout: 2 * time.Minute}
		go func() { _ = t.server.Serve((*webListener)(t)) }()
	}
	go t.accept()
	return t, nil
}

// Raft is what Config.Transport takes.
func (t *Transport) Raft() raft.Transport { return t.raft }

func (t *Transport) Close() error {
	select {
	case <-t.done:
		return nil
	default:
	}
	close(t.done)
	if t.server != nil {
		_ = t.server.Close()
	}
	t.mu.Lock()
	for _, c := range t.clients {
		c.CloseIdleConnections()
	}
	t.mu.Unlock()
	err := t.ln.Close()
	return errors.Join(err, t.raft.Close())
}

// verify accepts a certificate of the cluster's authority whose node passes
// ok. Node certificates name the node, not an address.
func (t *Transport) verify(ok func(id string) bool) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("no certificate")
		}
		leaf := cs.PeerCertificates[0]
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: t.cfg.Roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
			return err
		}
		if !ok(leaf.Subject.CommonName) {
			return fmt.Errorf("node %s may not connect here", leaf.Subject.CommonName)
		}
		return nil
	}
}

func (t *Transport) voter(id string) bool {
	return slices.ContainsFunc(t.cfg.Peers, func(p Peer) bool { return p.ID == id })
}

func (t *Transport) accept() {
	cfg := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		GetCertificate:         func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return t.cfg.Cert() },
		ClientAuth:             tls.RequireAnyClientCert, // checked by verify
		VerifyConnection:       t.verify(t.voter),
		SessionTicketsDisabled: true,
	}
	for {
		raw, err := t.ln.Accept()
		if err != nil {
			select {
			case <-t.done:
				return
			case <-time.After(100 * time.Millisecond):
				continue
			}
		}
		go t.serve(tls.Server(raw, cfg))
	}
}

func (t *Transport) serve(c *tls.Conn) {
	_ = c.SetDeadline(time.Now().Add(handshakeTimeout))
	kind := make([]byte, 1)
	if _, err := io.ReadFull(c, kind); err != nil {
		t.cfg.Log.Debug("ha: refused a connection", "from", c.RemoteAddr(), "err", err)
		c.Close()
		return
	}
	switch kind[0] {
	case forRaft:
		var theirs [membershipLen]byte
		if _, err := io.ReadFull(c, theirs[:]); err != nil || theirs != t.membership() {
			t.cfg.Log.Debug("ha: refused a vote from another voter list", "from", c.RemoteAddr())
			c.Close()
			return
		}
		_ = c.SetDeadline(time.Time{})
		select {
		case t.conns <- c:
		case <-t.done:
			c.Close()
		}
	case forHTTP:
		peer := c.ConnectionState().PeerCertificates[0].Subject.CommonName
		if t.server == nil || !slices.ContainsFunc(t.cfg.Peers, func(p Peer) bool { return p.ID == peer && p.Role == Standby }) {
			t.cfg.Log.Debug("ha: refused a request", "from", c.RemoteAddr(), "node", peer)
			c.Close()
			return
		}
		_ = c.SetDeadline(time.Time{})
		select {
		case t.web <- c:
		case <-t.done:
			c.Close()
		}
	case forStatus:
		_ = json.NewEncoder(c).Encode(t.cfg.Status())
		c.Close()
	default:
		c.Close()
	}
}

// dial connects to the voter id at addr and says what for.
func (t *Transport) dial(ctx context.Context, addr, id string, kind byte) (net.Conn, error) {
	d := tls.Dialer{Config: &tls.Config{
		MinVersion:           tls.VersionTLS13,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return t.cfg.Cert() },
		// Node certificates carry no address, so verify checks the chain
		// and the node's name instead of the host.
		InsecureSkipVerify: true,
		VerifyConnection:   t.verify(func(got string) bool { return got == id }),
	}}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	hello := []byte{kind}
	if kind == forRaft {
		m := t.membership()
		hello = append(hello, m[:]...)
	}
	if _, err := c.Write(hello); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// Client sends HTTP requests to the voter p, whatever host their URL names.
func (t *Transport) Client(p Peer) *http.Client {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.clients[p]
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{IdleConnTimeout: time.Minute,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return t.dial(ctx, p.Addr, p.ID, forHTTP) }}}
		t.clients[p] = c
	}
	return c
}

// webListener hands the HTTP server the connections accept sorted out.
type webListener Transport

func (l *webListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.web:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *webListener) Close() error   { return nil }
func (l *webListener) Addr() net.Addr { return l.ln.Addr() }

// Query asks a voter for its Status.
func (t *Transport) Query(ctx context.Context, p Peer) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	c, err := t.dial(ctx, p.Addr, p.ID, forStatus)
	if err != nil {
		return Status{}, err
	}
	defer c.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	var out Status
	err = json.NewDecoder(c).Decode(&out)
	return out, err
}

// stream is the Transport as raft's stream layer.
type stream Transport

func (s *stream) Accept() (net.Conn, error) {
	select {
	case c := <-s.conns:
		return c, nil
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func (s *stream) Close() error   { return s.ln.Close() }
func (s *stream) Addr() net.Addr { return address(s.cfg.Listen) }

func (s *stream) Dial(addr raft.ServerAddress, timeout time.Duration) (net.Conn, error) {
	i := slices.IndexFunc(s.cfg.Peers, func(p Peer) bool { return p.Addr == string(addr) })
	if i < 0 {
		return nil, fmt.Errorf("no voter at %s", addr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return (*Transport)(s).dial(ctx, string(addr), s.cfg.Peers[i].ID, forRaft)
}

// address is the address the others know this node by.
type address string

func (a address) Network() string { return "tcp" }
func (a address) String() string  { return string(a) }

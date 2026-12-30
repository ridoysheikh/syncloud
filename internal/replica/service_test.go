package replica

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/ridoysheikh/syncloud/internal/agentgw"
	"github.com/ridoysheikh/syncloud/internal/backup"
	controlv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/control/v1"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/store"
)

type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type cluster struct {
	*rig
	ca   *pki.CA
	addr string
	svc  *Service
	data string // the leader's data directory
	log  *slog.Logger
	logs *logs
}

const secretKey = "PRIVATE-KEY-MATERIAL-7f3a"

func newCluster(t *testing.T) *cluster {
	t.Helper()
	r := newRig(t)
	data := filepath.Dir(r.path)
	ca, err := pki.LoadOrCreateCA(data)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("master.key", secretKey)
	write("recovery-key", "never-leaves")
	l := &logs{}
	log := slog.New(slog.NewTextHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
	gw := agentgw.New(r.st, nil, log)
	svc := &Service{
		Source: r.src, Log: log, Every: 100 * time.Millisecond, Temp: data,
		Files: func() (map[string]string, error) { return backup.StateFiles(data, nil) },
		Allow: func(ctx context.Context) (string, error) {
			n, err := gw.Authenticate(ctx)
			if err != nil {
				return "", err
			}
			role, err := r.st.ControllerRole(ctx, n.ID)
			if err != nil || role != store.ControllerStandby {
				return "", status.Error(codes.PermissionDenied, "not a standby controller")
			}
			return n.ID, nil
		},
	}
	gw.Register(func(s grpc.ServiceRegistrar) { controlv1.RegisterControlServiceServer(s, svc) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = gw.ServeListener(ctx, ca, []string{"127.0.0.1"}, ln)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return &cluster{rig: r, ca: ca, addr: ln.Addr().String(), svc: svc, data: data, log: log, logs: l}
}

// node joins a node and returns its client TLS settings.
func (c *cluster) node(name, role string) *tls.Config {
	t := c.t
	t.Helper()
	id := "node_" + name
	key, csr, err := pki.NewNodeKey(name)
	if err != nil {
		t.Fatal(err)
	}
	cert, serial, err := c.ca.SignNodeCSR(csr, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := c.st.CreateJoinToken(c.ctx, store.JoinToken{ID: "tok_" + name, TokenHash: name, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := c.st.JoinNode(c.ctx, name, store.Node{ID: id, Name: name, CertSerial: serial, CreatedAt: now}, now); err != nil {
		t.Fatal(err)
	}
	if role != "" {
		if err := c.st.SetController(c.ctx, id, role, now); err != nil {
			t.Fatal(err)
		}
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: c.ca.Pool(), ServerName: pki.GatewayName, MinVersion: tls.VersionTLS13}
}

// follower starts a standby and returns a channel with its session's end.
func (c *cluster) follower(cfg *tls.Config) (*Follower, <-chan error) {
	c.t.Helper()
	return c.followerWith(cfg, "", nil)
}

// followerWith is follower for a standby of a release.
func (c *cluster) followerWith(cfg *tls.Config, release string, upgrade func(string)) (*Follower, <-chan error) {
	c.t.Helper()
	f, err := NewFollower(cfg, filepath.Join(c.t.TempDir(), "data"), c.log)
	if err != nil {
		c.t.Fatal(err)
	}
	f.Version, f.OnUpgrade = release, upgrade
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- f.Follow(ctx, c.addr)
	}()
	c.t.Cleanup(func() { cancel(); <-finished })
	return f, done
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func (c *cluster) caughtUp(f *Follower) func() bool {
	return func() bool {
		at, ok := f.Position()
		return ok && at == c.src.End() && c.svc.Acked() == at
	}
}

func TestStandbyReceivesDatabaseAndFiles(t *testing.T) {
	c := newCluster(t)
	c.write(20, 3000)
	f, _ := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))

	c.write(10, 3000)
	until(t, "the new writes", c.caughtUp(f))
	// A change that appears, and one that changes.
	os.MkdirAll(filepath.Join(c.data, "registry"), 0o700)
	os.WriteFile(filepath.Join(c.data, "registry", "registry-token.key"), []byte("registry"), 0o600)
	os.WriteFile(filepath.Join(c.data, "master.key"), []byte("rotated"), 0o600)
	until(t, "the files", func() bool {
		a, _ := os.ReadFile(filepath.Join(f.Dir, "registry", "registry-token.key"))
		b, _ := os.ReadFile(filepath.Join(f.Dir, "master.key"))
		return string(a) == "registry" && string(b) == "rotated"
	})

	c.src.At = 1
	c.svc.Tick(c.ctx)
	until(t, "the checkpoint", c.caughtUp(f))
	if at, _ := f.Position(); at.Offset != 0 {
		t.Fatalf("no checkpoint happened: standby at %+v", at)
	}
	if sum(t, f.DB()) != sum(t, c.path) {
		t.Fatal("the database files differ")
	}
}

// A large transaction comes in parts.
func TestLargeTransactionArrives(t *testing.T) {
	c := newCluster(t)
	f, _ := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))
	c.write(1, 6<<20)
	until(t, "the large write", c.caughtUp(f))
}

func TestWorkerCannotReadTheState(t *testing.T) {
	c := newCluster(t)
	for name, role := range map[string]string{"w1": "", "ctl-2": store.ControllerWitness} {
		t.Run(name, func(t *testing.T) {
			f, done := c.follower(c.node(name, role))
			select {
			case err := <-done:
				if status.Code(err) != codes.PermissionDenied {
					t.Fatalf("Follow = %v, want PermissionDenied", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the session stays open")
			}
			entries, _ := os.ReadDir(f.Dir)
			if len(entries) != 0 {
				t.Fatalf("it received %v", entries)
			}
		})
	}
}

func TestRemovedStandbyStopsReceiving(t *testing.T) {
	c := newCluster(t)
	f, done := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))
	if err := c.st.RemoveController(c.ctx, "node_ctl-1"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("Follow = %v, want PermissionDenied", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the session stays open")
	}
}

func TestStateFilesArePrivate(t *testing.T) {
	c := newCluster(t)
	f, _ := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))
	seen := map[string]bool{}
	err := filepath.WalkDir(f.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("%s has mode %v", p, info.Mode().Perm())
		}
		seen[d.Name()] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !seen["master.key"] || !seen["ca.key"] || seen["recovery-key"] {
		t.Fatalf("received %v", seen)
	}
	if out := c.logs.String(); strings.Contains(out, secretKey) || strings.Contains(out, "PRIVATE KEY") {
		t.Fatal("a key is in the log")
	}
	// A name that leaves the directory, or names the database, is refused.
	for _, name := range []string{"../escape", "syncloud.db", "recovery-key"} {
		if err := f.save(name, []byte("x")); err == nil {
			t.Errorf("save(%q) accepted", name)
		}
	}
}

// While nothing is written a standby still hears that it is in step, and it
// says when a copy replaces the old one.
func TestIdleStandbyKeepsHearing(t *testing.T) {
	c := newCluster(t)
	c.write(5, 100)
	var copies, applied atomic.Int64
	f, err := NewFollower(c.node("ctl-1", store.ControllerStandby), filepath.Join(t.TempDir(), "data"), c.log)
	if err != nil {
		t.Fatal(err)
	}
	f.OnCopy = func() { copies.Add(1) }
	f.OnApplied = func(Position) { applied.Add(1) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.Follow(ctx, c.addr)
	}()
	t.Cleanup(func() { cancel(); <-done })
	until(t, "the first copy", c.caughtUp(f))
	if copies.Load() != 1 || applied.Load() < 1 {
		t.Fatalf("copies %d, applied %d", copies.Load(), applied.Load())
	}
	before := applied.Load()
	until(t, "word while idle", func() bool { return applied.Load() >= before+3 })
	if at, ok := f.Position(); !ok || at != c.src.End() || sum(t, f.DB()+"-wal") != sum(t, c.path+"-wal") {
		t.Fatalf("idle messages changed the copy: %+v", at)
	}
}

// The leader knows a standby holds a file once the standby says so on
// connecting: sending it is not enough.
func TestServiceKnowsWhatAStandbyHolds(t *testing.T) {
	c := newCluster(t)
	list := []byte(`{"voters":[]}`)
	if err := os.WriteFile(filepath.Join(c.data, "controllers.json"), list, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := NewFollower(c.node("ctl-1", store.ControllerStandby), filepath.Join(t.TempDir(), "data"), c.log)
	if err != nil {
		t.Fatal(err)
	}
	follow := func() (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = f.Follow(ctx, c.addr)
		}()
		return func() { cancel(); <-done }
	}
	stop := follow()
	until(t, "the first copy", c.caughtUp(f))
	if c.svc.Holds("node_ctl-1", "controllers.json", list) {
		t.Error("counted as held before the standby said so")
	}
	stop()
	stop = follow() // as a standby does when the list changes
	defer stop()
	until(t, "the standby's word", func() bool { return c.svc.Holds("node_ctl-1", "controllers.json", list) })
	if c.svc.Holds("node_ctl-1", "controllers.json", []byte("another")) || c.svc.Holds("node_ctl-2", "controllers.json", list) {
		t.Error("held by the wrong standby, or the wrong contents")
	}
}

// A state file may be larger than one gRPC message holds by default (4 MB).
func TestLargeStateFileArrives(t *testing.T) {
	c := newCluster(t)
	big := bytes.Repeat([]byte("x"), 5<<20)
	if err := os.WriteFile(filepath.Join(c.data, "master.key"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	f, done := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the large file", func() bool {
		select {
		case err := <-done:
			t.Fatalf("the session ended: %v", err)
		default:
		}
		got, _ := os.ReadFile(filepath.Join(f.Dir, "master.key"))
		return bytes.Equal(got, big)
	})
}

// A leader whose power is cut says nothing more: the connection stays open and
// silent. The standby must give up on it soon, so that it can follow the next.
func TestStandbyGivesUpOnASilentLeader(t *testing.T) {
	c := newCluster(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var silent atomic.Bool
	pipe := func(dst, src net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 && !silent.Load() {
				if _, err := dst.Write(buf[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	leader := c.addr
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", leader)
			if err != nil {
				in.Close()
				return
			}
			t.Cleanup(func() { in.Close(); out.Close() })
			go pipe(out, in)
			go pipe(in, out)
		}
	}()
	c.addr = ln.Addr().String()
	f, done := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))
	silent.Store(true)
	select {
	case <-done:
	case <-time.After(25 * time.Second):
		t.Fatal("still on the silent connection after 25 s")
	}
}

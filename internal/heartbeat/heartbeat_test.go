package heartbeat

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func newSender(t *testing.T) (*Sender, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, err := secrets.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return New(st, box, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

// pings counts the calls an address received.
func pings(t *testing.T, status int) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/ping/secret-token", &n
}

func set(t *testing.T, s *Sender, url string) {
	t.Helper()
	if err := s.Set(context.Background(), url); err != nil {
		t.Fatal(err)
	}
}

func TestHealthyControllerSends(t *testing.T) {
	s, _ := newSender(t)
	url, n := pings(t, 200)
	set(t, s, url)
	s.Beat(context.Background())
	st := s.Status(context.Background())
	if n.Load() != 1 || st.LastSuccess == nil || st.LastError != "" {
		t.Fatalf("%d calls, %+v", n.Load(), st)
	}
}

func TestUnhealthyControllerStaysSilent(t *testing.T) {
	s, _ := newSender(t)
	url, n := pings(t, 200)
	set(t, s, url)
	s.Healthy = func(context.Context) error { return errors.New("services are not being reconciled") }
	s.Beat(context.Background())
	if st := s.Status(context.Background()); n.Load() != 0 || !strings.Contains(st.LastError, "not being reconciled") {
		t.Fatalf("%d calls, %+v", n.Load(), st)
	}
}

// A controller that stands aside (another one owns the cluster, or this is a
// restore rehearsal) must not say the platform is alive.
func TestStandbyDoesNotSend(t *testing.T) {
	s, _ := newSender(t)
	url, n := pings(t, 200)
	set(t, s, url)
	s.Standby = func() (string, bool) { return "replaced", true }
	s.Beat(context.Background())
	if err := s.Test(context.Background()); err == nil {
		t.Error("a test from a standby was sent")
	}
	if n.Load() != 0 {
		t.Fatalf("%d calls", n.Load())
	}
}

// Knowing the address is enough to fake a heartbeat.
func TestURLIsSealedAndNeverShown(t *testing.T) {
	ctx := context.Background()
	s, db := newSender(t)
	url, _ := pings(t, 500)
	set(t, s, url)
	if v, _, _ := db.GetSetting(ctx, settingURL); v == "" || strings.Contains(v, "secret-token") {
		t.Errorf("stored as %q", v)
	}
	err := s.Test(ctx)
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("test: %v", err)
	}
	s.Beat(ctx)
	st := s.Status(ctx)
	if !st.Configured || st.Host == "" || st.LastSuccess != nil || st.LastError == "" || strings.Contains(st.Host+st.LastError, "secret-token") {
		t.Errorf("%+v", st)
	}
	// An address that cannot be reached is not echoed either.
	set(t, s, "http://127.0.0.1:1/ping/secret-token")
	if err := s.Test(ctx); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("unreachable: %v", err)
	}
}

func TestSetChecksAndRemoves(t *testing.T) {
	ctx := context.Background()
	s, _ := newSender(t)
	for _, bad := range []string{"ftp://x/y", "not a url", "https://"} {
		if err := s.Set(ctx, bad); !errors.Is(err, ErrURL) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	url, n := pings(t, 200)
	set(t, s, url)
	s.Beat(ctx)
	set(t, s, "")
	s.Beat(ctx)
	if st := s.Status(ctx); n.Load() != 1 || st.Configured || st.LastSuccess != nil {
		t.Fatalf("%d calls after removing, %+v", n.Load(), st)
	}
}

func TestRunKeepsBeating(t *testing.T) {
	s, _ := newSender(t)
	url, n := pings(t, 200)
	set(t, s, url)
	s.Every = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	for end := time.Now().Add(5 * time.Second); n.Load() < 3 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if n.Load() < 3 {
		t.Fatalf("%d calls", n.Load())
	}
}

package nodepool

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/cloud"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A controller on standby creates and removes no cloud servers.
func TestStandbyChangesNoServers(t *testing.T) {
	ctx := context.Background()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(make([]byte, 32))
	m := &Manager{st: st, box: box, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp_1", Name: "hook", Type: "webhook",
		ConfigEnc: m.SealProvider("cp_1", cloud.Config{URL: srv.URL}), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m.Standby = func() (string, bool) { return "replaced", true }
	p, err := m.Provider(ctx, "cp_1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateServer(ctx, cloud.ServerSpec{Name: "w-1"}); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("create: %v", err)
	}
	if err := p.DeleteServer(ctx, "1"); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("delete: %v", err)
	}
	if calls != 0 {
		t.Errorf("the provider was called %d times", calls)
	}
}

// A controller on standby moves no floating IPs either.
func TestStandbyMovesNoAddresses(t *testing.T) {
	ctx := context.Background()
	moves := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		moves++
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(make([]byte, 32))
	m := &Manager{st: st, box: box, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp_1", Name: "hook", Type: "webhook",
		ConfigEnc: m.SealProvider("cp_1", cloud.Config{URL: srv.URL}), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m.Standby = func() (string, bool) { return "replaced", true }
	a, err := m.Addresses(ctx, "cp_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Move(ctx, "7", "srv-1"); !errors.Is(err, backup.ErrStandby) || moves != 0 {
		t.Errorf("standby moved an address: %v (%d calls)", err, moves)
	}
	if _, err := m.Addresses(ctx, "cp_nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown provider: %v", err)
	}
}

// Nor does it touch a provider load balancer's targets.
func TestStandbyChangesNoTargets(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _ := secrets.New(make([]byte, 32))
	m := &Manager{st: st, box: box, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "cp_1", Name: "h", Type: "hetzner",
		ConfigEnc: m.SealProvider("cp_1", cloud.Config{Token: "t", URL: "http://127.0.0.1:1"}), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	m.Standby = func() (string, bool) { return "replaced", true }
	b, err := m.BalancerProvider(ctx, "cp_1")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.SyncTargets(ctx, "7", nil); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("standby changed targets: %v", err)
	}
}

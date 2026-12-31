package certs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func newTestManager(t *testing.T, acme bool) (*Manager, *store.Store, *secrets.Box) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(make([]byte, 32))
	m := New(st, box, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), Config{ACME: acme})
	return m, st, box
}

func TestSelfSignedWhenACMEDisabled(t *testing.T) {
	m, _, _ := newTestManager(t, false)
	m.issue = func(context.Context, string) ([]byte, []byte, time.Time, error) {
		t.Fatal("ACME used while disabled")
		return nil, nil, time.Time{}, nil
	}
	m.SetHosts([]string{"b.example.com", "a.example.com", "a.example.com"})
	m.Reconcile(context.Background())
	l := m.List()
	if len(l) != 2 || l[0].Host != "a.example.com" || l[0].Status != StatusSelfSigned || len(m.Pairs()) != 2 {
		t.Fatalf("%+v", l)
	}
}

func TestIssueBackoffAndReload(t *testing.T) {
	ctx := context.Background()
	m, st, box := newTestManager(t, true)
	now := time.Unix(1_800_000_000, 0)
	m.now = func() time.Time { return now }
	calls := 0
	fail := errors.New("connection refused")
	m.issue = func(_ context.Context, host string) ([]byte, []byte, time.Time, error) {
		calls++
		if calls == 1 {
			return nil, nil, time.Time{}, fail
		}
		c, k, _, err := selfSigned(host, now)
		return c, k, now.Add(90 * 24 * time.Hour), err
	}
	m.SetHosts([]string{"x.example.com"})

	m.Reconcile(ctx) // placeholder + failed attempt
	v := m.List()[0]
	if v.Status != StatusFailed || v.Issuer != IssuerSelfSigned || v.NextAttemptAt == nil || calls != 1 || len(m.Pairs()) != 1 {
		t.Fatalf("after failure: %+v calls=%d", v, calls)
	}
	m.Reconcile(ctx) // still backing off
	if calls != 1 {
		t.Fatal("retried during backoff")
	}
	if err := m.Renew(ctx, "x.example.com"); err != nil {
		t.Fatal(err)
	}
	m.Reconcile(ctx)
	if v := m.List()[0]; v.Status != StatusValid || v.Issuer != IssuerACME || calls != 2 {
		t.Fatalf("after renew: %+v", v)
	}
	m.Reconcile(ctx) // not due
	if calls != 2 {
		t.Fatal("renewed a fresh certificate")
	}
	if err := m.Renew(ctx, "other.example.com"); !errors.Is(err, ErrUnknownHost) {
		t.Fatal(err)
	}

	// A new manager loads the stored certificate and key.
	m2 := New(st, box, nil, m.log, Config{ACME: true})
	if err := m2.Load(ctx); err != nil {
		t.Fatal(err)
	}
	m2.SetHosts([]string{"x.example.com"})
	if p := m2.Pairs(); len(p) != 1 || p[0].KeyPEM != m.Pairs()[0].KeyPEM {
		t.Fatal("reload lost the key")
	}
}

// A certificate of a name nothing uses would report its failure for ever.
func TestUnusedCertificatesAreForgotten(t *testing.T) {
	ctx := context.Background()
	m, st, _ := newTestManager(t, true)
	now := time.Unix(1_800_000_000, 0)
	m.now = func() time.Time { return now }
	m.cfg.RenewBefore = 30 * 24 * time.Hour
	m.issue = func(_ context.Context, host string) ([]byte, []byte, time.Time, error) {
		if host == "good.example.com" {
			c, k, _, err := selfSigned(host, now)
			return c, k, now.Add(90 * 24 * time.Hour), err
		}
		return nil, nil, time.Time{}, errors.New("no DNS record")
	}
	hosts := func() (out []string) {
		recs, err := st.ListCertificates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			out = append(out, r.Host)
		}
		slices.Sort(out)
		if n := len(m.cache); n != len(out) {
			t.Fatalf("%d in memory, %v stored", n, out)
		}
		return out
	}
	all := []string{"bad.example.com", "good.example.com", "live.example.com"}
	m.SetHosts(all)
	m.Reconcile(ctx)
	if got := hosts(); !slices.Equal(got, all) {
		t.Fatal(got)
	}
	m.SetHosts(nil) // not known yet: nothing is judged unused
	m.Reconcile(ctx)
	if got := hosts(); !slices.Equal(got, all) {
		t.Fatal(got)
	}
	m.SetHosts([]string{"live.example.com"})
	m.Reconcile(ctx)
	// A fresh certificate is kept for the name's return; issuing is rate limited.
	if got := hosts(); !slices.Equal(got, []string{"good.example.com", "live.example.com"}) {
		t.Fatal(got)
	}
	now = now.Add(70 * 24 * time.Hour)
	m.Reconcile(ctx)
	if got := hosts(); !slices.Equal(got, []string{"live.example.com"}) {
		t.Fatal(got)
	}
}

func TestFailedCertificateCoveredByARequestedOneIsForgotten(t *testing.T) {
	ctx := context.Background()
	m, st, _ := newTestManager(t, true)
	m.issue = func(context.Context, string) ([]byte, []byte, time.Time, error) {
		return nil, nil, time.Time{}, errors.New("no DNS record")
	}
	m.SetHosts([]string{"shop.example.test"})
	m.Reconcile(ctx)
	pki := newPKI(t)
	leaf, key := pki.leaf(t, time.Now().AddDate(1, 0, 0), "*.example.test")
	if _, err := m.Import(ctx, ImportInput{Chain: pemOf(leaf, pki.inter), Key: string(encodeKey(key))}); err != nil {
		t.Fatal(err)
	}
	m.Reconcile(ctx)
	recs, err := st.ListCertificates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || !recs[0].Managed {
		t.Fatalf("%+v", recs)
	}
}

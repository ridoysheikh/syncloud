package certs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby orders no certificates, by itself or when asked.
func TestStandbyOrdersNoCertificates(t *testing.T) {
	ctx := context.Background()
	m, _, _ := newTestManager(t, true)
	m.issue = func(context.Context, string) ([]byte, []byte, time.Time, error) {
		t.Error("an order was placed on standby")
		return nil, nil, time.Time{}, errors.New("no")
	}
	m.Standby = func() (string, bool) { return "replaced", true }
	m.SetHosts([]string{"a.example.com"})
	m.Reconcile(ctx)
	if l := m.List(); len(l) != 1 || len(m.Pairs()) != 1 {
		t.Fatalf("the host still gets a placeholder: %+v", l)
	}
	if _, err := m.Request(ctx, RequestInput{Names: []string{"b.example.com"}}); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("request: %v", err)
	}
	if err := m.Renew(ctx, "a.example.com"); !errors.Is(err, backup.ErrStandby) {
		t.Errorf("renew: %v", err)
	}
}

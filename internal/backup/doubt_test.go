package backup

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// A controller that cannot find out whether it still owns the cluster acts
// when that is likely (a short outage), and holds back when it is not: the
// storage refuses its key, or it comes back after a long time.
func TestOwnershipThatCannotBeConfirmed(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, _ := newTestManager(t)
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, m, OwnerOwned)
	held := func(m *Manager) (bool, bool) {
		_, standby := m.Standby()
		_, silent := m.Silenced()
		return standby, silent
	}
	// Its key is refused: nothing is written outside, notifications still go.
	s.Deny("InvalidAccessKeyId")
	if _, err := m.CheckOwner(ctx); err == nil {
		t.Fatal("no error")
	}
	if standby, silent := held(m); !standby || silent {
		t.Errorf("key refused: standby %v, silenced %v", standby, silent)
	}
	if reason, _ := m.Standby(); !strings.Contains(reason, "refuses") {
		t.Errorf("reason %q", reason)
	}
	s.Deny("")
	check(t, m, OwnerOwned)
	if standby, _ := held(m); standby {
		t.Error("held after the key works again")
	}
	// A restart during a short outage carries on…
	restart := func(after time.Duration) *Manager {
		n := NewManager(m.st, m.box, m.dataDir, nil, m.log)
		if err := n.Load(ctx); err != nil {
			t.Fatal(err)
		}
		n.cfg.Endpoint = "http://127.0.0.1:1"
		n.now = func() time.Time { return time.Now().Add(after) }
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, _ = n.CheckOwner(cctx)
		return n
	}
	if standby, _ := held(restart(time.Minute)); standby {
		t.Error("held after a short outage")
	}
	// …one that comes back much later waits until it knows.
	if standby, _ := held(restart(3 * time.Hour)); !standby {
		t.Error("a controller back after hours acts without knowing it still owns the cluster")
	}
}

// The address is never written over another controller's claim.
func TestAddressNotPublishedOverATakeover(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	first, _ := newTestManager(t)
	if err := first.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, first, OwnerOwned)
	next := restoredFrom(t, first, s)
	if err := WriteClaim(next.dataDir); err != nil {
		t.Fatal(err)
	}
	check(t, next, OwnerClaimed)
	ca, _ := pki.LoadOrCreateCA(t.TempDir())
	// The old one has not looked at the marker since.
	if err := first.PublishAddress(ctx, ctladdr.Address{Controller: "old"}, ca.Sign); !errors.Is(err, ErrStandby) {
		t.Errorf("%v", err)
	}
	if _, ok := s.Get("backups", "prod/syncloud-cluster/address.json"); ok {
		t.Error("written")
	}
	if id, err := ControllerID(next.dataDir); err != nil || id == "" || id != marker(t, next).ControllerID {
		t.Errorf("controller ID %q %v", id, err)
	}
}

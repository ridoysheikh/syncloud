package backup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// The owner writes its address to the storage, signed, and hands agents a
// link to read it; a replaced controller does neither.
func TestPublishAddress(t *testing.T) {
	ctx := context.Background()
	s := s3test.New(t, "backups")
	m, _ := newTestManager(t)
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	where := ctladdr.Address{Gateways: []ctladdr.Endpoint{{Address: "203.0.113.50:7443"}}, Controller: "https://dash"}
	if err := m.PublishAddress(ctx, where, ca.Sign); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("without storage: %v", err)
	}
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, m, OwnerOwned)
	if err := m.PublishAddress(ctx, where, ca.Sign); err != nil {
		t.Fatal(err)
	}
	b, ok := s.Get("backups", "prod/syncloud-cluster/address.json")
	if !ok {
		t.Fatalf("not written: %v", s.Keys("backups"))
	}
	got, err := ctladdr.Open(b, ca.CertPEM)
	id, _, _ := m.st.GetSetting(ctx, settingCluster)
	if err != nil || got.ClusterID != id || got.Epoch != 1 || got.IssuedAt.IsZero() || got.Controller != "https://dash" {
		t.Errorf("%+v %v", got, err)
	}
	url, cluster, expires, err := m.AddressLink(ctx)
	if err != nil || cluster != id || !strings.Contains(url, "address.json") || !strings.Contains(url, "X-Amz-Expires=604800") || time.Until(expires) < 6*24*time.Hour {
		t.Fatalf("link %s %s %v %v", url, cluster, expires, err)
	}
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); res.StatusCode != 200 || string(body) != string(b) {
		t.Errorf("read through the link: %d", res.StatusCode)
	}
	m.setStandby("replaced")
	before := s.Keys("backups")
	where.Controller = "https://old"
	if err := m.PublishAddress(ctx, where, ca.Sign); !errors.Is(err, ErrStandby) {
		t.Errorf("on standby: %v", err)
	}
	if _, _, _, err := m.AddressLink(ctx); !errors.Is(err, ErrStandby) {
		t.Errorf("a link on standby: %v", err)
	}
	if after, _ := s.Get("backups", "prod/syncloud-cluster/address.json"); string(after) != string(b) || len(s.Keys("backups")) != len(before) {
		t.Error("written on standby")
	}
}

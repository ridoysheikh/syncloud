package ctladdr

import (
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/pki"
)

func TestSignedByTheClusterCA(t *testing.T) {
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := Address{ClusterID: "clu_1", Epoch: 2, IssuedAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC),
		Gateways: []Endpoint{{Address: "203.0.113.50:7443"}}, Controller: "https://x"}
	b, err := Seal(a, ca.Sign)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(b, ca.CertPEM)
	if err != nil || got.ClusterID != "clu_1" || got.Epoch != 2 || !got.IssuedAt.Equal(a.IssuedAt) || got.Gateways[0].Address != "203.0.113.50:7443" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := Open(b, other.CertPEM); err == nil {
		t.Error("another CA's signature was accepted")
	}
	forged := []byte(string(b[:len(b)/2]) + "x" + string(b[len(b)/2+1:]))
	if _, err := Open(forged, ca.CertPEM); err == nil {
		t.Error("a changed file was accepted")
	}
	if _, err := Open([]byte("{}"), ca.CertPEM); err == nil {
		t.Error("an unsigned file was accepted")
	}
}

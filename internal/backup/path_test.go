package backup

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/pki"
	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// Backups go to a storage under a path, and agents can read the address link.
func TestStorageUnderAPath(t *testing.T) {
	ctx := context.Background()
	s := s3test.NewSigned(t, "/storage/v1/s3", "SK", "backups")
	m, _ := newTestManager(t)
	if err := m.SetConfig(ctx, s3Config(s, "prod")); err != nil {
		t.Fatal(err)
	}
	check(t, m, OwnerOwned)
	ca, err := pki.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.PublishAddress(ctx, ctladdr.Address{Controller: "https://dash"}, ca.Sign); err != nil {
		t.Fatal(err)
	}
	link, _, _, err := m.AddressLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || len(b) == 0 {
		t.Fatalf("link %s: %d %s", link, res.StatusCode, b)
	}
}

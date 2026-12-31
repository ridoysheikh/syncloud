package s3

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestEndpointUnderAPath(t *testing.T) {
	ctx := context.Background()
	srv := s3test.NewSigned(t, "/storage/v1/s3", "SK", "media")
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(make([]byte, 32))
	m := New(st, box)
	e, err := m.Put(ctx, "", EndpointInput{Name: "supa", URL: srv.URL + "/", AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if e.URL != srv.URL {
		t.Fatalf("stored %q, want %q", e.URL, srv.URL)
	}
	if bs, err := m.Buckets(ctx, "supa"); err != nil || len(bs) != 1 {
		t.Fatalf("buckets: %v %v", bs, err)
	}
}

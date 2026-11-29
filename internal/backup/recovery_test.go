package backup

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func newTestManager(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	box, _, err := secrets.LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return NewManager(st, box, dir, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

// Hand-entered keys become a registered connection, so everything else can
// be backed up to the same storage with them.
func TestHandEnteredKeysBecomeConnection(t *testing.T) {
	ctx := context.Background()
	m, st := newTestManager(t)
	conns := []Creds{{ID: "s3e_0", Name: "recovery", URL: "http://other:9000", AccessKeyID: "X"}}
	m.Connections = func(context.Context) ([]Creds, error) { return conns, nil }
	m.Connection = func(_ context.Context, ref string) (Creds, error) {
		for _, c := range conns {
			if c.ID == ref || c.Name == ref {
				return c, nil
			}
		}
		return Creds{}, store.ErrNotFound
	}
	var got Creds
	m.Register = func(_ context.Context, c Creds) (string, error) {
		got = c
		c.ID = "s3e_new"
		conns = append(conns, c)
		return c.ID, nil
	}
	c, err := m.adopt(ctx, Config{Endpoint: "https://s3.example.com", Region: "eu", Bucket: "b", Prefix: "p", AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "recovery-2" || got.URL != "https://s3.example.com" || got.SecretAccessKey != "SK" || !got.PathStyle || got.Region != "eu" {
		t.Errorf("registered %+v", got)
	}
	if c.EndpointID != "s3e_new" || c.Bucket != "b" || c.Prefix != "p" {
		t.Errorf("config %+v", c)
	}
	// Without a way to register, the keys stay as entered.
	m.Register = nil
	if c, _ := m.adopt(ctx, Config{Endpoint: "https://s3.example.com", AccessKeyID: "AK"}); c.EndpointID != "" {
		t.Errorf("adopted without Register: %+v", c)
	}
	_ = st
}

func TestRecoveryStorage(t *testing.T) {
	m, _ := newTestManager(t)
	if _, ok := m.Recovery(); ok {
		t.Error("recovery storage without backups")
	}
	m.cfg = &Config{Endpoint: "https://s3", AccessKeyID: "AK", Bucket: "b"}
	if _, ok := m.Recovery(); ok {
		t.Error("recovery storage from hand-entered keys")
	}
	m.cfg = &Config{EndpointID: "s3e_1", Bucket: "b", Prefix: "team/prod"}
	s, ok := m.Recovery()
	if !ok || s.EndpointID != "s3e_1" || s.Bucket != "b" || s.Path("syncloud-pg", "db_1") != "team/prod/syncloud-pg/db_1" {
		t.Errorf("%+v %v", s, ok)
	}
	if (Storage{Bucket: "b"}).Path("syncloud-pg", "db_1") != "syncloud-pg/db_1" {
		t.Error("an empty prefix")
	}
}

func TestInsideCluster(t *testing.T) {
	nodes := []string{"203.0.113.7", "172.22.0.3"}
	for url, want := range map[string]bool{
		"http://127.0.0.1:9000":                               true,
		"http://localhost:9000":                               true,
		"http://10.91.2.4:9000":                               true,
		"http://10.90.0.1:9000":                               true,
		"http://minio.production.shop.syncloud.internal:9000": true,
		"https://203.0.113.7:9000":                            true,
		"http://172.22.0.3:9000":                              true,
		"https://s3.eu-central-1.amazonaws.com":               false,
		"https://abc.r2.cloudflarestorage.com":                false,
		"http://172.22.0.9:9000":                              false,
	} {
		if got := InsideCluster(url, nodes); got != want {
			t.Errorf("%s: %v", url, got)
		}
	}
}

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

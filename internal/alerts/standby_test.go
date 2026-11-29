package alerts

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A controller on standby sends no notifications.
func TestStandbySendsNothing(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, `ok`)
	}))
	defer srv.Close()
	m, _ := newTestManager(t)
	m.Standby = func() (string, bool) { return "replaced", true }
	err := m.send(context.Background(), "webhook", ChannelConfig{URL: srv.URL}, Notification{Kind: "test"})
	if !errors.Is(err, backup.ErrStandby) || calls != 0 {
		t.Errorf("%v, %d calls", err, calls)
	}
}

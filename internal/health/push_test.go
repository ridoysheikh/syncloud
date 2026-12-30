package health

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Uptime checks are written the way every other metric is, so that a
// standby gets its copy.
func TestUptimeIsWrittenThroughImport(t *testing.T) {
	var got string
	m := &Monitor{cfg: Config{VictoriaMetricsURL: "http://127.0.0.1:1", Import: func(_ context.Context, text string) error {
		got = text
		return nil
	}}}
	m.push(context.Background(), store.Service{ID: "svc_1", Project: "shop", Environment: "production", Name: "web"}, Check{OK: true, At: time.UnixMilli(1000)})
	if !strings.Contains(got, `syncloud_uptime_up{service_id="svc_1",project="shop",environment="production",service="web"} 1 1000`) {
		t.Errorf("imported %q", got)
	}
}

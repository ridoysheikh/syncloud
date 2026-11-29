package dr

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/regstorage"
)

// On standby the controller is shown as at risk with the reason, and nothing
// is turned on or moved.
func TestStandbyIsShownAndChangesNothing(t *testing.T) {
	ctx := context.Background()
	m, b, d, r, _ := newTest(time.Now())
	b.standby = "another controller took over"
	d.unprotected = []string{"db_1"}
	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverDisk}}
	m.Tick(ctx)
	if len(d.tried) != 0 || len(r.starts) != 0 {
		t.Errorf("changed: %v %v", d.tried, r.starts)
	}
	if it := byKind(m.Items(ctx), "controller"); it.State != StateAtRisk || !strings.Contains(it.Reason, "took over") {
		t.Errorf("%+v", it)
	}
}

package dr

import (
	"context"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/regstorage"
)

func TestHeldTurnsNothingOn(t *testing.T) {
	m, _, d, r, _ := newTest(time.Now())
	d.unprotected = []string{"db_1"}
	r.st = regstorage.Status{Target: regstorage.Target{Driver: regstorage.DriverDisk}}
	m.Hold = func(string) bool { return true }
	m.Tick(context.Background())
	if len(d.tried) != 0 || len(r.starts) != 0 {
		t.Errorf("changed: %v %v", d.tried, r.starts)
	}
}

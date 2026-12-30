package dbs

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

var fiveHere = backup.Storage{EndpointID: "s3e_1", Bucket: "b", Prefix: "p"}

func TestChangedDataIsCopiedWithinFiveMinutes(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		ago  time.Duration
		mark string
		want bool
	}{
		"written to":           {5 * time.Minute, "3@100", true},
		"written to, too soon": {4 * time.Minute, "3@100", false},
		"saved since":          {5 * time.Minute, "0@200", true},
		"as it was":            {5 * time.Minute, "1@100", false},
	} {
		at := now.Add(-c.ago)
		r := snapRecord{At: &at, Store: &fiveHere, Changes: "1@100"}
		if got := snapshotDue(Spec{Persistence: "aof"}, r, fiveHere, now, c.mark); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Nothing written, nothing sent: an idle database costs no requests.
func TestIdleMakesNoExtraRequests(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := now
	r := snapRecord{At: &at, Store: &fiveHere, Changes: "0@100"}
	for d := time.Duration(0); d < 14*24*time.Hour; d += 5 * time.Minute {
		if snapshotDue(Spec{Persistence: "aof"}, r, fiveHere, now.Add(d), "0@100") {
			t.Fatalf("copied again after %v with nothing written", d)
		}
	}
}

func TestSlowCopiesWaitLonger(t *testing.T) {
	for took, want := range map[int]time.Duration{0: 5 * time.Minute, 60: 5 * time.Minute, 90: 15 * time.Minute, 600: 100 * time.Minute} {
		if got := snapshotInterval(snapRecord{TookSeconds: took}); got != want {
			t.Errorf("a copy of %d s: next after %v, want %v", took, got, want)
		}
	}
}

func TestFailedCopyRetriesThenWaits(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		failures int
		ago      time.Duration
		want     bool
	}{
		"once":          {1, 6 * time.Minute, true},
		"again at once": {1, 2 * time.Minute, false},
		"three times":   {3, 30 * time.Minute, false},
		"an hour on":    {3, time.Hour, true},
	} {
		tried := now.Add(-c.ago)
		r := snapRecord{TriedAt: &tried, Error: "boom", Failures: c.failures}
		if got := snapshotDue(Spec{Persistence: "aof"}, r, fiveHere, now, "1@1"); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// The newest twelve stay, and older ones are thinned to one per window.
func TestRecentCopiesThenOnePerWindow(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var names []string
	for i := range 288 { // a day of copies, five minutes apart
		names = append(names, snapshotName(start.Add(time.Duration(i)*5*time.Minute)))
	}
	drop := pruneSnapshots(append(slices.Clone(names), "other.txt"), 28, 6*time.Hour)
	var kept []string
	for _, n := range names {
		if !slices.Contains(drop, n) {
			kept = append(kept, n)
		}
	}
	want := []string{}
	for _, h := range []int{0, 6, 12, 18} {
		want = append(want, snapshotName(start.Add(time.Duration(h)*time.Hour)))
	}
	want = append(want, names[len(names)-12:]...)
	if !slices.Equal(kept, want) || slices.Contains(drop, "other.txt") {
		t.Fatalf("kept %v", kept)
	}
	// Running it again on what is left removes nothing.
	if again := pruneSnapshots(kept, 28, 6*time.Hour); len(again) != 0 {
		t.Errorf("thinned further: %v", again)
	}
	// Keep bounds both the recent and the older ones.
	if got := len(names) - len(pruneSnapshots(names, 2, 6*time.Hour)); got != 4 {
		t.Error(fmt.Sprint("keep 2 leaves ", got))
	}
}

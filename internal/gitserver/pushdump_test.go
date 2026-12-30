package gitserver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// The daily dumps and the ones taken after pushes are kept apart: a busy day
// of pushes does not push out last week.
func TestPushDumpsKeepSix(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var daily, pushed []string
	for i := range 9 {
		daily = append(daily, dumpName(start.AddDate(0, 0, i)))
		pushed = append(pushed, pushDumpName(start.AddDate(0, 0, 8).Add(time.Duration(i+1)*10*time.Minute)))
	}
	drop := pruneDumps(append(append([]string{"other"}, daily...), pushed...))
	slices.Sort(drop)
	want := append(append([]string{}, daily[:2]...), pushed[:3]...)
	slices.Sort(want)
	if !slices.Equal(drop, want) {
		t.Fatalf("drop %v", drop)
	}
	if !isDump(pushed[0]) || !isPushDump(pushed[0]) || isPushDump(daily[0]) {
		t.Error("names are not told apart")
	}
}

func TestDumpDue(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	for name, c := range map[string]struct {
		dailyAt, at      time.Time
		daily, afterPush bool
	}{
		"never":              {time.Time{}, time.Time{}, true, false},
		"a day old":          {ago(25 * time.Hour), ago(10 * time.Minute), true, false},
		"just dumped":        {ago(time.Hour), ago(2 * time.Minute), false, false},
		"some minutes since": {ago(time.Hour), ago(4 * time.Minute), false, true},
	} {
		if daily, push := dumpDue(c.dailyAt, c.at, now, 20*time.Second); daily != c.daily || push != c.afterPush {
			t.Errorf("%s: daily %v, push %v", name, daily, push)
		}
	}
}

// A dump holds the whole server: one that takes minutes is not repeated after
// every push.
func TestSlowDumpsSpaceOut(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	if _, push := dumpDue(ago(time.Hour), ago(10*time.Minute), now, 2*time.Minute); push {
		t.Error("a two-minute dump again after ten minutes")
	}
	if _, push := dumpDue(ago(time.Hour), ago(20*time.Minute), now, 2*time.Minute); !push {
		t.Error("a two-minute dump not again after twenty minutes")
	}
	if daily, _ := dumpDue(ago(25*time.Hour), ago(time.Minute), now, time.Hour); !daily {
		t.Error("the daily dump waits for nothing")
	}
}

func TestPushSinceDumpIsSeen(t *testing.T) {
	out := ""
	var script string
	m := &Manager{openFn: func(cmd []string) (<-chan *agentv1.ExecOutput, func(), error) {
		script = cmd[len(cmd)-1]
		ch := make(chan *agentv1.ExecOutput, 2)
		ch <- &agentv1.ExecOutput{Data: []byte(out)}
		ch <- &agentv1.ExecOutput{Exited: true}
		close(ch)
		return ch, func() {}, nil
	}}
	if changed, err := m.pushedSinceDump(context.Background()); err != nil || changed {
		t.Fatalf("nothing pushed: %v %v", changed, err)
	}
	if !strings.Contains(script, "-newer "+dumpMarker) || !strings.Contains(script, repositoryDir) {
		t.Errorf("script: %s", script)
	}
	out = repositoryDir + "/app/site.git/refs/heads\n"
	if changed, err := m.pushedSinceDump(context.Background()); err != nil || !changed {
		t.Fatalf("pushed: %v %v", changed, err)
	}
}

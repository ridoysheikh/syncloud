package netcfg

import (
	"errors"
	"strings"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Names that do not resolve are reported; the node still runs its tasks.
func TestDNSFailureIsReportedNotFatal(t *testing.T) {
	m, err := New(t.TempDir(), nil, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	m.noteDNS(errors.New("address already in use"))
	m.noteApplied(&agentv1.NetworkConfig{Generation: 7})
	st := m.Status()
	if st.GetGeneration() != 7 || !strings.Contains(st.GetError(), "address already in use") {
		t.Fatalf("generation %d, error %q", st.GetGeneration(), st.GetError())
	}
	if err := m.Ready(); err != nil {
		t.Fatal(err)
	}
	m.noteDNS(nil)
	if got := m.Status().GetError(); got != "" {
		t.Fatalf("after it recovers: %q", got)
	}
}

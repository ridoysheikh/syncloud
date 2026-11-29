package gitserver

import (
	"testing"

	"github.com/ridoysheikh/syncloud/internal/domain"
)

// While a move copies the server, nothing outside reaches it and its
// container is made anew, which ends pushes under way.
func TestFrozen(t *testing.T) {
	frozen := false
	m := &Manager{Frozen: func() bool { return frozen }, Endpoints: func() domain.Endpoints { return domain.Endpoints{BaseDomain: "example.com"} }}
	m.s.Enabled = true
	if m.PublicHost() == "" || m.PublicHost() != m.Host() || m.Config().Frozen {
		t.Fatalf("normally: %q %q %+v", m.PublicHost(), m.Host(), m.Config())
	}
	frozen = true
	if m.PublicHost() != "" || !m.Config().Frozen || m.Host() == "" {
		t.Errorf("frozen: %q %q %+v", m.PublicHost(), m.Host(), m.Config())
	}
}

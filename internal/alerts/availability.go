package alerts

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Risk is a weak point that would cause an outage (Monitoring → Readiness).
type Risk struct {
	Key, Label, Message string
	// Accepted: somebody said to leave it as it is.
	Accepted bool
}

// settingAvailability marks that what was weak when this alert type arrived
// has been summed up, rather than sent finding by finding.
const settingAvailability = "alerts.availability_summed"

var errNotSummed = errors.New("still collecting what is already at risk")

func (m *Manager) observeAvailability(ctx context.Context, r Rule) ([]observation, error) {
	if m.Sources.Availability == nil {
		return nil, errors.New("readiness is not available")
	}
	risks, err := m.Sources.Availability(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]observation, 0, len(risks))
	for _, x := range risks {
		out = append(out, observation{key: x.Key, label: x.Label, message: x.Message, quiet: x.Accepted})
	}
	_, summed, err := m.st.GetSetting(ctx, settingAvailability)
	if err != nil {
		return nil, err
	}
	if summed {
		return out, nil
	}
	return out, m.sumUp(ctx, r, out)
}

// sumUp waits as long as a finding has to last, then sends what is at risk
// already as one message and starts those alerts as sent.
func (m *Manager) sumUp(ctx context.Context, r Rule, obs []observation) error {
	now := m.now()
	m.mu.Lock()
	if m.summingSince.IsZero() {
		m.summingSince = now
	}
	since := m.summingSince
	if m.states[r.ID] == nil {
		m.states[r.ID] = map[string]*store.AlertState{}
	}
	cur := m.states[r.ID]
	m.mu.Unlock()
	if now.Sub(since).Seconds() < float64(r.ForSeconds) {
		return errNotSummed
	}
	var lines []string
	for _, o := range obs {
		if o.quiet {
			continue
		}
		s := &store.AlertState{RuleID: r.ID, Key: o.key, State: "firing", Since: since.UTC(), Label: o.label, Message: o.message}
		cur[o.key] = s
		if err := m.st.PutAlertState(ctx, *s); err != nil {
			return err
		}
		lines = append(lines, "- "+o.label+": "+o.message)
	}
	if err := m.st.SetSetting(ctx, settingAvailability, now.UTC().Format("2006-01-02T15:04:05Z")); err != nil {
		return err
	}
	if n := len(lines); n > 0 {
		label := fmt.Sprintf("%d weak points", n)
		if n == 1 {
			label = "1 weak point"
		}
		m.notify(ctx, r, "event", store.AlertState{RuleID: r.ID, Key: "availability-summary", Label: label,
			Message: "These would cause an outage (Monitoring → Readiness):\n" + strings.Join(lines, "\n")})
	}
	return nil
}

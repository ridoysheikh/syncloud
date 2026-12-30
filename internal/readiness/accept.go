package readiness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// Settings is where acceptances are kept.
type Settings interface {
	GetSetting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

const settingAccepted = "readiness.accepted"

// Acceptance is somebody's decision to leave a weak point as it is.
type Acceptance struct {
	Severity string `json:"severity"` // how bad it was then
	// What somebody needs to be shown the finding, kept so that stopping can
	// be checked after the finding is gone.
	Action   string    `json:"action"`
	Resource string    `json:"resource"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	// GoneSince: since when the finding has not been there.
	GoneSince *time.Time `json:"goneSince,omitempty"`
}

// forgetAfter is how long a finding must stay away before its acceptance
// ends, so that one that flickers is not asked about again.
const forgetAfter = time.Hour

// Acceptances are the accepted risks, by finding key.
type Acceptances struct {
	st Settings
	mu sync.Mutex // one change at a time
}

func NewAcceptances(st Settings) *Acceptances { return &Acceptances{st: st} }

func (a *Acceptances) all(ctx context.Context) (map[string]Acceptance, error) {
	out := map[string]Acceptance{}
	v, ok, err := a.st.GetSetting(ctx, settingAccepted)
	if err != nil || !ok {
		return out, err
	}
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("accepted risks: %w", err)
	}
	return out, nil
}

// Mark sets Accepted on the findings somebody accepted and that have not got
// worse since.
func (a *Acceptances) Mark(ctx context.Context, findings []Finding) ([]Finding, error) {
	all, err := a.all(ctx)
	if err != nil {
		return findings, err
	}
	for i, f := range findings {
		if x, ok := all[f.Key]; ok && !Higher(f.Severity, x.Severity) {
			findings[i].Accepted = true
		}
	}
	return findings, nil
}

// Seen is told every finding of a complete look. An acceptance whose finding
// has stayed away for forgetAfter ends.
func (a *Acceptances) Seen(ctx context.Context, findings []Finding, now time.Time) error {
	there := map[string]bool{}
	for _, f := range findings {
		there[f.Key] = true
	}
	return a.change(ctx, func(all map[string]Acceptance) {
		for key, x := range all {
			switch {
			case there[key]:
				x.GoneSince = nil
			case x.GoneSince == nil:
				at := now.UTC()
				x.GoneSince = &at
			case now.Sub(*x.GoneSince) >= forgetAfter:
				delete(all, key)
				continue
			}
			all[key] = x
		}
	})
}

// Get is the acceptance of the finding called key.
func (a *Acceptances) Get(ctx context.Context, key string) (Acceptance, bool, error) {
	all, err := a.all(ctx)
	x, ok := all[key]
	return x, ok, err
}

// Accept leaves f as it is, for as long as it does not get worse.
func (a *Acceptances) Accept(ctx context.Context, f Finding, by string) error {
	return a.change(ctx, func(all map[string]Acceptance) {
		all[f.Key] = Acceptance{Severity: f.Severity, Action: f.Action, Resource: f.Resource, By: by, At: time.Now().UTC()}
	})
}

// Undo stops accepting the finding called key.
func (a *Acceptances) Undo(ctx context.Context, key string) error {
	return a.change(ctx, func(all map[string]Acceptance) { delete(all, key) })
}

func (a *Acceptances) change(ctx context.Context, change func(map[string]Acceptance)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	all, err := a.all(ctx)
	if err != nil {
		return err
	}
	before, err := json.Marshal(all)
	if err != nil {
		return err
	}
	change(all)
	b, err := json.Marshal(all)
	if err != nil || bytes.Equal(before, b) {
		return err // nothing to write
	}
	return a.st.SetSetting(ctx, settingAccepted, string(b))
}

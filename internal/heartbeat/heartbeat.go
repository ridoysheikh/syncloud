// Package heartbeat calls an address you choose while the controller is
// healthy. Whoever watches that address (a ping service, the watchdog) tells
// you when the calls stop, which the cluster cannot do once it is dead.
package heartbeat

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	// Every is the time between calls.
	Every = 60 * time.Second

	settingURL  = "heartbeat.url"  // sealed: knowing it is enough to fake a call
	settingLast = "heartbeat.last" // the last call that was answered
)

var seal = []byte("heartbeat-url")

// ErrURL refuses an address that cannot be called.
var ErrURL = errors.New("the address must be an http(s) URL")

// Status is what the dashboard shows. The address itself is never returned.
type Status struct {
	Configured  bool       `json:"configured"`
	Host        string     `json:"host,omitempty"`
	LastSuccess *time.Time `json:"lastSuccess,omitempty"`
	LastError   string     `json:"lastError,omitempty"`
}

// Sender makes the calls. Only the leader runs one.
type Sender struct {
	// Healthy is nil or says why the platform is not working: then no call is
	// made, so that the watcher notices.
	Healthy func(context.Context) error
	// Standby is nil or says that this controller stands aside (another one
	// owns the cluster, or this is a restore rehearsal).
	Standby func() (string, bool)
	Every   time.Duration

	st     *store.Store
	box    *secrets.Box
	log    *slog.Logger
	client *http.Client

	lastError lockedString
}

func New(st *store.Store, box *secrets.Box, log *slog.Logger) *Sender {
	return &Sender{st: st, box: box, log: log, Every: Every, client: &http.Client{Timeout: 10 * time.Second}}
}

// Set saves the address to call ("" removes it).
func (s *Sender) Set(ctx context.Context, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return ErrURL
		}
		raw = base64.StdEncoding.EncodeToString(s.box.Seal([]byte(raw), seal))
	}
	// The former address's successes say nothing about this one.
	s.lastError.set("")
	if err := s.st.DeleteSetting(ctx, settingLast); err != nil {
		return err
	}
	if raw == "" {
		return s.st.DeleteSetting(ctx, settingURL)
	}
	return s.st.SetSetting(ctx, settingURL, raw)
}

// address is the URL to call ("" = none).
func (s *Sender) address(ctx context.Context) (string, error) {
	v, ok, err := s.st.GetSetting(ctx, settingURL)
	if err != nil || !ok {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return "", err
	}
	b, err = s.box.Open(b, seal)
	return string(b), err
}

// Status reports whether calls are being answered.
func (s *Sender) Status(ctx context.Context) Status {
	out := Status{LastError: s.lastError.get()}
	addr, err := s.address(ctx)
	if err != nil {
		return Status{LastError: err.Error()}
	}
	if addr == "" {
		return Status{}
	}
	out.Configured = true
	if u, err := url.Parse(addr); err == nil {
		out.Host = u.Host
	}
	if v, ok, err := s.st.GetSetting(ctx, settingLast); err == nil && ok {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			out.LastSuccess = &t
		}
	}
	return out
}

// Test makes one call now, healthy or not: it tries the address.
func (s *Sender) Test(ctx context.Context) error {
	addr, err := s.address(ctx)
	if err != nil {
		return err
	}
	if addr == "" {
		return errors.New("no heartbeat address is set")
	}
	return s.call(ctx, addr)
}

// Beat makes the call of one interval, if the platform is healthy.
func (s *Sender) Beat(ctx context.Context) {
	addr, err := s.address(ctx)
	if err != nil {
		s.note(err)
		return
	}
	if addr == "" {
		return
	}
	if s.Healthy != nil {
		if err := s.Healthy(ctx); err != nil {
			s.note(fmt.Errorf("not sent, the platform is not healthy: %w", err))
			return
		}
	}
	s.note(s.call(ctx, addr))
}

// note keeps the last failure, logging it when it changes.
func (s *Sender) note(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg != s.lastError.get() && msg != "" {
		s.log.Warn("heartbeat", "err", msg)
	}
	s.lastError.set(msg)
}

// call reports errors without the address: it is a secret, and errors are
// shown and logged.
func (s *Sender) call(ctx context.Context, addr string) error {
	if s.Standby != nil {
		if reason, held := s.Standby(); held {
			return errors.New("not sent, this controller is on standby: " + reason)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return ErrURL
	}
	req.Header.Set("User-Agent", "SynCloud-Heartbeat")
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("request to %s failed: %w", req.URL.Host, ue.Err)
		}
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s answered HTTP %d", req.URL.Host, resp.StatusCode)
	}
	return s.st.SetSetting(ctx, settingLast, time.Now().UTC().Format(time.RFC3339))
}

// Run calls now and then every interval, until ctx ends.
func (s *Sender) Run(ctx context.Context) {
	t := time.NewTicker(s.Every)
	defer t.Stop()
	for {
		s.Beat(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

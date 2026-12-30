// Package watchdog asks SynCloud clusters and other web addresses whether
// they answer, from a machine outside them, and says so through alert
// channels when one stays silent.
package watchdog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/miekg/dns"

	"github.com/ridoysheikh/syncloud/internal/notify"
)

// UserAgent names the watchdog's questions, so that a cluster knows it is
// being watched.
const UserAgent = "SynCloud-Watchdog"

const (
	// Every is the time between questions, After how long a target stays
	// silent before someone is told: upgrades and take-overs are shorter.
	Every = 30 * time.Second
	After = 3 * time.Minute

	maxPending = 100
)

// resolvers are asked when no target answers, to tell a dead target from a
// watchdog that lost its own internet.
var resolvers = []string{"1.1.1.1:53", "8.8.8.8:53", "9.9.9.9:53"}

// public tells an address on the internet from one on this machine or its
// network, which answers with or without the internet.
var public = func(ip net.IP) bool { return ip.IsGlobalUnicast() && !ip.IsPrivate() }

// Target is an address that should answer. A SynCloud cluster's is
// https://<dashboard>/api/v1/system/health.
type Target struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Channel is where the alerts go: the channel types of SynCloud's alerts.
type Channel struct {
	Type string `json:"type"`
	notify.ChannelConfig
}

// Config is what a watchdog watches and whom it tells.
type Config struct {
	Targets  []Target
	Every    time.Duration // 0 = Every
	After    time.Duration // 0 = After
	Channels []Channel
}

// Parse reads a configuration file: {"targets":[…],"channels":[…],"every":"30s","after":"3m"}.
func Parse(b []byte) (Config, error) {
	var in struct {
		Targets  []Target  `json:"targets"`
		Channels []Channel `json:"channels"`
		Every    string    `json:"every"`
		After    string    `json:"after"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Config{}, fmt.Errorf("the configuration is not valid: %w", err)
	}
	c := Config{Targets: in.Targets, Channels: in.Channels}
	for _, d := range []struct {
		name, in string
		out      *time.Duration
	}{{"every", in.Every, &c.Every}, {"after", in.After, &c.After}} {
		if d.in == "" {
			continue
		}
		v, err := time.ParseDuration(d.in)
		if err != nil || v < time.Second {
			return Config{}, fmt.Errorf("%s must be a duration like 30s or 3m", d.name)
		}
		*d.out = v
	}
	return c, nil
}

type state struct {
	downSince time.Time
	alerted   bool
}

type pending struct {
	n  notify.Notification
	to []Channel // those that have not taken it yet
}

// Watchdog watches the targets of one configuration.
type Watchdog struct {
	// Online and Send are replaced in tests.
	Online func(context.Context) bool
	Send   func(context.Context, Channel, notify.Notification) error

	cfg     Config
	log     *slog.Logger
	client  *http.Client
	states  []state
	pending []pending
}

// New checks the configuration.
func New(cfg Config, log *slog.Logger) (*Watchdog, error) {
	if len(cfg.Targets) == 0 {
		return nil, errors.New("at least one target is needed")
	}
	if len(cfg.Channels) == 0 {
		return nil, errors.New("at least one channel is needed, or nobody is told")
	}
	names := map[string]bool{}
	for _, t := range cfg.Targets {
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("target %q: url must be an http(s) URL", t.Name)
		}
		if t.Name == "" || names[t.Name] {
			return nil, errors.New("every target needs a name of its own")
		}
		names[t.Name] = true
	}
	for i := range cfg.Channels {
		c := &cfg.Channels[i]
		if _, err := c.Validate(c.Type); err != nil {
			return nil, fmt.Errorf("channel %d: %w", i+1, err)
		}
		if c.Type == "email" && c.SMTPHost == "" {
			return nil, fmt.Errorf("channel %d: the watchdog needs its own smtpHost and from for email", i+1)
		}
	}
	if cfg.Every <= 0 {
		cfg.Every = Every
	}
	if cfg.After <= 0 {
		cfg.After = After
	}
	return &Watchdog{
		cfg: cfg, log: log, client: &http.Client{Timeout: 10 * time.Second}, states: make([]state, len(cfg.Targets)),
		Online: func(ctx context.Context) bool { return online(ctx, resolvers) || reachable(ctx, cfg.Channels) },
		Send: func(ctx context.Context, c Channel, n notify.Notification) error {
			return notify.Send(ctx, c.Type, c.ChannelConfig, n)
		},
	}, nil
}

// online reports whether any resolver answers at all.
func online(ctx context.Context, servers []string) bool {
	q := new(dns.Msg)
	q.SetQuestion(".", dns.TypeNS)
	c := &dns.Client{Timeout: 3 * time.Second}
	for _, s := range servers {
		if _, _, err := c.ExchangeContext(ctx, q, s); err == nil {
			return true
		}
	}
	return false
}

// reachable reports whether the server of any channel takes a connection:
// some networks drop DNS to outside servers, and whoever can be told shows
// just as well that there is an internet.
func reachable(ctx context.Context, channels []Channel) bool {
	d := net.Dialer{Timeout: 3 * time.Second}
	for _, c := range channels {
		host, port := server(c)
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			continue
		}
		for _, ip := range ips {
			if !public(ip) {
				continue
			}
			if conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port)); err == nil {
				conn.Close()
				return true
			}
		}
	}
	return false
}

// server is where a channel's messages go.
func server(c Channel) (host, port string) {
	address := c.URL
	switch c.Type {
	case "email":
		return c.SMTPHost, strconv.Itoa(c.SMTPPort)
	case "telegram":
		address = notify.TelegramAPI
	}
	u, err := url.Parse(address)
	if err != nil {
		return "", ""
	}
	port = u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return u.Hostname(), port
}

// WarnIfBlind says so when nothing shows that this machine is online: when
// every target stops answering then, nobody is told.
func (w *Watchdog) WarnIfBlind(ctx context.Context) {
	if !w.Online(ctx) {
		w.log.Warn("cannot tell whether this machine is online: no outside DNS server (1.1.1.1, 8.8.8.8 or 9.9.9.9, UDP 53) and no channel answers. " +
			"While that lasts, nobody is told when every target stops answering")
	}
}

// ask is nil when the address answers without an error status.
func (w *Watchdog) ask(ctx context.Context, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := w.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	if resp.StatusCode >= 400 {
		return fmt.Errorf("it answers HTTP %d %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	return nil
}

// Step asks every target once and returns what there is to tell.
func (w *Watchdog) Step(ctx context.Context, now time.Time) []notify.Notification {
	errs := make([]error, len(w.cfg.Targets))
	var wg sync.WaitGroup
	for i, t := range w.cfg.Targets {
		wg.Go(func() { errs[i] = w.ask(ctx, t.URL) })
	}
	wg.Wait()
	if !slices.Contains(errs, nil) && !w.Online(ctx) {
		// Our own internet is down: nothing is known about the targets.
		for i := range w.states {
			if !w.states[i].alerted {
				w.states[i].downSince = time.Time{}
			}
		}
		w.log.Warn("no target and no resolver answers: the watchdog is offline")
		return nil
	}
	var out []notify.Notification
	for i, t := range w.cfg.Targets {
		s := &w.states[i]
		n := notify.Notification{Rule: "Watchdog", Severity: "critical", Instance: t.Name, At: now, URL: t.URL}
		switch err := errs[i]; {
		case err != nil && s.downSince.IsZero():
			s.downSince = now
			w.log.Warn("no answer", "target", t.Name, "err", err)
		case err != nil && !s.alerted && now.Sub(s.downSince) >= w.cfg.After-time.Second: // tickers jitter
			s.alerted = true
			n.Kind = "firing"
			n.Message = fmt.Sprintf("%s has not answered for %s: %s", t.Name, now.Sub(s.downSince).Round(time.Second), err)
			out = append(out, n)
		case err == nil:
			if s.alerted {
				n.Kind = "resolved"
				n.Message = fmt.Sprintf("%s answers again after %s", t.Name, now.Sub(s.downSince).Round(time.Second))
				out = append(out, n)
			}
			*s = state{}
		}
	}
	return out
}

// Tick takes one step and delivers: a channel that does not take a message
// gets it again next time.
func (w *Watchdog) Tick(ctx context.Context, now time.Time) {
	for _, n := range w.Step(ctx, now) {
		w.log.Info("alert", "status", n.Kind, "target", n.Instance)
		w.pending = append(w.pending, pending{n: n, to: w.cfg.Channels})
	}
	if extra := len(w.pending) - maxPending; extra > 0 {
		w.pending = w.pending[extra:]
	}
	var keep []pending
	for _, p := range w.pending {
		var failed []Channel
		for _, c := range p.to {
			if err := w.Send(ctx, c, p.n); err != nil {
				w.log.Warn("send the alert", "channel", c.Type, "err", err)
				failed = append(failed, c)
			}
		}
		if len(failed) > 0 {
			keep = append(keep, pending{n: p.n, to: failed})
		}
	}
	w.pending = keep
}

// Run watches until ctx ends.
func (w *Watchdog) Run(ctx context.Context) {
	w.WarnIfBlind(ctx)
	t := time.NewTicker(w.cfg.Every)
	defer t.Stop()
	for {
		w.Tick(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

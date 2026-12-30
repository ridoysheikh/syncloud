package watchdog

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/ridoysheikh/syncloud/internal/notify"
)

// site is a web address that can be switched off.
func site(t *testing.T) (string, *atomic.Bool) {
	t.Helper()
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &down
}

type rig struct {
	w      *Watchdog
	now    time.Time
	online bool
	sent   []notify.Notification
	broken bool // the channel takes nothing
}

func newRig(t *testing.T, targets ...Target) *rig {
	t.Helper()
	w, err := New(Config{Targets: targets, Channels: []Channel{{Type: "webhook", ChannelConfig: notify.ChannelConfig{URL: "https://hooks.example.com/x"}}}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{w: w, now: time.Unix(10_000, 0), online: true}
	w.Online = func(context.Context) bool { return r.online }
	w.Send = func(_ context.Context, _ Channel, n notify.Notification) error {
		if r.broken {
			return errors.New("channel down")
		}
		r.sent = append(r.sent, n)
		return nil
	}
	return r
}

// run steps every 30 s for d.
func (r *rig) run(d time.Duration) {
	for end := r.now.Add(d); !r.now.After(end); r.now = r.now.Add(30 * time.Second) {
		r.w.Tick(context.Background(), r.now)
	}
}

func (r *rig) kinds() string {
	var out []string
	for _, n := range r.sent {
		out = append(out, n.Kind+" "+n.Instance)
	}
	return strings.Join(out, ", ")
}

func TestThreeMinutesThenOneAlert(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	r.run(time.Minute)
	down.Store(true)
	r.run(150 * time.Second)
	if r.kinds() != "" {
		t.Fatalf("before three minutes: %s", r.kinds())
	}
	r.run(10 * time.Minute)
	if r.kinds() != "firing prod" {
		t.Fatalf("got %q", r.kinds())
	}
	if n := r.sent[0]; n.Severity != "critical" || !strings.Contains(n.Message, "503") {
		t.Errorf("%+v", n)
	}
}

// A planned upgrade takes the dashboard away for a moment.
func TestShortOutageIsQuiet(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	for range 5 {
		down.Store(true)
		r.run(time.Minute)
		down.Store(false)
		r.run(time.Minute)
	}
	if r.kinds() != "" {
		t.Fatalf("got %q", r.kinds())
	}
}

func TestRecoveryMessage(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	down.Store(true)
	r.run(5 * time.Minute)
	down.Store(false)
	r.run(5 * time.Minute)
	if r.kinds() != "firing prod, resolved prod" {
		t.Fatalf("got %q", r.kinds())
	}
	if !strings.Contains(r.sent[1].Message, "after 5m") {
		t.Errorf("how long: %q", r.sent[1].Message)
	}
}

func TestOwnOutageIsSilent(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	down.Store(true)
	r.online = false
	r.run(30 * time.Minute)
	if r.kinds() != "" {
		t.Fatalf("while the watchdog is offline: %s", r.kinds())
	}
	// Back online: the time it could not see does not count.
	r.online = true
	r.run(150 * time.Second)
	if r.kinds() != "" {
		t.Fatalf("right after coming back online: %s", r.kinds())
	}
	r.run(2 * time.Minute)
	if r.kinds() != "firing prod" {
		t.Fatalf("got %q", r.kinds())
	}
}

// One address answering shows the watchdog is online: no resolver is asked.
func TestOnlyTheDeadTargetIsReported(t *testing.T) {
	good, _ := site(t)
	bad, down := site(t)
	down.Store(true)
	r := newRig(t, Target{Name: "good", URL: good}, Target{Name: "bad", URL: bad})
	r.online = false
	r.run(5 * time.Minute)
	if r.kinds() != "firing bad" {
		t.Fatalf("got %q", r.kinds())
	}
}

func TestUndeliveredAlertIsSentAgain(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	down.Store(true)
	r.broken = true
	r.run(6 * time.Minute)
	r.broken = false
	r.run(3 * time.Minute)
	if r.kinds() != "firing prod" {
		t.Fatalf("got %q", r.kinds())
	}
}

func TestConfigIsChecked(t *testing.T) {
	ok := Target{Name: "a", URL: "https://a.example.com"}
	hook := Channel{Type: "webhook", ChannelConfig: notify.ChannelConfig{URL: "https://h.example.com"}}
	for name, c := range map[string]Config{
		"no target":              {Channels: []Channel{hook}},
		"no channel":             {Targets: []Target{ok}},
		"bad address":            {Targets: []Target{{Name: "a", URL: "ftp://x"}}, Channels: []Channel{hook}},
		"two targets, one name":  {Targets: []Target{ok, ok}, Channels: []Channel{hook}},
		"unknown channel":        {Targets: []Target{ok}, Channels: []Channel{{Type: "pigeon"}}},
		"email without a server": {Targets: []Target{ok}, Channels: []Channel{{Type: "email", ChannelConfig: notify.ChannelConfig{To: []string{"a@example.com"}}}}},
	} {
		if _, err := New(c, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseConfig(t *testing.T) {
	c, err := Parse([]byte(`{"targets":[{"name":"prod","url":"https://c.example.com/api/v1/system/health"}],"after":"5m",
		"channels":[{"type":"telegram","botToken":"t","chatId":"1"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.After != 5*time.Minute || c.Every != 0 || c.Targets[0].Name != "prod" || c.Channels[0].BotToken != "t" {
		t.Errorf("%+v", c)
	}
	if _, err := Parse([]byte(`{"targets":[],"aftre":"5m"}`)); err == nil {
		t.Error("a misspelt field is accepted")
	}
}

// A resolver that answers at all shows the watchdog is online.
func TestOnlineAsksTheResolvers(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &dns.Server{PacketConn: pc, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(q)
		_ = w.WriteMsg(m)
	})}
	go func() { _ = srv.ActivateAndServe() }()
	t.Cleanup(func() { _ = srv.Shutdown() })
	ctx := context.Background()
	if !online(ctx, []string{"127.0.0.1:1", pc.LocalAddr().String()}) {
		t.Error("an answering resolver: offline")
	}
	if online(ctx, []string{"127.0.0.1:1"}) {
		t.Error("nothing answers: online")
	}
}

// Checks come from a ticker, so the one due at three minutes can be a few
// milliseconds early: it must not wait for the next one.
func TestAnEarlyTickStillCounts(t *testing.T) {
	url, down := site(t)
	r := newRig(t, Target{Name: "prod", URL: url})
	down.Store(true)
	r.w.Tick(context.Background(), r.now)
	r.w.Tick(context.Background(), r.now.Add(3*time.Minute-5*time.Millisecond))
	if r.kinds() != "firing prod" {
		t.Fatalf("got %q", r.kinds())
	}
}

// Some networks drop DNS to outside servers. A channel that can be reached
// shows just as well that there is an internet to tell someone over.
func TestAReachableChannelMeansOnline(t *testing.T) {
	was, wasPublic := resolvers, public
	t.Cleanup(func() { resolvers, public = was, wasPublic })
	resolvers = []string{"127.0.0.1:1"}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var logs bytes.Buffer
	w, err := New(Config{Targets: []Target{{Name: "prod", URL: "http://127.0.0.1:1"}},
		Channels: []Channel{{Type: "webhook", ChannelConfig: notify.ChannelConfig{URL: "http://" + ln.Addr().String() + "/hook"}}}},
		slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// A relay on this machine or its network says nothing about the internet.
	if w.Online(ctx) {
		t.Error("a channel on the loopback address counts")
	}
	w.WarnIfBlind(ctx)
	if !strings.Contains(logs.String(), "cannot tell whether this machine is online") {
		t.Errorf("no warning: %q", logs.String())
	}

	public = func(net.IP) bool { return true }
	logs.Reset()
	if !w.Online(ctx) {
		t.Error("the channel answers: offline")
	}
	w.WarnIfBlind(ctx)
	if logs.Len() > 0 {
		t.Errorf("warned while online: %q", logs.String())
	}
	ln.Close()
	if w.Online(ctx) {
		t.Error("nothing answers: online")
	}
}

package fanout

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// store is a fake VictoriaMetrics or VictoriaLogs: it keeps what it was sent.
type store struct {
	mu   sync.Mutex
	got  []string // "path body"
	fail bool
}

func (s *store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	s.got = append(s.got, r.URL.RequestURI()+" "+string(b))
}

func (s *store) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func serve(t *testing.T, h http.Handler) *httptest.Server {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

func run(t *testing.T, w *Writer) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// A second store that hangs or is gone costs the first one nothing.
func TestSecondStoreNeverBlocks(t *testing.T) {
	first := &store{}
	release := make(chan struct{})
	hang := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release) })
	w := &Writer{Local: serve(t, first).URL, Second: func() (*http.Client, string, string, bool) {
		return http.DefaultClient, hang.URL, "s1", true
	}}
	run(t, w)
	start := time.Now()
	for range 100 {
		if err := w.Post(context.Background(), "/api/v1/import/prometheus", []byte("up 1\n")); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > 2*time.Second || len(first.all()) != 100 {
		t.Fatalf("the first store took %d writes in %s", len(first.all()), took)
	}
	// Only the first store's failure is the caller's.
	first.fail = true
	if err := w.Post(context.Background(), "/api/v1/import/prometheus", []byte("up 1\n")); err == nil {
		t.Error("a failing first store went unnoticed")
	}
}

// With the queue full the oldest goes, and the gap is told.
func TestQueueDropsOldest(t *testing.T) {
	second := &store{fail: true}
	up := serve(t, second).URL
	var mu sync.Mutex
	var states []State
	w := &Writer{Local: serve(t, &store{}).URL, Limit: 3 * 8, Retry: 10 * time.Millisecond,
		Second:  func() (*http.Client, string, string, bool) { return http.DefaultClient, up, "s1", true },
		Changed: func(s State) { mu.Lock(); states = append(states, s); mu.Unlock() },
	}
	run(t, w)
	for _, n := range []string{"1", "2", "3", "4", "5", "6"} {
		if err := w.Post(context.Background(), "/p", []byte("sample "+n)); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now()
	second.mu.Lock()
	second.fail = false
	second.mu.Unlock()
	until(t, "the queue to drain", func() bool {
		got := second.all()
		return len(got) > 0 && got[len(got)-1] == "/p sample 6"
	})
	if got := second.all(); !slices.Equal(got, []string{"/p sample 4", "/p sample 5", "/p sample 6"}) {
		t.Errorf("sent %v", got)
	}
	until(t, "the gap to be told", func() bool {
		s := w.State()
		return s.Node == "s1" && !s.Gap.IsZero() && !s.Since.Before(s.Gap) && s.Since.Before(before.Add(5*time.Second))
	})
	mu.Lock()
	defer mu.Unlock()
	if len(states) == 0 || states[len(states)-1] != w.State() {
		t.Errorf("told %+v, is %+v", states, w.State())
	}
}

// What the second store already holds counts from when it first got it,
// also after the leader restarted.
func TestSinceOutlivesARestart(t *testing.T) {
	up := serve(t, &store{}).URL
	then := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	var node atomic.Value
	node.Store("s1")
	w := &Writer{Local: up, Was: State{Node: "s1", Since: then},
		Second: func() (*http.Client, string, string, bool) { return http.DefaultClient, up, node.Load().(string), true }}
	run(t, w)
	_ = w.Post(context.Background(), "/p", []byte("x"))
	until(t, "the copy", func() bool { return w.State().Node == "s1" })
	if got := w.State().Since; !got.Equal(then) {
		t.Errorf("since %s, want %s", got, then)
	}
	// Another standby starts empty.
	node.Store("s2")
	_ = w.Post(context.Background(), "/p", []byte("y"))
	until(t, "the other standby", func() bool { s := w.State(); return s.Node == "s2" && s.Since.After(then.Add(30*time.Minute)) })
}

// The standby that takes over reads what the leader wrote to it from its own
// stores, and it accepts nothing else.
func TestTakeoverReadsItsOwnStore(t *testing.T) {
	leaderVM, standbyVM, standbyVL := &store{}, &store{}, &store{}
	receiver := serve(t, Receiver(serve(t, standbyVM).URL, serve(t, standbyVL).URL))
	second := func(prefix string) func() (*http.Client, string, string, bool) {
		return func() (*http.Client, string, string, bool) {
			return http.DefaultClient, receiver.URL + prefix, "s1", true
		}
	}
	metrics := &Writer{Local: serve(t, leaderVM).URL, Second: second(MetricsPath)}
	logs := &Writer{Local: serve(t, &store{}).URL, Second: second(LogsPath)}
	run(t, metrics)
	run(t, logs)
	if err := metrics.Post(context.Background(), "/api/v1/import/prometheus?extra_label=edge%3Dctl-0", []byte("up 1\n")); err != nil {
		t.Fatal(err)
	}
	if err := logs.Post(context.Background(), "/insert/jsonline?_msg_field=_msg", []byte(`{"_msg":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	until(t, "both copies", func() bool { return len(standbyVM.all()) == 1 && len(standbyVL.all()) == 1 })
	if got, want := standbyVM.all()[0], leaderVM.all()[0]; got != want {
		t.Errorf("standby got %q, leader %q", got, want)
	}
	if got := standbyVL.all()[0]; !strings.HasPrefix(got, "/insert/jsonline?_msg_field=_msg ") {
		t.Errorf("logs: %q", got)
	}
	for _, path := range []string{MetricsPath + "/api/v1/admin/tsdb/delete_series", LogsPath + "/select/logsql/query", "/other"} {
		resp, err := http.Post(receiver.URL+path, "text/plain", strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}

// Package fanout keeps a second copy of metrics and logs: each write goes to
// the local store, then to a queue for a standby controller's (Phase 30g).
// The second store never slows the first.
package fanout

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The paths a standby's Receiver serves each store under.
const (
	MetricsPath = "/metrics"
	LogsPath    = "/logs"
)

const (
	queueLimit = 64 << 20
	retryEvery = 5 * time.Second
)

// State is what the second store holds.
type State struct {
	Node string // the standby being written to ("" none yet)
	// Since is from when it has everything the first one got.
	Since time.Time
	// Gap is where the last dropped data ended (zero: nothing was dropped).
	Gap time.Time
}

// Writer sends each request to the local store and queues it for the second
// one.
type Writer struct {
	Local string
	// Second is the standby written to: a client, the base URL there and the
	// server's name. ok is false when there is none.
	Second func() (client *http.Client, base, node string, ok bool)
	// Changed is told when State changed (nil: nobody).
	Changed func(State)
	// Was is the State when the program started.
	Was State
	// Limit and Retry default to 64 MB and 5 s.
	Limit  int
	Retry  time.Duration
	Client *http.Client // for the local store (nil: a 30 s client)

	mu      sync.Mutex
	queue   []request
	size    int
	dropped int // requests ever dropped from the front
	state   *State
	wake    chan struct{}
}

type request struct {
	path string
	body []byte
	at   time.Time
}

// Post writes body to path of the local store; only its failure is returned.
func (w *Writer) Post(ctx context.Context, path string, body []byte) error {
	client := w.Client
	if client == nil {
		client = defaultClient
	}
	err := post(ctx, client, w.Local+path, path, body)
	if w.Second == nil {
		return err
	}
	// Queued also when the first store failed: the second may take it.
	w.mu.Lock()
	limit := w.Limit
	if limit == 0 {
		limit = queueLimit
	}
	w.queue = append(w.queue, request{path: path, body: bytes.Clone(body), at: time.Now()})
	w.size += len(body)
	lost := false
	for w.size > limit && len(w.queue) > 1 {
		w.size -= len(w.queue[0].body)
		w.queue[0] = request{}
		w.queue = w.queue[1:]
		w.dropped++
		lost = true
	}
	var told *State
	if lost {
		s := w.load()
		s.Since = w.queue[0].at.UTC() // the oldest that will still arrive
		s.Gap = s.Since
		c := *s
		told = &c
	}
	wake := w.signal()
	w.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
	if told != nil && w.Changed != nil && told.Node != "" {
		w.Changed(*told)
	}
	return err
}

var defaultClient = &http.Client{Timeout: 30 * time.Second}

func post(ctx context.Context, client *http.Client, url, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if strings.HasPrefix(path, "/insert/") { // VictoriaLogs
		req.Header.Set("Content-Type", "application/stream+json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(b))
	}
	return nil
}

// State reports what the second store holds.
func (w *Writer) State() State {
	w.mu.Lock()
	defer w.mu.Unlock()
	return *w.load()
}

func (w *Writer) load() *State {
	if w.state == nil {
		s := w.Was
		w.state = &s
	}
	return w.state
}

func (w *Writer) signal() chan struct{} {
	if w.wake == nil {
		w.wake = make(chan struct{}, 1)
	}
	return w.wake
}

// Run sends the queue to the second store, in order, until ctx ends.
func (w *Writer) Run(ctx context.Context) {
	retry := w.Retry
	if retry == 0 {
		retry = retryEvery
	}
	w.mu.Lock()
	wake := w.signal()
	w.mu.Unlock()
	for ctx.Err() == nil {
		w.mu.Lock()
		var next request
		var at int
		ok := len(w.queue) > 0
		if ok {
			next, at = w.queue[0], w.dropped
		}
		w.mu.Unlock()
		if !ok {
			select {
			case <-wake:
			case <-ctx.Done():
			}
			continue
		}
		client, base, node, ok := w.Second()
		var err error
		if ok {
			err = post(ctx, client, base+next.path, next.path, next.body)
		}
		if !ok || err != nil {
			select {
			case <-time.After(retry):
			case <-ctx.Done():
			}
			continue
		}
		w.mu.Lock()
		if at == w.dropped { // still at the front
			w.size -= len(next.body)
			w.queue[0] = request{}
			w.queue = w.queue[1:]
			w.dropped++
		}
		s := w.load()
		changed := s.Node != node
		if changed {
			if s.Node != "" {
				*s = State{} // another standby starts empty
			}
			s.Node, s.Since = node, next.at.UTC()
		}
		now := *s
		w.mu.Unlock()
		if changed && w.Changed != nil {
			w.Changed(now)
		}
	}
}

// Receiver is what a standby serves to the leader: writes into its own
// stores, and nothing else.
func Receiver(metricsURL, logsURL string) http.Handler {
	mux := http.NewServeMux()
	for pattern, target := range map[string]string{
		MetricsPath + "/api/v1/import/prometheus": metricsURL,
		LogsPath + "/insert/jsonline":             logsURL,
	} {
		prefix := MetricsPath
		if strings.HasPrefix(pattern, LogsPath) {
			prefix = LogsPath
		}
		mux.HandleFunc("POST "+pattern, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, queueLimit))
			if err != nil {
				http.Error(w, "read", http.StatusBadRequest)
				return
			}
			path := strings.TrimPrefix(r.URL.RequestURI(), prefix)
			if err := post(r.Context(), defaultClient, target+path, path, body); err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	return mux
}

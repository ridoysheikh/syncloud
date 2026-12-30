package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A change is answered only after it was confirmed (copied to a standby);
// reads and refusals are answered at once.
func TestChangesAreConfirmedBeforeTheAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		method string
		handle func(http.ResponseWriter)
		waits  bool
	}{
		"a change":            {"POST", func(w http.ResponseWriter) { w.WriteHeader(201) }, true},
		"a body only":         {"PUT", func(w http.ResponseWriter) { _, _ = w.Write([]byte("{}")) }, true},
		"nothing written":     {"DELETE", func(http.ResponseWriter) {}, true},
		"a read":              {"GET", func(w http.ResponseWriter) { w.WriteHeader(200) }, false},
		"a refused change":    {"POST", func(w http.ResponseWriter) { w.WriteHeader(400) }, false},
		"a failed change":     {"PATCH", func(w http.ResponseWriter) { w.WriteHeader(500) }, false},
		"redirect after save": {"POST", func(w http.ResponseWriter) { w.WriteHeader(303) }, true},
	} {
		rec := httptest.NewRecorder()
		calls, sentEarly := 0, false
		s := &Server{confirm: func(context.Context) {
			calls++
			sentEarly = rec.Body.Len() > 0 || rec.Flushed
		}}
		s.confirmed(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { c.handle(w) })).
			ServeHTTP(rec, httptest.NewRequest(c.method, "/api/v1/x", nil))
		want := 0
		if c.waits {
			want = 1
		}
		if calls != want || sentEarly {
			t.Errorf("%s: confirmed %d times (want %d), answer sent early: %v", name, calls, want, sentEarly)
		}
	}
}

package move

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func oldController(t *testing.T, calls *[]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Move SYN-MOVE-T" || r.Header.Get("X-Move-Receiver") != "new" {
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error":{"code":"unauthorized","message":"the move token is not valid"}}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		*calls = append(*calls, strings.TrimSpace(r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/cluster-move/handover")+" "+string(b)))
		switch {
		case strings.HasSuffix(r.URL.Path, "/backup"):
			w.Write([]byte("bundle"))
		case strings.HasSuffix(r.URL.Path, "/prepare") && strings.Contains(string(b), "busy"):
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"error":{"code":"conflict","message":"a build is under way: wait for it to finish"}}`)
		case r.Method == http.MethodGet && !strings.HasSuffix(r.URL.Path, "/backup"):
			json.NewEncoder(w).Encode(map[string]any{"version": "1.2.0", "move": map[string]any{"state": "ready", "step": "waiting"}, "positions": map[string]string{"db_1": "0/5"}})
		case strings.HasSuffix(r.URL.Path, "/commit"):
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":{"code":"conflict","message":"the move is not open any more"}}`)
		default:
			json.NewEncoder(w).Encode(map[string]any{"version": "1.2.0", "move": map[string]any{"state": "ready", "step": "waiting"}})
		}
	})
}

func TestClient(t *testing.T) {
	ctx := context.Background()
	var calls []string
	srv := httptest.NewTLSServer(oldController(t, &calls))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	c := Client{URL: srv.URL + "/", Token: "SYN-MOVE-T", Receiver: "new", Pin: pin}

	s, err := c.Status(ctx)
	if err != nil || s.Version != "1.2.0" || s.Move.State != Ready || s.Move.Step != "waiting" {
		t.Fatalf("status: %+v %v", s, err)
	}
	if b, err := c.Backup(ctx); err != nil || string(b) != "bundle" {
		t.Fatalf("backup: %q %v", b, err)
	}
	if err := c.Prepare(ctx, "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	if s.Positions["db_1"] != "0/5" {
		t.Errorf("positions: %v", s.Positions)
	}
	if err := c.Copy(ctx, "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	var checks *ChecksError
	if err := c.Prepare(ctx, "busy"); !errors.As(err, &checks) || !strings.Contains(err.Error(), "build") {
		t.Errorf("checks refused: %v", err)
	}
	if err := c.Report(ctx, "restoring", ""); err != nil {
		t.Fatal(err)
	}
	err = c.Commit(ctx)
	if !errors.Is(err, ErrNotOpen) || !strings.Contains(err.Error(), "not open") {
		t.Errorf("a refused commit: %v", err)
	}
	want := []string{"GET", "GET /backup", `POST /prepare {"address":"203.0.113.9"}`, `POST /copy {"address":"203.0.113.9"}`, `POST /prepare {"address":"busy"}`, `POST /report {"problem":"","step":"restoring"}`, "POST /commit"}
	if !slices.Equal(calls, want) {
		t.Errorf("calls\n got %q\nwant %q", calls, want)
	}
	calls = nil
	bad := c
	bad.Token = "SYN-MOVE-WRONG"
	if _, err := bad.Status(ctx); !errors.Is(err, ErrToken) {
		t.Errorf("a wrong token: %v", err)
	}

	// The server must be the pinned one, or have a certificate that checks.
	for name, p := range map[string]string{"another pin": "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", "no pin": ""} {
		x := c
		x.Pin = p
		if _, err := x.Status(ctx); err == nil || errors.Is(err, ErrToken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(calls) != 0 {
		t.Errorf("the token reached a server that was not checked: %v", calls)
	}
}

func TestClientRefusesPlainHTTPAndRedirects(t *testing.T) {
	ctx := context.Background()
	var calls []string
	srv := httptest.NewServer(oldController(t, &calls))
	defer srv.Close()
	c := Client{URL: srv.URL, Token: "SYN-MOVE-T", Receiver: "new"}
	if _, err := c.Status(ctx); err == nil || !strings.Contains(err.Error(), "https") || len(calls) != 0 {
		t.Errorf("plain HTTP: %v %v", err, calls)
	}
	c.AllowHTTP = true
	if _, err := c.Status(ctx); err != nil {
		t.Errorf("allowed: %v", err)
	}
	calls = nil
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+r.URL.Path, http.StatusFound)
	}))
	defer away.Close()
	c.URL = away.URL
	if _, err := c.Status(ctx); err == nil || len(calls) != 0 {
		t.Errorf("a redirect was followed: %v %v", err, calls)
	}
	for _, u := range []string{"", "ftp://x", "old.example.com"} {
		c.URL = u
		if _, err := c.Status(ctx); err == nil {
			t.Errorf("%q was accepted", u)
		}
	}
}

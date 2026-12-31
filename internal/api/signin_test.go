package api

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
)

// login signs in from its own address, so only the account limit applies.
func (e *testEnv) login(t *testing.T, ip, email, password, otp string) (int, string) {
	t.Helper()
	resp, body := e.do(t, "POST", "/api/v1/auth/login",
		map[string]string{"email": email, "password": password, "otp": otp},
		map[string]string{"X-Forwarded-For": ip})
	return resp.StatusCode, errCode(body)
}

func clock(at *time.Time) func(*Options) {
	return func(o *Options) { o.Now = func() time.Time { return *at } }
}

func enroll(t *testing.T, e *testEnv, at time.Time) string {
	t.Helper()
	resp, body := e.do(t, "POST", "/api/v1/iam/mfa", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("begin MFA: %d %v", resp.StatusCode, body)
	}
	secret := body["secret"].(string)
	code, _ := auth.TOTPCode(secret, at)
	if resp, body := e.do(t, "POST", "/api/v1/iam/mfa/enable", map[string]string{"code": code}, nil); resp.StatusCode != 200 {
		t.Fatalf("enable MFA: %d %v", resp.StatusCode, body)
	}
	return secret
}

func TestAccountLocksAfterRepeatedFailures(t *testing.T) {
	at := time.Now()
	e := newEnv(t, clock(&at))
	e.setupRoot(t)

	for _, email := range []string{"root@example.com", "nobody@example.com"} {
		for i := range 5 {
			if st, _ := e.login(t, fmt.Sprintf("10.0.0.%d", i), email, "wrong-password-here", ""); st != 401 {
				t.Fatalf("%s attempt %d: %d", email, i+1, st)
			}
		}
		if st, code := e.login(t, "10.0.0.99", email, pw, ""); st != 429 || code != CodeRateLimited {
			t.Fatalf("%s after five failures: %d %s", email, st, code)
		}
	}
	at = at.Add(16 * time.Minute)
	if st, _ := e.login(t, "10.0.1.1", "ROOT@example.com", pw, ""); st != 200 {
		t.Fatalf("after the lock ran out: %d", st)
	}
}

func TestSignInClearsFailures(t *testing.T) {
	e := newEnv(t)
	e.setupRoot(t)
	for round := range 2 {
		for i := range 4 {
			e.login(t, fmt.Sprintf("10.%d.0.%d", round, i), "root@example.com", "wrong-password-here", "")
		}
		if st, _ := e.login(t, fmt.Sprintf("10.%d.1.1", round), "root@example.com", pw, ""); st != 200 {
			t.Fatalf("round %d: %d", round, st)
		}
	}
}

func TestTOTPCodeWorksOnce(t *testing.T) {
	at := time.Now()
	e := newEnv(t, clock(&at))
	e.setupRoot(t)
	secret := enroll(t, e, at)

	at = at.Add(time.Minute)
	code, _ := auth.TOTPCode(secret, at)
	if st, _ := e.as(t).login(t, "10.0.0.1", "root@example.com", pw, code); st != 200 {
		t.Fatalf("first use: %d", st)
	}
	if st, _ := e.as(t).login(t, "10.0.0.2", "root@example.com", pw, code); st != 401 {
		t.Fatalf("second use: %d", st)
	}
}

func TestWrongCodesLockButPromptsDoNot(t *testing.T) {
	at := time.Now()
	e := newEnv(t, clock(&at))
	e.setupRoot(t)
	secret := enroll(t, e, at)
	at = at.Add(time.Minute)

	other := e.as(t)
	for i := range 8 {
		if st, code := other.login(t, fmt.Sprintf("10.0.0.%d", i), "root@example.com", pw, ""); st != 401 || code != CodeMFARequired {
			t.Fatalf("prompt %d: %d %s", i, st, code)
		}
	}
	for i := range 5 {
		// Prompts in between must not give attempts back.
		other.login(t, fmt.Sprintf("10.0.2.%d", i), "root@example.com", pw, "")
		if st, _ := other.login(t, fmt.Sprintf("10.0.1.%d", i), "root@example.com", pw, "000000x"); st != 401 {
			t.Fatalf("wrong code %d: %d", i, st)
		}
	}
	code, _ := auth.TOTPCode(secret, at)
	if st, _ := other.login(t, "10.0.3.1", "root@example.com", pw, code); st != 429 {
		t.Fatalf("after five wrong codes: %d", st)
	}
}

func TestMFARequiredByDefault(t *testing.T) {
	at := time.Now()
	e := newEnv(t, clock(&at), mfaDefault)
	e.setupRoot(t)

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/projects", nil},
		{"GET", "/api/v1/stream", nil},
		{"POST", "/api/v1/iam/tokens", map[string]string{"name": "x"}},
		{"POST", "/api/v1/iam/access-keys", map[string]string{}},
		{"POST", "/api/v1/auth/device/approve", map[string]string{"userCode": "ABCD-EFGH"}},
		{"POST", "/api/v1/shell", map[string]string{}},
	} {
		if resp, body := e.do(t, c.method, c.path, c.body, nil); resp.StatusCode != 403 || errCode(body) != CodeMFARequired {
			t.Errorf("%s %s before enrolling: %d %v", c.method, c.path, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/iam/me/permissions"} {
		if resp, _ := e.do(t, "GET", path, nil, nil); resp.StatusCode != 200 {
			t.Errorf("%s before enrolling: %d", path, resp.StatusCode)
		}
	}
	enroll(t, e, at)
	if resp, body := e.do(t, "GET", "/api/v1/projects", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("after enrolling: %d %v", resp.StatusCode, body)
	}
}

func TestSetupCanLeaveMFAOptional(t *testing.T) {
	e := newEnv(t, mfaDefault)
	resp, body := e.do(t, "POST", "/api/v1/setup", map[string]any{"setupToken": e.token, "email": "root@example.com", "name": "Root", "password": pw, "requireMfa": false}, nil)
	if resp.StatusCode != 201 {
		t.Fatalf("setup: %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, "GET", "/api/v1/projects", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("projects: %d %v", resp.StatusCode, body)
	}
}

// The authenticator entry is named after the workspace, or what the person
// typed.
func TestAuthenticatorEntryName(t *testing.T) {
	e := newEnv(t)
	e.setupRoot(t)
	begin := func(body any, label string) {
		t.Helper()
		resp, out := e.do(t, "POST", "/api/v1/iam/mfa", body, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("begin MFA: %d %v", resp.StatusCode, out)
		}
		uri := out["uri"].(string)
		u, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		// Authenticator apps show a "+" as it is, so spaces must be %20.
		if got := strings.TrimPrefix(u.Path, "/"); got != label+":root@example.com" || u.Query().Get("issuer") != label || strings.Contains(uri, "+") {
			t.Errorf("want %q: %s", label, uri)
		}
	}
	begin(nil, "SynCloud")
	if resp, out := e.do(t, "PUT", "/api/v1/branding", map[string]string{"name": "Acme: Prod Cloud"}, nil); resp.StatusCode != 200 {
		t.Fatalf("branding: %d %v", resp.StatusCode, out)
	}
	begin(nil, "Acme Prod Cloud")
	begin(map[string]string{"title": "  "}, "Acme Prod Cloud")
	begin(map[string]string{"title": " Work:  eu servers "}, "Work eu servers")
	if resp, out := e.do(t, "POST", "/api/v1/iam/mfa", map[string]string{"title": strings.Repeat("a", 61)}, nil); resp.StatusCode != 400 {
		t.Errorf("a long title: %d %v", resp.StatusCode, out)
	}
}

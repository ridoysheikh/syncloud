package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestUserRecovery(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	hash, _ := auth.HashPassword("the-old-password")
	u := store.User{ID: "usr_root", Email: "root@example.com", Name: "Root", PasswordHash: hash, IsRoot: true, CreatedAt: now}
	if err := st.CreateRootUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	lock := func() {
		for range store.MaxSignInFailures {
			if _, err := st.TakeSignInAttempt(ctx, u.Email, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	run := func(args ...string) {
		t.Helper()
		if err := userCmd(append(args, "--data-dir", dir)); err != nil {
			t.Fatalf("user %v: %v", args, err)
		}
	}
	locked := func() bool {
		locks, err := st.SignInLocks(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		return len(locks) > 0
	}

	lock()
	run("list")
	run("unlock", "ROOT@example.com")
	if locked() {
		t.Error("still locked after unlock")
	}

	if err := st.SetMFA(ctx, u.ID, []byte("sealed"), true); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, store.Session{TokenHash: "h", UserID: u.ID, CreatedAt: now, ExpiresAt: now.Add(time.Hour), LastSeenAt: now}); err != nil {
		t.Fatal(err)
	}
	lock()
	run("reset-mfa", u.Email)
	got, _ := st.IAMUser(ctx, u.ID)
	if got.MFAEnabled || len(got.MFASecret) != 0 || locked() {
		t.Errorf("after reset-mfa: mfa=%v secret=%d locked=%v", got.MFAEnabled, len(got.MFASecret), locked())
	}
	if _, err := st.SessionByHash(ctx, "h", now); err == nil {
		t.Error("the session survived reset-mfa")
	}

	defer func(old func(string, bool) (string, error)) { ask = old }(ask)
	ask = func(string, bool) (string, error) { return "the-new-password", nil }
	run("reset-password", u.Email)
	got, _ = st.IAMUser(ctx, u.ID)
	if ok, _ := auth.VerifyPassword("the-new-password", got.PasswordHash); !ok {
		t.Error("the password did not change")
	}

	if err := userCmd([]string{"unlock", "nobody@example.com", "--data-dir", dir}); err == nil {
		t.Error("an unknown email was accepted")
	}
	if err := userCmd([]string{"list", "--data-dir", t.TempDir()}); err == nil {
		t.Error("a directory without a database was accepted")
	}
}

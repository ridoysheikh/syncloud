package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// A restored controller, and one a person says so for, take the recovery
// storage over at their next start.
func TestRestoreAndTakeOwnershipClaimTheStorage(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	box, rk, err := secrets.LoadOrCreate(src)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(src, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "recovery.state", `{"id":"rec_old","active":true}`); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := backup.Create(ctx, st, box, src, &b); err != nil {
		t.Fatal(err)
	}
	st.Close()
	file := filepath.Join(t.TempDir(), "c.synbak")
	if err := os.WriteFile(file, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "data")
	if err := run([]string{"restore", "--file", file, "--data-dir", dst, "--recovery-key", rk}); err != nil {
		t.Fatal(err)
	}
	claim := filepath.Join(dst, "controller.claim")
	if _, err := os.Stat(claim); err != nil {
		t.Errorf("after a restore: %v", err)
	}
	restored, err := store.Open(ctx, filepath.Join(dst, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := restored.GetSetting(ctx, "recovery.state"); ok {
		t.Error("a recovery the backup was made in the middle of carries on")
	}
	restored.Close()
	os.Remove(claim)
	if err := run([]string{"take-ownership", "--data-dir", dst}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claim); err != nil {
		t.Errorf("after take-ownership: %v", err)
	}
	if err := run([]string{"take-ownership", "--data-dir", t.TempDir()}); err == nil {
		t.Error("a directory without a controller was accepted")
	}
}

package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

func objAt(t time.Time) Object {
	return Object{Name: "syncloud-" + t.UTC().Format("20060102T150405Z") + Ext, CreatedAt: t}
}

// The newest copies are kept, plus the newest copy of each recent day, so a
// problem noticed days later can still be undone.
func TestKeepBackupsDailyTier(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 30, 0, 0, time.UTC)
	var objs []Object // newest first, like list()
	for h := 0; h < 72; h++ {
		objs = append(objs, objAt(now.Add(-time.Duration(h)*time.Hour)))
	}
	for d := 3; d < 43; d++ { // one at 23:00 on each older day
		day := time.Date(now.Year(), now.Month(), now.Day(), 23, 0, 0, 0, time.UTC).AddDate(0, 0, -d)
		objs = append(objs, objAt(day))
	}
	keep := keepBackups(objs, 48, 30, now)
	for i, o := range objs {
		day := o.CreatedAt.UTC().Truncate(24 * time.Hour)
		age := now.UTC().Truncate(24*time.Hour).Sub(day) / (24 * time.Hour)
		newestOfDay := i == 0 || objs[i-1].CreatedAt.UTC().Truncate(24*time.Hour) != day
		want := i < 48 || (age < 30 && newestOfDay)
		if keep[o.Name] != want {
			t.Errorf("%s (day -%d, newest of its day %v): kept %v, want %v", o.Name, age, newestOfDay, keep[o.Name], want)
		}
	}
	if keepBackups(objs, 48, 0, now)[objs[60].Name] {
		t.Error("days 0 keeps only the newest copies")
	}
}

func TestBundleCarriesHostFiles(t *testing.T) {
	ctx := context.Background()
	src, dst := t.TempDir(), t.TempDir()
	box, rk, err := secrets.LoadOrCreate(src)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(src, "syncloud.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	env := filepath.Join(t.TempDir(), "controller.env")
	os.WriteFile(env, []byte("SYNCLOUD_PUBLIC_IP=203.0.113.9\n"), 0o600)
	var buf bytes.Buffer
	files := map[string]string{"host/controller.env": env, "host/missing": filepath.Join(t.TempDir(), "nope")}
	if err := CreateWith(ctx, st, box, src, files, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(buf.Bytes(), rk, dst, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "host", "controller.env")); err != nil || string(b) != "SYNCLOUD_PUBLIC_IP=203.0.113.9\n" {
		t.Errorf("controller.env: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "host", "missing")); err == nil {
		t.Error("a missing host file was invented")
	}
	var meta Meta
	b, err := os.ReadFile(filepath.Join(dst, MetaFile))
	if err != nil || json.Unmarshal(b, &meta) != nil || meta.Version == "" || meta.CreatedAt.IsZero() {
		t.Errorf("meta: %s %v", b, err)
	}
}

// Changes that a restore must not lose start a backup at once, but a burst
// of them starts one.
func TestKickRunsOnce(t *testing.T) {
	m := &Manager{kick: make(chan struct{}, 1)}
	for i := 0; i < 5; i++ {
		m.Kick()
	}
	if n := len(m.kick); n != 1 {
		t.Fatal(fmt.Sprint("queued kicks: ", n))
	}
	now := time.Now()
	if d := kickDelay(now, nil); d != 0 {
		t.Errorf("never run: %v", d)
	}
	last := now.Add(-10 * time.Second)
	if d := kickDelay(now, &last); d != 50*time.Second {
		t.Errorf("run 10 s ago: %v", d)
	}
	last = now.Add(-2 * time.Minute)
	if d := kickDelay(now, &last); d != 0 {
		t.Errorf("run 2 min ago: %v", d)
	}
}

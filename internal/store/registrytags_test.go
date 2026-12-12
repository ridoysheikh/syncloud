package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// The record of what each tag points to follows pushes and deletes, in the
// order they happened rather than the order they arrived.
func TestRegistryTagsFollowPushesAndDeletes(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	n := 0
	event := func(action, tag, digest string, when time.Time) {
		t.Helper()
		n++
		if _, err := s.RecordRegistryEvents(ctx, []RegistryEvent{{EventID: string(rune('a' + n)), At: when, Action: action, Repository: "shop/api", Tag: tag, Digest: digest}}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(tag, digest string) {
		t.Helper()
		got, err := s.RegistryTag(ctx, "shop/api", tag)
		if err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if got.Digest != digest {
			t.Errorf("%s points to %q, want %q", tag, got.Digest, digest)
		}
	}

	event("push", "v1", "sha256:one", at)
	want("v1", "sha256:one")
	event("push", "v1", "sha256:two", at.Add(time.Minute))
	want("v1", "sha256:two")
	// A notification retried late does not undo a newer push.
	event("push", "v1", "sha256:old", at.Add(-time.Minute))
	want("v1", "sha256:two")
	// A platform manifest is pushed by digest; a pull moves nothing.
	event("push", "", "sha256:child", at.Add(2*time.Minute))
	event("pull", "v1", "sha256:other", at.Add(2*time.Minute))
	want("v1", "sha256:two")

	event("push", "v2", "sha256:two", at)
	event("delete", "", "sha256:two", at.Add(3*time.Minute)) // the manifest: every tag on it
	want("v1", "")
	want("v2", "")
	event("push", "v3", "sha256:three", at)
	event("delete", "v3", "", at.Add(time.Minute)) // one tag
	want("v3", "")
}

package store

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// A restored or moved cluster starts with no standbys, and with a newer epoch
// than any its agents have seen.
func TestResetControllers(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.UnixMilli(1_900_000_000_000)
	if err := st.ResetControllers(ctx, now); err != nil {
		t.Fatal(err)
	}
	// The backup may be from before the first standby, while the servers have
	// since seen an epoch: a restore always outranks what they know.
	if e, err := st.Epoch(ctx); err != nil || e != uint64(now.UnixMilli()) {
		t.Fatalf("a backup from before any standby: epoch %d, %v", e, err)
	}
	if err := st.CreateJoinToken(ctx, JoinToken{ID: "tok", TokenHash: "w-01", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := st.JoinNode(ctx, "w-01", Node{ID: "node_a", Name: "w-01", CreatedAt: now}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetController(ctx, "node_a", ControllerStandby, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetEpoch(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetControllers(ctx, now); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListControllers(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("controllers left: %v %v", rows, err)
	}
	if e, err := st.Epoch(ctx); err != nil || e != uint64(now.UnixMilli()) {
		t.Fatalf("epoch %s, %v", strconv.FormatUint(e, 10), err)
	}
}

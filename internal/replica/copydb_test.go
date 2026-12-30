package replica

import (
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// A standby reads its copy while the leader still writes into it, through a
// copy of its own: opening the real files would fold their log in.
func TestCopyOfTheCopy(t *testing.T) {
	c := newCluster(t)
	f, _ := c.follower(c.node("ctl-1", store.ControllerStandby))
	until(t, "the first copy", c.caughtUp(f))
	if err := c.st.SetSetting(c.ctx, "copied", "yes"); err != nil {
		t.Fatal(err)
	}
	until(t, "the write", c.caughtUp(f))

	for range 2 {
		dir := t.TempDir()
		if err := f.CopyDB(dir); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(c.ctx, filepath.Join(dir, "syncloud.db"))
		if err != nil {
			t.Fatal(err)
		}
		v, _, err := st.GetSetting(c.ctx, "copied")
		_, _ = v, st.Close()
		if err != nil || v != "yes" {
			t.Fatalf("read from the copy: %q, %v", v, err)
		}
	}
	// Following goes on undisturbed.
	c.write(3, 100)
	until(t, "writes after the reads", c.caughtUp(f))
}

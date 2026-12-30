package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/ha"
)

// What says whose data a controller holds is its own: the leader's, copied to
// a standby, would have the standby take an old copy for its own data.
func TestAControllersOwnRecordsAreNotSent(t *testing.T) {
	dir := t.TempDir()
	if err := ha.WriteCopy(dir, ha.Copy{Epoch: 3, Led: true}); err != nil {
		t.Fatal(err)
	}
	if err := ha.WriteLocal(dir, ha.Local{Self: "node_1", Leads: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ha.ClusterFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := StateFiles(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[ha.ClusterFile] == "" {
		t.Errorf("sent to a standby: %v", files)
	}
	for _, name := range []string{"copy.json", "ha.json"} {
		if StateName(name) {
			t.Errorf("%s: a standby accepts it", name)
		}
	}
}

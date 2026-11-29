package gitserver

import (
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

// A dump counts only in the storage it was written to.
func TestDumpDoesNotCountInAnotherStorage(t *testing.T) {
	current := backup.Storage{EndpointID: "s3e_1", Bucket: "b"}
	on := true
	m := &Manager{Storage: func() (backup.Storage, bool) { return current, on }}
	s, _ := m.storage()
	at := time.Now()
	m.dumpAt, m.dumpTried, m.dumpIn = at, at, s
	if got, _, _ := m.DumpState(); !got.Equal(at) {
		t.Errorf("same storage: %v", got)
	}
	current.Bucket = "other"
	if got, _, _ := m.DumpState(); !got.IsZero() {
		t.Errorf("another storage: %v", got)
	}
	on = false
	if got, _, _ := m.DumpState(); !got.IsZero() {
		t.Errorf("no storage: %v", got)
	}
}

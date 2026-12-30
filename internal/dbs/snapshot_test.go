package dbs

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
)

func TestSnapshotCodec(t *testing.T) {
	entries := []snapEntry{
		{Key: "user:1", Dump: []byte{0, 1, 2, 3}},
		{DB: 3, Key: "session:é", ExpiresAt: 1_800_000_000_000, Dump: bytes.Repeat([]byte{7}, 70_000)},
		{Key: "", ExpiresAt: 5, Dump: nil},
	}
	var buf bytes.Buffer
	w := newSnapWriter(&buf)
	for _, e := range entries {
		if err := w.write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	var got []snapEntry
	if err := readSnapshot(bytes.NewReader(buf.Bytes()), func(e snapEntry) error { got = append(got, e); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(entries) {
		t.Fatalf("%d entries", len(got))
	}
	for i := range entries {
		if got[i].Key != entries[i].Key || got[i].ExpiresAt != entries[i].ExpiresAt || got[i].DB != entries[i].DB || !bytes.Equal(got[i].Dump, entries[i].Dump) {
			t.Errorf("entry %d: %+v", i, got[i])
		}
	}
	if err := readSnapshot(bytes.NewReader(buf.Bytes()[:buf.Len()-4]), func(snapEntry) error { return nil }); err == nil {
		t.Error("a snapshot without its end was accepted")
	}
	if err := readSnapshot(bytes.NewReader([]byte("nope")), func(snapEntry) error { return nil }); err == nil {
		t.Error("not a snapshot, accepted")
	}
}

func TestSnapshotNamesAndRetention(t *testing.T) {
	names := []string{"snap-20261129T000000Z.svk", "snap-20261128T180000Z.svk", "snap-20261129T060000Z.svk", "snap-20261128T120000Z.svk", "other.txt"}
	// The newest, then one older one; the rest and nothing else go.
	if drop := pruneSnapshots(names, 1, 6*time.Hour); !slices.Equal(drop, []string{"snap-20261128T180000Z.svk", "snap-20261128T120000Z.svk"}) {
		t.Errorf("drop %v", drop)
	}
}

func TestSnapshotDue(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	aof := Spec{Persistence: "aof"}
	here := backup.Storage{EndpointID: "s3e_1", Bucket: "b", Prefix: "p"}
	elsewhere := backup.Storage{EndpointID: "s3e_2", Bucket: "b", Prefix: "p"}
	for name, c := range map[string]struct {
		spec Spec
		r    snapRecord
		due  bool
	}{
		"never taken":           {aof, snapRecord{}, true},
		"taken 1 h ago":         {aof, snapRecord{At: ago(time.Hour), Store: &here}, false},
		"taken 7 h ago":         {aof, snapRecord{At: ago(7 * time.Hour), Store: &here}, true},
		"the storage changed":   {aof, snapRecord{At: ago(time.Hour), Store: &elsewhere}, true},
		"failed 10 min ago":     {aof, snapRecord{TriedAt: ago(10 * time.Minute), Error: "boom", Failures: 3}, false},
		"failed 2 h ago":        {aof, snapRecord{TriedAt: ago(2 * time.Hour), Error: "boom", Failures: 3}, true},
		"memory only (a cache)": {Spec{Persistence: "none"}, snapRecord{}, false},
		"being restored":        {aof, snapRecord{Restore: &SnapshotRestoreState{}}, false},
		"restored":              {aof, snapRecord{Restore: &SnapshotRestoreState{Done: true}}, true},
	} {
		if got := snapshotDue(c.spec, c.r, here, now, ""); got != c.due {
			t.Errorf("%s: %v", name, got)
		}
	}
}

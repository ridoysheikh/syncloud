package gitserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

func TestDumpNamesAndRetention(t *testing.T) {
	at := time.Date(2026, 11, 29, 3, 4, 5, 0, time.UTC)
	if n := dumpName(at); n != "git-20261129T030405Z.tgz.enc" {
		t.Fatal(n)
	}
	var names []string
	for d := 0; d < 10; d++ {
		names = append(names, dumpName(at.AddDate(0, 0, -d)))
	}
	names = append(names, "other.txt")
	keep, drop := dumpsToKeep(names, 7)
	if len(keep) != 7 || keep[0] != dumpName(at) || len(drop) != 3 || drop[2] != dumpName(at.AddDate(0, 0, -9)) {
		t.Errorf("keep %v drop %v", keep, drop)
	}
}

// What the server's cat prints arrives in pieces; it is sealed as it comes,
// and a failed command fails the copy.
func TestStreamExecToSeal(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	data := make([]byte, 300_000)
	rand.Read(data)
	out := make(chan *agentv1.ExecOutput, 64)
	go func() {
		for b := data; len(b) > 0; {
			n := min(len(b), 9000)
			out <- &agentv1.ExecOutput{Data: b[:n]}
			b = b[n:]
		}
		out <- &agentv1.ExecOutput{Exited: true}
		close(out)
	}()
	var sealed bytes.Buffer
	w, _ := backup.NewSealWriter(&sealed, key)
	n, err := copyExec(context.Background(), out, w)
	if err != nil || n != int64(len(data)) {
		t.Fatalf("%d %v", n, err)
	}
	w.Close()
	r, _ := backup.NewOpenReader(&sealed, key)
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("opened %d bytes: %v", len(got), err)
	}

	bad := make(chan *agentv1.ExecOutput, 2)
	bad <- &agentv1.ExecOutput{Data: []byte("partial")}
	bad <- &agentv1.ExecOutput{Exited: true, ExitCode: 1}
	close(bad)
	if _, err := copyExec(context.Background(), bad, io.Discard); err == nil {
		t.Error("a failed command was accepted")
	}
	cut := make(chan *agentv1.ExecOutput, 1)
	cut <- &agentv1.ExecOutput{Data: []byte("partial")}
	close(cut)
	if _, err := copyExec(context.Background(), cut, io.Discard); err == nil {
		t.Error("a session that ended without exiting was accepted")
	}
}

// Forgejo appends .tar.gz to a dump name that does not end with it, and the
// copy would then read a file that is not there.
func TestDumpFileKeepsItsName(t *testing.T) {
	if !strings.HasSuffix(dumpFile, ".tar.gz") {
		t.Error(dumpFile)
	}
}

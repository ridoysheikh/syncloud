package gitserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// fakeFile answers the commands that read a file in the container. mangle
// changes what a read returns (output lost or damaged on the way).
func fakeFile(t *testing.T, data []byte, mangle func(read int, b []byte) []byte) (execOpen, *int) {
	reads := new(int)
	return func(cmd []string) (<-chan *agentv1.ExecOutput, func(), error) {
		script := cmd[len(cmd)-1]
		var out []byte
		switch {
		case strings.HasPrefix(script, "stat "):
			sum := sha256.Sum256(data)
			out = []byte(fmt.Sprintf("%d\n%s  /f\n", len(data), hex.EncodeToString(sum[:])))
		case strings.HasPrefix(script, "dd "):
			var bs, skip int
			if _, err := fmt.Sscanf(script, "dd if=/f bs=%d skip=%d count=1", &bs, &skip); err != nil {
				t.Fatalf("read command %q: %v", script, err)
			}
			*reads++
			from := min(bs*skip, len(data))
			out = append([]byte(nil), data[from:min(from+bs, len(data))]...)
			if mangle != nil {
				out = mangle(*reads, out)
			}
		default:
			t.Fatalf("unexpected command %q", cmd)
		}
		ch := make(chan *agentv1.ExecOutput, 256)
		for len(out) > 0 {
			n := min(32<<10, len(out))
			ch <- &agentv1.ExecOutput{Data: out[:n]}
			out = out[n:]
		}
		ch <- &agentv1.ExecOutput{Exited: true}
		close(ch)
		return ch, func() {}, nil
	}, reads
}

// The dump is read in pieces the exec relay can hold whole, and is accepted
// only if what arrived is the file in the container.
func TestFetchFileVerifiesWhatArrives(t *testing.T) {
	data := make([]byte, 3*fetchChunk+1234)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fetch := func(mangle func(int, []byte) []byte) ([]byte, int, error) {
		open, reads := fakeFile(t, data, mangle)
		var got bytes.Buffer
		err := fetchFile(ctx, open, "/f", &got)
		return got.Bytes(), *reads, err
	}

	got, reads, err := fetch(nil)
	if err != nil || !bytes.Equal(got, data) || reads != 4 {
		t.Fatalf("%d bytes in %d reads: %v", len(got), reads, err)
	}
	// Output lost once: that piece is read again.
	got, reads, err = fetch(func(read int, b []byte) []byte {
		if read == 2 {
			return b[:len(b)-32<<10]
		}
		return b
	})
	if err != nil || !bytes.Equal(got, data) || reads != 5 {
		t.Fatalf("after a lost frame: %d bytes in %d reads: %v", len(got), reads, err)
	}
	if _, _, err = fetch(func(_ int, b []byte) []byte { return b[:len(b)-1] }); err == nil {
		t.Error("a file that always arrives short was accepted")
	}
	if _, _, err = fetch(func(read int, b []byte) []byte {
		if read == 1 {
			b[10] ^= 1
		}
		return b
	}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("a damaged file was accepted: %v", err)
	}
}

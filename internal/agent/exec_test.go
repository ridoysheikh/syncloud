package agent

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"io"
	"testing"
	"testing/iotest"
)

// frames is Docker's non-TTY output: payloads of up to size bytes, each
// behind an 8-byte header.
func frames(data []byte, size int) []byte {
	var out bytes.Buffer
	for i := 0; len(data) > 0; i++ {
		n := min(size, len(data))
		hdr := [8]byte{byte(1 + i%2)} // stdout and stderr
		binary.BigEndian.PutUint32(hdr[4:], uint32(n))
		out.Write(hdr[:])
		out.Write(data[:n])
		data = data[n:]
	}
	return out.Bytes()
}

// A frame arrives in as many reads as the connection likes: the headers must
// never end up in the output (a Git server dump is copied this way).
func TestExecOutputKeepsFramedBytes(t *testing.T) {
	data := make([]byte, 200_000)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	for name, wrap := range map[string]func(io.Reader) io.Reader{
		"whole":    func(r io.Reader) io.Reader { return r },
		"halves":   iotest.HalfReader,
		"one byte": iotest.OneByteReader,
	} {
		var got []byte
		copyOutput(wrap(bytes.NewReader(frames(data, 32<<10))), false, func(b []byte) {
			if len(b) > 32<<10 {
				t.Fatalf("%s: a message of %d bytes", name, len(b))
			}
			got = append(got, b...)
		})
		if !bytes.Equal(got, data) {
			t.Errorf("%s: %d bytes out, want %d unchanged", name, len(got), len(data))
		}
	}
}

// Output that is not framed (a TTY, or an error message from Docker) passes
// through as it is.
func TestExecOutputPassesUnframedBytes(t *testing.T) {
	for name, c := range map[string]struct {
		tty bool
		in  string
	}{
		"tty":        {true, "\x01\x00\x00\x00 raw"},
		"not framed": {false, "OCI runtime exec failed: no such file"},
		"short":      {false, "oops"},
	} {
		var got []byte
		copyOutput(bytes.NewReader([]byte(c.in)), c.tty, func(b []byte) { got = append(got, b...) })
		if string(got) != c.in {
			t.Errorf("%s: %q, want %q", name, got, c.in)
		}
	}
}

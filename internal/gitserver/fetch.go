package gitserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/system"
)

// A file is copied out of the server's container over the exec relay, which
// drops output a slow reader does not take. So it is read in pieces the relay
// can hold whole, each piece collected before it is passed on, and the result
// is compared with the file's size and checksum in the container.

// fetchChunk is one piece: far less than the relay's buffer.
const fetchChunk = 512 << 10

// fetchTries is how often one piece is read before the copy fails.
const fetchTries = 3

// execOpen starts a command in the server's container.
type execOpen func(cmd []string) (out <-chan *agentv1.ExecOutput, close func(), err error)

// open is execOpen over the exec relay.
func (m *Manager) open(cmd []string) (<-chan *agentv1.ExecOutput, func(), error) {
	if m.openFn != nil {
		return m.openFn(cmd)
	}
	s, err := m.Exec.Open(m.Sys.NodeID(), system.GitServerTaskID, cmd, false, 0, 0)
	if err != nil {
		return nil, nil, err
	}
	return s.Out, s.Close, nil
}

// output runs a script and returns what it printed, at most limit bytes.
func output(ctx context.Context, open execOpen, script string, limit int) ([]byte, error) {
	out, done, err := open([]string{"sh", "-c", script})
	if err != nil {
		return nil, err
	}
	defer done()
	var b bytes.Buffer
	_, err = copyExec(ctx, out, &limited{w: &b, left: limit})
	return b.Bytes(), err // what arrived, also when it failed
}

type limited struct {
	w    io.Writer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errors.New("more output than expected")
	}
	l.left -= len(p)
	return l.w.Write(p)
}

// fetchFile writes the file at path (no spaces or quotes in it) to w. It
// fails unless every byte arrived unchanged.
func fetchFile(ctx context.Context, open execOpen, path string, w io.Writer) error {
	info, err := output(ctx, open, "stat -c %s "+path+" && sha256sum "+path, 4<<10)
	if err != nil {
		return fmt.Errorf("read the size of %s: %w", path, err)
	}
	f := strings.Fields(string(info))
	if len(f) < 2 {
		return fmt.Errorf("read the size of %s: %q", path, info)
	}
	size, err := strconv.Atoi(f[0])
	if err != nil {
		return fmt.Errorf("read the size of %s: %q", path, info)
	}
	sum := sha256.New()
	for i, off := 0, 0; off < size; i, off = i+1, off+fetchChunk {
		want := min(fetchChunk, size-off)
		script := fmt.Sprintf("dd if=%s bs=%d skip=%d count=1 2>/dev/null", path, fetchChunk, i)
		var piece []byte
		for try := 1; ; try++ {
			piece, err = output(ctx, open, script, want)
			if err == nil && len(piece) != want {
				err = fmt.Errorf("%d bytes arrived, want %d", len(piece), want)
			}
			if err == nil {
				break
			}
			if try == fetchTries || ctx.Err() != nil {
				return fmt.Errorf("copy %s at byte %d: %w", path, off, err)
			}
		}
		sum.Write(piece)
		if _, err := w.Write(piece); err != nil {
			return err
		}
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != f[1] {
		return fmt.Errorf("copy %s: the checksum does not match the file in the container", path)
	}
	return nil
}

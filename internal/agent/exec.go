package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// execSessions runs interactive commands in task containers (kubectl exec).
type execSessions struct {
	docker *docker.Client
	log    *slog.Logger
	out    chan *agentv1.ExecOutput

	mu       sync.Mutex
	sessions map[string]*execSession
	// hostShell allows sessions on the node itself (node shells).
	hostShell bool
}

func newExecSessions(d *docker.Client, log *slog.Logger) *execSessions {
	return &execSessions{docker: d, log: log, out: make(chan *agentv1.ExecOutput, 256), sessions: map[string]*execSession{}}
}

type execSession struct {
	in     chan *agentv1.ExecInput // input queued until the exec is attached
	cancel context.CancelFunc
}

func (e *execSessions) handle(ctx context.Context, in *agentv1.ExecInput) {
	id := in.GetSessionId()
	if st := in.GetStart(); st != nil {
		sctx, cancel := context.WithCancel(ctx)
		s := &execSession{in: make(chan *agentv1.ExecInput, 1024), cancel: cancel}
		e.mu.Lock()
		e.sessions[id] = s
		e.mu.Unlock()
		go e.run(sctx, id, st, s)
		return
	}
	e.mu.Lock()
	s := e.sessions[id]
	e.mu.Unlock()
	if s == nil {
		return
	}
	if in.GetClose() {
		s.cancel()
		return
	}
	select {
	case s.in <- in:
	default: // a client flooding input faster than the command reads it
	}
}

func (e *execSessions) emit(o *agentv1.ExecOutput) {
	select {
	case e.out <- o:
	case <-time.After(5 * time.Second): // the stream is gone; the session ends anyway
	}
}

func (e *execSessions) run(ctx context.Context, id string, st *agentv1.ExecStart, s *execSession) {
	defer func() {
		s.cancel()
		e.mu.Lock()
		delete(e.sessions, id)
		e.mu.Unlock()
	}()
	fail := func(err error) {
		e.emit(&agentv1.ExecOutput{SessionId: id, Exited: true, ExitCode: -1, Error: err.Error()})
	}
	if st.GetHost() {
		if !e.hostShell {
			fail(errors.New("node shells are turned off on this node (syncloud-agent run --no-host-shell)"))
			return
		}
		e.runHost(ctx, id, st, s, fail)
		return
	}
	list, err := e.docker.List(ctx, LabelTaskID+"="+st.GetTaskId())
	if err != nil || len(list) == 0 || list[0].State != "running" {
		fail(errNotRunning)
		return
	}
	cmd := st.GetCommand()
	if len(cmd) == 0 {
		cmd = []string{"sh"}
	}
	execID, err := e.docker.ExecCreate(ctx, list[0].ID, cmd, st.GetTty())
	if err != nil {
		fail(err)
		return
	}
	conn, br, err := e.docker.ExecStart(ctx, execID, st.GetTty())
	if err != nil {
		fail(err)
		return
	}
	go func() { <-ctx.Done(); conn.Close() }()
	if st.GetTty() && st.GetCols() > 0 {
		_ = e.docker.ExecResize(ctx, execID, st.GetCols(), st.GetRows())
	}
	e.log.Info("exec started", "task", st.GetTaskId(), "command", cmd)

	go func() { // queued and new input -> command
		for {
			select {
			case <-ctx.Done():
				return
			case in := <-s.in:
				switch m := in.Msg.(type) {
				case *agentv1.ExecInput_Stdin:
					_, _ = conn.Write(m.Stdin)
				case *agentv1.ExecInput_StdinEof:
					if cw, ok := conn.(interface{ CloseWrite() error }); ok {
						_ = cw.CloseWrite()
					}
				case *agentv1.ExecInput_Resize:
					_ = e.docker.ExecResize(ctx, execID, m.Resize.GetCols(), m.Resize.GetRows())
				}
			}
		}
	}()

	copyOutput(br, st.GetTty(), func(data []byte) {
		e.emit(&agentv1.ExecOutput{SessionId: id, Data: data})
	})
	code := -1
	for range 10 { // the exit code is set shortly after the stream closes
		c, done, err := e.docker.ExecExitCode(context.WithoutCancel(ctx), execID)
		if err != nil || done {
			code = c
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	e.emit(&agentv1.ExecOutput{SessionId: id, Exited: true, ExitCode: int32(code)})
}

// outputChunk is the most one output message carries.
const outputChunk = 32 << 10

// copyOutput reads a command's output until it ends, passing it on in
// messages. A TTY's output is raw. Without one, Docker frames it (an 8-byte
// header, then the payload) and a read can end anywhere in a frame, so the
// frames are read whole: no header byte may reach the output.
func copyOutput(r io.Reader, tty bool, emit func([]byte)) {
	buf := make([]byte, outputChunk)
	raw := func() {
		for {
			n, err := r.Read(buf)
			if n > 0 {
				emit(bytes.Clone(buf[:n]))
			}
			if err != nil {
				return
			}
		}
	}
	if tty {
		raw()
		return
	}
	var hdr [8]byte
	for {
		n, err := io.ReadFull(r, hdr[:])
		if n > 0 && (n < len(hdr) || hdr[0] > 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0) {
			// Not a frame (an error message from Docker): as it is.
			emit(bytes.Clone(hdr[:n]))
			raw()
			return
		}
		if err != nil {
			return
		}
		for left := int(binary.BigEndian.Uint32(hdr[4:])); left > 0; {
			k, err := io.ReadFull(r, buf[:min(left, len(buf))])
			if k > 0 {
				emit(bytes.Clone(buf[:k]))
				left -= k
			}
			if err != nil {
				return
			}
		}
	}
}

type agentError string

func (e agentError) Error() string { return string(e) }

const errNotRunning = agentError("the task is not running on this node")

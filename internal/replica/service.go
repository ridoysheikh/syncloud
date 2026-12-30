package replica

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	controlv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/control/v1"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// part is how much of a copy, chunk or file travels in one message.
const part = 1 << 20

// Service is the leader's side: it keeps each connected standby's copy of the
// database and the state files up to date.
type Service struct {
	controlv1.UnimplementedControlServiceServer
	Source *Source
	// Files are the state files by name.
	Files func() (map[string]string, error)
	// Allow returns which standby is calling, or why it may not.
	Allow func(context.Context) (string, error)
	// Every is how often files and permission are checked again.
	Every time.Duration
	// Temp holds a full copy while it is sent.
	Temp string
	Log  *slog.Logger
	// Limit is how long Confirm waits (default two seconds).
	Limit time.Duration
	// Version is the release the leader runs; a standby on an older one is
	// told to upgrade.
	Version string

	mu       sync.Mutex
	standbys map[*standby]bool
	changed  chan struct{} // see signal
	// Set while a standby is too slow to be waited for.
	behindSince, markAt time.Time
	mark                Position
	target              string // the release being installed (Upgrade)
}

type standby struct {
	id      string
	version string
	acked   Position
	copied  bool
	// had is what it said it held when it connected.
	had map[string][]byte
}

// Upgrade tells the standbys to run a release the leader is about to install.
func (s *Service) Upgrade(release string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.target = release
}

// wanted is the release a standby should run ("": the one it has).
func (s *Service) wanted(has string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	want := s.Version
	if version.Newer(s.target, want) {
		want = s.target
	}
	if version.Newer(want, has) {
		return want
	}
	return ""
}

func (s *Service) every() time.Duration {
	if s.Every > 0 {
		return s.Every
	}
	return 5 * time.Second
}

// Acked is the position every connected standby with a copy has, or the end
// of the log when there is none.
func (s *Service) Acked() Position {
	end := s.Source.End()
	s.mu.Lock()
	defer s.mu.Unlock()
	at := end
	for sb := range s.standbys {
		if sb.copied && before(sb.acked, at) {
			at = sb.acked
		}
	}
	return at
}

func before(a, b Position) bool {
	if a.Generation != b.Generation {
		return a.Generation < b.Generation
	}
	return a.Offset < b.Offset
}

// Run folds the log into the database when it is due, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(s.every())
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.Tick(ctx)
		}
	}
}

// Tick is one round of Run.
func (s *Service) Tick(ctx context.Context) {
	if !s.Source.Due(time.Now()) {
		return
	}
	switch err := s.Source.Checkpoint(ctx, s.Acked()); {
	case err == nil:
	case errors.Is(err, ErrBusy), errors.Is(err, ErrBehind):
		s.Log.Debug("controllers: checkpoint waits", "err", err)
	default:
		s.Log.Warn("controllers: checkpoint", "err", err)
	}
}

// Follow serves one standby.
func (s *Service) Follow(stream controlv1.ControlService_FollowServer) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	id, err := s.Allow(ctx)
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	have := maps.Clone(first.GetHello().GetFiles())
	if have == nil {
		have = map[string][]byte{}
	}

	sb := &standby{id: id, version: first.GetHello().GetVersion(), had: first.GetHello().GetFiles()}
	s.mu.Lock()
	if s.standbys == nil {
		s.standbys = map[*standby]bool{}
	}
	s.standbys[sb] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.standbys, sb)
		s.wake()
		s.mu.Unlock()
	}()
	s.Log.Info("controllers: standby connected", "node", id)

	go func() {
		defer cancel()
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			if p := msg.GetAck().GetPosition(); p != nil {
				s.confirmed(sb, Position{p.Generation, p.Offset})
			}
		}
	}()

	var pos Position
	resync := true
	var checked time.Time
	told := ""
	for ctx.Err() == nil {
		if v := s.wanted(sb.version); v != "" && v != told {
			if err := stream.Send(&controlv1.FollowResponse{Kind: &controlv1.FollowResponse_Upgrade_{
				Upgrade: &controlv1.FollowResponse_Upgrade{Version: v}}}); err != nil {
				return err
			}
			told = v
		}
		// Files first: a copy of the database is no use without the keys.
		if time.Since(checked) >= s.every() {
			if _, err := s.Allow(ctx); err != nil {
				return err
			}
			if err := s.sendFiles(stream, have); err != nil {
				return err
			}
			checked = time.Now()
		}
		if resync {
			s.mu.Lock()
			sb.copied = false
			s.wake()
			s.mu.Unlock()
			pos, err = s.sendCopy(ctx, stream)
			if errors.Is(err, ErrResync) {
				time.Sleep(time.Second) // the log moved under the copy
				continue
			}
			if err != nil {
				return err
			}
			resync = false
		}
		wait, stop := context.WithTimeout(ctx, s.every())
		c, err := s.Source.Next(wait, pos)
		stop()
		switch {
		case errors.Is(err, ErrResync):
			resync = true
		case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && pos == s.Source.End():
			// Nothing was written: say so, or the standby can't tell a
			// quiet leader from having fallen behind.
			if err := sendChunk(stream, Chunk{From: pos}); err != nil {
				return err
			}
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		case err != nil:
			return err
		default:
			if err := sendChunk(stream, c); err != nil {
				return err
			}
			if c.Checkpoint {
				pos = Position{pos.Generation + 1, 0}
			} else {
				pos.Offset += int64(len(c.Data))
			}
		}
	}
	return ctx.Err()
}

// sendFiles sends the state files the standby doesn't have as they are now.
func (s *Service) sendFiles(stream controlv1.ControlService_FollowServer, have map[string][]byte) error {
	files, err := s.Files()
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data, err := os.ReadFile(files[name])
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if string(have[name]) == string(sum[:]) {
			continue
		}
		if err := stream.Send(&controlv1.FollowResponse{Kind: &controlv1.FollowResponse_File_{
			File: &controlv1.FollowResponse_File{Name: name, Data: data}}}); err != nil {
			return err
		}
		s.Log.Debug("controllers: sent a file", "name", name)
		have[name] = sum[:]
	}
	return nil
}

// sendCopy sends a full copy. It is written to disk first, so that a slow
// standby doesn't keep the log from being folded in.
func (s *Service) sendCopy(ctx context.Context, stream controlv1.ControlService_FollowServer) (Position, error) {
	f, err := os.CreateTemp(s.Temp, ".copy-*")
	if err != nil {
		return Position{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	at, err := s.Source.Snapshot(ctx, f)
	if err != nil {
		return Position{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Position{}, err
	}
	r := bufio.NewReader(f)
	buf := make([]byte, part)
	for {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if err := stream.Send(&controlv1.FollowResponse{Kind: &controlv1.FollowResponse_Copy_{
				Copy: &controlv1.FollowResponse_Copy{Data: buf[:n]}}}); err != nil {
				return Position{}, err
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return Position{}, err
		}
	}
	return at, stream.Send(&controlv1.FollowResponse{Kind: &controlv1.FollowResponse_Copied_{
		Copied: &controlv1.FollowResponse_Copied{Position: wire(at)}}})
}

func sendChunk(stream controlv1.ControlService_FollowServer, c Chunk) error {
	for {
		data := c.Data[:min(len(c.Data), part)]
		c.Data = c.Data[len(data):]
		msg := &controlv1.FollowResponse_Chunk{From: wire(c.From), Data: data, Checkpoint: c.Checkpoint, More: len(c.Data) > 0}
		if c.Checkpoint {
			msg.Sum = c.Sum[:]
		}
		if err := stream.Send(&controlv1.FollowResponse{Kind: &controlv1.FollowResponse_Chunk_{Chunk: msg}}); err != nil {
			return err
		}
		if len(c.Data) == 0 {
			return nil
		}
	}
}

func wire(p Position) *controlv1.Position {
	return &controlv1.Position{Generation: p.Generation, Offset: p.Offset}
}

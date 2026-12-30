package replica

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"time"
)

// waitLimit is how long an answer waits for a standby.
const waitLimit = 2 * time.Second

func (s *Service) limit() time.Duration {
	if s.Limit > 0 {
		return s.Limit
	}
	return waitLimit
}

// Confirm waits until one standby holds everything written so far, so that a
// change reported as done survives this server. It gives up after the limit,
// and then nobody waits until a standby has caught up: a slow one costs one
// pause, not one per request. With no standby that has a copy it returns at
// once.
func (s *Service) Confirm(ctx context.Context) {
	end := s.Source.End()
	timer := time.NewTimer(s.limit())
	defer timer.Stop()
	for {
		s.mu.Lock()
		waiting := false
		for sb := range s.standbys {
			if !sb.copied {
				continue
			}
			if !before(sb.acked, end) {
				s.mu.Unlock()
				return
			}
			waiting = true
		}
		if !waiting || !s.behindSince.IsZero() {
			s.mu.Unlock()
			return
		}
		changed := s.signal()
		s.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return
		case <-timer.C:
			s.mu.Lock()
			if s.behindSince.IsZero() {
				s.behindSince, s.mark, s.markAt = time.Now(), end, time.Now()
				s.Log.Warn("controllers: the standby is behind; changes are not waited for until it has caught up")
			}
			s.mu.Unlock()
			return
		}
	}
}

// Reach waits until the standby of that name holds everything written so far.
func (s *Service) Reach(ctx context.Context, id string) error {
	end := s.Source.End()
	for {
		s.mu.Lock()
		connected := false
		for sb := range s.standbys {
			if sb.id != id || !sb.copied {
				continue
			}
			if !before(sb.acked, end) {
				s.mu.Unlock()
				return nil
			}
			connected = true
		}
		if !connected {
			s.mu.Unlock()
			return fmt.Errorf("%s is not connected with a copy of the database", id)
		}
		changed := s.signal()
		s.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("%s has not caught up: %w", id, ctx.Err())
		}
	}
}

// signal is closed at the next confirmation or disconnection. s.mu is held.
func (s *Service) signal() <-chan struct{} {
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

// wake releases the waiters to look again. s.mu is held.
func (s *Service) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

// confirmed records what a standby holds. A standby that was behind has
// caught up once it has everything, or once it holds within the limit what
// had been written the last time it was looked at.
func (s *Service) confirmed(sb *standby, at Position) {
	end := s.Source.End()
	s.mu.Lock()
	defer s.mu.Unlock()
	sb.acked, sb.copied = at, true
	defer s.wake()
	if s.behindSince.IsZero() {
		return
	}
	switch {
	case !before(at, end), !before(at, s.mark) && time.Since(s.markAt) <= s.limit():
		s.behindSince = time.Time{}
		s.Log.Info("controllers: the standby has caught up")
	case !before(at, s.mark):
		s.mark, s.markAt = end, time.Now()
	}
}

// Behind reports whether changes stopped waiting for a slow standby, and
// since when.
func (s *Service) Behind() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.behindSince, !s.behindSince.IsZero()
}

// Copies is how many connected standbys hold a copy of the database.
func (s *Service) Copies() (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for sb := range s.standbys {
		if sb.copied {
			n++
		}
	}
	return n
}

// Holds reports whether the standby called node has said, on connecting, that
// it holds the file name with these contents.
func (s *Service) Holds(node, name string, data []byte) bool {
	sum := sha256.Sum256(data)
	s.mu.Lock()
	defer s.mu.Unlock()
	for sb := range s.standbys {
		if sb.id == node && bytes.Equal(sb.had[name], sum[:]) {
			return true
		}
	}
	return false
}

// Progress is what one connected standby holds.
type Progress struct {
	// Copy: it has the database (the first copy is over).
	Copy bool
	// Behind is how much of the log it does not have yet.
	Behind int64
	// Version is the release it runs.
	Version string
}

// Progress is each connected standby's, by the name Allow gave it.
func (s *Service) Progress() map[string]Progress {
	end := s.Source.End()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Progress{}
	for sb := range s.standbys {
		p := Progress{Copy: sb.copied, Behind: end.Offset, Version: sb.version}
		if sb.acked.Generation == end.Generation {
			p.Behind = max(end.Offset-sb.acked.Offset, 0)
		}
		if old, ok := out[sb.id]; !ok || p.Copy && (!old.Copy || p.Behind < old.Behind) {
			out[sb.id] = p
		}
	}
	return out
}

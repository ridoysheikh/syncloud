package replica

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	"github.com/ridoysheikh/syncloud/internal/backup"
	controlv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/control/v1"
)

// Follower is a standby's side: it writes what the leader sends into its own
// data directory.
type Follower struct {
	Dir string
	// Version is the release this standby runs; OnUpgrade is called when the
	// leader wants another. Both are set before Follow.
	Version   string
	OnUpgrade func(release string)
	// OnCopy is called before a new copy replaces the old one, OnApplied
	// each time the copy is in step with what the leader sent.
	OnCopy    func()
	OnApplied func(Position)

	tls *tls.Config
	log *slog.Logger

	mu     sync.Mutex
	target *Target
	seen   time.Time // when the leader was last heard
}

// NewFollower writes into dir what a leader sends, asking with the node's
// client certificate.
func NewFollower(cfg *tls.Config, dir string, log *slog.Logger) (*Follower, error) {
	f := &Follower{Dir: dir, tls: cfg, log: log}
	var err error
	f.target, err = OpenTarget(f.DB())
	return f, err
}

// DB is the path of the database copy.
func (f *Follower) DB() string { return filepath.Join(f.Dir, "syncloud.db") }

// CopyDB copies the database and its log into dir, between two writes of the
// leader's, so that dir holds a database that can be opened.
func (f *Follower) CopyDB(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, suffix := range []string{"", "-wal"} {
		from, err := os.Open(f.DB() + suffix)
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		to, err := os.OpenFile(filepath.Join(dir, filepath.Base(f.DB())+suffix), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err == nil {
			_, err = io.Copy(to, from)
			err = errors.Join(err, to.Close())
		}
		if err = errors.Join(err, from.Close()); err != nil {
			return err
		}
	}
	return nil
}

// Position is where the copy stands, and whether it is complete and follows
// the leader.
func (f *Follower) Position() (Position, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.target.Position()
}

// Heard is when the leader last sent something.
func (f *Follower) Heard() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen
}

// maxFile is the largest state file a standby takes.
const maxFile = 64 << 20

// Follow follows the leader at addr until the connection ends.
func (f *Follower) Follow(ctx context.Context, addr string) error {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(credentials.NewTLS(f.tls)),
		// A leader whose power is cut says nothing more: give up on it within
		// 20 s. The gateway allows a ping every 10 s.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 12 * time.Second, Timeout: 5 * time.Second}),
		// A state file travels as one message.
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxFile+1<<20)))
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := controlv1.NewControlServiceClient(conn).Follow(ctx)
	if err != nil {
		return err
	}
	have, err := f.hashes()
	if err != nil {
		return err
	}
	if err := stream.Send(&controlv1.FollowRequest{Kind: &controlv1.FollowRequest_Hello_{
		Hello: &controlv1.FollowRequest_Hello{Version: f.Version, Files: have}}}); err != nil {
		return streamError(stream, err)
	}

	var copying *os.File
	defer func() {
		if copying != nil {
			copying.Close()
			os.Remove(copying.Name())
		}
	}()
	var chunk []byte
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		f.mu.Lock()
		f.seen = time.Now()
		f.mu.Unlock()

		var at Position
		switch m := msg.Kind.(type) {
		case *controlv1.FollowResponse_Upgrade_:
			if f.OnUpgrade != nil {
				f.OnUpgrade(m.Upgrade.Version)
			}
			continue
		case *controlv1.FollowResponse_File_:
			if err := f.save(m.File.Name, m.File.Data); err != nil {
				return err
			}
			continue
		case *controlv1.FollowResponse_Copy_:
			if copying == nil {
				if err := os.MkdirAll(f.Dir, 0o700); err != nil {
					return err
				}
				if copying, err = os.CreateTemp(f.Dir, ".copy-*"); err != nil {
					return err
				}
			}
			if _, err := copying.Write(m.Copy.Data); err != nil {
				return err
			}
			continue
		case *controlv1.FollowResponse_Copied_:
			if copying == nil {
				return errors.New("an empty copy")
			}
			if _, err := copying.Seek(0, io.SeekStart); err != nil {
				return err
			}
			at = unwire(m.Copied.Position)
			if f.OnCopy != nil {
				f.OnCopy()
			}
			f.mu.Lock()
			err := f.target.Restore(copying, at)
			f.mu.Unlock()
			copying.Close()
			os.Remove(copying.Name())
			copying = nil
			if err != nil {
				return fmt.Errorf("restore the copy: %w", err)
			}
		case *controlv1.FollowResponse_Chunk_:
			chunk = append(chunk, m.Chunk.Data...)
			if m.Chunk.More {
				continue
			}
			c := Chunk{From: unwire(m.Chunk.From), Data: chunk, Checkpoint: m.Chunk.Checkpoint}
			copy(c.Sum[:], m.Chunk.Sum)
			chunk = nil
			f.mu.Lock()
			at, err = f.target.Apply(c)
			f.mu.Unlock()
			if err != nil {
				return err // connecting again takes a full copy
			}
		default:
			continue
		}
		if f.OnApplied != nil {
			f.OnApplied(at)
		}
		if err := stream.Send(&controlv1.FollowRequest{Kind: &controlv1.FollowRequest_Ack_{
			Ack: &controlv1.FollowRequest_Ack{Position: wire(at)}}}); err != nil {
			return streamError(stream, err)
		}
	}
}

// streamError is why a send failed: the send itself only says the stream ended.
func streamError(stream controlv1.ControlService_FollowClient, err error) error {
	if errors.Is(err, io.EOF) {
		for {
			if _, recv := stream.Recv(); recv != nil {
				return recv
			}
		}
	}
	return err
}

func unwire(p *controlv1.Position) Position {
	return Position{p.GetGeneration(), p.GetOffset()}
}

func (f *Follower) hashes() (map[string][]byte, error) {
	if _, err := os.Stat(f.Dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	// Host files are kept under the data directory, as a restore keeps them.
	files, err := backup.StateFiles(f.Dir, map[string]string{"host/controller.env": filepath.Join(f.Dir, "host", "controller.env")})
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for name, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		out[name] = sum[:]
	}
	return out, nil
}

// save writes one state file, readable by the controller alone.
func (f *Follower) save(name string, data []byte) error {
	if !backup.StateName(name) {
		return fmt.Errorf("the leader sent a file it may not: %q", name)
	}
	path := filepath.Join(f.Dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".file-*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

package recovery

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/s3"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Options say how this server is set up for the recovery.
type Options struct {
	DataDir string
	// EnvFile is the controller's settings file, written from the backup's.
	EnvFile string
	// Source is the storage as given; empty when recovering from a file, whose
	// own settings then apply.
	Source   Source
	PublicIP string
	Drill    bool
	// Version is this release.
	Version string
	// Rejoin writes the token the local agent joins again with.
	Rejoin func(dataDir string) error
	// Move: the backup comes from a controller that is being left (Phase
	// 29d). The recovery starts as a drill, until it is verified.
	Move *MoveSource
}

// MoveSource is the controller being moved away from.
type MoveSource struct {
	From, Pin, Token, Receiver string
	AllowHTTP                  bool
	// Copied are the finished copies on this server (Phase 29e).
	Copied map[string]string
}

// Report is what Prepare did.
type Report struct {
	// Resumed: an earlier run of this recovery had already restored.
	Resumed bool
	Files   int
}

const hostEnvFile = "host/controller.env"

// Prepare restores a backup into the data directory and sets it up to
// recover: nothing is left behind when it fails. Running it again resumes.
func Prepare(ctx context.Context, c Candidate, recoveryKey string, o Options) (Report, error) {
	if o.PublicIP == "" {
		return Report{}, errors.New("the public IP of this server is needed (--public-ip)")
	}
	if err := CheckVersion(c, o.Version); err != nil {
		return Report{}, err
	}
	abs, err := filepath.Abs(o.DataDir)
	if err != nil {
		return Report{}, err
	}
	o.DataDir = abs
	db := filepath.Join(o.DataDir, "syncloud.db")
	if _, err := os.Stat(db); err == nil {
		return resume(ctx, c, o, db)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Report{}, err
	}
	parent := filepath.Dir(o.DataDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return Report{}, err
	}
	tmp, err := os.MkdirTemp(parent, filepath.Base(o.DataDir)+".restore-*")
	if err != nil {
		return Report{}, err
	}
	defer os.RemoveAll(tmp)
	files, err := backup.Restore(c.Bundle, recoveryKey, tmp, false)
	if err != nil {
		return Report{}, err
	}
	oldEnv, err := os.ReadFile(filepath.Join(tmp, hostEnvFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Report{}, err
	}
	env, oldAddr, newAddr := controllerEnv(string(oldEnv), o)

	st, err := store.Open(ctx, filepath.Join(tmp, "syncloud.db"))
	if err != nil {
		return Report{}, err
	}
	defer st.Close()
	if err := repoint(ctx, st, tmp, c, o); err != nil {
		return Report{}, err
	}
	var moving *Move
	if o.Move != nil { // read before it is forgotten
		if moving, err = moveFrom(ctx, st, tmp, *o.Move); err != nil {
			return Report{}, err
		}
	}
	if err := Sanitize(ctx, st); err != nil {
		return Report{}, err
	}
	state := State{ID: auth.NewID("rec_"), Active: true, Drill: o.Drill || moving != nil, StartedAt: time.Now().UTC().Truncate(time.Second),
		Source: c.Where(), OldAddress: oldAddr, NewAddress: newAddr, OldIP: envValue(string(oldEnv), "SYNCLOUD_PUBLIC_IP"), NewIP: o.PublicIP,
		BackupAt: c.CreatedAt.UTC(), Phase: PhaseClaim, Move: moving}
	if err := SaveState(ctx, st, state); err != nil {
		return Report{}, err
	}
	if !state.Drill {
		if err := backup.WriteClaim(tmp); err != nil {
			return Report{}, err
		}
	}
	if err := o.Rejoin(tmp); err != nil {
		return Report{}, fmt.Errorf("prepare the local agent's token: %w", err)
	}
	if err := st.Close(); err != nil {
		return Report{}, err
	}
	if err := moveFiles(tmp, o.DataDir); err != nil {
		return Report{}, err
	}
	if err := writeEnv(o.EnvFile, env); err != nil {
		return Report{}, err
	}
	return Report{Files: len(files)}, nil
}

// moveFrom is the move a backup was made for: the one its controller made
// ready for this server.
func moveFrom(ctx context.Context, st *store.Store, dataDir string, from MoveSource) (*Move, error) {
	raw, ok, err := st.GetSetting(ctx, move.SettingState)
	if err != nil {
		return nil, err
	}
	var r move.Record
	if ok {
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("the move in the backup is damaged: %w", err)
		}
	}
	if r.State != move.Ready || r.Receiver != from.Receiver {
		return nil, errors.New("the backup is not the one the old controller made for this move")
	}
	box, err := secrets.Load(dataDir)
	if err != nil {
		return nil, err
	}
	return &Move{From: from.From, Pin: from.Pin, Receiver: from.Receiver, AllowHTTP: from.AllowHTTP, Finals: r.Finals, Copied: from.Copied,
		Token: base64.StdEncoding.EncodeToString(box.Seal([]byte(from.Token), []byte(moveTokenAAD)))}, nil
}

// Inspect reads a backup without restoring it: it is opened in a folder under
// work (dir), removed again once look returns.
func Inspect(ctx context.Context, c Candidate, recoveryKey, work string, look func(st *store.Store, box *secrets.Box, dir string) error) error {
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(work, ".syncloud-check-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if _, err := backup.Restore(c.Bundle, recoveryKey, tmp, false); err != nil {
		return err
	}
	st, err := store.Open(ctx, filepath.Join(tmp, "syncloud.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	box, err := secrets.Load(tmp)
	if err != nil {
		return err
	}
	return look(st, box, tmp)
}

// CheckStorage reports whether this server can read the recovery storage a
// backup names. work is a folder for a temporary copy, removed again.
func CheckStorage(ctx context.Context, c Candidate, recoveryKey, work string) error {
	return Inspect(ctx, c, recoveryKey, work, func(st *store.Store, box *secrets.Box, dir string) error {
		m := backup.NewManager(st, box, dir, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		conns := s3.New(st, box)
		m.Connection = func(ctx context.Context, ref string) (backup.Creds, error) {
			a, err := conns.Credentials(ctx, ref)
			return backup.Creds{ID: ref, URL: a.URL, Region: a.Region, AccessKeyID: a.AccessKeyID, SecretAccessKey: a.SecretAccessKey, PathStyle: a.PathStyle}, err
		}
		if err := m.Load(ctx); err != nil {
			return err
		}
		if err := m.Reachable(ctx); err != nil {
			return fmt.Errorf("this server cannot read the recovery storage: %w", err)
		}
		return nil
	})
}

// CheckVersion refuses a backup made by a newer release than this one.
func CheckVersion(c Candidate, ours string) error {
	if newer(c.Meta.Version, ours) {
		return fmt.Errorf("the backup was made by SynCloud %s, newer than this %s: install version %s (--version %s)",
			c.Meta.Version, ours, c.Meta.Version, c.Meta.Version)
	}
	return nil
}

// Existing is the recovery a data directory already holds, if any.
func Existing(ctx context.Context, dataDir string) (State, bool) {
	db := filepath.Join(dataDir, "syncloud.db")
	if _, err := os.Stat(db); err != nil {
		return State{}, false
	}
	return readState(ctx, db)
}

// repoint makes the restored controller reach the storage as the person did.
func repoint(ctx context.Context, st *store.Store, dataDir string, c Candidate, o Options) error {
	if o.Source.URL == "" {
		return nil
	}
	box, err := secrets.Load(dataDir)
	if err != nil {
		return err
	}
	access := o.Source.config()
	access.Prefix = c.Prefix
	conns := s3.New(st, box)
	return backup.Repoint(ctx, st, box, access, func(ctx context.Context, id string, a backup.Config) error {
		return conns.Repoint(ctx, id, s3.EndpointInput{URL: a.Endpoint, Region: a.Region, AccessKeyID: a.AccessKeyID,
			SecretAccessKey: a.SecretAccessKey, PathStyle: a.PathStyle})
	})
}

// readState reads a data directory's recovery state without changing
// anything in it.
func readState(ctx context.Context, db string) (State, bool) {
	var s State
	h, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		return s, false
	}
	defer h.Close()
	var raw string
	if err := h.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, SettingState).Scan(&raw); err != nil {
		return s, false
	}
	return s, json.Unmarshal([]byte(raw), &s) == nil
}

// resume carries on a recovery already restored into the data directory;
// any other controller there is left alone.
func resume(ctx context.Context, c Candidate, o Options, db string) (Report, error) {
	s, ok := readState(ctx, db)
	same := ok && s.Move == nil && s.Source == c.Where() && s.Drill == o.Drill
	if o.Move != nil {
		// A move is the same one for the same token; it is a drill only
		// until it switched.
		same = ok && s.Move != nil && s.Move.From == o.Move.From && s.Move.Receiver == o.Move.Receiver && !s.Move.Cancelled
	}
	if !same || !s.Active {
		return Report{}, fmt.Errorf("%s already has a controller: recover onto a server without one", o.DataDir)
	}
	st, err := store.Open(ctx, db)
	if err != nil {
		return Report{}, err
	}
	defer st.Close()
	if err := repoint(ctx, st, o.DataDir, c, o); err != nil { // a corrected key applies
		return Report{}, err
	}
	oldEnv, err := os.ReadFile(filepath.Join(o.DataDir, hostEnvFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Report{}, err
	}
	env, _, _ := controllerEnv(string(oldEnv), o)
	if err := writeEnv(o.EnvFile, env); err != nil {
		return Report{}, err
	}
	if err := o.Rejoin(o.DataDir); err != nil {
		return Report{}, err
	}
	return Report{Resumed: true}, nil
}

// moveFiles puts the restored files in place, the database last: until it is
// there, the directory holds no controller.
func moveFiles(from, to string) error {
	if _, err := os.Stat(to); errors.Is(err, os.ErrNotExist) {
		return os.Rename(from, to)
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	var names, last []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "syncloud.db") {
			last = append([]string{e.Name()}, last...)
		} else {
			names = append(names, e.Name())
		}
	}
	// The database file itself after its journal files.
	for i, n := range last {
		if n == "syncloud.db" {
			last = append(append(last[:i:i], last[i+1:]...), n)
			break
		}
	}
	for _, n := range append(names, last...) {
		if err := os.RemoveAll(filepath.Join(to, n)); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(from, n), filepath.Join(to, n)); err != nil {
			return err
		}
	}
	return nil
}

// envValue is a setting of an environment file.
func envValue(env, key string) string {
	for _, l := range strings.Split(env, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+"="); ok {
			return strings.Trim(v, `"'`)
		}
	}
	return ""
}

// controllerEnv is the backup's controller settings for this server: the
// data directory and this server's addresses replace the old ones. A name
// the agents were told to dial is kept.
func controllerEnv(old string, o Options) (env, oldAddr, newAddr string) {
	if old == "" {
		old = "# SynCloud controller settings (flags: syncloud-controller --help)\nSYNCLOUD_LISTEN=127.0.0.1:7070\nSYNCLOUD_AGENT_LISTEN=0.0.0.0:7443\n"
	}
	lines := strings.Split(strings.TrimRight(old, "\n"), "\n")
	oldAddr = envValue(old, "SYNCLOUD_AGENT_ADVERTISE")
	host, port := o.PublicIP, "7443"
	if h, p, err := net.SplitHostPort(oldAddr); err == nil {
		port = p
		if _, err := netip.ParseAddr(h); err != nil && h != "" {
			host = h
		}
	}
	newAddr = net.JoinHostPort(host, port)
	set := map[string]string{"SYNCLOUD_DATA_DIR": o.DataDir, "SYNCLOUD_PUBLIC_IP": o.PublicIP, "SYNCLOUD_AGENT_ADVERTISE": newAddr}
	done := map[string]bool{}
	for i, l := range lines {
		key, _, ok := strings.Cut(strings.TrimSpace(l), "=")
		if v, replace := set[key]; ok && replace {
			lines[i], done[key] = key+"="+v, true
		}
	}
	for _, key := range []string{"SYNCLOUD_DATA_DIR", "SYNCLOUD_PUBLIC_IP", "SYNCLOUD_AGENT_ADVERTISE"} {
		if !done[key] {
			lines = append(lines, key+"="+set[key])
		}
	}
	return strings.Join(lines, "\n") + "\n", oldAddr, newAddr
}

func writeEnv(path, env string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(env), 0o600)
}

// newer reports whether version a is newer than b; false when either is not
// a release number (a development build).
func newer(a, b string) bool {
	parse := func(v string) ([3]int, bool) {
		var out [3]int
		v, _, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
		parts := strings.Split(v, ".")
		if len(parts) != 3 {
			return out, false
		}
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil {
				return out, false
			}
			out[i] = n
		}
		return out, true
	}
	x, okA := parse(a)
	y, okB := parse(b)
	if !okA || !okB {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// Sanitize makes a restored controller forget what is no longer safe to act
// on, since the backup is older than the cluster was: a move of the
// controller it was made on (it would think itself left), removals of database
// volumes (the volume may hold newer data by now; the containers are still
// stopped) and cloud servers it was waiting for (they may have joined since,
// and would be deleted).
func Sanitize(ctx context.Context, st *store.Store) error {
	if err := st.DeleteSetting(ctx, move.SettingState); err != nil {
		return fmt.Errorf("forget the move: %w", err)
	}
	if err := st.ForgetDatabaseOrphanVolumes(ctx); err != nil {
		return fmt.Errorf("forget pending volume removals: %w", err)
	}
	if err := st.AbandonCreatingPoolServers(ctx, "being created when the restored backup was made: check it at the provider", time.Now().UTC()); err != nil {
		return fmt.Errorf("forget cloud servers being created: %w", err)
	}
	if err := st.ResetControllers(ctx, time.Now()); err != nil {
		return fmt.Errorf("forget the old standby controllers: %w", err)
	}
	return nil
}

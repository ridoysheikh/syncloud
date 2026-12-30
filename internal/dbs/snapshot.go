package dbs

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/redis/go-redis/v9"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// Valkey snapshots (Phase 29b): the controller copies every key with DUMP
// and PTTL into an encrypted object in the recovery storage, or in a bucket
// chosen for the database, and loads one
// with RESTORE into a new database. Keys are copied one after another, so a
// snapshot is not one instant across keys: a key written during it may be
// copied before or after the change.

const (
	snapMagic = "SVK1\n"
	snapEnd   = ^uint32(0) // key length that ends the snapshot
	// By default a database with persistence is copied every 6 hours and
	// the newest 28 copies are kept (a week).
	snapshotEveryHours = 6
	snapshotKeep       = 28
	maxSnapshotKeep    = 500
	// snapshotRetry is the wait after a failed snapshot.
	snapshotRetry = time.Hour
)

// SnapshotSpec is how a Valkey database is backed up.
type SnapshotSpec struct {
	// Off: no copies are taken; those already taken stay.
	Off bool `json:"off,omitempty"`
	// Endpoint (an S3 connection) and Bucket are a place of the database's
	// own; both empty, the copies go to the recovery storage.
	Endpoint   string `json:"endpoint,omitempty"`
	Bucket     string `json:"bucket,omitempty"`
	EveryHours int    `json:"everyHours"`
	// Keep is how many copies are kept.
	Keep int `json:"keep"`
}

func (b *SnapshotSpec) normalize() error {
	if b.EveryHours == 0 {
		b.EveryHours = snapshotEveryHours
	}
	if b.Keep == 0 {
		b.Keep = snapshotKeep
	}
	if b.EveryHours < 1 || b.EveryHours > 168 {
		return errors.New("backup.everyHours must be between 1 and 168")
	}
	if b.Keep < 1 || b.Keep > maxSnapshotKeep {
		return fmt.Errorf("backup.keep must be between 1 and %d", maxSnapshotKeep)
	}
	if (b.Endpoint == "") != (b.Bucket == "") {
		return errors.New("backup: give both endpoint and bucket, or neither for the recovery storage")
	}
	return nil
}

// snapshots is the database's backup settings, with the defaults.
func (s Spec) snapshots() SnapshotSpec {
	b := SnapshotSpec{}
	if s.Backup != nil {
		b = *s.Backup
	}
	if b.EveryHours == 0 {
		b.EveryHours = snapshotEveryHours
	}
	if b.Keep == 0 {
		b.Keep = snapshotKeep
	}
	return b
}

// snapshotStorage is where a Valkey database's new snapshots go: its folder
// in its own bucket, else in the recovery storage. None with backups off.
func (m *Manager) snapshotStorage(d store.Database) (backup.Storage, bool) {
	spec, _ := parseSpec(d.Spec)
	var s backup.Storage
	switch b := spec.snapshots(); {
	case b.Off:
		return s, false
	case b.Endpoint != "":
		s = backup.Storage{EndpointID: b.Endpoint, Bucket: b.Bucket}
	default:
		if m.Recovery == nil {
			return s, false
		}
		var ok bool
		if s, ok = m.Recovery(); !ok {
			return s, false
		}
	}
	s.Prefix = s.Path("syncloud-valkey", d.ID)
	return s, true
}

// snapEntry is one key.
type snapEntry struct {
	DB        uint32 // the logical database
	Key       string
	ExpiresAt int64 // unix milliseconds; 0: no expiry
	Dump      []byte
}

type snapWriter struct {
	w   *bufio.Writer
	err error
}

func newSnapWriter(w io.Writer) *snapWriter {
	s := &snapWriter{w: bufio.NewWriterSize(w, 64<<10)}
	_, s.err = s.w.WriteString(snapMagic)
	return s
}

func (s *snapWriter) u32(v uint32) {
	if s.err == nil {
		s.err = binary.Write(s.w, binary.BigEndian, v)
	}
}

func (s *snapWriter) write(e snapEntry) error {
	if len(e.Key) >= int(snapEnd) || len(e.Dump) >= int(snapEnd) {
		return fmt.Errorf("key %q is too large", e.Key)
	}
	s.u32(uint32(len(e.Key))) // first: snapEnd here ends the snapshot
	s.u32(e.DB)
	if s.err == nil {
		_, s.err = s.w.WriteString(e.Key)
	}
	if s.err == nil {
		s.err = binary.Write(s.w, binary.BigEndian, e.ExpiresAt)
	}
	s.u32(uint32(len(e.Dump)))
	if s.err == nil {
		_, s.err = s.w.Write(e.Dump)
	}
	return s.err
}

func (s *snapWriter) close() error {
	s.u32(snapEnd)
	if s.err == nil {
		s.err = s.w.Flush()
	}
	return s.err
}

// errSnapshot means a snapshot ended early or is not one.
var errSnapshot = errors.New("the snapshot is incomplete or not a Valkey snapshot")

// readSnapshot calls fn for every key, and fails when the snapshot has no
// end marker.
func readSnapshot(r io.Reader, fn func(snapEntry) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	head := make([]byte, len(snapMagic))
	if _, err := io.ReadFull(br, head); err != nil || string(head) != snapMagic {
		return errSnapshot
	}
	for {
		var kl uint32
		if err := binary.Read(br, binary.BigEndian, &kl); err != nil {
			return errSnapshot
		}
		if kl == snapEnd {
			return nil
		}
		var e snapEntry
		if binary.Read(br, binary.BigEndian, &e.DB) != nil {
			return errSnapshot
		}
		key := make([]byte, kl)
		if _, err := io.ReadFull(br, key); err != nil {
			return errSnapshot
		}
		e.Key = string(key)
		var dl uint32
		if binary.Read(br, binary.BigEndian, &e.ExpiresAt) != nil || binary.Read(br, binary.BigEndian, &dl) != nil {
			return errSnapshot
		}
		e.Dump = make([]byte, dl)
		if _, err := io.ReadFull(br, e.Dump); err != nil {
			return errSnapshot
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}

// onDatabase is a client of one logical database of the server c reaches.
func onDatabase(c *redis.Client, db int) *redis.Client {
	o := *c.Options()
	o.DB = db
	return redis.NewClient(&o)
}

// logicalDatabases lists the databases that hold keys.
func logicalDatabases(ctx context.Context, c *redis.Client) ([]int, error) {
	info, err := c.Info(ctx, "keyspace").Result()
	if err != nil {
		return nil, err
	}
	var out []int
	for _, line := range strings.Split(info, "\n") {
		name, _, ok := strings.Cut(strings.TrimSpace(line), ":")
		num, isDB := strings.CutPrefix(name, "db")
		if n, err := strconv.Atoi(num); ok && isDB && err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

// writeSnapshot copies every key of every logical database of the server c
// reaches.
func writeSnapshot(ctx context.Context, c *redis.Client, w *snapWriter) (int, error) {
	dbs, err := logicalDatabases(ctx, c)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, db := range dbs {
		one := onDatabase(c, db)
		k, err := writeDatabase(ctx, one, uint32(db), w)
		one.Close()
		n += k
		if err != nil {
			return n, fmt.Errorf("database %d: %w", db, err)
		}
	}
	return n, nil
}

// writeDatabase copies the keys of one logical database.
func writeDatabase(ctx context.Context, c *redis.Client, db uint32, w *snapWriter) (int, error) {
	n := 0
	var cursor uint64
	for {
		keys, next, err := c.Scan(ctx, cursor, "", 500).Result()
		if err != nil {
			return n, err
		}
		pipe := c.Pipeline()
		dumps := make([]*redis.StringCmd, len(keys))
		ttls := make([]*redis.DurationCmd, len(keys))
		for i, k := range keys {
			dumps[i], ttls[i] = pipe.Dump(ctx, k), pipe.PTTL(ctx, k)
		}
		if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
			return n, err
		}
		now := time.Now()
		for i, k := range keys {
			dump, err := dumps[i].Result()
			if errors.Is(err, redis.Nil) {
				continue // deleted since the scan
			} else if err != nil {
				return n, err
			}
			ttl := ttls[i].Val()
			if ttl == -2 { // expired since
				continue
			}
			// The moment it expires, so loading it later gives it no new
			// life. -1 (no expiry) stays 0; under 1 ms left is not "none".
			var at int64
			if ttl != -1 {
				at = now.Add(max(ttl, time.Millisecond)).UnixMilli()
			}
			if err := w.write(snapEntry{DB: db, Key: k, ExpiresAt: at, Dump: []byte(dump)}); err != nil {
				return n, err
			}
			n++
		}
		if cursor = next; cursor == 0 {
			return n, nil
		}
	}
}

// loadSnapshot restores every key into the server c reaches. Keys whose time
// has passed are not created.
func loadSnapshot(ctx context.Context, c *redis.Client, r io.Reader) (int, error) {
	n := 0
	var (
		db   uint32
		one  *redis.Client
		pipe redis.Pipeliner
	)
	flush := func() error {
		if pipe == nil || pipe.Len() == 0 {
			return nil
		}
		_, err := pipe.Exec(ctx)
		return err
	}
	defer func() {
		if one != nil {
			one.Close()
		}
	}()
	err := readSnapshot(r, func(e snapEntry) error {
		if one == nil || e.DB != db {
			if err := flush(); err != nil {
				return err
			}
			if one != nil {
				one.Close()
			}
			db, one = e.DB, onDatabase(c, int(e.DB))
			pipe = one.Pipeline()
		}
		args := []any{"restore", e.Key, e.ExpiresAt, string(e.Dump), "replace"}
		if e.ExpiresAt > 0 {
			args = append(args, "absttl")
		}
		pipe.Do(ctx, args...)
		n++
		if pipe.Len() >= 200 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return n, err
	}
	return n, flush()
}

func snapshotName(t time.Time) string { return "snap-" + t.UTC().Format("20060102T150405Z") + ".svk" }

// snapshotRecent are the copies never thinned.
const snapshotRecent = 12

// pruneSnapshots lists the copies to remove: all but the newest twelve and,
// older than those, the first of every window, at most keep of each. Other
// objects are never touched.
func pruneSnapshots(names []string, keep int, every time.Duration) (drop []string) {
	var snaps []string
	for _, n := range names {
		if strings.HasPrefix(n, "snap-") && strings.HasSuffix(n, ".svk") {
			snaps = append(snaps, n)
		}
	}
	slices.Sort(snaps)
	slices.Reverse(snaps) // names hold the UTC time: newest first
	if len(snaps) <= min(snapshotRecent, keep) {
		return nil
	}
	older := snaps[min(snapshotRecent, keep):]
	window := func(name string) int64 {
		at, err := time.Parse("snap-20060102T150405Z.svk", name)
		if err != nil {
			return 0
		}
		return at.Unix() / int64(every/time.Second)
	}
	first := map[int64]string{}
	for _, n := range older {
		first[window(n)] = n // the later one in the list is the older
	}
	kept := 0
	for _, n := range older {
		if first[window(n)] == n && kept < keep {
			kept++
			continue
		}
		drop = append(drop, n)
	}
	return drop
}

// Snapshot is one stored snapshot.
type Snapshot struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

func (m *Manager) storageClient(ctx context.Context, s backup.Storage) (*minio.Client, error) {
	if m.S3 == nil {
		return nil, errors.New("S3 endpoints are not available")
	}
	a, err := m.S3(ctx, s.EndpointID)
	if err != nil {
		return nil, err
	}
	return s3Client(a)
}

func listSnapshots(ctx context.Context, cl *minio.Client, s backup.Storage) ([]Snapshot, error) {
	out := []Snapshot{}
	for o := range cl.ListObjects(ctx, s.Bucket, minio.ListObjectsOptions{Prefix: s.Prefix + "/"}) {
		if o.Err != nil {
			return nil, o.Err
		}
		name := strings.TrimPrefix(o.Key, s.Prefix+"/")
		if strings.HasPrefix(name, "snap-") && strings.HasSuffix(name, ".svk") {
			out = append(out, Snapshot{Name: name, Size: o.Size, CreatedAt: o.LastModified.UTC()})
		}
	}
	slices.SortFunc(out, func(a, b Snapshot) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

// Snapshots lists a Valkey database's snapshots, newest first.
func (m *Manager) Snapshots(ctx context.Context, d store.Database) ([]Snapshot, error) {
	if d.Engine != EngineValkey {
		return nil, ErrInvalid{errors.New(d.Name + " is not a Valkey database")}
	}
	s, ok := m.snapshotLocation(d)
	if !ok {
		return []Snapshot{}, nil
	}
	cl, err := m.storageClient(ctx, s)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return listSnapshots(ctx, cl, s)
}

// SnapshotStatus is a Valkey database's backups as the dashboard shows them.
type SnapshotStatus struct {
	Items []Snapshot `json:"items"`
	Off   bool       `json:"off"`
	// Location is where new snapshots go, or with backups off where the
	// existing ones are.
	Location string     `json:"location,omitempty"`
	LastAt   *time.Time `json:"lastAt,omitempty"`
	// EverySeconds is how soon a change is copied: five minutes, or longer
	// when copies are slow.
	EverySeconds int `json:"everySeconds,omitempty"`
	// Error is the last attempt's; ListError why Items could not be read.
	Error     string `json:"error,omitempty"`
	ListError string `json:"listError,omitempty"`
}

// SnapshotStatus reports the backups. Storage that cannot be read is
// reported, not an error: the settings must stay in reach to correct it.
func (m *Manager) SnapshotStatus(ctx context.Context, d store.Database) (SnapshotStatus, error) {
	if d.Engine != EngineValkey {
		return SnapshotStatus{}, ErrInvalid{errors.New(d.Name + " is not a Valkey database")}
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return SnapshotStatus{}, err
	}
	r := parseSnapRecord(d.Snapshots)
	out := SnapshotStatus{Items: []Snapshot{}, Off: spec.snapshots().Off, LastAt: r.At, Error: r.Error}
	if !out.Off && spec.Persistence != "none" {
		out.EverySeconds = int(snapshotInterval(r) / time.Second)
	}
	to, ok := m.snapshotStorage(d)
	if !ok {
		to, ok = m.snapshotLocation(d)
	}
	if ok {
		out.Location = "s3://" + to.Bucket + "/" + to.Prefix
	}
	if items, err := m.Snapshots(ctx, d); err != nil {
		out.ListError = err.Error()
	} else {
		out.Items = items
	}
	return out, nil
}

// errSnapshotBusy: one snapshot or restore runs at a time.
var errSnapshotBusy = ErrInvalid{errors.New("a snapshot is already running")}

// snapshotKey returns the database's snapshot key, making it first.
func (m *Manager) snapshotKey(ctx context.Context, d store.Database) (string, error) {
	sec, err := m.secrets(d)
	if err != nil {
		return "", err
	}
	if sec.SnapshotKey != "" {
		return sec.SnapshotKey, nil
	}
	sec.SnapshotKey = newWalgKey()
	b, _ := json.Marshal(sec)
	if err := m.st.SetDatabaseSecrets(ctx, d.ID, m.box.Seal(b, aad(d.ID))); err != nil {
		return "", err
	}
	m.lifecycle() // the next controller backup must carry the key
	return sec.SnapshotKey, nil
}

// snapshotClient reaches the primary with timeouts for long copies.
func (m *Manager) snapshotClient(ctx context.Context, d store.Database) (*redis.Client, error) {
	c, err := m.primaryClient(ctx, d)
	if err != nil {
		return nil, err
	}
	o := *c.Options()
	o.ReadTimeout, o.WriteTimeout, o.PoolSize = 30*time.Second, 30*time.Second, 1
	return redis.NewClient(&o), nil
}

// TakeSnapshot copies a Valkey database into its folder in the recovery
// storage and removes copies beyond the newest snapshotKeep.
func (m *Manager) TakeSnapshot(ctx context.Context, d store.Database) (Snapshot, error) {
	if m.backupHeld(d.ID) {
		return Snapshot{}, backup.ErrRecovering
	}
	if err := backup.StandbyError(m.Standby); err != nil {
		return Snapshot{}, err
	}
	if d.Engine != EngineValkey {
		return Snapshot{}, ErrInvalid{errors.New(d.Name + " is not a Valkey database")}
	}
	if !m.snapMu.TryLock() {
		return Snapshot{}, errSnapshotBusy
	}
	defer m.snapMu.Unlock()
	// Read again now that no other snapshot runs: the caller's copy may be
	// from before one made the key.
	d, err := m.st.DatabaseByID(ctx, d.ID)
	if err != nil {
		return Snapshot{}, err
	}
	spec, err := parseSpec(d.Spec)
	if err != nil {
		return Snapshot{}, err
	}
	settings := spec.snapshots()
	if settings.Off {
		return Snapshot{}, ErrInvalid{fmt.Errorf("backups of %s are turned off", d.Name)}
	}
	s, ok := m.snapshotStorage(d)
	if !ok {
		return Snapshot{}, ErrInvalid{errNoRecovery}
	}
	if r := parseSnapRecord(d.Snapshots).Restore; r != nil && !r.Done && r.Tries < restoreTries {
		return Snapshot{}, ErrInvalid{errors.New(d.Name + " is still being restored from a snapshot")}
	}
	key, err := m.snapshotKey(ctx, d)
	if err != nil {
		return Snapshot{}, err
	}
	rawKey, _ := hex.DecodeString(key)
	c, err := m.snapshotClient(ctx, d)
	if err != nil {
		return Snapshot{}, err
	}
	defer c.Close()
	cl, err := m.storageClient(ctx, s)
	if err != nil {
		return Snapshot{}, err
	}
	// Before the copy: what is written while it runs is copied next time.
	mark := ""
	if raw, err := c.Info(ctx, "persistence").Result(); err == nil {
		mark = writeMark(parseInfo(raw))
	}
	started := time.Now()
	now := m.now().UTC()
	name := snapshotName(now)
	pr, pw := io.Pipe()
	keys := 0
	go func() {
		sw, err := backup.NewSealWriter(pw, rawKey)
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		w := newSnapWriter(sw)
		if keys, err = writeSnapshot(ctx, c, w); err == nil {
			if err = w.close(); err == nil {
				err = sw.Close()
			}
		}
		pw.CloseWithError(err)
	}()
	info, err := cl.PutObject(ctx, s.Bucket, s.Path(name), pr, -1, minio.PutObjectOptions{ContentType: "application/octet-stream", PartSize: 16 << 20})
	_ = pr.CloseWithError(err)
	m.recordSnapshot(ctx, d.ID, s, now, mark, time.Since(started), err)
	if err != nil {
		return Snapshot{}, fmt.Errorf("snapshot of %s: %w", d.Name, err)
	}
	m.event(ctx, d.ID, "snapshot", "", name, fmt.Sprintf("%d keys", keys), "syncloud")
	if all, err := listSnapshots(ctx, cl, s); err == nil && !(m.Hold != nil && m.Hold("prune")) {
		names := make([]string, len(all))
		for i, x := range all {
			names[i] = x.Name
		}
		for _, n := range pruneSnapshots(names, settings.Keep, time.Duration(settings.EveryHours)*time.Hour) {
			_ = cl.RemoveObject(ctx, s.Bucket, s.Path(n), minio.RemoveObjectOptions{})
		}
	}
	return Snapshot{Name: name, Size: info.Size, CreatedAt: now}, nil
}

// recordSnapshot notes when the last snapshot ran, how it went and, when it
// succeeded, where it is.
func (m *Manager) recordSnapshot(ctx context.Context, id string, to backup.Storage, at time.Time, mark string, took time.Duration, err error) {
	if err == nil {
		if kerr := m.keepFormerSnapshots(ctx, id, to); kerr != nil {
			// The record keeps pointing at the old storage; tried again.
			m.log.Warn("keep the former snapshot storage", "database", id, "err", kerr)
			return
		}
	}
	uerr := m.updateSnapRecord(ctx, id, func(r *snapRecord) {
		r.TriedAt, r.Error = &at, ""
		if err != nil {
			r.Error = err.Error()
			r.Failures++
		} else {
			r.At, r.Store, r.Changes, r.SameAt = &at, &to, mark, nil
			r.TookSeconds, r.Failures = int(took/time.Second), 0
		}
	})
	if uerr != nil {
		m.log.Warn("record a snapshot", "database", id, "err", uerr)
	}
}

// keepFormerSnapshots records the storage snapshots were in before they
// moved to another.
func (m *Manager) keepFormerSnapshots(ctx context.Context, id string, to backup.Storage) error {
	d, err := m.st.DatabaseByID(ctx, id)
	if err != nil {
		return err
	}
	r := parseSnapRecord(d.Snapshots)
	if r.Store == nil || *r.Store == to {
		return nil
	}
	sec, err := m.secrets(d)
	if err != nil {
		return err
	}
	return m.keepSnapshots(ctx, d, *r.Store, sec)
}

// snapshotEvery is the longest a written change waits for its copy (Phase
// 30f), and snapshotSlow the copy time after which copies space out.
const (
	snapshotEvery = 5 * time.Minute
	snapshotSlow  = time.Minute
	// snapshotQuick is how many failures are retried soon.
	snapshotQuick = 3
)

// snapshotInterval is the wait from one copy to the next.
func snapshotInterval(r snapRecord) time.Duration {
	if took := time.Duration(r.TookSeconds) * time.Second; took > snapshotSlow {
		return max(snapshotEvery, 10*took)
	}
	return snapshotEvery
}

// writeMark says where a Valkey primary's writes stand: it moves with every
// write, and with every save.
func writeMark(i Info) string {
	if i["rdb_changes_since_last_save"] == "" {
		return ""
	}
	return i["rdb_changes_since_last_save"] + "@" + i["rdb_last_save_time"]
}

// snapshotDue reports whether a Valkey database should be copied now, to the
// current storage. mark is the primary's writeMark, "" when unknown.
func snapshotDue(spec Spec, r snapRecord, current backup.Storage, now time.Time, mark string) bool {
	if spec.Persistence == "none" {
		return false
	}
	if x := r.Restore; x != nil && !x.Done {
		return false // a copy now would be of half-loaded data
	}
	if r.TriedAt != nil && r.Error != "" {
		wait := snapshotRetry
		if r.Failures < snapshotQuick {
			wait = snapshotEvery
		}
		if now.Sub(*r.TriedAt) < wait {
			return false
		}
	}
	if r.At == nil || r.stale(current) {
		return true
	}
	since := now.Sub(*r.At)
	if mark == "" || r.Changes == "" {
		// Nothing to compare: by the clock, as before.
		return since >= time.Duration(spec.snapshots().EveryHours)*time.Hour
	}
	return mark != r.Changes && since >= snapshotInterval(r)
}

// snapshotTick starts a due snapshot in the background.
func (m *Manager) snapshotTick(ctx context.Context, d store.Database) {
	spec, err := parseSpec(d.Spec)
	if err != nil || d.Deleting {
		return
	}
	spec.ForEngine(d.Engine)
	s, ok := m.snapshotStorage(d)
	if !ok || backup.StandbyError(m.Standby) != nil || m.backupHeld(d.ID) {
		return
	}
	r, mark, now := parseSnapRecord(d.Snapshots), m.primaryMark(ctx, d), m.now()
	if !snapshotDue(spec, r, s, now, mark) {
		// Unchanged since its copy: said now and then, so that an idle
		// database still counts as protected.
		if r.At != nil && mark != "" && mark == r.Changes && (r.SameAt == nil || now.Sub(*r.SameAt) >= time.Hour) {
			at := now.UTC()
			_ = m.updateSnapRecord(ctx, d.ID, func(x *snapRecord) { x.SameAt = &at })
		}
		return
	}
	if _, err := m.primaryClient(ctx, d); err != nil {
		return // not up yet
	}
	go func() {
		// Busy with another database: the next tick tries again.
		if _, err := m.TakeSnapshot(context.WithoutCancel(ctx), d); err != nil && err != error(errSnapshotBusy) {
			m.log.Warn("valkey snapshot", "database", d.Name, "err", err)
		}
	}()
}

// primaryMark is the writeMark of the primary as last probed.
func (m *Manager) primaryMark(ctx context.Context, d store.Database) string {
	members, err := m.st.DatabaseMembers(ctx, d.ID)
	if err != nil {
		return ""
	}
	p, ok := primaryMember(parseState(d.State), members)
	if l := m.liveOf(p.ID); ok && l != nil && l.Role == "master" && l.Info != nil {
		return writeMark(l.Info)
	}
	return ""
}

// SnapshotRestore creates a Valkey database from a snapshot: of a database
// (From) or of a deleted one (Kept), the newest unless Name is given.
type SnapshotRestore struct {
	From string `json:"from,omitempty"`
	Kept string `json:"kept,omitempty"`
	Name string `json:"name,omitempty"`
}

// SnapshotRestoreState records it, until the keys are loaded.
type SnapshotRestoreState struct {
	Source   string     `json:"source"` // the database's name, as it was
	Endpoint string     `json:"endpoint"`
	Bucket   string     `json:"bucket"`
	Prefix   string     `json:"prefix"`
	Name     string     `json:"name"`
	Done     bool       `json:"done,omitempty"`
	Keys     int        `json:"keys,omitempty"`
	Tries    int        `json:"tries,omitempty"`
	TriedAt  *time.Time `json:"triedAt,omitempty"`
	Error    string     `json:"error,omitempty"`
	// Own: the database loads its own snapshot after the recovery that
	// began at Since.
	Own   bool      `json:"own,omitempty"`
	Since time.Time `json:"since,omitzero"`
}

// restoreTries is how often loading a snapshot is tried, 5 minutes apart.
const restoreTries = 6

// planSnapshotRestore finds the snapshot and its key.
func (m *Manager) planSnapshotRestore(ctx context.Context, r SnapshotRestore) (SnapshotRestoreState, string, error) {
	var st SnapshotRestoreState
	var key string
	var s backup.Storage
	switch {
	case (r.From == "") == (r.Kept == ""):
		return st, "", ErrInvalid{errors.New("snapshot: restore from a database (from) or a kept backup (kept)")}
	case r.From != "":
		src, err := m.st.DatabaseByName(ctx, r.From)
		if err != nil {
			return st, "", ErrInvalid{fmt.Errorf("no database %q to restore from", r.From)}
		}
		if src.Engine != EngineValkey {
			return st, "", ErrInvalid{fmt.Errorf("%s is not a Valkey database", src.Name)}
		}
		sec, err := m.secrets(src)
		if err != nil {
			return st, "", err
		}
		var ok bool
		if s, ok = m.snapshotLocation(src); !ok || sec.SnapshotKey == "" {
			return st, "", ErrInvalid{fmt.Errorf("%s has no snapshot yet", src.Name)}
		}
		st.Source, key = src.Name, sec.SnapshotKey
	default:
		k, err := m.st.KeptArchive(ctx, r.Kept)
		if err != nil || k.Engine != EngineValkey {
			return st, "", ErrInvalid{fmt.Errorf("no kept Valkey backup %q (synctl db kept)", r.Kept)}
		}
		if key, err = m.keptKey(ctx, k.ID); err != nil {
			return st, "", err
		}
		s, st.Source = backup.Storage{EndpointID: k.EndpointID, Bucket: k.Bucket, Prefix: k.Prefix}, k.Name
	}
	cl, err := m.storageClient(ctx, s)
	if err != nil {
		return st, "", err
	}
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	snaps, err := listSnapshots(lctx, cl, s)
	if err != nil {
		return st, "", fmt.Errorf("list the snapshots of %s: %w", st.Source, err)
	}
	for _, x := range snaps {
		if r.Name == "" || x.Name == r.Name {
			st.Endpoint, st.Bucket, st.Prefix, st.Name = s.EndpointID, s.Bucket, s.Prefix, x.Name
			return st, key, nil
		}
	}
	if r.Name != "" {
		return st, "", ErrInvalid{fmt.Errorf("%s has no snapshot %s", st.Source, r.Name)}
	}
	return st, "", ErrInvalid{fmt.Errorf("%s has no snapshot yet", st.Source)}
}

// restorePending reports whether a restore should be tried now.
func restorePending(r *SnapshotRestoreState, now time.Time) bool {
	return r != nil && !r.Done && r.Tries < restoreTries && (r.TriedAt == nil || now.Sub(*r.TriedAt) >= 5*time.Minute)
}

// claimRestore takes the snapshot lock for a restore that is still due. It
// reads the record again under the lock: the caller's copy may be from
// before the restore finished, and loading it again would write the snapshot
// over what the database holds now.
func (m *Manager) claimRestore(ctx context.Context, id string) (store.Database, SnapshotRestoreState, bool) {
	if !m.snapMu.TryLock() {
		return store.Database{}, SnapshotRestoreState{}, false
	}
	d, err := m.st.DatabaseByID(ctx, id)
	if err == nil && !d.Deleting {
		if r := parseSnapRecord(d.Snapshots).Restore; restorePending(r, m.now()) {
			return d, *r, true
		}
	}
	m.snapMu.Unlock()
	return store.Database{}, SnapshotRestoreState{}, false
}

// restoreTick loads the snapshot a new Valkey database was created from,
// once its primary answers.
func (m *Manager) restoreTick(ctx context.Context, d store.Database) {
	if d.Deleting || !restorePending(parseSnapRecord(d.Snapshots).Restore, m.now()) {
		return
	}
	if _, err := m.primaryClient(ctx, d); err != nil {
		return
	}
	d, r, ok := m.claimRestore(ctx, d.ID)
	if !ok {
		return
	}
	go func() {
		defer m.snapMu.Unlock()
		ctx := context.WithoutCancel(ctx)
		keys, err := m.loadRestore(ctx, d, r)
		m.finishRestore(ctx, d, keys, err)
	}()
}

// finishRestore records how a try to load a snapshot went.
func (m *Manager) finishRestore(ctx context.Context, d store.Database, keys int, err error) {
	var x SnapshotRestoreState
	now := m.now().UTC()
	uerr := m.updateSnapRecord(ctx, d.ID, func(r *snapRecord) {
		if r.Restore == nil {
			return
		}
		r.Restore.Tries++
		r.Restore.TriedAt = &now
		if err != nil {
			r.Restore.Error = err.Error()
		} else {
			r.Restore.Done, r.Restore.Keys, r.Restore.Error = true, keys, ""
		}
		x = *r.Restore
	})
	if uerr != nil {
		m.log.Warn("record a snapshot restore", "database", d.Name, "err", uerr)
		return
	}
	if err != nil {
		m.log.Warn("valkey snapshot restore", "database", d.Name, "try", x.Tries, "err", err)
		if x.Tries >= restoreTries {
			m.event(ctx, d.ID, "restore", "", "", "the snapshot could not be loaded: "+err.Error(), "syncloud")
		}
	} else {
		m.event(ctx, d.ID, "restore", x.Source, x.Name, fmt.Sprintf("%d keys loaded", keys), "syncloud")
	}
	m.publish(ctx, d.ID)
}

func (m *Manager) loadRestore(ctx context.Context, d store.Database, r SnapshotRestoreState) (int, error) {
	sec, err := m.secrets(d)
	if err != nil {
		return 0, err
	}
	key, err := hex.DecodeString(sec.RestoreSnapshotKey)
	if err != nil {
		return 0, err
	}
	s := backup.Storage{EndpointID: r.Endpoint, Bucket: r.Bucket, Prefix: r.Prefix}
	cl, err := m.storageClient(ctx, s)
	if err != nil {
		return 0, err
	}
	obj, err := cl.GetObject(ctx, s.Bucket, s.Path(r.Name), minio.GetObjectOptions{})
	if err != nil {
		return 0, err
	}
	defer obj.Close()
	plain, err := backup.NewOpenReader(obj, key)
	if err != nil {
		return 0, err
	}
	c, err := m.snapshotClient(ctx, d)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return loadSnapshot(ctx, c, plain)
}

package backup

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/ridoysheikh/syncloud/internal/events"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	settingConfig = "backup.config"
	settingSecret = "backup.secret"
	settingStatus = "backup.status"

	// TopicUpdated carries Status after every backup run.
	TopicUpdated = "backup.updated"
)

// Config is where and how often backups go. With EndpointID the
// credentials are a registered S3 connection's, read live at every run, so
// rotating its key there applies here too; otherwise they are the ones
// entered with the settings, and the secret is stored sealed.
type Config struct {
	// EndpointID is a registered S3 connection (ID; name accepted on input).
	EndpointID string `json:"endpointId,omitempty"`
	// EndpointName is the connection's name (shown, not stored).
	EndpointName    string `json:"endpointName,omitempty"`
	Endpoint        string `json:"endpoint"` // e.g. https://s3.eu-central-1.amazonaws.com, http://10.0.0.5:9000
	Region          string `json:"region"`
	PathStyle       bool   `json:"pathStyle,omitempty"`
	Bucket          string `json:"bucket"`
	Prefix          string `json:"prefix"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	IntervalMinutes int    `json:"intervalMinutes"`
	Retain          int    `json:"retain"`
	// RetainDays keeps, besides the newest Retain, the newest backup of each
	// of the last RetainDays days (default 30; -1 none).
	RetainDays int `json:"retainDays"`
}

type Status struct {
	LastRunAt     *time.Time `json:"lastRunAt"`
	LastSuccessAt *time.Time `json:"lastSuccessAt"`
	LastError     string     `json:"lastError"`
	LastObject    string     `json:"lastObject"`
	LastSize      int64      `json:"lastSize"`
	// LastScheduledAt is the last backup that was not only for a change, and
	// BackedUpChange the newest audited change in a backup (changes.go).
	LastScheduledAt *time.Time `json:"lastScheduledAt,omitempty"`
	BackedUpChange  int64      `json:"backedUpChange,omitempty"`
}

type Object struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

// Creds are a registered S3 connection's live credentials.
type Creds struct {
	ID, Name, URL, Region, AccessKeyID, SecretAccessKey string
	PathStyle                                           bool
}

type Manager struct {
	// Alone reports that no standby keeps a copy of this controller, so
	// changes are backed up soon (changes.go); nil: alone.
	Alone func() bool
	// Drill: this controller is a recovery rehearsal and writes nothing.
	Drill func() bool
	// HoldPrune holds back removing old backups (a recovery is running).
	HoldPrune func() bool
	// Connection resolves a registered S3 connection (by ID or name); nil
	// means only entered credentials can be used.
	Connection func(ctx context.Context, ref string) (Creds, error)
	// Connections lists the registered S3 connections, so backups set up
	// with entered keys can move to the matching one (adopt).
	Connections func(ctx context.Context) ([]Creds, error)
	// Register adds an S3 connection and returns its ID: hand-entered keys
	// become one, so the rest of the data can use the same storage.
	Register func(ctx context.Context, c Creds) (string, error)
	// HostFiles are files outside the data directory each bundle carries
	// (bundle name -> path), such as the controller's settings.
	HostFiles map[string]string
	// Address is where this controller is reached (shown in the owner
	// marker).
	Address func() string

	st      *store.Store
	box     *secrets.Box
	dataDir string
	bus     *events.Bus
	log     *slog.Logger
	now     func() time.Time

	mu     sync.Mutex
	cfg    *Config
	status Status
	// standby is why this controller may not write outside ("" when it may);
	// Retired reports whether this controller handed the cluster to a new
	// server (Phase 29d); may be nil.
	Retired func() bool
	// ownerChecked when the marker was last read.
	standby string
	// doubt is why ownership cannot be relied on; verified: it was confirmed
	// since this process started.
	doubt        string
	verified     bool
	ownerChecked time.Time
	ownMu        sync.Mutex // one ownership check at a time
	run          sync.Mutex // one backup at a time
	kick         chan struct{}
}

func NewManager(st *store.Store, box *secrets.Box, dataDir string, bus *events.Bus, log *slog.Logger) *Manager {
	return &Manager{st: st, box: box, dataDir: dataDir, bus: bus, log: log, now: time.Now, kick: make(chan struct{}, 1)}
}

// Load reads the stored configuration and last status.
func (m *Manager) Load(ctx context.Context) error {
	id, err := readIdentity(m.dataDir)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.standby = id.Replaced
	m.mu.Unlock()
	raw, ok, err := m.st.GetSetting(ctx, settingConfig)
	if err != nil {
		return err
	}
	if ok {
		var c Config
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return err
		}
		// With a connection the credentials are read at every run (live).
		if c.EndpointID == "" {
			sec, _, err := m.st.GetSetting(ctx, settingSecret)
			if err != nil {
				return err
			}
			sealed, err := base64.StdEncoding.DecodeString(sec)
			if err != nil {
				return err
			}
			plain, err := m.box.Open(sealed, []byte(settingSecret))
			if err != nil {
				return fmt.Errorf("backup secret: %w", err)
			}
			c.SecretAccessKey = string(plain)
		}
		m.cfg = &c
	}
	if raw, ok, _ := m.st.GetSetting(ctx, settingStatus); ok {
		_ = json.Unmarshal([]byte(raw), &m.status)
	}
	// Entered keys that are a registered connection's: use the connection,
	// so a key rotated there applies to backups too. Otherwise register
	// them, so the rest of the data can be backed up there (Phase 29b).
	if cr, ok := m.matchConnection(ctx, false); ok {
		if err := m.useConnection(ctx, cr); err != nil {
			m.log.Warn("backups: use the matching S3 connection", "connection", cr.Name, "err", err)
		}
	} else if m.cfg != nil && m.cfg.EndpointID == "" && m.Register != nil {
		if c, err := m.adopt(ctx, *m.cfg); err != nil {
			m.log.Warn("backups: register the backup storage as an S3 connection", "err", err)
		} else if err := m.useConnection(ctx, Creds{ID: c.EndpointID, Name: c.EndpointName}); err != nil {
			m.log.Warn("backups: use the new S3 connection", "err", err)
		}
	}
	return nil
}

func sameURL(a, b string) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "/")) }
	return norm(a) == norm(b)
}

// matchConnection finds the registered connection backups set up with
// entered keys should use: the one with the same address and access key
// ID or, once the entered key is refused (rejected), the only one with the
// same address (the key was rotated there).
func (m *Manager) matchConnection(ctx context.Context, rejected bool) (Creds, bool) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	if cfg == nil || cfg.EndpointID != "" || m.Connections == nil || m.Connection == nil {
		return Creds{}, false
	}
	conns, err := m.Connections(ctx)
	if err != nil {
		return Creds{}, false
	}
	var same []Creds
	for _, c := range conns {
		if sameURL(c.URL, cfg.Endpoint) {
			if c.AccessKeyID == cfg.AccessKeyID {
				return c, true
			}
			same = append(same, c)
		}
	}
	if rejected && len(same) == 1 {
		return same[0], true
	}
	return Creds{}, false
}

// useConnection switches the backup settings to a connection, keeping the
// bucket, prefix and schedule; the entered secret is deleted.
func (m *Manager) useConnection(ctx context.Context, cr Creds) error {
	m.mu.Lock()
	if m.cfg == nil {
		m.mu.Unlock()
		return ErrNotConfigured
	}
	c := *m.cfg
	m.mu.Unlock()
	c.EndpointID, c.EndpointName = cr.ID, ""
	c.Endpoint, c.Region, c.AccessKeyID, c.SecretAccessKey, c.PathStyle = "", "", "", "", false
	raw, _ := json.Marshal(c)
	if err := m.st.SetSetting(ctx, settingConfig, string(raw)); err != nil {
		return err
	}
	if err := m.st.DeleteSetting(ctx, settingSecret); err != nil {
		return err
	}
	m.mu.Lock()
	m.cfg = &c
	m.mu.Unlock()
	m.log.Info("backups now use the S3 connection's keys", "connection", cr.Name)
	return nil
}

// keyRejected reports an S3 error that means the key is wrong or gone.
func keyRejected(err error) bool {
	var r minio.ErrorResponse
	return errors.As(err, &r) && (r.Code == "SignatureDoesNotMatch" || r.Code == "InvalidAccessKeyId")
}

// Config returns the configuration without the secret; with a connection,
// its current address and key ID.
func (m *Manager) Config() (Config, bool) {
	m.mu.Lock()
	if m.cfg == nil {
		m.mu.Unlock()
		return Config{}, false
	}
	c := *m.cfg
	m.mu.Unlock()
	if c.EndpointID != "" && m.Connection != nil {
		if cr, err := m.Connection(context.Background(), c.EndpointID); err == nil {
			c.EndpointName, c.Endpoint, c.Region, c.AccessKeyID, c.PathStyle = cr.Name, cr.URL, cr.Region, cr.AccessKeyID, cr.PathStyle
		}
	}
	c.SecretAccessKey = ""
	return c, true
}

// live is the configuration with the credentials to use now: a
// connection's are read again every time, never kept.
func (m *Manager) live(ctx context.Context) (Config, error) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	if cfg == nil {
		return Config{}, ErrNotConfigured
	}
	c := *cfg
	if c.EndpointID == "" {
		return c, nil
	}
	if m.Connection == nil {
		return c, errors.New("S3 connections are not available")
	}
	cr, err := m.Connection(ctx, c.EndpointID)
	if err != nil {
		return c, fmt.Errorf("S3 connection %s: %w", c.EndpointID, err)
	}
	c.EndpointName, c.Endpoint, c.Region, c.AccessKeyID, c.SecretAccessKey, c.PathStyle = cr.Name, cr.URL, cr.Region, cr.AccessKeyID, cr.SecretAccessKey, cr.PathStyle
	return c, nil
}

// EndpointInUse blocks deleting the S3 connection backups go to.
func (m *Manager) EndpointInUse(_ context.Context, id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cfg != nil && m.cfg.EndpointID == id {
		return "controller backups; choose another destination under Settings → Backups first"
	}
	return ""
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Validate checks and normalizes c; an empty secret keeps the stored one.
func (m *Manager) normalize(ctx context.Context, c Config) (Config, error) {
	c.EndpointID, c.EndpointName = strings.TrimSpace(c.EndpointID), ""
	if c.EndpointID != "" {
		if m.Connection == nil {
			return c, errors.New("S3 connections are not available")
		}
		cr, err := m.Connection(ctx, c.EndpointID)
		if err != nil {
			return c, fmt.Errorf("no S3 connection %q", c.EndpointID)
		}
		c.EndpointID, c.EndpointName = cr.ID, cr.Name
		c.Endpoint, c.Region, c.AccessKeyID, c.SecretAccessKey, c.PathStyle = cr.URL, cr.Region, cr.AccessKeyID, cr.SecretAccessKey, cr.PathStyle
	}
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	c.Bucket = strings.TrimSpace(c.Bucket)
	c.Prefix = strings.Trim(strings.TrimSpace(c.Prefix), "/")
	c.AccessKeyID = strings.TrimSpace(c.AccessKeyID)
	c.SecretAccessKey = strings.TrimSpace(c.SecretAccessKey) // a pasted newline breaks every signature
	if u, err := url.Parse(c.Endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return c, errors.New("endpoint must be a URL like https://s3.amazonaws.com or http://10.0.0.5:9000")
	}
	if c.Bucket == "" || c.AccessKeyID == "" {
		return c, errors.New("bucket and access key ID are required")
	}
	if c.SecretAccessKey == "" {
		m.mu.Lock()
		if m.cfg != nil && m.cfg.EndpointID == "" {
			c.SecretAccessKey = m.cfg.SecretAccessKey
		}
		m.mu.Unlock()
		if c.SecretAccessKey == "" {
			return c, errors.New("secret access key is required")
		}
	}
	if c.IntervalMinutes == 0 {
		c.IntervalMinutes = 60
	}
	if c.Retain == 0 {
		c.Retain = 48
	}
	if c.IntervalMinutes < 5 || c.IntervalMinutes > 7*24*60 {
		return c, errors.New("interval must be between 5 minutes and 7 days")
	}
	if c.Retain < 1 || c.Retain > 1000 {
		return c, errors.New("retain must be between 1 and 1000")
	}
	if c.RetainDays == 0 {
		c.RetainDays = 30
	}
	if c.RetainDays < -1 || c.RetainDays > 3650 {
		return c, errors.New("retainDays must be between 1 and 3650 (-1: no daily copies)")
	}
	return c, nil
}

// SetConfig validates c, checks that the bucket is reachable, stores it and
// triggers a first backup.
func (m *Manager) SetConfig(ctx context.Context, c Config) error {
	if m.drill() {
		return StandbyError(m.Standby) // trying the storage would write to it
	}
	c, err := m.check(ctx, c)
	if err != nil {
		return err
	}
	if c, err = m.adopt(ctx, c); err != nil {
		return err
	}
	return m.save(ctx, c)
}

func (m *Manager) drill() bool { return m.Drill != nil && m.Drill() }

// Check validates c and that its bucket takes uploads, without storing it.
func (m *Manager) Check(ctx context.Context, c Config) error {
	_, err := m.check(ctx, c)
	return err
}

func (m *Manager) check(ctx context.Context, c Config) (Config, error) {
	if m.drill() {
		return c, StandbyError(m.Standby)
	}
	c, err := m.normalize(ctx, c)
	if err != nil {
		return c, err
	}
	cl, err := s3Client(c)
	if err != nil {
		return c, err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	exists, err := cl.BucketExists(cctx, c.Bucket)
	if err != nil {
		return c, fmt.Errorf("cannot reach the bucket: %w", explainS3(err, c))
	}
	if !exists {
		return c, fmt.Errorf("bucket %q does not exist", c.Bucket)
	}
	// Reaching the bucket is not enough: check that this key may upload.
	probe := objectKey(c, ".syncloud-write-check")
	if _, err := cl.PutObject(cctx, c.Bucket, probe, strings.NewReader("ok"), 2, minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		return c, fmt.Errorf("the bucket is reachable but uploads fail: %w", explainS3(err, c))
	}
	_ = cl.RemoveObject(cctx, c.Bucket, probe, minio.RemoveObjectOptions{})
	if err := m.checkOwnFolder(ctx, cl, c); err != nil {
		return c, err
	}
	return c, nil
}

// save stores a checked configuration and starts a first backup.
func (m *Manager) save(ctx context.Context, c Config) error {
	pub := c
	pub.SecretAccessKey, pub.EndpointName = "", ""
	if c.EndpointID != "" {
		// Only the reference is stored: the connection's keys are read at
		// every run, so a key rotated there is used here at once.
		pub.Endpoint, pub.Region, pub.AccessKeyID, pub.PathStyle = "", "", "", false
	}
	raw, _ := json.Marshal(pub)
	if err := m.st.SetSetting(ctx, settingConfig, string(raw)); err != nil {
		return err
	}
	if c.EndpointID != "" {
		if err := m.st.DeleteSetting(ctx, settingSecret); err != nil {
			return err
		}
	} else {
		sealed := m.box.Seal([]byte(c.SecretAccessKey), []byte(settingSecret))
		if err := m.st.SetSetting(ctx, settingSecret, base64.StdEncoding.EncodeToString(sealed)); err != nil {
			return err
		}
	}
	if c.EndpointID != "" {
		c = pub
	}
	m.mu.Lock()
	m.cfg = &c
	m.mu.Unlock()
	select {
	case m.kick <- struct{}{}:
	default:
	}
	return nil
}

// Disable turns backups off (existing objects are kept).
func (m *Manager) Disable(ctx context.Context) error {
	for _, k := range []string{settingConfig, settingSecret} {
		if err := m.st.DeleteSetting(ctx, k); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.cfg = nil
	m.mu.Unlock()
	return nil
}

// Kick asks for a backup soon: something a restore must not lose changed
// (a database created or deleted, a key or the storage changed).
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// kickDelay is how long a kicked backup waits: a burst of changes makes one
// backup, at most one a minute.
func kickDelay(now time.Time, last *time.Time) time.Duration {
	if last == nil {
		return 0
	}
	return max(0, time.Minute-now.Sub(*last))
}

// Run takes a backup whenever one is due or was kicked, until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	pending := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.kick:
			pending = true
		}
		m.mu.Lock()
		cfg, checked := m.cfg, m.ownerChecked
		m.mu.Unlock()
		if cfg == nil {
			pending = false
			continue
		}
		if m.now().Sub(checked) >= time.Minute {
			if _, err := m.CheckOwner(ctx); err != nil {
				m.log.Warn("check who owns the recovery storage", "err", err)
			}
		}
		k := m.due(ctx, pending)
		if k == dueNot {
			continue
		}
		pending = pending && k == dueChange // a kick still wants its own
		if _, err := m.run1(ctx, k == dueChange); err != nil {
			m.log.Warn("backup failed", "err", err)
		}
	}
}

// ErrNotConfigured is returned when no S3 destination is set.
var ErrNotConfigured = errors.New("backups are not configured")

// RunNow uploads a backup and applies retention.
func (m *Manager) RunNow(ctx context.Context) (Object, error) { return m.run1(ctx, false) }

// run1 takes a backup; change marks one taken only because something changed.
func (m *Manager) run1(ctx context.Context, change bool) (Object, error) {
	m.run.Lock()
	defer m.run.Unlock()
	m.mu.Lock()
	configured := m.cfg != nil
	m.mu.Unlock()
	if !configured {
		return Object{}, ErrNotConfigured
	}
	start := m.now().UTC()
	if _, err := m.CheckOwner(ctx); err != nil {
		m.log.Warn("check who owns the recovery storage", "err", err)
	}
	// Read before the copy: what changes while it is made goes into the next.
	changed, cerr := m.st.LastChange(ctx)
	if cerr != nil {
		m.log.Warn("read the last change", "err", cerr)
	}
	name := backupName(start, change)
	var cfg Config
	var obj Object
	err := StandbyError(m.Standby) // nothing is uploaded or removed
	if err == nil {
		cfg, err = m.live(ctx)
	}
	if err == nil {
		obj, err = m.upload(ctx, cfg, start, name)
	}
	// The entered key was refused, but a registered connection to the same
	// S3 has the current one (rotated there): use it, and keep it if it works.
	if keyRejected(err) {
		if cr, ok := m.matchConnection(ctx, true); ok {
			alt := cfg
			alt.EndpointID, alt.EndpointName = cr.ID, cr.Name
			alt.Endpoint, alt.Region, alt.AccessKeyID, alt.SecretAccessKey, alt.PathStyle = cr.URL, cr.Region, cr.AccessKeyID, cr.SecretAccessKey, cr.PathStyle
			if o, aerr := m.upload(ctx, alt, start, name); aerr == nil {
				obj, err = o, nil
				if uerr := m.useConnection(ctx, cr); uerr != nil {
					m.log.Warn("backups: keep using the S3 connection", "err", uerr)
				}
			}
		}
	}
	m.mu.Lock()
	m.status.LastRunAt = &start
	if !change {
		m.status.LastScheduledAt = &start
	}
	if err == nil && cerr == nil {
		m.status.BackedUpChange = changed
	}
	if err != nil {
		m.status.LastError = err.Error()
	} else {
		m.status.LastError = ""
		m.status.LastSuccessAt = &start
		m.status.LastObject = obj.Name
		m.status.LastSize = obj.Size
	}
	st := m.status
	m.mu.Unlock()
	raw, _ := json.Marshal(st)
	if serr := m.st.SetSetting(ctx, settingStatus, string(raw)); serr != nil {
		m.log.Warn("save backup status", "err", serr)
	}
	if m.bus != nil {
		m.bus.Publish(TopicUpdated, st)
	}
	if err == nil {
		m.log.Info("backup uploaded", "object", obj.Name, "bytes", obj.Size)
	}
	return obj, err
}

func (m *Manager) upload(ctx context.Context, cfg Config, at time.Time, name string) (Object, error) {
	var buf bytes.Buffer
	if err := CreateWith(ctx, m.st, m.box, m.dataDir, m.HostFiles, &buf); err != nil {
		return Object{}, err
	}
	cl, err := s3Client(cfg)
	if err != nil {
		return Object{}, err
	}
	key := objectKey(cfg, name)
	uctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	size := int64(buf.Len())
	if _, err := cl.PutObject(uctx, cfg.Bucket, key, &buf, size, minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
		return Object{}, fmt.Errorf("upload: %w", explainS3(err, cfg))
	}
	if m.HoldPrune == nil || !m.HoldPrune() {
		if err := m.prune(uctx, cl, cfg); err != nil {
			m.log.Warn("backup retention", "err", err)
		}
	}
	return Object{Name: name, Size: size, CreatedAt: at}, nil
}

func objectKey(cfg Config, name string) string {
	if cfg.Prefix == "" {
		return name
	}
	return path.Join(cfg.Prefix, name)
}

func (m *Manager) prune(ctx context.Context, cl *minio.Client, cfg Config) error {
	objs, err := list(ctx, cl, cfg)
	if err != nil {
		return err
	}
	days := cfg.RetainDays
	if days == 0 {
		days = 30 // saved before daily copies existed
	}
	keep := keepBackups(objs, cfg.Retain, days, m.now())
	for _, o := range objs {
		if keep[o.Name] {
			continue
		}
		if err := cl.RemoveObject(ctx, cfg.Bucket, objectKey(cfg, o.Name), minio.RemoveObjectOptions{}); err != nil {
			return err
		}
	}
	return nil
}

// keepBackups picks the backups to keep from objs (newest first): the newest
// retain, and the newest of each of the last days UTC days (today included).
// Those made for changes are counted apart, so that a busy hour leaves the
// history as long as it was.
func keepBackups(objs []Object, retain, days int, now time.Time) map[string]bool {
	keep := map[string]bool{}
	today := now.UTC().Truncate(24 * time.Hour)
	seen := map[time.Time]bool{}
	i, changes := -1, 0
	for _, o := range objs {
		if isChangeBackup(o.Name) {
			if changes++; changes <= keepChanges {
				keep[o.Name] = true
			}
			continue
		}
		if i++; i < retain {
			keep[o.Name] = true
		}
		day := o.CreatedAt.UTC().Truncate(24 * time.Hour)
		if days > 0 && !seen[day] && today.Sub(day) < time.Duration(days)*24*time.Hour {
			keep[o.Name] = true
		}
		seen[day] = true
	}
	return keep
}

// List returns stored backups, newest first.
func (m *Manager) List(ctx context.Context) ([]Object, error) {
	cfg, err := m.live(ctx)
	if err != nil {
		return nil, err
	}
	cl, err := s3Client(cfg)
	if err != nil {
		return nil, err
	}
	objs, err := list(ctx, cl, cfg)
	return objs, explainS3(err, cfg)
}

func list(ctx context.Context, cl *minio.Client, cfg Config) ([]Object, error) {
	prefix := ""
	if cfg.Prefix != "" {
		prefix = cfg.Prefix + "/"
	}
	var out []Object
	for o := range cl.ListObjects(ctx, cfg.Bucket, minio.ListObjectsOptions{Prefix: prefix + "syncloud-"}) {
		if o.Err != nil {
			return nil, o.Err
		}
		name := strings.TrimPrefix(o.Key, prefix)
		if strings.Contains(name, "/") || !strings.HasSuffix(name, Ext) {
			continue
		}
		out = append(out, Object{Name: name, Size: o.Size, CreatedAt: o.LastModified.UTC()})
	}
	// Names embed the UTC timestamp, so they sort chronologically.
	slices.SortFunc(out, func(a, b Object) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

// Download fetches one backup (by name, or the newest when name is "").
func Download(ctx context.Context, cfg Config, name string) ([]byte, string, error) {
	cl, err := s3Client(cfg)
	if err != nil {
		return nil, "", err
	}
	if name == "" {
		objs, err := list(ctx, cl, cfg)
		if err != nil {
			return nil, "", err
		}
		if len(objs) == 0 {
			return nil, "", errors.New("no backups found")
		}
		name = objs[0].Name
	}
	o, err := cl.GetObject(ctx, cfg.Bucket, objectKey(cfg, name), minio.GetObjectOptions{})
	if err != nil {
		return nil, "", err
	}
	defer o.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(o); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), name, nil
}

func s3Client(c Config) (*minio.Client, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, err
	}
	lookup := minio.BucketLookupAuto
	if c.PathStyle {
		lookup = minio.BucketLookupPath
	}
	return minio.New(u.Host, &minio.Options{
		Creds:        credentials.NewStaticV4(c.AccessKeyID, c.SecretAccessKey, ""),
		Secure:       u.Scheme == "https",
		Region:       c.Region,
		BucketLookup: lookup,
	})
}

// WriteBundle streams a fresh backup bundle (for downloads without S3).
func (m *Manager) WriteBundle(ctx context.Context, w io.Writer) error {
	return CreateWith(ctx, m.st, m.box, m.dataDir, m.HostFiles, w)
}

// RekeyResult is the outcome of re-keying the stored backups.
type RekeyResult struct {
	Rekeyed int `json:"rekeyed"`
	// Current already opened with the current recovery key.
	Current int `json:"current"`
	// Skipped were made with another master key and left as they are.
	Skipped []string `json:"skipped"`
	// Failed could not be read or written (name: error).
	Failed []string `json:"failed"`
}

// RekeyAll re-keys every stored backup in place so it opens with the
// current recovery key (Phase 19b). Backups are not run meanwhile.
func (m *Manager) RekeyAll(ctx context.Context) (RekeyResult, error) {
	if _, err := m.CheckOwner(ctx); err != nil {
		m.log.Warn("check who owns the recovery storage", "err", err)
	}
	if err := StandbyError(m.Standby); err != nil {
		return RekeyResult{}, err
	}
	res := RekeyResult{Skipped: []string{}, Failed: []string{}}
	m.run.Lock()
	defer m.run.Unlock()
	live, err := m.live(ctx)
	if err != nil {
		return res, err
	}
	cfg := &live
	cl, err := s3Client(live)
	if err != nil {
		return res, err
	}
	objs, err := list(ctx, cl, live)
	if err != nil {
		return res, explainS3(err, live)
	}
	for _, o := range objs {
		key := objectKey(*cfg, o.Name)
		err := func() error {
			obj, err := cl.GetObject(ctx, cfg.Bucket, key, minio.GetObjectOptions{})
			if err != nil {
				return err
			}
			defer obj.Close()
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(obj); err != nil {
				return err
			}
			out, err := Rekey(buf.Bytes(), m.box)
			if err != nil {
				return err
			}
			_, err = cl.PutObject(ctx, cfg.Bucket, key, bytes.NewReader(out), int64(len(out)), minio.PutObjectOptions{ContentType: "application/octet-stream"})
			return err
		}()
		switch {
		case errors.Is(err, ErrCurrent):
			res.Current++
		case errors.Is(err, ErrOtherMasterKey):
			res.Skipped = append(res.Skipped, o.Name)
		case err != nil:
			res.Failed = append(res.Failed, o.Name+": "+err.Error())
		default:
			res.Rekeyed++
		}
	}
	m.log.Info("backups re-keyed", "rekeyed", res.Rekeyed, "current", res.Current, "skipped", len(res.Skipped), "failed", len(res.Failed))
	return res, nil
}

// explainS3 says what to do about the S3 errors a changed key causes; the
// provider's own text says only that a signature does not match.
func explainS3(err error, c Config) error {
	if err == nil {
		return nil
	}
	where := "under Settings → Backups → Edit"
	if c.EndpointID != "" {
		where = "on the S3 connection " + orName(c) + " (Storage)"
	}
	var hint string
	switch minio.ToErrorResponse(err).Code {
	case "SignatureDoesNotMatch":
		hint = fmt.Sprintf("the secret access key does not belong to access key ID %s: it is wrong, or the key was rotated at the provider. Enter the current secret %s", c.AccessKeyID, where)
	case "InvalidAccessKeyId":
		hint = fmt.Sprintf("the provider does not know access key ID %s: it was deleted or rotated. Enter the current key %s", c.AccessKeyID, where)
	case "AccessDenied":
		hint = fmt.Sprintf("access key ID %s may not write to bucket %s: give it read, write, list and delete there", c.AccessKeyID, c.Bucket)
	case "RequestTimeTooSkewed":
		hint = "this server's clock is off: sync it (timedatectl set-ntp true)"
	default:
		return err
	}
	return fmt.Errorf("%s (%w)", hint, err)
}

func orName(c Config) string {
	if c.EndpointName != "" {
		return c.EndpointName
	}
	return c.EndpointID
}

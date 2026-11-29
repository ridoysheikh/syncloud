package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// One controller owns a cluster's recovery storage (Phase 29c). A marker
// object says which. A controller recovered on another server takes the
// marker over; the one it replaced, should it come back, then writes nothing
// to the storage, to DNS or to anything else outside.

// OwnerState is what the marker says about this controller.
type OwnerState string

const (
	OwnerOwned    OwnerState = "owned"
	OwnerClaimed  OwnerState = "claimed"  // taken over just now
	OwnerReplaced OwnerState = "replaced" // another controller took over
	OwnerForeign  OwnerState = "foreign"  // another cluster's folder
	OwnerUnknown  OwnerState = "unknown"  // the storage could not be read
)

const (
	settingCluster = "cluster.id"
	// idFile and claimFile belong to this server and are never in a bundle:
	// who this controller is, and that a person asked it to take over.
	idFile    = "controller.id"
	claimFile = "controller.claim"
	markerKey = "syncloud-cluster/owner.json"
)

// Owner is the marker.
type Owner struct {
	ClusterID    string `json:"clusterId"`
	ControllerID string `json:"controllerId"`
	// Epoch counts takeovers: a marker with a lower one than a controller
	// claimed with was written late by one already replaced.
	Epoch     int       `json:"epoch"`
	Address   string    `json:"address,omitempty"`
	Version   string    `json:"version,omitempty"`
	ClaimedAt time.Time `json:"claimedAt"`
	SeenAt    time.Time `json:"seenAt"`
}

// ErrNothingToRestore means the recovery storage holds nothing to bring an
// item back from, as opposed to a failure to look or to restore.
var ErrNothingToRestore = errors.New("there is nothing to restore it from")

// ErrRecovering means the work waits for a recovery to finish.
var ErrRecovering = errors.New("held until the recovery reaches it")

// ErrStandby means this controller may not write outside the cluster.
var ErrStandby = errors.New("this controller is on standby")

// StandbyError is ErrStandby with the reason, or nil; standby may be nil.
func StandbyError(standby func() (string, bool)) error {
	if standby != nil {
		if reason, held := standby(); held {
			return fmt.Errorf("%w: %s", ErrStandby, reason)
		}
	}
	return nil
}

type identity struct {
	ID    string `json:"id"`
	Epoch int    `json:"epoch,omitempty"`
	// Replaced is why this controller was replaced. It stays until a person
	// takes ownership again on its server.
	Replaced string `json:"replaced,omitempty"`
	// Verified is when the marker last confirmed what this controller is.
	Verified time.Time `json:"verified,omitzero"`
}

func readIdentity(dataDir string) (identity, error) {
	var id identity
	b, err := os.ReadFile(filepath.Join(dataDir, idFile))
	if errors.Is(err, os.ErrNotExist) {
		return id, nil
	} else if err != nil {
		return id, err
	}
	if err := json.Unmarshal(b, &id); err != nil {
		return id, fmt.Errorf("%s: %w", idFile, err)
	}
	return id, nil
}

func writeIdentity(dataDir string, id identity) error {
	b, _ := json.Marshal(id)
	tmp := filepath.Join(dataDir, idFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dataDir, idFile))
}

// WriteClaim asks the controller of dataDir to take over its recovery
// storage when it next starts. Only a recovery, or a person on the server,
// calls it.
func WriteClaim(dataDir string) error {
	return os.WriteFile(filepath.Join(dataDir, claimFile), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
}

func (m *Manager) claimPending() bool {
	_, err := os.Stat(filepath.Join(m.dataDir, claimFile))
	return err == nil
}

// Standby reports whether this controller must not write outside, and why.
func (m *Manager) Standby() (string, bool) {
	if reason, held := m.Silenced(); held {
		return reason, true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.doubt, m.doubt != ""
}

// Silenced is Standby for notifications: they still go out while ownership
// merely cannot be confirmed, so that a person hears about it.
func (m *Manager) Silenced() (string, bool) {
	if m.drill() {
		return "it is a recovery drill, or a move still being verified: nothing is written outside this server", true
	}
	if m.Retired != nil && m.Retired() {
		return "it handed the cluster over to a new server", true
	}
	m.mu.Lock()
	reason, configured := m.standby, m.cfg != nil
	m.mu.Unlock()
	if configured && m.claimPending() {
		return "it is taking over the recovery storage", true
	}
	return reason, reason != ""
}

func (m *Manager) setStandby(reason string) {
	m.mu.Lock()
	changed := m.standby != reason
	m.standby = reason
	m.mu.Unlock()
	if !changed {
		return
	}
	if reason != "" {
		m.log.Error("on standby: nothing is written to storage, DNS or other services", "reason", reason)
	} else {
		m.log.Info("no longer on standby")
	}
}

// ReadOwner reads the marker of the storage cfg points at.
func ReadOwner(ctx context.Context, cfg Config) (Owner, bool, error) {
	var o Owner
	cl, err := s3Client(cfg)
	if err != nil {
		return o, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	obj, err := cl.GetObject(ctx, cfg.Bucket, objectKey(cfg, markerKey), minio.GetObjectOptions{})
	if err != nil {
		return o, false, explainS3(err, cfg)
	}
	defer obj.Close()
	b, err := io.ReadAll(io.LimitReader(obj, 1<<20))
	var r minio.ErrorResponse
	if errors.As(err, &r) && r.Code == "NoSuchKey" {
		return o, false, nil
	} else if err != nil {
		return o, false, explainS3(err, cfg)
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return o, false, fmt.Errorf("the owner marker is damaged: %w", err)
	}
	return o, true, nil
}

func writeOwner(ctx context.Context, cfg Config, o Owner) error {
	cl, err := s3Client(cfg)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(o, "", "  ")
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err = cl.PutObject(ctx, cfg.Bucket, objectKey(cfg, markerKey), bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{ContentType: "application/json"})
	if err != nil {
		return explainS3(err, cfg)
	}
	return nil
}

// Reachable reads the owner marker: whether this server can use the storage.
func (m *Manager) Reachable(ctx context.Context) error {
	cfg, err := m.live(ctx)
	if err != nil {
		return err
	}
	_, _, err = ReadOwner(ctx, cfg)
	return err
}

// ControllerID is the identity of the controller of a data directory ("" when
// it has none yet).
func ControllerID(dataDir string) (string, error) {
	id, err := readIdentity(dataDir)
	return id.ID, err
}

// unseenLimit: a controller that starts without reaching the storage carries
// on if it saw the marker this recently.
const unseenLimit = time.Hour

// CheckOwner reads the marker, takes it or refreshes it when this controller
// may, and updates Standby. With the storage unreachable the last verdict
// stands, unless the storage refuses the key or this controller has been
// away too long to rely on it.
func (m *Manager) CheckOwner(ctx context.Context) (OwnerState, error) {
	m.ownMu.Lock()
	defer m.ownMu.Unlock()
	state, err := m.checkOwner(ctx)
	m.weigh(err)
	return state, err
}

// refused: the storage answered, and said no to this key.
func refused(err error) bool {
	var r minio.ErrorResponse
	return errors.As(err, &r) && (r.Code == "AccessDenied" || keyRejected(err))
}

// weigh decides whether an ownership that could not be checked is held on to.
func (m *Manager) weigh(err error) {
	me, ierr := readIdentity(m.dataDir)
	if ierr != nil || me.ID == "" {
		return // never an owner: nothing to have lost
	}
	now := m.now().UTC()
	m.mu.Lock()
	doubt := m.doubt
	switch {
	case err == nil:
		doubt, m.verified = "", true
	case refused(err):
		doubt = "the recovery storage refuses this controller's key, so it cannot tell whether it still owns the cluster: " + err.Error()
	case !m.verified && now.Sub(me.Verified) > unseenLimit:
		doubt = "it cannot reach the recovery storage and has not seen it since " + me.Verified.Format(time.RFC3339) + ": another controller may have taken over"
	}
	changed := doubt != m.doubt
	m.doubt = doubt
	m.mu.Unlock()
	if changed && doubt != "" {
		m.log.Error("on standby: nothing is written to storage, DNS or other services", "reason", doubt)
	}
	if err == nil {
		me.Verified = now
		if werr := writeIdentity(m.dataDir, me); werr != nil {
			m.log.Warn("save the controller's identity", "err", werr)
		}
	}
}

func (m *Manager) checkOwner(ctx context.Context) (OwnerState, error) {
	m.mu.Lock()
	m.ownerChecked = m.now()
	m.mu.Unlock()
	if m.drill() {
		return OwnerUnknown, nil // not even the marker is read for taking
	}
	me, err := readIdentity(m.dataDir)
	if err != nil {
		return OwnerUnknown, err
	}
	claim := m.claimPending()
	if me.Replaced != "" && !claim {
		m.setStandby(me.Replaced)
		return OwnerReplaced, nil
	}
	cfg, err := m.live(ctx)
	if errors.Is(err, ErrNotConfigured) {
		m.setStandby("") // no shared storage to own
		return OwnerUnknown, nil
	} else if err != nil {
		return OwnerUnknown, err
	}
	marker, found, err := ReadOwner(ctx, cfg)
	if err != nil {
		return OwnerUnknown, err
	}
	cluster, have, err := m.st.GetSetting(ctx, settingCluster)
	if err != nil {
		return OwnerUnknown, err
	}
	switch {
	case !have && !found:
		cluster = auth.NewID("clu_")
	case !have && claim:
		cluster = marker.ClusterID // a backup from before clusters had IDs
	case found && (!have || marker.ClusterID != cluster):
		m.setStandby("the backup folder belongs to another SynCloud cluster: choose another folder under Settings → Backups")
		return OwnerForeign, nil
	}
	if !have {
		if err := m.st.SetSetting(ctx, settingCluster, cluster); err != nil {
			return OwnerUnknown, err
		}
	}
	if me.ID == "" {
		me.ID = auth.NewID("ctl_")
		if err := writeIdentity(m.dataDir, me); err != nil {
			return OwnerUnknown, err
		}
	}
	now := m.now().UTC().Truncate(time.Second)
	next := Owner{ClusterID: cluster, ControllerID: me.ID, Version: version.Version, ClaimedAt: now, SeenAt: now}
	if m.Address != nil {
		next.Address = m.Address()
	}
	state := OwnerOwned
	switch {
	case !found:
		next.Epoch = me.Epoch + 1
	case marker.ControllerID == me.ID && !claim:
		next.Epoch, next.ClaimedAt = marker.Epoch, marker.ClaimedAt
	case claim:
		next.Epoch = max(marker.Epoch, me.Epoch) + 1
	case marker.Epoch < me.Epoch:
		next.Epoch = me.Epoch // written late by a controller we replaced
	default:
		me.Replaced = fmt.Sprintf("another controller took over this cluster's recovery storage on %s (%s). If that was a mistake, run syncloud-controller take-ownership on this server and restart it",
			marker.ClaimedAt.Format(time.RFC3339), marker.Address)
		if err := writeIdentity(m.dataDir, me); err != nil {
			return OwnerUnknown, err
		}
		m.setStandby(me.Replaced)
		return OwnerReplaced, nil
	}
	if claim {
		state = OwnerClaimed
	}
	if err := writeOwner(ctx, cfg, next); err != nil {
		return OwnerUnknown, err
	}
	me.Epoch, me.Replaced = next.Epoch, ""
	if err := writeIdentity(m.dataDir, me); err != nil {
		return OwnerUnknown, err
	}
	if claim {
		if err := os.Remove(filepath.Join(m.dataDir, claimFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return OwnerUnknown, err
		}
		m.log.Info("took over the recovery storage", "epoch", next.Epoch)
	}
	m.setStandby("")
	return state, nil
}

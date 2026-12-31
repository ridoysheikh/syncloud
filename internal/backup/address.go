package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/minio/minio-go/v7"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	"github.com/ridoysheikh/syncloud/internal/s3conn"
)

const (
	addressKey = "syncloud-cluster/address.json"
	// linkLife is how long a link to the address file works; S3 allows no
	// more.
	linkLife = 7 * 24 * time.Hour
)

// clusterStorage is the storage the owner writes to, and the cluster's ID.
func (m *Manager) clusterStorage(ctx context.Context) (Config, string, error) {
	cfg, err := m.live(ctx)
	if err != nil {
		return cfg, "", err
	}
	if err := StandbyError(m.Standby); err != nil {
		return cfg, "", err
	}
	id, ok, err := m.st.GetSetting(ctx, settingCluster)
	if err != nil {
		return cfg, "", err
	}
	if !ok {
		return cfg, "", errors.New("the recovery storage has not been taken yet")
	}
	return cfg, id, nil
}

// PublishAddress writes where this controller is into the recovery storage,
// signed by the cluster CA.
func (m *Manager) PublishAddress(ctx context.Context, where ctladdr.Address, sign func([]byte) ([]byte, error)) error {
	cfg, cluster, err := m.clusterStorage(ctx)
	if err != nil {
		return err
	}
	me, err := readIdentity(m.dataDir)
	if err != nil {
		return err
	}
	// Looked at again right now: a takeover since the last check must not be
	// written over.
	marker, found, err := ReadOwner(ctx, cfg)
	if err != nil {
		return err
	}
	if found && (marker.ControllerID != me.ID || marker.Epoch > me.Epoch) {
		return fmt.Errorf("%w: another controller owns the recovery storage", ErrStandby)
	}
	where.ClusterID, where.Epoch, where.IssuedAt = cluster, me.Epoch, m.now().UTC().Truncate(time.Second)
	b, err := ctladdr.Seal(where, sign)
	if err != nil {
		return err
	}
	cl, err := s3Client(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := cl.PutObject(ctx, cfg.Bucket, objectKey(cfg, addressKey), bytes.NewReader(b), int64(len(b)), minio.PutObjectOptions{ContentType: "application/json"}); err != nil {
		return explainS3(err, cfg)
	}
	return nil
}

// AddressLink is a temporary read-only link to the address file, for agents.
// It gives no other access to the storage.
func (m *Manager) AddressLink(ctx context.Context) (link, cluster string, expires time.Time, err error) {
	cfg, cluster, err := m.clusterStorage(ctx)
	if err != nil {
		return "", "", expires, err
	}
	cl, err := s3Client(cfg)
	if err != nil {
		return "", "", expires, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	link, err = s3conn.PresignGet(ctx, cl, cfg.conn(), cfg.Bucket, objectKey(cfg, addressKey), linkLife)
	if err != nil {
		return "", "", expires, explainS3(err, cfg)
	}
	return link, cluster, m.now().Add(linkLife), nil
}

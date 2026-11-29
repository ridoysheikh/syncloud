package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/minio/minio-go/v7"
)

// Retention deletes old backups in its folder, whoever made them. A folder
// with another cluster's backups, such as a lost cluster's storage given to
// a new install, is therefore refused: those backups hold the only keys to
// that cluster's data.

// ErrForeignBackups: the folder holds another cluster's backups.
var ErrForeignBackups = errors.New("this folder already holds the backups of another SynCloud cluster")

// checkOwnFolder refuses a folder whose newest or oldest backup was not
// made with this cluster's key (the oldest shows a folder shared before).
func (m *Manager) checkOwnFolder(ctx context.Context, cl *minio.Client, c Config) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	objs, err := list(ctx, cl, c)
	if err != nil {
		return fmt.Errorf("cannot list the folder: %w", explainS3(err, c))
	}
	if len(objs) == 0 {
		return nil
	}
	ends := []Object{objs[0]}
	if len(objs) > 1 {
		ends = append(ends, objs[len(objs)-1])
	}
	for _, o := range ends {
		obj, err := cl.GetObject(ctx, c.Bucket, objectKey(c, o.Name), minio.GetObjectOptions{})
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", o.Name, explainS3(err, c))
		}
		b, err := io.ReadAll(obj)
		obj.Close()
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", o.Name, explainS3(err, c))
		}
		if !m.ownBundle(b) {
			return fmt.Errorf("%w (%s). Backups kept here would delete them over time. Choose another folder, or restore from them with syncloud-controller restore", ErrForeignBackups, o.Name)
		}
	}
	return nil
}

// ownBundle reports whether this cluster's master key opens a bundle.
func (m *Manager) ownBundle(bundle []byte) bool {
	_, sealed, err := split(bundle)
	if err != nil {
		return false
	}
	_, err = m.box.Open(sealed, []byte(aad))
	return err == nil
}

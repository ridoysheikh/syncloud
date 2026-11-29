package backup

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/s3/s3test"
)

// Retention deletes old backups in its folder. A folder that holds another
// cluster's backups (a new install pointed at the lost one's storage) must
// be refused: they hold the only keys to that cluster's data.
func TestAnotherClustersFolderIsRefused(t *testing.T) {
	ctx := context.Background()
	s3 := s3test.New(t, "backups")
	bundle := func(m *Manager) []byte {
		var b bytes.Buffer
		if err := Create(ctx, m.st, m.box, m.dataDir, &b); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	lost, _ := newTestManager(t)
	fresh, _ := newTestManager(t)
	at := time.Now().Add(-time.Hour)
	s3.Put("backups", "prod/syncloud-20261101T000000Z.synbak", bundle(lost), at)

	cfg := func(prefix string) Config {
		return Config{Endpoint: s3.URL, Region: "us-east-1", Bucket: "backups", Prefix: prefix, AccessKeyID: "AK", SecretAccessKey: "SK", PathStyle: true}
	}
	for what, f := range map[string]func() error{
		"check": func() error { return fresh.Check(ctx, cfg("prod")) },
		"save":  func() error { return fresh.SetConfig(ctx, cfg("prod")) },
	} {
		if err := f(); !errors.Is(err, ErrForeignBackups) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, ok := fresh.Config(); ok {
		t.Error("the refused settings were saved")
	}
	// Its own folder, another folder and an empty one are fine.
	if err := lost.Check(ctx, cfg("prod")); err != nil {
		t.Errorf("the cluster's own backups: %v", err)
	}
	if err := fresh.Check(ctx, cfg("other")); err != nil {
		t.Errorf("an empty folder: %v", err)
	}
	if err := fresh.Check(ctx, cfg("")); err != nil {
		t.Errorf("the bucket's root, whose backups are in a folder: %v", err)
	}
	// A folder shared already: the oldest is another cluster's.
	s3.Put("backups", "prod/syncloud-20261102T000000Z.synbak", bundle(fresh), time.Now())
	if err := fresh.Check(ctx, cfg("prod")); !errors.Is(err, ErrForeignBackups) {
		t.Errorf("a shared folder: %v", err)
	}
}

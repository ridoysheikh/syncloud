package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ha"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/upgrade"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// standbyUpgradeWait is how long the standbys have to run a new release.
const standbyUpgradeWait = 5 * time.Minute

// tooOld reports that the data was migrated by a newer release than this one:
// this controller must not lead on it.
func (h *standbys) tooOld() bool {
	c, err := ha.ReadCluster(h.cfg.DataDir)
	return err == nil && c != nil && c.Schema > store.LatestSchema()
}

// selfUpgrade installs the release the leader asks for. The guard it starts
// restarts this process.
func (h *standbys) selfUpgrade(ctx context.Context, release string) {
	if release == version.Version || !h.upgrading.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.upgrading.Store(false)
		h.log.Info("standby controller: upgrading to the leader's release", "version", release)
		err := upgrade.BeginStandby(ctx, h.cfg.DataDir, upgrade.Source{Base: h.cfg.ReleaseURL}, release, version.Version, h.cfg.DownloadsDir)
		if err != nil {
			h.log.Error("standby controller: upgrade", "version", release, "err", err)
			select { // the leader asks again on the next connection
			case <-ctx.Done():
			case <-time.After(time.Minute):
			}
		}
	}()
}

// upgradeStandbys has the standbys run release before the leader changes, and
// then, when there is a vote to hand over in, makes one of them the leader:
// this server upgrades as a standby afterwards.
func (c *control) upgradeStandbys(ctx context.Context, release string) (bool, error) {
	if c.h == nil {
		return false, nil
	}
	svc := c.h.copier.Load()
	if svc == nil {
		return false, nil
	}
	var names []string
	for _, v := range c.h.cluster.Voters {
		if v.Role == ha.Standby && v.ID != c.h.local.Self {
			names = append(names, v.Name)
		}
	}
	if len(names) == 0 {
		return false, nil
	}
	svc.Upgrade(release)
	deadline := time.Now().Add(standbyUpgradeWait)
	for {
		var waiting []string
		progress := svc.Progress()
		for _, n := range names {
			if p, ok := progress[n]; !ok || p.Version != release || !p.Copy {
				waiting = append(waiting, n)
			}
		}
		if len(waiting) == 0 {
			break
		}
		if time.Now().After(deadline) {
			svc.Upgrade("")
			return false, errors.New(strings.Join(waiting, ", ") + " did not come back with the new release: check it, or remove it under Controllers")
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if len(c.h.cluster.Voters) < 3 {
		return false, nil
	}
	if err := c.HandOver(ctx, names[0]); err != nil {
		return false, fmt.Errorf("hand over to %s: %w", names[0], err)
	}
	return true, nil
}

// standbyGuard is started by a standby's upgrade as a copy of the old binary.
func standbyGuard(args []string) error {
	fl := flag.NewFlagSet("syncloud-controller standby-guard", flag.ContinueOnError)
	dataDir := fl.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	if err := fl.Parse(args); err != nil {
		return err
	}
	return upgrade.StandbyGuard(context.Background(), *dataDir, 0)
}

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// endMove forgets a move of this controller: taken back, it carries on, even
// where it had handed the cluster over.
func endMove(db string) error {
	st, err := store.Open(context.Background(), db)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.DeleteSetting(context.Background(), move.SettingState)
}

// takeOwnership lets a controller that was replaced own the recovery storage
// again, from its next start. It is for a person on that server who knows the
// other controller is not in use.
func takeOwnership(args []string) error {
	fs := flag.NewFlagSet("syncloud-controller take-ownership", flag.ContinueOnError)
	dataDir := fs.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := refuseOnStandby(*dataDir); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(*dataDir, "syncloud.db")); err != nil {
		return fmt.Errorf("no controller in %s: %w", *dataDir, err)
	}
	if err := endMove(filepath.Join(*dataDir, "syncloud.db")); err != nil {
		return err
	}
	if err := backup.WriteClaim(*dataDir); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "This controller takes over the recovery storage when it next starts:")
	fmt.Fprintln(os.Stderr, "  systemctl restart syncloud-controller")
	fmt.Fprintln(os.Stderr, "The controller that owns it now stops writing to the storage, DNS and other services.")
	return nil
}

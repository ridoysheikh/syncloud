// syncloud-watchdog runs on a machine outside a cluster and tells you when
// the cluster (or any web address) stops answering.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ridoysheikh/syncloud/internal/notify"
	"github.com/ridoysheikh/syncloud/internal/version"
	"github.com/ridoysheikh/syncloud/internal/watchdog"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "syncloud-watchdog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("syncloud-watchdog", flag.ContinueOnError)
	path := fs.String("config", "", "configuration file (default: the systemd credential \"config\", else $SYNCLOUD_WATCHDOG_CONFIG with the JSON itself)")
	test := fs.Bool("test", false, "send a test message to every channel and exit")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println("syncloud-watchdog", version.Version)
		return nil
	}
	raw, err := readConfig(*path, os.Getenv)
	if err != nil {
		return err
	}
	cfg, err := watchdog.Parse(raw)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	w, err := watchdog.New(cfg, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	names := make([]string, len(cfg.Targets))
	for i, t := range cfg.Targets {
		names[i] = t.Name
	}
	if *test {
		n := notify.Notification{Kind: "test", Rule: "Watchdog", Instance: strings.Join(names, ", "), At: time.Now(),
			Message: "The watchdog can reach you."}
		var failed error
		for _, c := range cfg.Channels {
			if err := w.Send(ctx, c, n); err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", c.Type, err))
			}
		}
		w.WarnIfBlind(ctx)
		return failed
	}
	log.Info("watching", "targets", strings.Join(names, ", "), "version", version.Version)
	w.Run(ctx)
	return nil
}

// readConfig takes the file named, the credential systemd hands over, or the
// JSON in the environment (for a watchdog run as a container).
func readConfig(path string, env func(string) string) ([]byte, error) {
	if dir := env("CREDENTIALS_DIRECTORY"); path == "" && dir != "" {
		path = filepath.Join(dir, "config")
	}
	if path == "" {
		if v := env("SYNCLOUD_WATCHDOG_CONFIG"); v != "" {
			return []byte(v), nil
		}
	}
	return os.ReadFile(cmp.Or(path, "/etc/syncloud-watchdog.json"))
}

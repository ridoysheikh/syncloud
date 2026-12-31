// Command syncloud-controller runs the SynCloud control plane.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata" // job schedules use IANA timezones even on hosts without tzdata

	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/version"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "syncloud-controller:", err)
		code := 1
		var c interface{ ExitCode() int }
		if errors.As(err, &c) {
			code = c.ExitCode()
		}
		os.Exit(code)
	}
}

const usage = `Usage: syncloud-controller [serve] [flags]   run the controller (default)
       syncloud-controller doctor [flags]    check every component and print fixes
       syncloud-controller restore [flags]   restore a backup into the data directory
       syncloud-controller recover [flags]   rebuild a lost cluster on this server (used by install.sh --restore)
       syncloud-controller recovery-key rotate|verify|rekey  manage the backup recovery key (host only)
       syncloud-controller user list|unlock|reset-mfa|reset-password  recover an account (host only)
       syncloud-controller become-standby    make this joined server a standby controller
       syncloud-controller take-over         lead instead of a lost controller (two controllers only)
       syncloud-controller take-ownership    let a replaced controller own the recovery storage again
       syncloud-controller upgrade [flags]   upgrade to a new release, rolling back if it is unhealthy
       syncloud-controller uninstall [--purge]  remove SynCloud from this host
       syncloud-controller version`

func run(args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "serve":
			return serve(args[1:])
		case "doctor":
			return doctor(args[1:])
		case "restore":
			return restore(args[1:])
		case "recover":
			return recoverCmd(args[1:])
		case "take-over":
			return takeOverCmd(args[1:])
		case "become-standby":
			return becomeStandbyCmd(args[1:])
		case "recovery-key":
			return recoveryKeyCmd(args[1:])
		case "user":
			return userCmd(args[1:])
		case "take-ownership":
			return takeOwnership(args[1:])
		case "upgrade":
			return upgradeCmd(args[1:])
		case "upgrade-guard":
			return upgradeGuard(args[1:])
		case "standby-guard":
			return standbyGuard(args[1:])
		case "uninstall":
			return uninstallCmd(args[1:])
		case "version":
			fmt.Println(version.Version)
			return nil
		case "help":
			fmt.Println(usage)
			return nil
		}
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
	return serve(args)
}

func serve(args []string) error {
	cfg, err := config.LoadController(args)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if cfg.Dev {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	local, err := rolesOf(ctx, cfg)
	if err != nil {
		return err
	}
	if local == nil {
		return lead(ctx, stop, cfg, log, nil)
	}
	return runRoles(ctx, stop, cfg, log, *local, func() (config.Controller, error) { return config.LoadController(args) })
}

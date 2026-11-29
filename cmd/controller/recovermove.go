package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// Taking a cluster over from a controller that still runs (Phase 29d).

type moveOptions struct {
	from, pin, tokenFile, keyFile, dataDir, envFile, agentDir, publicIP string
	yes                                                                 bool
}

// movedSource names a backup that came from the old controller.
const movedSource = "the old controller"

// moveWait bounds the whole hand-over before the controller starts.
const moveWait = 2 * time.Hour

// receiverID is what this server is to the old controller: the same when the
// command is run again here with the same token, and no other server's.
func receiverID(token string) string {
	machine, _ := os.ReadFile("/etc/machine-id")
	host, _ := os.Hostname()
	sum := sha256.Sum256([]byte(strings.TrimSpace(string(machine)) + "|" + host + "|" + token))
	return "srv_" + hex.EncodeToString(sum[:12])
}

// recoverMove checks that this server can do its part, has the old controller
// stop its writes and make a final backup, and restores that. The controller,
// once started, verifies the data and only then takes the cluster over.
func recoverMove(o moveOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), moveWait)
	defer cancel()
	if err := freshServer(o.dataDir, o.agentDir); err != nil {
		return err
	}
	token, err := secretFrom(o.tokenFile, "SYNCLOUD_MOVE_TOKEN", "Move token", "--move-token-file")
	if err != nil {
		return err
	}
	from := strings.TrimRight(o.from, "/")
	allowHTTP := os.Getenv("SYNCLOUD_MOVE_ALLOW_HTTP") == "1"
	source := &recovery.MoveSource{From: from, Pin: o.pin, Token: token, Receiver: receiverID(token), AllowHTTP: allowHTTP}
	options := func() (recovery.Options, error) {
		if o.publicIP == "" {
			ip, err := domain.NewDetector("").PublicIP(ctx)
			if err != nil {
				return recovery.Options{}, fmt.Errorf("detect this server's public IP (give --public-ip): %w", err)
			}
			o.publicIP = ip
		}
		return recovery.Options{DataDir: o.dataDir, EnvFile: o.envFile, PublicIP: o.publicIP, Version: version.Version,
			Rejoin: writeLocalRejoinToken, Move: source}, nil
	}
	if s, ok := recovery.Existing(ctx, o.dataDir); ok && s.Move != nil {
		// Restored before: carry on without asking anything of the old one.
		opts, err := options()
		if err != nil {
			return err
		}
		if _, err := recovery.Prepare(ctx, recovery.Candidate{File: true, Object: movedSource}, "", opts); err != nil {
			return fmt.Errorf("%w (to start the move over, remove %s)", err, o.dataDir)
		}
		fmt.Fprintln(os.Stderr, "\nThis move was started before; it carries on when the controller starts.")
		return nil
	}

	old := move.Client{URL: from, Token: token, Receiver: source.Receiver, Pin: o.pin, AllowHTTP: allowHTTP}
	status, err := old.Status(ctx)
	if err != nil {
		return err
	}
	switch status.Move.State {
	case move.Waiting, move.Preparing, move.Ready:
	case move.Committed:
		return errors.New("the old controller already handed the cluster over: recover it from the storage with --restore")
	default:
		return fmt.Errorf("the move is %s on the old controller: start a new one there", status.Move.State)
	}
	key, err := secretFrom(o.keyFile, "SYNCLOUD_RECOVERY_KEY", "Recovery key", "--recovery-key-file")
	if err != nil {
		return err
	}
	fetch := func() (recovery.Candidate, error) {
		b, err := old.Backup(ctx)
		if err != nil {
			return recovery.Candidate{}, err
		}
		c, err := recovery.FromBundle(b, movedSource, key)
		if err != nil {
			return c, err
		}
		return c, recovery.CheckVersion(c, version.Version)
	}
	// Everything that could stop this server is tried before the old one
	// stops anything.
	c, err := fetch()
	if err != nil {
		return err
	}
	if err := recovery.CheckStorage(ctx, c, key, filepath.Dir(o.dataDir)); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nFrom:    %s (SynCloud %s)\n\n", from, status.Version)
	fmt.Fprintln(os.Stderr, "The old server stops what writes to its data, and changes are paused there,")
	fmt.Fprintln(os.Stderr, "until this server has copied and verified it. Cancel there at any time before.")
	if !o.yes {
		v, aerr := ask("\nMove this cluster onto this server? [y/N] ", false)
		if aerr != nil {
			return errors.New("not confirmed: run it at a terminal, or give --yes")
		}
		if !strings.EqualFold(v, "y") && !strings.EqualFold(v, "yes") {
			return errors.New("cancelled")
		}
	}
	opts, err := options()
	if err != nil {
		return err
	}
	if status.Move.State == move.Waiting {
		if err := old.Prepare(ctx, o.publicIP); err != nil {
			return err
		}
	}
	if err := waitReady(ctx, old); err != nil {
		return err
	}
	if c, err = fetch(); err != nil {
		return err
	}
	r, err := recovery.Prepare(ctx, c, key, opts)
	if err != nil {
		return fmt.Errorf("%w (the old controller waits: run this again, or cancel the move there)", err)
	}
	fmt.Fprintf(os.Stderr, "\nRestored %d files. Start the controller: it copies the data, verifies it and\nthen takes the cluster over by itself.\n", r.Files)
	return nil
}

// moveRetries is how many looks in a row may fail.
const moveRetries = 60

// waitReady follows the old controller's preparation.
func waitReady(ctx context.Context, old move.Client) error {
	step, failed := "", 0
	for {
		s, err := old.Status(ctx)
		if err != nil {
			if failed++; failed >= moveRetries {
				return fmt.Errorf("%w (run this again, or cancel the move on the old server)", err)
			}
		} else {
			failed = 0
			switch s.Move.State {
			case move.Ready:
				return nil
			case move.Failed:
				return fmt.Errorf("the old server could not prepare: %s. It carries on as before", s.Move.Problem)
			case move.Preparing:
				if s.Move.Step != "" && s.Move.Step != step {
					step = s.Move.Step
					fmt.Fprintf(os.Stderr, "  old server: %s\n", step)
				}
			default:
				return fmt.Errorf("the move is %s on the old server. It carries on as before", s.Move.State)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(movePoll):
		}
	}
}

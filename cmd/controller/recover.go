package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/domain"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// Exit codes the installer reads.
const (
	exitOwnerActive     = 3
	exitSeveralClusters = 4
)

type exitError struct {
	error
	code int
}

func (e exitError) ExitCode() int { return e.code }
func (e exitError) Unwrap() error { return e.error }

// ownerActiveWithin: a controller that wrote the owner marker this recently
// is still running.
const ownerActiveWithin = 5 * time.Minute

// movePoll is how often the old controller is asked how far it got.
var movePoll = 2 * time.Second

var errNoTerminal = errors.New("there is no terminal to ask on")

// ask puts a question to the person at the terminal, also when the command's
// input is a pipe (curl … | sudo bash).
var ask = func(prompt string, secret bool) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errNoTerminal
	}
	defer tty.Close()
	fmt.Fprint(tty, prompt)
	if secret {
		b, err := term.ReadPassword(int(tty.Fd()))
		fmt.Fprintln(tty)
		return strings.TrimSpace(string(b)), err
	}
	line, err := bufio.NewReader(tty).ReadString('\n')
	return strings.TrimSpace(line), err
}

// secretFrom reads a secret from a file, the environment or the terminal;
// it is never a plain argument.
func secretFrom(file, env, prompt, how string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		return strings.TrimSpace(string(b)), err
	}
	if v := os.Getenv(env); v != "" {
		return strings.TrimSpace(v), nil
	}
	v, err := ask(prompt+": ", true)
	if err != nil || v == "" {
		return "", fmt.Errorf("%s is needed: give %s or set %s", prompt, how, env)
	}
	return v, nil
}

// recoverCmd restores a lost cluster's controller onto this server (Phase
// 29c). The installer runs it; the controller, once started, recovers
// everything else by itself.
func recoverCmd(args []string) error {
	fs := flag.NewFlagSet("syncloud-controller recover", flag.ContinueOnError)
	dataDir := fs.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	envFile := fs.String("env-file", controllerEnvFile, "controller settings file to write")
	publicIP := fs.String("public-ip", os.Getenv("SYNCLOUD_PUBLIC_IP"), "this server's public IP (detected when empty)")
	var src recovery.Source
	fs.StringVar(&src.URL, "s3-endpoint", "", "recovery storage: S3 endpoint URL")
	fs.StringVar(&src.Bucket, "s3-bucket", "", "recovery storage: bucket")
	fs.StringVar(&src.Prefix, "s3-prefix", "", "folder in the bucket (only needed when asked for)")
	fs.StringVar(&src.AccessKeyID, "s3-access-key-id", "", "recovery storage: access key ID")
	secretFile := fs.String("s3-secret-key-file", "", "file holding the S3 secret (or $SYNCLOUD_BACKUP_SECRET_ACCESS_KEY, or asked)")
	keyFile := fs.String("recovery-key-file", "", "file holding the recovery key (or $SYNCLOUD_RECOVERY_KEY, or asked)")
	restoreFile := fs.String("restore-file", "", "recover from a downloaded backup; the storage access inside it is used")
	drill := fs.Bool("drill", false, "rehearse: read only, change nothing outside this server")
	yes := fs.Bool("yes", false, "don't ask to confirm")
	takeOver := fs.Bool("take-over", false, "take over although the old controller is still active")
	moveFrom := fs.String("move-from", "", "take over from a controller that still runs: its dashboard address")
	movePin := fs.String("move-pin", "", "the old certificate's public key, while it is self-signed")
	tokenFile := fs.String("move-token-file", "", "file holding the move token (or $SYNCLOUD_MOVE_TOKEN, or asked)")
	pgImage := fs.String("postgres-image", os.Getenv("SYNCLOUD_POSTGRES_IMAGE"), "with --move-from: the images the controller will run databases with, as VERSION=IMAGE")
	releaseURL := fs.String("release-url", envOr("SYNCLOUD_RELEASE_URL", version.Repository), "with --move-from: where the release's images are downloaded from")
	downloads := fs.String("downloads-dir", envOr("SYNCLOUD_DOWNLOADS_DIR", "/usr/local/lib/syncloud/downloads"), "with --move-from: release files placed by hand")
	agentDir := fs.String("agent-data-dir", envOr("SYNCLOUD_AGENT_DATA_DIR", "/var/lib/syncloud-agent"), "this server's agent state, which a fresh recovery must not have")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s3Given := src.URL != "" || src.Bucket != "" || src.AccessKeyID != "" || src.Prefix != "" || *secretFile != ""
	switch {
	case *moveFrom != "" && (s3Given || *restoreFile != "" || *drill || *takeOver):
		return errors.New("--move-from takes the backup from the old controller: leave out the S3 options, --restore-file, --drill and --take-over")
	case *moveFrom != "":
		return recoverMove(moveOptions{from: *moveFrom, pin: *movePin, tokenFile: *tokenFile, keyFile: *keyFile,
			dataDir: *dataDir, envFile: *envFile, agentDir: *agentDir, publicIP: *publicIP, yes: *yes,
			postgresImage: *pgImage, releaseURL: *releaseURL, downloads: *downloads})
	case *restoreFile != "" && (src.URL != "" || src.Bucket != "" || src.AccessKeyID != "" || src.Prefix != ""):
		return errors.New("give --restore-file or the --s3-* options, not both")
	case *restoreFile == "" && (src.URL == "" || src.Bucket == "" || src.AccessKeyID == ""):
		return errors.New("give --s3-endpoint, --s3-bucket and --s3-access-key-id (or --restore-file)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if err := freshServer(*dataDir, *agentDir); err != nil {
		return err
	}

	var err error
	if *restoreFile == "" {
		if src.SecretAccessKey, err = secretFrom(*secretFile, "SYNCLOUD_BACKUP_SECRET_ACCESS_KEY", "S3 secret access key", "--s3-secret-key-file"); err != nil {
			return err
		}
	}
	key, err := secretFrom(*keyFile, "SYNCLOUD_RECOVERY_KEY", "Recovery key", "--recovery-key-file")
	if err != nil {
		return err
	}
	var c recovery.Candidate
	if *restoreFile != "" {
		b, rerr := os.ReadFile(*restoreFile)
		if rerr != nil {
			return rerr
		}
		c, err = recovery.FromBundle(b, *restoreFile, key)
	} else {
		fmt.Fprintln(os.Stderr, "Looking for backups…")
		c, err = recovery.Find(ctx, src, key)
	}
	var several *recovery.SeveralClustersError
	if errors.As(err, &several) {
		return exitError{err, exitSeveralClusters}
	} else if err != nil {
		return err
	}
	made := "an earlier version"
	if c.Meta.Version != "" {
		made = "SynCloud " + c.Meta.Version
	}
	fmt.Fprintf(os.Stderr, "\nBackup:  %s\nFrom:    %s\nMade:    %s by %s\n", c.Object, c.Where(), c.CreatedAt.Local().Format(time.RFC1123), made)
	active := false
	if o := c.Owner; o != nil {
		ago := time.Since(o.SeenAt).Round(time.Second)
		// Running the command again, the activity may be this server's own.
		mine, _ := backup.ControllerID(*dataDir)
		active = ago < ownerActiveWithin && (mine == "" || o.ControllerID != mine)
		fmt.Fprintf(os.Stderr, "Owner:   %s, last active %s ago\n", o.Address, ago)
	}
	if *drill {
		fmt.Fprintln(os.Stderr, "\nDrill: nothing outside this server is changed.")
	}
	if !*yes {
		v, aerr := ask("\nRestore this onto this server? [y/N] ", false)
		if aerr != nil {
			return errors.New("not confirmed: run it at a terminal, or give --yes")
		}
		if !strings.EqualFold(v, "y") && !strings.EqualFold(v, "yes") {
			return errors.New("cancelled")
		}
	}
	if active && !*drill && !*takeOver {
		fmt.Fprintln(os.Stderr, "\nThe old controller is still active. Taking over stops it writing to the backups, DNS and other services.")
		if v, aerr := ask(`Type "take over" to go on: `, false); aerr != nil || v != "take over" {
			return exitError{errors.New("the old controller is still active: stop it, or give --take-over"), exitOwnerActive}
		}
	}
	if *publicIP == "" {
		if *publicIP, err = domain.NewDetector("").PublicIP(ctx); err != nil {
			return fmt.Errorf("detect this server's public IP (give --public-ip): %w", err)
		}
	}
	r, err := recovery.Prepare(ctx, c, key, recovery.Options{DataDir: *dataDir, EnvFile: *envFile, Source: src,
		PublicIP: *publicIP, Drill: *drill, Version: version.Version, Rejoin: writeLocalRejoinToken})
	if err != nil {
		return err
	}
	if r.Resumed {
		fmt.Fprintln(os.Stderr, "\nThis recovery was started before; it carries on.")
	} else {
		fmt.Fprintf(os.Stderr, "\nRestored %d files. Start the controller: it recovers everything else by itself.\n", r.Files)
	}
	return nil
}

// forgetStale drops what a restored database says that is no longer safe to
// act on, including a recovery the backup was made in the middle of.
func forgetStale(ctx context.Context, dataDir string) error {
	st, err := store.Open(ctx, filepath.Join(dataDir, "syncloud.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.DeleteSetting(ctx, recovery.SettingState); err != nil {
		return err
	}
	return recovery.Sanitize(ctx, st)
}

// freshServer refuses a server that already belongs to a cluster as a node:
// its agent would not join the recovered controller. A recovery being run
// again has its database already.
func freshServer(dataDir, agentDir string) error {
	if _, err := os.Stat(filepath.Join(dataDir, "syncloud.db")); err == nil {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(agentDir, "agent.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var agent struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(b, &agent)
	return fmt.Errorf("this server already runs a SynCloud agent (node %s): recover onto a server without one, or remove it first with syncloud-agent uninstall --purge", agent.Name)
}

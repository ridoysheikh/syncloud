package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const userUsage = `Usage: syncloud-controller user list           [--data-dir DIR]
       syncloud-controller user unlock         EMAIL [--data-dir DIR]
       syncloud-controller user reset-mfa      EMAIL [--data-dir DIR]
       syncloud-controller user reset-password EMAIL [--data-dir DIR]

  list            every account, with its MFA and lock state
  unlock          lift the lock left by too many failed sign-ins
  reset-mfa       forget the authenticator (lost phone); they set up a new one
  reset-password  set a new password, asked on the terminal

The two resets also sign the account out and lift its lock. Access keys and
tokens are not touched.`

// userCmd recovers accounts from the controller host, for when nobody can
// sign in to do it.
func userCmd(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(userUsage)
		return nil
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("syncloud-controller user "+sub, flag.ContinueOnError)
	dataDir := fs.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	email := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		email, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if email == "" {
		email = fs.Arg(0)
	}
	switch sub {
	case "list":
	case "unlock", "reset-mfa", "reset-password":
		if email == "" {
			return fmt.Errorf("give the account's email\n%s", userUsage)
		}
	default:
		return fmt.Errorf("unknown command %q\n%s", sub, userUsage)
	}

	dir, err := filepath.Abs(*dataDir)
	if err != nil {
		return err
	}
	if err := refuseOnStandby(dir); err != nil {
		return err
	}
	// Checked first: opening a missing database would create an empty one.
	db := filepath.Join(dir, "syncloud.db")
	if _, err := os.Stat(db); errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("%w: run this as root (sudo) on the controller host", err)
	} else if err != nil {
		return fmt.Errorf("no SynCloud database in %s (see --data-dir): %w", dir, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := store.Open(ctx, db)
	if err != nil {
		return err
	}
	defer st.Close()
	if sub == "list" {
		return listAccounts(ctx, st)
	}

	found, err := st.UserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("no account with the email %s (see `syncloud-controller user list`)", email)
	} else if err != nil {
		return err
	}
	u, err := st.IAMUser(ctx, found.ID)
	if err != nil {
		return err
	}
	var action, done string
	switch sub {
	case "unlock":
		action, done = "auth:Unlock", "Unlocked."
	case "reset-mfa":
		if err := st.SetMFA(ctx, u.ID, nil, false); err != nil {
			return err
		}
		action, done = "auth:ResetMFA", "MFA is off for this account; they set up a new authenticator at the next sign-in if it is required."
	case "reset-password":
		if u.Kind == store.UserService {
			return errors.New("service accounts have no password")
		}
		hash, err := askNewPassword()
		if err != nil {
			return err
		}
		if err := st.SetPassword(ctx, u.ID, hash); err != nil {
			return err
		}
		action, done = "auth:ResetPassword", "Password changed."
	}
	if sub != "unlock" {
		if err := st.DeleteUserSessions(ctx, u.ID); err != nil {
			return err
		}
		if err := st.DeleteUserTempCredentials(ctx, u.ID); err != nil {
			return err
		}
	}
	if err := st.ClearSignInFailures(ctx, u.Email); err != nil {
		return err
	}
	if err := st.WriteAudit(ctx, store.AuditEvent{At: time.Now(), Action: action, Resource: "srn:syncloud:user/" + u.ID,
		UserAgent: "syncloud-controller", Detail: map[string]any{"via": "controller host"}}); err != nil {
		return err
	}
	fmt.Println(done)
	return nil
}

func listAccounts(ctx context.Context, st *store.Store) error {
	users, err := st.ListIAMUsers(ctx)
	if err != nil {
		return err
	}
	locks, err := st.SignInLocks(ctx, time.Now())
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "EMAIL\tNAME\tMFA\tSTATE")
	for _, u := range users {
		if u.Kind == store.UserService {
			continue
		}
		mfa, state := "off", "ok"
		if u.MFAEnabled {
			mfa = "on"
		}
		if until, ok := locks[strings.ToLower(u.Email)]; ok {
			state = "locked until " + until.Format(time.Kitchen)
		}
		if u.Disabled {
			state = "disabled"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", u.Email, u.Name, mfa, state)
	}
	return w.Flush()
}

func askNewPassword() (string, error) {
	first, err := ask("New password (12 or more characters): ", true)
	if err != nil {
		return "", err
	}
	again, err := ask("Again: ", true)
	if err != nil {
		return "", err
	}
	if first != again {
		return "", errors.New("the passwords do not match")
	}
	return auth.HashPassword(first)
}

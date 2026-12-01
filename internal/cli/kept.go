package cli

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// keptCommands are the backups of deleted databases (Phase 29b).
func keptCommands(a *app, s *scope) *cobra.Command {
	type kept struct {
		ID, Name, Engine, Version, Project, Environment, Endpoint, Bucket, Prefix, Database string
		DeletedAt                                                                           time.Time
	}
	kc := &cobra.Command{
		Use: "kept", Short: "Backups of deleted databases, kept until purged", Args: cobra.NoArgs,
		Annotations: op("listKeptBackups"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out struct{ Items []kept }
			if err := a.do(cmd, "GET", "/api/v1/backups/kept", nil, &out); err != nil {
				return err
			}
			rows := [][]string{}
			for _, k := range out.Items {
				owner := "standalone"
				if k.Project != "" {
					owner = k.Project + "/" + k.Environment
				}
				rows = append(rows, []string{k.ID, k.Name, owner, k.Engine + " " + k.Version, "s3://" + k.Bucket + "/" + k.Prefix, k.DeletedAt.Format(time.RFC3339)})
			}
			return a.printer().table(out.Items, []string{"ID", "DATABASE", "OWNER", "ENGINE", "LOCATION", "DELETED"}, rows)
		},
	}
	var yes bool
	purge := &cobra.Command{
		Use: "purge ID", Short: "Forget a kept backup's key: its objects in S3 can then no longer be opened", Args: cobra.ExactArgs(1),
		Annotations: op("purgeKeptBackup"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return errors.New("this cannot be undone: pass --yes")
			}
			if err := a.do(cmd, "DELETE", "/api/v1/backups/kept/"+args[0], nil, nil); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "Forgot %s. Delete its objects from the bucket browser if you no longer need them.\n", args[0])
			return nil
		},
	}
	purge.Flags().BoolVar(&yes, "yes", false, "confirm")
	var standalone bool
	var at string
	restore := &cobra.Command{
		Use: "restore ID NAME", Short: "Create a database from a deleted database's backup", Args: cobra.ExactArgs(2),
		Example:     `  synctl db kept restore kept_abc123 orders -p shop --time 2026-11-29T10:00:00Z`,
		Annotations: op("createDatabase"),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := map[string]any{"kept": args[0]}
			if at != "" {
				t, err := time.Parse(time.RFC3339, at)
				if err != nil {
					return errors.New("--time takes RFC 3339, e.g. 2026-10-07T14:05:00Z")
				}
				r["targetTime"] = t
			}
			body := map[string]any{"name": args[1], "engine": "postgres", "restore": r}
			if s.project != "" && !standalone {
				body["project"], body["environment"] = s.project, s.env
			}
			var v dbView
			if err := a.do(cmd, "POST", "/api/v1/databases", body, &v); err != nil {
				return err
			}
			if a.output == "json" {
				return a.printer().json(v)
			}
			fmt.Fprintf(a.out, "Restoring into %s (%s); it is ready when its health is healthy: synctl db get %s\n", v.Name, v.owner(), v.Name)
			fmt.Fprintf(a.out, "Its passwords are new: synctl db credentials %s\n", v.Name)
			return nil
		},
	}
	restore.Flags().BoolVar(&standalone, "standalone", false, "create outside any project even when $SYNCLOUD_PROJECT is set")
	restore.Flags().StringVar(&at, "time", "", "the moment to restore to (default: the latest state)")
	kc.AddCommand(purge, restore)
	return kc
}

// snapshotCommands are Valkey snapshots (Phase 29b).
func snapshotCommands(a *app) []*cobra.Command {
	type snap struct {
		Name      string
		Size      int64
		CreatedAt time.Time
	}
	list := &cobra.Command{
		Use: "snapshots NAME", Short: "A Valkey database's snapshots, newest first", Args: cobra.ExactArgs(1),
		Annotations: op("listDatabaseSnapshots"),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct {
				Items     []snap
				ListError string
			}
			if err := a.do(cmd, "GET", dbItem(args[0])+"/snapshots", nil, &out); err != nil {
				return err
			}
			if out.ListError != "" {
				return fmt.Errorf("the snapshots cannot be read: %s", out.ListError)
			}
			rows := [][]string{}
			for _, s := range out.Items {
				rows = append(rows, []string{s.Name, s.CreatedAt.Format(time.RFC3339), bytesIEC(uint64(s.Size))})
			}
			return a.printer().table(out.Items, []string{"SNAPSHOT", "TAKEN", "SIZE"}, rows)
		},
	}
	take := &cobra.Command{
		Use: "snapshot NAME", Short: "Take a snapshot of a Valkey database now", Args: cobra.ExactArgs(1),
		Annotations: op("createDatabaseSnapshot"),
		RunE: func(cmd *cobra.Command, args []string) error {
			var s snap
			if err := a.do(cmd, "POST", dbItem(args[0])+"/snapshots", nil, &s); err != nil {
				return err
			}
			if a.output == "json" {
				return a.printer().json(s)
			}
			fmt.Fprintf(a.out, "Took %s (%s).\n", s.Name, bytesIEC(uint64(s.Size)))
			return nil
		},
	}
	return []*cobra.Command{list, take}
}

// protectionCommand shows what is backed up and what is at risk.
func protectionCommand(a *app) *cobra.Command {
	return &cobra.Command{
		Use: "protection", Short: "What is backed up to the recovery storage, and what is at risk", Args: cobra.NoArgs,
		Annotations: op("getDataProtection"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out struct {
				Items []struct {
					Kind, Name, Owner, State, Reason, Location string
					LastBackup                                 *time.Time
				}
				Carry *struct{ URL, Region, Bucket, Prefix, AccessKeyID string }
			}
			if err := a.do(cmd, "GET", "/api/v1/backups/protection", nil, &out); err != nil {
				return err
			}
			if a.output == "json" {
				return a.printer().json(out)
			}
			rows := [][]string{}
			risk := 0
			for _, i := range out.Items {
				last, name := "", i.Name
				if i.LastBackup != nil {
					last = i.LastBackup.Format(time.RFC3339)
				}
				if i.Owner != "" {
					name += " (" + i.Owner + ")"
				}
				if i.State == "at-risk" {
					risk++
				}
				rows = append(rows, []string{i.Kind, name, i.State, last, i.Reason})
			}
			if err := a.printer().table(out.Items, []string{"KIND", "NAME", "STATE", "LAST BACKUP", "WHY"}, rows); err != nil {
				return err
			}
			if risk > 0 {
				fmt.Fprintf(a.out, "\n%d at risk.\n", risk)
			}
			if c := out.Carry; c != nil {
				fmt.Fprintf(a.out, "\nKeep off the servers, with the secret access key and the recovery key:\n  S3 address:    %s\n  Bucket:        %s\n  Folder:        %s\n  Access key ID: %s\n", c.URL, c.Bucket, c.Prefix, c.AccessKeyID)
			}
			return nil
		},
	}
}

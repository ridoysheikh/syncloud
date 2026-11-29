package cli

import (
	"fmt"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

// The recovery of a cluster on a new server (Phase 29c).

type recoveryItem struct {
	Kind, ID, Name, State, Detail string
	Attempts                      int
	RecoveredTo, RetryAt          *time.Time
}

type recoveryOut struct {
	Recovery *struct {
		Active, Drill      bool
		Phase, Source      string
		Problem            string
		BackupAt           time.Time
		FinishedAt         *time.Time
		DNSChanged, Manual []string
		Items              []recoveryItem
	}
	Standby string
}

func recoveryCommand(a *app) *cobra.Command {
	root := &cobra.Command{
		Use: "recovery", Short: "The recovery of this cluster on a new server", Args: cobra.NoArgs,
		Annotations: op("getRecovery"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out recoveryOut
			if err := a.do(cmd, "GET", "/api/v1/cluster-restore", nil, &out); err != nil {
				return err
			}
			if a.output == "json" {
				return a.printer().json(out)
			}
			if out.Standby != "" {
				fmt.Fprintf(a.out, "On standby: %s\n\n", out.Standby)
			}
			r := out.Recovery
			if r == nil {
				fmt.Fprintln(a.out, "This cluster was never recovered.")
				return nil
			}
			what := "Recovery"
			if r.Drill {
				what = "Drill"
			}
			state := "running, " + r.Phase
			if r.FinishedAt != nil {
				state = "finished " + r.FinishedAt.Local().Format(time.RFC3339)
			}
			fmt.Fprintf(a.out, "%s: %s\nFrom:  %s (backup of %s)\n", what, state, r.Source, r.BackupAt.Local().Format(time.RFC3339))
			if r.Problem != "" {
				fmt.Fprintf(a.out, "Stopped by: %s\n", r.Problem)
			}
			fmt.Fprintln(a.out)
			rows := [][]string{}
			for _, i := range r.Items {
				detail := i.Detail
				if i.RecoveredTo != nil {
					detail += " (data of " + i.RecoveredTo.Local().Format(time.RFC3339) + ")"
				}
				rows = append(rows, []string{i.Kind, i.Name, i.State, i.ID, detail})
			}
			if err := a.printer().table(r.Items, []string{"KIND", "NAME", "STATE", "ID", "DETAIL"}, rows); err != nil {
				return err
			}
			if len(r.DNSChanged) > 0 {
				fmt.Fprintf(a.out, "\nDNS records moved:\n")
				for _, c := range r.DNSChanged {
					fmt.Fprintf(a.out, "  %s\n", c)
				}
			}
			if len(r.Manual) > 0 {
				fmt.Fprintf(a.out, "\nFor you to do:\n")
				for _, m := range r.Manual {
					fmt.Fprintf(a.out, "  %s\n", m)
				}
			}
			return nil
		},
	}
	var to string
	retry := &cobra.Command{
		Use: "retry ITEM", Short: "Try a failed item again, a database optionally up to an earlier moment", Args: cobra.ExactArgs(1),
		Example:     "  synctl recovery retry db_abc123\n  synctl recovery retry db_abc123 --to 2026-11-28T10:00:00Z",
		Annotations: op("retryRecoveryItem"),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{}
			if to != "" {
				at, err := time.Parse(time.RFC3339, to)
				if err != nil {
					return fmt.Errorf("--to must be a time like 2026-11-28T10:00:00Z: %w", err)
				}
				body["targetTime"] = at.UTC()
			}
			if err := a.do(cmd, "POST", "/api/v1/cluster-restore/items/"+url.PathEscape(args[0])+"/retry", body, nil); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "Trying %s again; follow it with: synctl recovery\n", args[0])
			return nil
		},
	}
	retry.Flags().StringVar(&to, "to", "", "recover a database up to this moment instead of the latest")
	root.AddCommand(retry)
	return root
}

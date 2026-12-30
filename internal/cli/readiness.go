package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ridoysheikh/syncloud/internal/client"
)

func (a *app) readinessCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "readiness", Short: "What would fail badly: the cluster's weak points, worst first", Args: cobra.NoArgs, Annotations: op("getReadiness"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			findings, err := c.GetReadiness(ctx(cmd))
			if err != nil {
				return err
			}
			if len(findings) == 0 {
				fmt.Fprintln(a.out, "Nothing found: no single failure of a server takes something down.")
				return nil
			}
			rows := make([][]string, 0, len(findings))
			for _, f := range findings {
				severity := f.Severity
				if f.Accepted {
					severity += " (accepted)"
				}
				rows = append(rows, []string{severity, f.Title, f.Fix, f.Key})
			}
			return a.printer().table(findings, []string{"SEVERITY", "FINDING", "FIX", "KEY"}, rows)
		},
	}
	change := func(use, short, opID, done string, do func(*client.Client, context.Context, string) error) *cobra.Command {
		return &cobra.Command{
			Use: use + " KEY", Short: short, Args: cobra.ExactArgs(1), Annotations: op(opID),
			RunE: func(cmd *cobra.Command, args []string) error {
				c, err := a.client()
				if err != nil {
					return err
				}
				if err := do(c, ctx(cmd), args[0]); err != nil {
					return err
				}
				fmt.Fprintln(a.out, done)
				return nil
			},
		}
	}
	cmd.AddCommand(
		change("accept", "Leave a finding as it is: no alert until it gets worse (KEY from `synctl readiness`)", "acceptRisk", "Accepted.", (*client.Client).AcceptRisk),
		change("unaccept", "Stop accepting a finding", "unacceptRisk", "No longer accepted.", (*client.Client).UnacceptRisk),
	)
	return cmd
}

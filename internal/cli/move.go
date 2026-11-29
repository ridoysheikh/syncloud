package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// A planned move of the controller to a new server (Phase 29d).

type moveOut struct {
	Move *struct {
		ID, State, Step, Problem, Address string
		NewStep, NewProblem               string
		ExpiresAt                         time.Time
	}
	Checks struct{ Problems, Warnings []string }
}

func (a *app) printMove(out moveOut) {
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(a.out, "\n%s:\n", title)
		for _, i := range items {
			fmt.Fprintf(a.out, "  %s\n", i)
		}
	}
	m := out.Move
	if m == nil {
		fmt.Fprintln(a.out, "No move was started.")
	} else {
		fmt.Fprintf(a.out, "Move: %s\n", m.State)
		if m.State == "copying" {
			fmt.Fprintln(a.out, "The new server is copying the databases. Nothing has stopped here yet.")
		}
		for _, line := range [][2]string{{"Step", m.Step}, {"Problem", m.Problem}, {"New server", m.Address}, {"It reports", m.NewStep}, {"Its problem", m.NewProblem}} {
			if line[1] != "" {
				fmt.Fprintf(a.out, "%s: %s\n", line[0], line[1])
			}
		}
	}
	list("Fix before a move can start", out.Checks.Problems)
	list("To know", out.Checks.Warnings)
}

func clusterCommand(a *app) *cobra.Command {
	cluster := &cobra.Command{Use: "cluster", Short: "The cluster as a whole"}
	move := &cobra.Command{Use: "move", Short: "Move the controller to a new server"}
	show := func(cmd *cobra.Command, method string) error {
		var out moveOut
		if err := a.do(cmd, method, "/api/v1/cluster-move", nil, &out); err != nil {
			return err
		}
		if a.output == "json" {
			return a.printer().json(out)
		}
		a.printMove(out)
		return nil
	}
	move.AddCommand(
		&cobra.Command{
			Use: "status", Short: "How far a move got, and what stands in the way of one", Args: cobra.NoArgs,
			Annotations: op("getMove"),
			RunE:        func(cmd *cobra.Command, _ []string) error { return show(cmd, "GET") },
		},
		&cobra.Command{
			Use: "start", Short: "Start a move: shows the command and the token for the new server", Args: cobra.NoArgs,
			Annotations: op("startMove"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				var out struct {
					Move           map[string]any
					Token, Command string
				}
				if err := a.do(cmd, "POST", "/api/v1/cluster-move", nil, &out); err != nil {
					return err
				}
				if a.output == "json" {
					return a.printer().json(out)
				}
				fmt.Fprintf(a.out, "Run this on the new server:\n\n  %s\n\nIt asks for this token (shown once, valid for 1 hour) and the recovery key:\n\n  %s\n\n", out.Command, out.Token)
				fmt.Fprintln(a.out, "Follow it with: synctl cluster move status")
				return nil
			},
		},
		&cobra.Command{
			Use: "cancel", Short: "Cancel the move; the cluster carries on here", Args: cobra.NoArgs,
			Annotations: op("cancelMove"),
			RunE:        func(cmd *cobra.Command, _ []string) error { return show(cmd, "DELETE") },
		},
	)
	cluster.AddCommand(move)
	return cluster
}

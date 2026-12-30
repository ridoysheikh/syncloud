package cli

import (
	"fmt"
	"net/url"
	"time"

	"github.com/spf13/cobra"
)

type controllerList struct {
	Controllers []struct {
		Node        string `json:"node"`
		Role        string `json:"role"`
		Connected   bool   `json:"connected"`
		Zone        string `json:"zone"`
		Copy        bool   `json:"copy"`
		BehindBytes int64  `json:"behindBytes"`
		// HistorySince is set on the standby that has the metrics and logs.
		HistorySince *time.Time `json:"historySince,omitempty"`
	} `json:"controllers"`
	Automatic bool     `json:"automatic"`
	Missing   []string `json:"missing"`
	Notes     []string `json:"notes"`
}

// controllersCmd manages standby controllers (Phase 30d).
func (a *app) controllersCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "controllers", Aliases: []string{"controller"}, Short: "Standby controllers that take over when the leader dies"}
	var witness bool
	add := &cobra.Command{
		Use: "add NODE", Short: "Make a server a standby controller, or with --witness one that only votes", Args: cobra.ExactArgs(1),
		Annotations: op("addController"),
		RunE: func(cmd *cobra.Command, args []string) error {
			role := "standby"
			if witness {
				role = "witness"
			}
			var out struct {
				Warnings []string `json:"warnings"`
				Command  string   `json:"command"`
			}
			if err := a.do(cmd, "POST", "/api/v1/controllers", map[string]string{"node": args[0], "role": role}, &out); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s is now a %s\n", args[0], role)
			for _, w := range out.Warnings {
				fmt.Fprintln(a.out, "Warning: "+w)
			}
			if out.Command != "" {
				fmt.Fprintf(a.out, "\nRun this on %s:\n\n  %s\n", args[0], out.Command)
			}
			return nil
		},
	}
	add.Flags().BoolVar(&witness, "witness", false, "only vote: the server is given no secrets")
	cmd.AddCommand(add,
		&cobra.Command{
			Use: "list", Aliases: []string{"ls"}, Short: "List the controllers and what failover still lacks", Args: cobra.NoArgs,
			Annotations: op("listControllers"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				var list controllerList
				if err := a.do(cmd, "GET", "/api/v1/controllers", nil, &list); err != nil {
					return err
				}
				rows := [][]string{}
				for _, c := range list.Controllers {
					state, copied := "connected", "-"
					if !c.Connected {
						state = "offline"
					}
					switch {
					case c.Role != "standby":
					case !c.Copy:
						copied = "no copy"
					case c.BehindBytes == 0:
						copied = "up to date"
					default:
						copied = fmt.Sprintf("%d bytes behind", c.BehindBytes)
					}
					history := "-"
					if c.HistorySince != nil {
						history = "since " + c.HistorySince.Local().Format("2006-01-02 15:04")
					}
					rows = append(rows, []string{c.Node, c.Role, orDash(c.Zone), state, copied, history})
				}
				if err := a.printer().table(list, []string{"NODE", "ROLE", "ZONE", "STATE", "COPY", "HISTORY"}, rows); err != nil || a.output == "json" {
					return err
				}
				if list.Automatic {
					fmt.Fprintln(a.out, "\nAutomatic failover: on")
				} else {
					fmt.Fprintln(a.out, "\nAutomatic failover: off")
				}
				for _, m := range append(list.Missing, list.Notes...) {
					fmt.Fprintln(a.out, "  - "+m)
				}
				return nil
			},
		},
		&cobra.Command{
			Use: "remove NODE", Aliases: []string{"rm"}, Short: "Stop a server being a standby or witness", Args: cobra.ExactArgs(1),
			Annotations: op("removeController"),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := a.do(cmd, "DELETE", "/api/v1/controllers/"+url.PathEscape(args[0]), nil, nil); err != nil {
					return err
				}
				fmt.Fprintln(a.out, "Removed "+args[0])
				return nil
			},
		},
		&cobra.Command{
			Use: "hand-over NODE", Short: "Make a standby the leading controller", Args: cobra.ExactArgs(1),
			Annotations: op("handOverController"),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := a.do(cmd, "POST", "/api/v1/controllers/"+url.PathEscape(args[0])+"/hand-over", nil, nil); err != nil {
					return err
				}
				fmt.Fprintf(a.out, "%s is taking over; the dashboard answers again in a few seconds\n", args[0])
				return nil
			},
		},
	)
	return cmd
}

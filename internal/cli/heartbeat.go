package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
)

func (a *app) heartbeatCmd() *cobra.Command {
	hb := &cobra.Command{Use: "heartbeat", Short: "Call an address while the platform is healthy, so a silence tells you it is not"}
	hb.AddCommand(&cobra.Command{
		Use: "get", Short: "Show the heartbeat (never the address)", Args: cobra.NoArgs, Annotations: op("getHeartbeat"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			v, err := c.GetHeartbeat(ctx(cmd))
			if err != nil {
				return err
			}
			if !v.Configured {
				fmt.Fprintln(a.out, "No heartbeat is set: synctl settings heartbeat set URL")
				return nil
			}
			last := "-"
			if v.LastSuccess != nil {
				last = v.LastSuccess.Local().Format(time.DateTime)
			}
			return a.printer().table(v, []string{"FIELD", "VALUE"}, [][]string{{"Calls", v.Host}, {"Last answered", last}, {"Problem", orDash(v.LastError)}})
		},
	}, &cobra.Command{
		Use: "set [URL]", Short: "Set the address to call every minute (or $SYNCLOUD_HEARTBEAT_URL: it is a secret)",
		Example: "  SYNCLOUD_HEARTBEAT_URL=… synctl settings heartbeat set",
		Args:    cobra.MaximumNArgs(1), Annotations: op("setHeartbeat"),
		RunE: func(cmd *cobra.Command, args []string) error {
			url := os.Getenv("SYNCLOUD_HEARTBEAT_URL")
			if len(args) == 1 {
				url = args[0]
			}
			if url == "" {
				return errors.New("give the address, or set $SYNCLOUD_HEARTBEAT_URL")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			v, err := c.SetHeartbeat(ctx(cmd), url)
			if err != nil {
				return err
			}
			fmt.Fprintf(a.out, "%s is called every minute while the platform is healthy. Try it: synctl settings heartbeat test\n", v.Host)
			return nil
		},
	}, &cobra.Command{
		Use: "test", Short: "Call the address once, now", Args: cobra.NoArgs, Annotations: op("testHeartbeat"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			sendErr, err := c.TestHeartbeat(ctx(cmd))
			if err != nil {
				return err
			}
			if sendErr != "" {
				return errors.New("the call failed: " + sendErr)
			}
			fmt.Fprintln(a.out, "Answered.")
			return nil
		},
	}, &cobra.Command{
		Use: "remove", Short: "Stop calling", Args: cobra.NoArgs, Annotations: op("deleteHeartbeat"),
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := c.DeleteHeartbeat(ctx(cmd)); err != nil {
				return err
			}
			fmt.Fprintln(a.out, "The heartbeat is off.")
			return nil
		},
	})
	return hb
}

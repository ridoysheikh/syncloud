package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

type globalDNSView struct {
	Zone          string `json:"zone"`
	ChallengeZone string `json:"challengeZone"`
	NameServers   []struct {
		Node    string `json:"node"`
		Host    string `json:"host"`
		Address string `json:"address"`
		Region  string `json:"region"`
		Zone    string `json:"zone"`
	} `json:"nameServers"`
	Suggested []string `json:"suggested"`
	Records   []struct {
		Name  string `json:"name"`
		Type  string `json:"type"`
		Value string `json:"value"`
	} `json:"records"`
	RecordErrors []string `json:"recordErrors"`
	Warnings     []string `json:"warnings"`
	Projects     []struct {
		Project string `json:"project"`
		Name    string `json:"name"`
	} `json:"projects"`
	Provider bool   `json:"provider"`
	Credit   string `json:"credit"`
}

// globalDNSCmd manages the delegated subdomain (Phase 30e).
func (a *app) globalDNSCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "global-dns", Short: "A delegated subdomain that sends visitors to the nearest region that is up"}
	show := func(v globalDNSView) error {
		if a.output == "json" {
			return a.printer().table(v, nil, nil)
		}
		if v.Zone == "" {
			fmt.Fprintln(a.out, "Global DNS is off.")
			if len(v.Suggested) > 0 {
				fmt.Fprintf(a.out, "Suggested name servers: %s\n", strings.Join(v.Suggested, ", "))
			}
			return nil
		}
		fmt.Fprintf(a.out, "Subdomain: %s\n\nName servers:\n", v.Zone)
		for _, n := range v.NameServers {
			fmt.Fprintf(a.out, "  %-20s %-28s %s %s\n", n.Node, n.Host, n.Address, orDash(strings.Trim(n.Region+"/"+n.Zone, "/")))
		}
		fmt.Fprintln(a.out, "\nRecords at the parent domain's DNS host:")
		for _, r := range v.Records {
			fmt.Fprintf(a.out, "  %-32s %-4s %s\n", r.Name, r.Type, r.Value)
		}
		if len(v.Projects) > 0 {
			fmt.Fprintf(a.out, "\nPoint app names at these with a CNAME (%s itself is the default load balancers):\n", v.Zone)
			for _, p := range v.Projects {
				fmt.Fprintf(a.out, "  %-20s %s\n", p.Project, p.Name)
			}
		}
		for _, w := range v.Warnings {
			fmt.Fprintln(a.out, "\nWarning: "+w)
		}
		for _, e := range v.RecordErrors {
			fmt.Fprintln(a.out, "Not created: "+e)
		}
		fmt.Fprintln(a.out, "\n"+v.Credit)
		return nil
	}
	var servers []string
	var create bool
	set := &cobra.Command{
		Use: "set SUBDOMAIN", Short: "Delegate a subdomain such as lb.example.com to load balancer servers", Args: cobra.ExactArgs(1),
		Annotations: op("setGlobalDNS"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(servers) == 0 {
				return errors.New("name the servers that answer: --name-server NODE (twice, in different regions)")
			}
			var v globalDNSView
			if err := a.do(cmd, "PUT", "/api/v1/global-dns", map[string]any{"zone": args[0], "nameServers": servers, "createRecords": create}, &v); err != nil {
				return err
			}
			return show(v)
		},
	}
	set.Flags().StringSliceVar(&servers, "name-server", nil, "a server that answers for the subdomain (repeat)")
	set.Flags().BoolVar(&create, "create-records", false, "create the records at the connected DNS provider")
	cmd.AddCommand(set,
		&cobra.Command{
			Use: "show", Short: "Show the subdomain, its name servers and the records", Args: cobra.NoArgs,
			Annotations: op("getGlobalDNS"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				var v globalDNSView
				if err := a.do(cmd, "GET", "/api/v1/global-dns", nil, &v); err != nil {
					return err
				}
				return show(v)
			},
		},
		&cobra.Command{
			Use: "off", Short: "Stop answering for the subdomain", Args: cobra.NoArgs,
			Annotations: op("deleteGlobalDNS"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := a.do(cmd, "DELETE", "/api/v1/global-dns", nil, nil); err != nil {
					return err
				}
				fmt.Fprintln(a.out, "Global DNS is off. Remove the records at your DNS host.")
				return nil
			},
		},
		&cobra.Command{
			Use: "check", Short: "Ask public resolvers whether the subdomain answers", Args: cobra.NoArgs,
			Annotations: op("checkGlobalDNS"),
			RunE: func(cmd *cobra.Command, _ []string) error {
				var out struct {
					Items []struct {
						Name   string `json:"name"`
						OK     bool   `json:"ok"`
						Detail string `json:"detail"`
					} `json:"items"`
				}
				if err := a.do(cmd, "POST", "/api/v1/global-dns/check", nil, &out); err != nil {
					return err
				}
				rows := [][]string{}
				for _, c := range out.Items {
					state := "ok"
					if !c.OK {
						state = "no"
					}
					rows = append(rows, []string{c.Name, state, c.Detail})
				}
				return a.printer().table(out, []string{"CHECK", "OK", "DETAIL"}, rows)
			},
		},
	)
	return cmd
}

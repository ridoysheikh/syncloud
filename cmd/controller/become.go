package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent"
	"github.com/ridoysheikh/syncloud/internal/config"
	"github.com/ridoysheikh/syncloud/internal/ha"
)

// becomeStandbyCmd turns a server that joined as a worker into a standby
// controller (Phase 30d). The controller must have been told first
// (`synctl controllers add NODE`); until then it waits.
func becomeStandbyCmd(args []string) error {
	fl := flag.NewFlagSet("become-standby", flag.ContinueOnError)
	dataDir := fl.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	agentDir := fl.String("agent-data-dir", envOr("SYNCLOUD_AGENT_DATA_DIR", "/var/lib/syncloud-agent"), "this server's agent state")
	if err := fl.Parse(args); err != nil {
		return err
	}
	id, err := agent.ReadIdentity(*agentDir)
	if err != nil {
		return fmt.Errorf("join this server to the cluster first (Nodes → Add node): %w", err)
	}
	local, err := ha.ReadLocal(*dataDir)
	if err != nil {
		return err
	}
	switch {
	case local != nil && local.Self == id.NodeID:
		fmt.Println("This server is set up as a standby controller already.")
		return nil
	case local != nil || fileExists(filepath.Join(*dataDir, "syncloud.db")):
		return fmt.Errorf("%s holds a controller's data: a standby starts empty (uninstall this controller first)", *dataDir)
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	if err := ha.WriteLocal(*dataDir, ha.Local{Self: id.NodeID, AgentDir: *agentDir}); err != nil {
		return err
	}
	fmt.Println("This server is a standby controller: start the syncloud-controller service.")
	return nil
}

// ownSettings are the leader's settings that describe its own server; a
// standby never takes them over.
var ownSettings = []string{
	"SYNCLOUD_DATA_DIR", "SYNCLOUD_AGENT_DATA_DIR", "SYNCLOUD_LISTEN", "SYNCLOUD_AGENT_LISTEN", "SYNCLOUD_AGENT_PROXY_LISTEN",
	"SYNCLOUD_AGENT_ADVERTISE", "SYNCLOUD_PUBLIC_IP", "SYNCLOUD_ACME_DNS_LISTEN",
}

// sharedSettings reads the leader's settings file and returns what a standby
// should run with too: the cluster's settings it has not set itself.
func sharedSettings(leaderEnv string, have func(string) string) map[string]string {
	own := map[string]bool{}
	for _, k := range ownSettings {
		own[k] = true
	}
	out := map[string]string{}
	for _, line := range strings.Split(leaderEnv, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || !strings.HasPrefix(key, "SYNCLOUD_") || own[key] || have(key) != "" {
			continue
		}
		value = strings.Trim(value, `"'`)
		if value != "" {
			out[key] = value
		}
	}
	return out
}

// takeOverSettings reloads the settings with the leader's, for a standby that
// is about to lead.
func takeOverSettings(cfg config.Controller, log *slog.Logger, reload func() (config.Controller, error)) config.Controller {
	b, err := os.ReadFile(filepath.Join(cfg.DataDir, "host", "controller.env"))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn("standby controller: read the leader's settings", "err", err)
		}
		return cfg
	}
	for k, v := range sharedSettings(string(b), os.Getenv) {
		if err := os.Setenv(k, v); err != nil {
			log.Warn("standby controller: set "+k, "err", err)
		}
	}
	next, err := reload()
	if err != nil {
		log.Warn("standby controller: keeping this server's settings", "err", err)
		return cfg
	}
	return next
}

// settingsToShare is the settings file the standbys are sent. A leader that
// was a standby before has the cluster's settings in the copy it followed:
// its own file goes first, and what it lacks is taken from that copy.
func settingsToShare(dataDir, system string) string {
	copied := filepath.Join(dataDir, "host", "controller.env")
	cluster, err := os.ReadFile(copied)
	if err != nil {
		return system
	}
	own, err := os.ReadFile(system)
	if err != nil {
		return copied
	}
	set := map[string]string{}
	for _, line := range strings.Split(string(own), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			set[k] = v
		}
	}
	missing := sharedSettings(string(cluster), func(k string) string { return set[k] })
	merged := strings.TrimRight(string(own), "\n") + "\n"
	for _, k := range slices.Sorted(maps.Keys(missing)) {
		merged += k + "=" + missing[k] + "\n"
	}
	if merged != string(cluster) {
		if err := os.WriteFile(copied, []byte(merged), 0o600); err != nil {
			return system
		}
	}
	return copied
}

// takeOverCmd orders a standby to lead instead of a lost leader. It is for
// two controllers, where nothing can vote; with more, they decide alone.
func takeOverCmd(args []string) error {
	fl := flag.NewFlagSet("take-over", flag.ContinueOnError)
	dataDir := fl.String("data-dir", envOr("SYNCLOUD_DATA_DIR", "/var/lib/syncloud"), "controller data directory")
	yes := fl.Bool("yes", false, "don't ask to confirm")
	if err := fl.Parse(args); err != nil {
		return err
	}
	local, err := ha.ReadLocal(*dataDir)
	if err != nil {
		return err
	}
	if local == nil {
		return errors.New("this is not a standby controller")
	}
	if local.Leads {
		return errors.New("this controller leads already")
	}
	cluster, err := ha.ReadCluster(*dataDir)
	if err != nil {
		return err
	}
	if cluster == nil {
		return errors.New("this standby has not heard from a leader yet: it has nothing to lead with")
	}
	rec, err := ha.ReadCopy(*dataDir)
	if err != nil {
		return err
	}
	// An election leaves a copy that fell behind for a person to order.
	old := rec != nil && !rec.Led && !rec.Partial && time.Since(rec.Synced) > freshFor
	if len(cluster.Voters) >= 3 && !old {
		return errors.New("an election decides here: if the leader is gone, a standby leads already. If most controllers are gone, bring one back, or restore the cluster from its backup")
	}
	if old {
		fmt.Printf("This copy was last in step with the leader %s ago: what changed since is lost.\n", time.Since(rec.Synced).Round(time.Minute))
		if len(cluster.Voters) >= 3 {
			fmt.Println("A majority of the controllers has to be running for this one to lead.")
		}
	}
	fmt.Printf("Make sure %s is really down or cut off for good. If both lead, the changes made\non it are lost when it returns: the servers obey the newer leader only.\n", cluster.Leader)
	if !*yes {
		fmt.Print("Type yes to take over: ")
		var answer string
		_, _ = fmt.Scanln(&answer)
		if answer != "yes" {
			return errors.New("cancelled")
		}
	}
	local.Takeover = true
	if err := ha.WriteLocal(*dataDir, *local); err != nil {
		return err
	}
	fmt.Println("Recorded. Restart the controller here to take over: systemctl restart syncloud-controller")
	return nil
}

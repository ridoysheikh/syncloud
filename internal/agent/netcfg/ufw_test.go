package netcfg

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// fakeUFW answers status and "show added" and records every change asked for.
func fakeUFW(status, added string, changes *[]string) func(...string) (string, error) {
	return func(args ...string) (string, error) {
		switch cmd := strings.Join(args, " "); cmd {
		case "status":
			return status, nil
		case "show added":
			return added, nil
		default:
			*changes = append(*changes, cmd)
			return "", nil
		}
	}
}

func rule(id, proto, ports string) *agentv1.FirewallRule {
	return &agentv1.FirewallRule{Id: id, Protocol: proto, Ports: ports}
}

func TestSyncUFWOpensSynCloudPortsAndLeavesTheOwnersRules(t *testing.T) {
	fw := &agentv1.Firewall{Rules: []*agentv1.FirewallRule{
		rule("builtin:service-tcp-2300", "tcp", "2300"),
		rule("builtin:node-service-udp-49160-49200", "udp", "49160-49200"),
		rule("builtin:controller-443", "tcp", "443"),
		rule("builtin:service-tcp-2500", "tcp", "2500"),
		rule("builtin:service-tcp-2600", "tcp", "2600"),
		rule("builtin:service-tcp-2700", "tcp", "2700"),
		rule("builtin:ssh", "tcp", "22"),
		rule("pol_x:0", "icmp", ""),
		rule("pol_x:1", "tcp", ""),
	}}
	added := `Added user rules (see 'ufw status' for running firewall):
ufw allow 443/tcp comment 'web'
ufw deny 2500/tcp
ufw allow from 10.0.0.1 to any port 2600 proto tcp
ufw allow 2700/tcp comment 'syncloud'
ufw allow 9999/tcp comment 'syncloud'
`
	var changes []string
	if err := syncUFW(fw, 51820, fakeUFW("Status: active\n", added, &changes)); err != nil {
		t.Fatal(err)
	}
	slices.Sort(changes)
	want := []string{
		"allow 2300/tcp comment syncloud",
		"allow 49160:49200/udp comment syncloud",
		"allow 51820/udp comment syncloud",
		"delete allow 9999/tcp",
	}
	if !slices.Equal(changes, want) {
		t.Fatalf("changes:\n%s\nwant:\n%s", strings.Join(changes, "\n"), strings.Join(want, "\n"))
	}
}

func TestSyncUFWDoesNothingWithoutAnActiveUFW(t *testing.T) {
	fw := &agentv1.Firewall{Rules: []*agentv1.FirewallRule{rule("builtin:service-tcp-2300", "tcp", "2300")}}
	var changes []string
	if err := syncUFW(fw, 51820, fakeUFW("Status: inactive\n", "", &changes)); err != nil || len(changes) != 0 {
		t.Fatalf("inactive: %v %v", changes, err)
	}
	missing := func(...string) (string, error) { return "", &exec.Error{Name: "ufw", Err: exec.ErrNotFound} }
	if err := syncUFW(fw, 51820, missing); err != nil {
		t.Fatalf("not installed: %v", err)
	}
	broken := func(...string) (string, error) { return "", errors.New("boom") }
	if err := syncUFW(fw, 51820, broken); err == nil {
		t.Fatal("a failing ufw is reported")
	}
}

// Uninstall takes back what was opened, even with ufw switched off since.
func TestRemoveUFWDeletesOnlySynCloudsRules(t *testing.T) {
	added := "ufw allow 443/tcp\nufw allow 2300/tcp comment 'syncloud'\nufw deny 2500/tcp\n"
	var changes []string
	n, err := removeUFW(fakeUFW("Status: inactive\n", added, &changes))
	if err != nil || n != 1 || !slices.Equal(changes, []string{"delete allow 2300/tcp"}) {
		t.Fatalf("removed %d %v: %v", n, changes, err)
	}
}

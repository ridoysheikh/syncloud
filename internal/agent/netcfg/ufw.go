package netcfg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// Another firewall on the node filters the same traffic as SynCloud's table,
// and a drop there wins over an accept here. So while ufw is active, the ports
// SynCloud opens are opened in it too. SynCloud's table still decides who may
// use them; ufw only has to let them through.

const ufwComment = "syncloud"

var (
	ufwOwned  = regexp.MustCompile(`^ufw allow (\S+) comment '` + ufwComment + `'$`)
	ufwAction = regexp.MustCompile(`^ufw (?:allow|deny|reject|limit) (\S+)`)
	ufwToPort = regexp.MustCompile(` port (\S+)`)
)

// ufwWanted are the ufw rules ("2300/tcp", "49160:49200/udp") for the ports
// fw opens and the mesh's WireGuard port. SSH is left to the owner's rules,
// so SynCloud never widens a restriction made there.
func ufwWanted(fw *agentv1.Firewall, wireguard uint32) []string {
	var want []string
	for _, r := range fw.GetRules() {
		p := r.GetProtocol()
		if r.GetId() == "builtin:ssh" || r.GetPorts() == "" || p != "tcp" && p != "udp" {
			continue
		}
		want = append(want, strings.ReplaceAll(r.GetPorts(), "-", ":")+"/"+p)
	}
	if fw != nil && wireguard > 0 {
		want = append(want, strconv.FormatUint(uint64(wireguard), 10)+"/udp")
	}
	slices.Sort(want)
	return slices.Compact(want)
}

// ufwRules are the rules SynCloud added (owned, by their spec) and the port
// numbers the owner's own rules name (theirs).
func ufwRules(run func(args ...string) (string, error)) (owned, theirs map[string]bool, err error) {
	added, err := run("show", "added")
	if err != nil {
		return nil, nil, fmt.Errorf("ufw show added: %w", err)
	}
	owned, theirs = map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(added) {
		line = strings.TrimSpace(line)
		if m := ufwOwned.FindStringSubmatch(line); m != nil {
			owned[m[1]] = true
			continue
		}
		for _, re := range []*regexp.Regexp{ufwAction, ufwToPort} {
			if m := re.FindStringSubmatch(line); m != nil {
				spec, _, _ := strings.Cut(m[1], "/")
				for _, port := range strings.Split(spec, ",") {
					theirs[port] = true
				}
			}
		}
	}
	return owned, theirs, nil
}

// RemoveUFW deletes every rule SynCloud added to ufw, for uninstall, and
// reports how many.
func RemoveUFW(ctx context.Context) (int, error) { return removeUFW(ufwExec(ctx)) }

func removeUFW(run func(args ...string) (string, error)) (int, error) {
	owned, _, err := ufwRules(run)
	if errors.Is(err, exec.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var failed []error
	for o := range owned {
		if _, err := run("delete", "allow", o); err != nil {
			failed = append(failed, fmt.Errorf("ufw delete allow %s: %w", o, err))
			continue
		}
		n++
	}
	return n, errors.Join(failed...)
}

// ufwExec runs the node's ufw.
func ufwExec(ctx context.Context) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "ufw", args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C") // its output is translated
		out, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return string(out), err
	}
}

// syncUFW opens the wanted ports in an active ufw and closes those it opened
// earlier that are no longer wanted. A port the owner has a rule for, to
// allow or to deny, is left alone: adding the same rule would replace theirs.
func syncUFW(fw *agentv1.Firewall, wireguard uint32, run func(args ...string) (string, error)) error {
	status, err := run("status")
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ufw status: %w", err)
	}
	if !strings.Contains(status, "Status: active") {
		return nil
	}
	owned, theirs, err := ufwRules(run)
	if err != nil {
		return err
	}
	want := ufwWanted(fw, wireguard)
	var failed []error
	for _, w := range want {
		port, _, _ := strings.Cut(w, "/")
		if owned[w] || theirs[port] {
			continue
		}
		if _, err := run("allow", w, "comment", ufwComment); err != nil {
			failed = append(failed, fmt.Errorf("ufw allow %s: %w", w, err))
		}
	}
	for o := range owned {
		if !slices.Contains(want, o) {
			if _, err := run("delete", "allow", o); err != nil {
				failed = append(failed, fmt.Errorf("ufw delete allow %s: %w", o, err))
			}
		}
	}
	return errors.Join(failed...)
}

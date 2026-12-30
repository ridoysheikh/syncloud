package netcfg

// While the controller is away (Phase 30a) nobody else moves a database's
// address after a failover, so the node asks the members which one is the
// primary and points the address there itself. With no answer, or two members
// claiming it, the address stays as it is.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

const (
	leaderEvery = 5 * time.Second
	// leaderGrace is how long the controller must have been gone.
	leaderGrace = 10 * time.Second
	askTimeout  = 2 * time.Second
)

// claim is what one member says about itself.
type claim struct{ primary, replica bool }

var askClient = &http.Client{Timeout: askTimeout}

// ask puts the question to one member.
func ask(ctx context.Context, c *agentv1.LeaderCheck, member string) claim {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	switch c.GetKind() {
	case "patroni":
		if patroniSays(ctx, member, "/primary") {
			return claim{primary: true}
		}
		return claim{replica: patroniSays(ctx, member, "/replica")}
	case "valkey":
		role, err := valkeyRole(ctx, member, c.GetUsername(), c.GetPassword())
		if err != nil {
			return claim{}
		}
		return claim{primary: role == "master", replica: role == "slave"}
	}
	return claim{}
}

// patroniSays reports Patroni's 200 for path; it needs no credentials.
func patroniSays(ctx context.Context, member, path string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+member+path, nil)
	if err != nil {
		return false
	}
	resp, err := askClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// valkeyRole logs in and returns the first field of ROLE.
func valkeyRole(ctx context.Context, member, user, password string) (string, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", member)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if d, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(d)
	}
	r := bufio.NewReader(conn)
	line := func() (string, error) {
		s, err := r.ReadString('\n')
		return strings.TrimRight(s, "\r\n"), err
	}
	send := func(args ...string) error {
		var b strings.Builder
		fmt.Fprintf(&b, "*%d\r\n", len(args))
		for _, a := range args {
			b.WriteString("$" + strconv.Itoa(len(a)) + "\r\n" + a + "\r\n")
		}
		_, err := io.WriteString(conn, b.String())
		return err
	}
	if err := send("AUTH", user, password); err != nil {
		return "", err
	}
	if reply, err := line(); err != nil || reply != "+OK" {
		return "", errors.New("authentication refused")
	}
	if err := send("ROLE"); err != nil {
		return "", err
	}
	// An array whose first element is the role: "*3", "$6", "master", …
	for _, prefix := range []string{"*", "$"} {
		if s, err := line(); err != nil || !strings.HasPrefix(s, prefix) {
			return "", errors.New("unexpected reply to ROLE")
		}
	}
	return line()
}

// askAll asks every member at once.
func askAll(ctx context.Context, c *agentv1.LeaderCheck) []claim {
	out := make([]claim, len(c.GetMembers()))
	var wg sync.WaitGroup
	for i, member := range c.GetMembers() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = ask(ctx, c, member)
		}()
	}
	wg.Wait()
	return out
}

// theOnly returns the index of the single member claiming to be primary.
func theOnly(answers []claim) (int, bool) {
	found, at := 0, 0
	for i, a := range answers {
		if a.primary {
			found, at = found+1, i
		}
	}
	return at, found == 1
}

// leaderOf returns the only member that says it is the primary; ok is false
// when none or several do.
func leaderOf(ctx context.Context, c *agentv1.LeaderCheck) (string, bool) {
	i, ok := theOnly(askAll(ctx, c))
	if !ok {
		return "", false
	}
	return c.GetMembers()[i], true
}

func portKey(service string, p *agentv1.VirtualPort) string {
	return service + "/" + strconv.Itoa(int(p.GetPort()))
}

// servicesLocked is the controller's directory with the node's own moves. m.mu
// must be held. The received message is never changed: it is what is saved.
func (m *Manager) servicesLocked() []*agentv1.VirtualService {
	svcs := m.discovery.GetServices()
	if m.awayLocked() {
		svcs = withoutCopies(everyCopy(svcs), m.deadLocked())
	}
	if len(m.moved) == 0 {
		return svcs
	}
	out := slices.Clone(svcs)
	for i, vs := range out {
		for j, p := range vs.GetPorts() {
			if b, ok := m.moved[portKey(vs.GetId(), p)]; ok {
				c := proto.Clone(out[i]).(*agentv1.VirtualService)
				c.Ports[j].Backends = b
				out[i] = c
			}
		}
	}
	return out
}

// awayLocked reports that the controller has been gone long enough for the
// node to act on its own.
func (m *Manager) awayLocked() bool {
	return !m.connected && time.Since(m.disconnectedAt) >= leaderGrace
}

// everyCopy widens the addresses the controller narrowed to the nearest
// copies.
func everyCopy(svcs []*agentv1.VirtualService) []*agentv1.VirtualService {
	out := slices.Clone(svcs)
	for i, vs := range out {
		for j, p := range vs.GetPorts() {
			if len(p.GetAllBackends()) > 0 {
				c := proto.Clone(out[i]).(*agentv1.VirtualService)
				c.Ports[j].Backends = p.GetAllBackends()
				out[i] = c
			}
		}
	}
	return out
}

// checkLeaders moves database addresses to where the members say the primary
// is, once the controller has been away for a while.
func (m *Manager) checkLeaders(ctx context.Context) {
	m.mu.Lock()
	away := m.awayLocked()
	svcs := m.servicesLocked()
	widen := away && !m.widened
	m.widened = away
	m.mu.Unlock()
	if !away {
		return
	}
	if widen {
		m.Kick() // apply the full lists
	}
	m.tryCopies(ctx)
	asked := map[string][]claim{} // the read and write addresses share a check
	changes := map[string][]string{}
	for _, vs := range svcs {
		for _, p := range vs.GetPorts() {
			c := p.GetLeader()
			if len(c.GetMembers()) == 0 {
				continue
			}
			key := strings.Join(c.GetMembers(), ",")
			answers, ok := asked[key]
			if !ok {
				answers = askAll(ctx, c)
				asked[key] = answers
			}
			primary, ok := theOnly(answers)
			if !ok {
				continue
			}
			var want, replicas []string
			for i, member := range c.GetMembers() {
				host, _, err := net.SplitHostPort(member)
				if err != nil {
					continue
				}
				backend := net.JoinHostPort(host, strconv.Itoa(int(p.GetPort())))
				if i == primary {
					want = []string{backend}
				} else if answers[i].replica {
					replicas = append(replicas, backend)
				}
			}
			if p.GetReplicas() && len(replicas) > 0 {
				slices.Sort(replicas)
				want = replicas
			}
			if len(want) > 0 && !slices.Equal(want, p.GetBackends()) {
				changes[portKey(vs.GetId(), p)] = want
				m.log.Warn("controller away: moving a database address", "service", vs.GetId(), "to", want)
			}
		}
	}
	if len(changes) == 0 {
		return
	}
	m.mu.Lock()
	if !m.connected {
		if m.moved == nil {
			m.moved = map[string][]string{}
		}
		for k, v := range changes {
			m.moved[k] = v
		}
	}
	m.mu.Unlock()
	m.Kick()
}

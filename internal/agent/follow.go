package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ridoysheikh/syncloud/internal/ctladdr"
	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
)

// A controller recovered on another server has a new address. While healthy,
// the controller gives each agent a temporary read-only link to a small file
// in the recovery storage; an agent that cannot reach it reads the file and
// moves, if the file is newer and signed by its cluster.

const (
	// followRounds is how many times every gateway address is tried first.
	followRounds = 3
	followEvery  = 15 * time.Second
	followLimit  = 64 << 10
)

// Follow is the link, and the newest file already acted on.
type Follow struct {
	URL       string    `json:"url"`
	ClusterID string    `json:"clusterId"`
	Epoch     int       `json:"epoch,omitempty"`
	IssuedAt  time.Time `json:"issuedAt,omitzero"`
}

func followDue(round int, last, now time.Time) bool {
	return round >= followRounds && now.Sub(last) >= followEvery
}

// follows accepts a controller by its epoch: a lower one than seen before is
// a controller that has been replaced.
func (a *agentLink) follows(epoch uint64) error {
	a.mu.Lock()
	seen := a.state.Epoch
	a.mu.Unlock()
	switch {
	case epoch < seen:
		return fmt.Errorf("this controller was replaced: its epoch is %d, a newer one had %d", epoch, seen)
	case epoch > seen:
		return a.saveState(func(st *State) { st.Epoch = epoch })
	}
	return nil
}

// saveState changes the agent's state file and the copy in memory.
func (a *agentLink) saveState(change func(*State)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := filepath.Join(a.dataDir, stateFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	change(&st)
	out, _ := json.MarshalIndent(st, "", "  ")
	if err := os.WriteFile(path+".tmp", append(out, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	a.state = st
	return nil
}

// setFollow remembers the link the controller sent.
func (a *agentLink) setFollow(msg *agentv1.FollowAddress) {
	if msg.GetUrl() == "" || msg.GetClusterId() == "" {
		return
	}
	err := a.saveState(func(st *State) {
		f := Follow{URL: msg.GetUrl(), ClusterID: msg.GetClusterId()}
		if st.Follow != nil && st.Follow.ClusterID == f.ClusterID {
			f.Epoch, f.IssuedAt = st.Follow.Epoch, st.Follow.IssuedAt
		}
		st.Follow = &f
	})
	if err != nil {
		a.log.Warn("save the link to the controller's address", "err", err)
	}
}

// follow reads the address file and moves to the addresses in it when it is
// newer than what is known. It reports whether the agent moved.
func (a *agentLink) follow(ctx context.Context) bool {
	a.mu.Lock()
	var f Follow
	if a.state.Follow != nil {
		f = *a.state.Follow
	}
	a.mu.Unlock()
	if f.URL == "" {
		return false
	}
	where, err := a.readAddress(ctx, f)
	if err != nil {
		a.log.Debug("read the controller's address", "err", err)
		return false
	}
	var eps []Endpoint
	direct := ""
	for _, g := range where.Gateways {
		if _, _, err := net.SplitHostPort(g.Address); err == nil {
			eps = append(eps, Endpoint{Address: g.Address, ServerName: g.ServerName})
			if g.ServerName == "" {
				direct = g.Address
			}
		}
	}
	if len(eps) == 0 {
		return false
	}
	err = a.saveState(func(st *State) {
		st.Gateways, st.Gateway = slices.Clone(eps), direct
		if where.Controller != "" {
			st.Controller = where.Controller
		}
		f.Epoch, f.IssuedAt = where.Epoch, where.IssuedAt
		st.Follow = &f
	})
	if err != nil {
		a.log.Warn("save the controller's new address", "err", err)
		return false
	}
	a.log.Info("the controller moved", "gateway", eps[0].Address, "controller", where.Controller)
	return true
}

func (a *agentLink) readAddress(ctx context.Context, f Follow) (ctladdr.Address, error) {
	var none ctladdr.Address
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return none, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return none, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return none, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, followLimit+1))
	if err != nil {
		return none, err
	}
	if len(b) > followLimit {
		return none, errors.New("the file is too large")
	}
	ca, err := os.ReadFile(filepath.Join(a.dataDir, caFile))
	if err != nil {
		return none, err
	}
	where, err := ctladdr.Open(b, ca)
	switch {
	case err != nil:
		return none, err
	case where.ClusterID != f.ClusterID:
		return none, errors.New("the file is another cluster's")
	case where.Epoch < f.Epoch || (where.Epoch == f.Epoch && !where.IssuedAt.After(f.IssuedAt)):
		return none, errors.New("the file is not newer")
	}
	return where, nil
}

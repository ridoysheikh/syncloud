package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/dbs"
	"github.com/ridoysheikh/syncloud/internal/dr"
	"github.com/ridoysheikh/syncloud/internal/gitserver"
	"github.com/ridoysheikh/syncloud/internal/move"
	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/recovery"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/system"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// What a planned move works through on the controller being left (Phase 29d).

// moveDatabases are the databases as the move of this server sees them.
type moveDatabases struct {
	m  *dbs.Manager
	st *store.Store
}

func (a moveDatabases) Position(ctx context.Context, id string) (string, error) {
	return a.m.Position(ctx, id)
}

func (a moveDatabases) node(ctx context.Context) (string, error) {
	n, err := a.st.NodeByName(ctx, leaderNode)
	if err != nil {
		return "", fmt.Errorf("find this server's node: %w", err)
	}
	return n.ID, nil
}

func (a moveDatabases) MoveList(ctx context.Context) ([]move.Database, error) {
	// Before this server has joined, no database can be on it (node is "").
	node, err := a.node(ctx)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	list, err := a.m.MoveList(ctx, node)
	if err != nil {
		return nil, err
	}
	var out []move.Database
	for _, d := range list {
		out = append(out, move.Database{ID: d.ID, Name: d.Name, Engine: d.Engine, EnvironmentID: d.EnvironmentID,
			Hosts: d.Hosts, Health: d.Health, Here: d.Here, CanSwitch: d.CanSwitch, Cache: d.Cache, BackedUp: d.BackedUp, Primary: d.Primary})
	}
	return out, nil
}

func (a moveDatabases) SwitchAway(ctx context.Context, id string) error {
	node, err := a.node(ctx)
	if err != nil {
		return err
	}
	return a.m.SwitchAway(ctx, id, node)
}

func (a moveDatabases) Freeze(ctx context.Context, id string) (move.Final, error) {
	d, err := a.st.DatabaseByID(ctx, id)
	if err != nil {
		return move.Final{}, err
	}
	p, err := a.m.Freeze(ctx, id)
	return move.Final{Kind: move.KindDatabase, ID: id, Name: d.Name, LSN: p.LSN, Snapshot: p.Snapshot}, err
}

func (a moveDatabases) StopMembers(ctx context.Context, id string) error {
	return a.m.StopMembers(ctx, id)
}

func (a moveDatabases) Release(ctx context.Context, id string) error { return a.m.Release(ctx, id) }

// moveUses: a service uses a database of its environment, or one its
// variables name.
func moveUses(d move.Database, s move.Service) bool {
	return dbs.UsedBy(dbs.RecoveryDatabase{EnvironmentID: d.EnvironmentID, Hosts: d.Hosts}, s.EnvironmentID, s.Env)
}

type moveApps struct {
	st *store.Store
	wl *workload.Manager
}

func (a moveApps) Services(ctx context.Context) ([]move.Service, error) {
	all, err := recoveryApps{st: a.st, wl: a.wl}.Services(ctx)
	if err != nil {
		return nil, err
	}
	var out []move.Service
	for _, s := range all {
		out = append(out, move.Service{ID: s.ID, Name: s.Name, EnvironmentID: s.EnvironmentID, Desired: s.Desired, Env: s.Env})
	}
	return out, nil
}

// Running counts the containers of a service that may still run: also those
// told to stop whose node has not said so.
func (a moveApps) Running(ctx context.Context, id string) (int, error) {
	tasks, err := a.st.ActiveTasks(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range tasks {
		if t.ServiceID == id {
			n++
		}
	}
	return n, nil
}

func (a moveApps) Enqueue(id string) { a.wl.Enqueue(id) }

// How long the frozen Git server may take to be there again.
const (
	gitRestartLimit = 5 * time.Minute
	gitRestartPoll  = 2 * time.Second
)

// moveGit copies the built-in Git server once nothing writes to it. Freezing
// makes its container anew, so the dump waits for the new one.
type moveGit struct {
	enabled func() bool
	// container is the Git server's container now, and its state.
	container func() (id, state string)
	answers   func(ctx context.Context) bool
	dump      func(ctx context.Context) (string, error)
	// apply gives the system tasks their current settings.
	apply       func()
	poll, limit time.Duration

	mu     sync.Mutex
	before string // the container before the settings changed
}

// newMoveGit works on the built-in Git server; sys is nil without the system
// tasks (and so without a Git server).
func newMoveGit(m *gitserver.Manager, sys *system.Manager, apply func()) *moveGit {
	return &moveGit{
		enabled: func() bool { return sys != nil && m.Status().Enabled },
		container: func() (string, string) {
			if sys == nil {
				return "", ""
			}
			t, _ := sys.Task(system.GitServerTaskID)
			return t.ContainerID, t.State
		},
		answers: m.Answering,
		dump: func(ctx context.Context) (string, error) {
			info, err := m.Dump(ctx)
			return info.Name, err
		},
		apply: func() {
			apply()
			m.Kick()
		},
		poll: gitRestartPoll, limit: gitRestartLimit,
	}
}

func (g *moveGit) Enabled() bool { return g.enabled() }

func (g *moveGit) Changed() {
	id, _ := g.container()
	g.mu.Lock()
	g.before = id
	g.mu.Unlock()
	g.apply()
}

func (g *moveGit) Dump(ctx context.Context) (string, error) {
	g.mu.Lock()
	before := g.before
	g.mu.Unlock()
	deadline := time.After(g.limit)
	for {
		if id, state := g.container(); id != "" && id != before && state == "running" && g.answers(ctx) {
			name, err := g.dump(ctx)
			if !errors.Is(err, gitserver.ErrDumping) {
				return name, err
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline:
			return "", errors.New("the Git server did not come back to be copied")
		case <-time.After(g.poll):
		}
	}
}

// moveSwitch is the old controller as the new one's recovery sees it.
type moveSwitch struct {
	gate    *recovery.Gate
	box     *secrets.Box
	dataDir string
}

func (m moveSwitch) client() (move.Client, error) {
	mv := m.gate.State().Move
	if mv == nil {
		return move.Client{}, errors.New("there is no move")
	}
	token, err := recovery.MoveToken(m.box, mv)
	if err != nil {
		return move.Client{}, err
	}
	return move.Client{URL: mv.From, Pin: mv.Pin, Token: token, Receiver: mv.Receiver, AllowHTTP: mv.AllowHTTP}, nil
}

func (m moveSwitch) Status(ctx context.Context) (string, error) {
	c, err := m.client()
	if err != nil {
		return "", err
	}
	s, err := c.Status(ctx)
	return s.Move.State, err
}

func (m moveSwitch) Commit(ctx context.Context) error {
	c, err := m.client()
	if err != nil {
		return err
	}
	return c.Commit(ctx)
}

func (m moveSwitch) TakeOver() error { return backup.WriteClaim(m.dataDir) }

func (m moveSwitch) Report(ctx context.Context, step, problem string) error {
	c, err := m.client()
	if err != nil {
		return err
	}
	return c.Report(ctx, step, problem)
}

// moveCluster is the controller as a whole.
type moveCluster struct {
	st         *store.Store
	nodes      func() []nodes.View
	volumes    func() map[string]map[string]bool
	databases  func(context.Context) ([]move.Database, error)
	protection func(context.Context) []dr.Item
	standby    func() (string, bool)
	recovering func() bool
	backups    *backup.Manager
	// retire drops the workers once the cluster is handed over.
	retire func()
}

func (c moveCluster) Facts(ctx context.Context) (move.Facts, error) {
	var f move.Facts
	if reason, held := c.standby(); held {
		f.Standby = reason
	}
	f.Recovering = c.recovering()
	controllers, err := c.st.ListControllers(ctx)
	if err != nil {
		return f, err
	}
	for _, n := range c.nodes() {
		if n.Name != leaderNode && slices.ContainsFunc(controllers, func(x store.Controller) bool { return x.NodeID == n.ID }) {
			f.Controllers = append(f.Controllers, n.Name)
		}
	}
	volumes := c.volumes()
	for _, n := range c.nodes() {
		switch {
		case !n.Connected || n.Status != store.NodeReady:
			f.Offline = append(f.Offline, n.Name)
		case n.Name != leaderNode:
			// An agent that can follow the controller also lists its volumes.
			if _, ok := volumes[n.ID]; !ok {
				f.Outdated = append(f.Outdated, n.Name)
			}
		}
	}
	for _, it := range c.protection(ctx) {
		if it.State == dr.StateAtRisk {
			f.AtRisk = append(f.AtRisk, it.Kind+" "+it.Name+": "+it.Reason)
		}
	}
	services, err := c.st.ListServices(ctx)
	if err != nil {
		return f, err
	}
	names := map[string]string{}
	for _, sv := range services {
		names[sv.ID] = sv.Project + "/" + sv.Environment + "/" + sv.Name
		_, err := c.st.ActiveDeployment(ctx, sv.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return f, err
		}
		f.Busy = append(f.Busy, "a deployment of "+names[sv.ID])
	}
	runs, err := c.st.ActiveRuns(ctx)
	if err != nil {
		return f, err
	}
	for _, r := range runs {
		what := "a job or build (" + r.ID + ")"
		if name := names[r.ServiceID]; name != "" {
			what = "a job or build of " + name
		}
		f.Busy = append(f.Busy, what)
	}
	if f.Databases, err = c.databases(ctx); err != nil {
		return f, err
	}
	return f, nil
}

func (c moveCluster) Backup(ctx context.Context) error {
	_, err := c.backups.RunNow(ctx)
	return err
}

func (c moveCluster) Retire(context.Context) { c.retire() }

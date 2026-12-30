package agent

// After a reboot without the controller (Phase 30a) containers must come back
// as they were: the other nodes' routes, DNS names and service addresses point
// at the address each task had, and Docker hands addresses out in start order.

import (
	"context"
	"log/slog"
	"time"

	"github.com/ridoysheikh/syncloud/internal/agent/docker"
	"github.com/ridoysheikh/syncloud/internal/agent/netcfg"
)

const (
	// addressGrace is how long the agent waits for the controller after it
	// starts before it restores containers by itself.
	addressGrace = 15 * time.Second
	labelService = "syncloud.service_id"
	labelJobRun  = "syncloud.job_run"
	labelMember  = "syncloud.db_member"
)

type containerAddr struct{ TaskID, ContainerID, IP string }

type addressMove struct{ TaskID, ContainerID, From, To string }

// planAddresses lists the containers whose address differs from the saved one.
// An address held by a container that is not moving is left to it.
func planAddresses(saved map[string]string, now []containerAddr) []addressMove {
	var moves []addressMove
	for _, c := range now {
		if to := saved[c.TaskID]; to != "" && to != c.IP {
			moves = append(moves, addressMove{c.TaskID, c.ContainerID, c.IP, to})
		}
	}
	// Dropping a move leaves its container on its address, which may block
	// another: repeat until nothing changes.
	for {
		moving := map[string]bool{}
		for _, m := range moves {
			moving[m.ContainerID] = true
		}
		held := map[string]bool{}
		for _, c := range now {
			if c.IP != "" && !moving[c.ContainerID] {
				held[c.IP] = true
			}
		}
		var ok []addressMove
		for _, m := range moves {
			if !held[m.To] {
				ok = append(ok, m)
			}
		}
		if len(ok) == len(moves) {
			return ok
		}
		moves = ok
	}
}

// restoreContainers gives this node's containers their saved addresses. With
// start it also starts the service containers that were running and are not:
// they have no restart policy, so after a reboot only the controller would.
func restoreContainers(ctx context.Context, d *docker.Client, saved map[string]string, start bool, log *slog.Logger) {
	list, err := d.List(ctx, LabelManaged+"=true")
	if err != nil {
		log.Warn("restore containers: list", "err", err)
		return
	}
	var now []containerAddr
	var stopped []string
	for _, c := range list {
		task := c.Labels[LabelTaskID]
		if task == "" || c.NetworkSettings == nil {
			continue
		}
		n, ok := c.NetworkSettings.Networks[netcfg.Network]
		if !ok {
			continue
		}
		if c.State != "running" {
			// One-off containers (jobs, database backups) are not restarted.
			if !start || saved[task] == "" || c.Labels[labelService] == "" || c.Labels[labelJobRun] != "" || c.Labels[labelMember] == "backup" {
				continue
			}
			stopped = append(stopped, c.ID)
			n.IPAddress = ""
		}
		now = append(now, containerAddr{task, c.ID, n.IPAddress})
	}

	// Disconnect all first, so two containers can swap addresses.
	moves := planAddresses(saved, now)
	aliases := map[string][]string{}
	for _, m := range moves {
		if info, err := d.Inspect(ctx, m.ContainerID); err == nil {
			aliases[m.ContainerID] = info.NetworkSettings.Networks[netcfg.Network].Aliases
		}
		if err := d.NetworkDisconnect(ctx, netcfg.Network, m.ContainerID); err != nil {
			log.Warn("restore address: disconnect", "task", m.TaskID, "err", err)
		}
	}
	for _, m := range moves {
		err := d.NetworkConnect(ctx, netcfg.Network, m.ContainerID, m.To, aliases[m.ContainerID])
		if err != nil {
			log.Warn("restore address", "task", m.TaskID, "address", m.To, "err", err)
			// Any address is better than no network.
			if err := d.NetworkConnect(ctx, netcfg.Network, m.ContainerID, "", aliases[m.ContainerID]); err != nil {
				log.Error("reconnect to the private network", "task", m.TaskID, "err", err)
			}
			continue
		}
		log.Info("restored address", "task", m.TaskID, "address", m.To)
	}
	for _, id := range stopped {
		if err := d.Start(ctx, id); err != nil {
			log.Warn("restart task container", "container", id, "err", err)
		}
	}
}

// keepAddresses restores containers when the controller is not there to do it:
// once after the agent starts, and again whenever a container starts.
func (a *agentLink) keepAddresses(ctx context.Context, d *docker.Client, started <-chan struct{}) {
	restore := func(start bool) {
		saved := a.net.SavedTaskIPs()
		if a.net.Connected() || len(saved) == 0 {
			return
		}
		restoreContainers(ctx, d, saved, start, a.log)
	}
	first := time.After(addressGrace)
	booted := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-first:
			// The containers need the private network back first.
			if a.net.Ready() != nil {
				first = time.After(2 * time.Second)
				continue
			}
			booted = true
			restore(true)
		case <-started:
			if booted {
				restore(false)
			}
		}
	}
}

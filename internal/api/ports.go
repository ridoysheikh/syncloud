package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/ports"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/workload"
)

// The port table (Phase 26): every public port on every load balancer.

// portRow is one claim with its owner's name.
type portRow struct {
	store.PortClaim
	Owner   string `json:"owner"`             // project/env/service, or the database's name
	Project string `json:"project,omitempty"` // the owner's project ("" for standalone databases)
}

func (s *Server) requirePorts(w http.ResponseWriter) bool {
	if s.ports == nil {
		writeError(w, http.StatusNotFound, CodeNotFound, "the port table is not enabled")
		return false
	}
	return true
}

// ownerName names a port's holder.
func (s *Server) ownerName(r *http.Request, kind, id string) (name, project string) {
	switch kind {
	case store.PortOwnerService:
		if sv, err := s.store.ServiceByID(r.Context(), id); err == nil {
			return sv.Project + "/" + sv.Environment + "/" + sv.Name, sv.Project
		}
	case store.PortOwnerDatabase:
		if d, err := s.store.DatabaseByID(r.Context(), id); err == nil {
			return d.Name, d.Project
		}
	}
	return id, ""
}

// handleListPublicPorts is the whole port table, the reserved ports and the
// ports a resync could not claim.
func (s *Server) handleListPublicPorts(w http.ResponseWriter, r *http.Request) {
	if !s.requirePorts(w) {
		return
	}
	claims, err := s.ports.Table(r.Context())
	if err != nil {
		s.internalError(w, "list public ports", err)
		return
	}
	names := map[string][2]string{}
	row := func(c store.PortClaim) portRow {
		k := c.OwnerKind + "/" + c.OwnerID
		n, ok := names[k]
		if !ok {
			a, b := s.ownerName(r, c.OwnerKind, c.OwnerID)
			n = [2]string{a, b}
			names[k] = n
		}
		return portRow{PortClaim: c, Owner: n[0], Project: n[1]}
	}
	items := make([]portRow, 0, len(claims))
	for _, c := range claims {
		items = append(items, row(c))
	}
	conflicts := []portRow{}
	for _, c := range s.ports.Conflicts() {
		conflicts = append(conflicts, row(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "reserved": s.ports.ReservedList(), "conflicts": conflicts})
}

// handleCheckProjectPublicPort says whether a port can be a public port of
// a service of the project, on every node of the project's load balancer.
// ?service= (a service of the project, in ?environment=) leaves that
// service's own ports out. ?on=server asks about the servers' own IPs
// instead, where a task opens the port itself (up to ?end= for a range). Holders outside the project are not named.
func (s *Server) handleCheckProjectPublicPort(w http.ResponseWriter, r *http.Request) {
	p, ok := s.project(w, r)
	if !ok || !s.requirePorts(w) {
		return
	}
	q := r.URL.Query()
	protocol := strings.ToLower(q.Get("protocol"))
	if protocol == "" {
		protocol = "tcp"
	}
	if protocol != "tcp" && protocol != "udp" {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "protocol: tcp or udp")
		return
	}
	port, err := strconv.Atoi(q.Get("port"))
	if err != nil || port < 1 || port > 65535 {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "port: a number from 1 to 65535")
		return
	}
	owner := ports.Owner{Kind: store.PortOwnerService, Project: p.Name}
	if name := q.Get("service"); name != "" {
		e, err := s.store.EnvironmentByName(r.Context(), p.ID, q.Get("environment"))
		if err == nil {
			if sv, err := s.store.ServiceByName(r.Context(), e.ID, name); err == nil {
				owner.ID = sv.ID
			} else if !errors.Is(err, store.ErrNotFound) {
				s.internalError(w, "get service", err)
				return
			}
		}
	}
	if q.Get("on") == "server" {
		s.checkServerPort(w, r, p.Name, owner.ID, protocol, port)
		return
	}
	states, err := s.ports.Check(r.Context(), owner, protocol, port, false)
	if err != nil {
		s.internalError(w, "check public port", err)
		return
	}
	state, reason := "free", ""
	for i, st := range states {
		if st.State == "taken" {
			name, project := s.ownerName(r, st.OwnerKind, st.OwnerID)
			if project != p.Name {
				name = "another project"
			} else if j := strings.Index(name, "/"); j >= 0 {
				name = name[j+1:] // env/service
			}
			states[i].Reason, states[i].OwnerID = name, ""
		}
		if state == "free" && st.State != "free" {
			state, reason = st.State, states[i].Reason
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"protocol": protocol, "port": port, "state": state, "reason": reason, "nodes": states})
}

// checkServerPort says whether a port can be opened on a server's own IP:
// not used by the platform, and on which servers something else already has
// it. The scheduler puts tasks on a server where it is free, so it is only
// taken when no server is.
func (s *Server) checkServerPort(w http.ResponseWriter, r *http.Request, project, own, protocol string, port int) {
	end := port
	if v := r.URL.Query().Get("end"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < port || n > 65535 {
			writeError(w, http.StatusBadRequest, CodeBadRequest, "end: a number from port to 65535")
			return
		}
		end = n
	}
	answer := func(state, reason string, nodes []ports.State) {
		writeJSON(w, http.StatusOK, map[string]any{"protocol": protocol, "port": port, "state": state, "reason": reason, "nodes": nodes})
	}
	if n, use := workload.HostReserved(protocol, port, end); use != "" {
		answer("reserved", fmt.Sprintf("%s %d is used by %s on every server", protocol, n, use), []ports.State{})
		return
	}
	busy := map[string]string{} // node name -> who has it
	claims, err := s.store.ListPortClaims(r.Context())
	if err != nil {
		s.internalError(w, "list public ports", err)
		return
	}
	for _, c := range claims {
		if c.Protocol == protocol && c.Port >= port && c.Port <= end && c.OwnerID != own {
			busy[c.Node] = "a load balancer port"
		}
	}
	if s.workloads != nil {
		for id, opened := range s.workloads.NodePorts(r.Context()) {
			n, ok := s.nodes.Get(id)
			if !ok {
				continue
			}
			for _, o := range opened {
				if o.ServiceID == own || !workload.PortsOverlap([]workload.Port{o.Port}, []workload.Port{{Protocol: protocol, Container: port, End: end}}) {
					continue
				}
				who := "another project's service"
				if rest, mine := strings.CutPrefix(o.Service, project+"/"); mine {
					who = rest
				}
				busy[n.Name] = who
			}
		}
	}
	states := []ports.State{}
	var where []string
	free := false
	for _, n := range s.nodes.List() {
		who := busy[n.Name]
		if who == "" && s.hostFW != nil {
			held := s.hostFW.Holders(n.Name)
			for i := port; i <= end && who == ""; i++ {
				who = held[protocol+"/"+strconv.Itoa(i)]
			}
		}
		if who == "" {
			free = free || n.Schedulable && !n.Draining
			states = append(states, ports.State{Node: n.Name, State: "free"})
			continue
		}
		states = append(states, ports.State{Node: n.Name, State: "taken", Reason: who})
		where = append(where, n.Name+" ("+who+")")
	}
	switch {
	case len(where) == 0:
		answer("free", "", states)
	case free:
		answer("free", "in use on "+strings.Join(where, ", ")+"; tasks go to another server", states)
	default:
		answer("taken", "in use on "+strings.Join(where, ", "), states)
	}
}

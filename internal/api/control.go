package api

// Standby controllers (Phase 30d): which servers may take over when the
// leading one dies, and how ready they are.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/nodes"
	"github.com/ridoysheikh/syncloud/internal/replica"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

// Control is the leading controller's side of its standbys.
type Control interface {
	// Progress is what each connected standby holds, by node name.
	Progress() map[string]replica.Progress
	// HandOver makes a standby the leader.
	HandOver(ctx context.Context, node string) error
	// Changed is called after the list of controllers changed.
	Changed()
	// History is the standby that has a copy of the metrics and logs, and
	// since when ("" while none does).
	History() (node string, since time.Time)
}

type noControl struct{}

func (noControl) Progress() map[string]replica.Progress  { return nil }
func (noControl) HandOver(context.Context, string) error { return errors.New("not available") }
func (noControl) Changed()                               {}
func (noControl) History() (string, time.Time)           { return "", time.Time{} }

const roleLeader = "leader"

type controllerView struct {
	Node      string `json:"node"`
	Role      string `json:"role"` // leader | standby | witness
	Connected bool   `json:"connected"`
	Zone      string `json:"zone"`
	// Copy and BehindBytes are a standby's database copy.
	Copy        bool  `json:"copy"`
	BehindBytes int64 `json:"behindBytes"`
	// HistorySince: from when this standby has the metrics and logs.
	HistorySince *time.Time `json:"historySince,omitempty"`
}

type controllersView struct {
	Controllers []controllerView `json:"controllers"`
	// Automatic: losing the leader is handled without anyone.
	Automatic bool `json:"automatic"`
	// Missing is what still has to be done for that.
	Missing []string `json:"missing"`
	Notes   []string `json:"notes"`
}

// voters lists the controllers: the leader, then the others by name.
func (s *Server) voters(ctx context.Context) ([]controllerView, error) {
	rows, err := s.store.ListControllers(ctx)
	if err != nil {
		return nil, err
	}
	var all []nodes.View
	if s.nodes != nil {
		all = s.nodes.List()
	}
	progress := s.control.Progress()
	copiedTo, since := s.control.History()
	view := func(n nodes.View, role string) controllerView {
		v := controllerView{Node: n.Name, Role: role, Connected: n.Connected}
		if n.Region != "" || n.Zone != "" {
			v.Zone = strings.Trim(n.Region+"/"+n.Zone, "/")
		}
		if p, ok := progress[n.Name]; ok && role == store.ControllerStandby {
			v.Copy, v.BehindBytes = p.Copy, p.Behind
		}
		if n.Name == copiedTo && role == store.ControllerStandby {
			at := since.UTC()
			v.HistorySince = &at
		}
		return v
	}
	leader := controllerView{Node: s.leaderNode, Role: roleLeader, Connected: true}
	var others []controllerView
	for _, n := range all {
		if n.Name == s.leaderNode {
			leader = view(n, roleLeader)
			leader.Connected = true
			continue
		}
		if i := slices.IndexFunc(rows, func(c store.Controller) bool { return c.NodeID == n.ID }); i >= 0 {
			others = append(others, view(n, rows[i].Role))
		}
	}
	slices.SortFunc(others, func(a, b controllerView) int { return strings.Compare(a.Node, b.Node) })
	return append([]controllerView{leader}, others...), nil
}

// live reports whether a controller can vote now.
func (v controllerView) live() bool {
	switch v.Role {
	case roleLeader:
		return true
	case store.ControllerStandby:
		return v.Copy
	}
	return v.Connected
}

func controllerState(voters []controllerView, imagesOnDisk bool) controllersView {
	out := controllersView{Controllers: voters, Missing: []string{}, Notes: []string{}}
	live, standbys := 0, 0
	zones := map[string]bool{}
	for _, v := range voters {
		zones[v.Zone] = true
		if v.live() {
			live++
		}
		switch {
		case v.Role == store.ControllerStandby && !v.Copy:
			out.Missing = append(out.Missing, v.Node+" has no copy yet: run the standby command on it, or check that it is running")
		case v.Role == store.ControllerStandby:
			standbys++
		case v.Role == store.ControllerWitness && !v.Connected:
			out.Missing = append(out.Missing, v.Node+" is not connected: it cannot vote")
		}
	}
	switch {
	case !slices.ContainsFunc(voters, func(v controllerView) bool { return v.Role == store.ControllerStandby }):
		out.Missing = append(out.Missing, "Add a standby controller: without one, losing this server stops all control until it is restored.")
	case len(voters) < 3:
		out.Missing = append(out.Missing, "Add a witness or a second standby: with two, nothing can tell a dead leader from a broken link, so you take over by hand.")
	}
	if len(voters) > 1 && len(zones) == 1 && !zones[""] {
		out.Notes = append(out.Notes, "All controllers are in one zone ("+voters[0].Zone+"): one power cut there takes them all.")
	}
	if imagesOnDisk && slices.ContainsFunc(voters, func(v controllerView) bool { return v.Role == store.ControllerStandby }) {
		out.Notes = append(out.Notes, "Images are on the leader's disk, so only the leader runs a registry: while it is down, no server can pull. Move the registry's storage to S3 to run one on every control server.")
	}
	out.Automatic = len(voters) >= 3 && standbys > 0 && live*2 > len(voters)
	return out
}

func (s *Server) handleListControllers(w http.ResponseWriter, r *http.Request) {
	voters, err := s.voters(r.Context())
	if err != nil {
		s.internalError(w, "list controllers", err)
		return
	}
	writeJSON(w, http.StatusOK, controllerState(voters, s.regStorage != nil && s.regStorage.S3() == nil))
}

func (s *Server) handleAddController(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node string `json:"node"`
		Role string `json:"role"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role == "" {
		req.Role = store.ControllerStandby
	}
	if req.Role != store.ControllerStandby && req.Role != store.ControllerWitness {
		writeError(w, http.StatusBadRequest, CodeBadRequest, "role is standby or witness")
		return
	}
	ctx := r.Context()
	var node nodes.View
	if s.nodes != nil {
		for _, n := range s.nodes.List() {
			if n.Name == req.Node || n.ID == req.Node {
				node = n
			}
		}
	}
	switch {
	case node.ID == "":
		writeError(w, http.StatusNotFound, CodeNotFound, "no such server: "+req.Node)
		return
	case node.Name == s.leaderNode:
		writeError(w, http.StatusConflict, CodeConflict, node.Name+" is the leading controller already")
		return
	case !node.Connected:
		writeError(w, http.StatusConflict, CodeConflict, node.Name+" is not connected")
		return
	}
	if _, err := s.store.NodeNetwork(ctx, node.ID); err != nil {
		writeError(w, http.StatusConflict, CodeConflict, node.Name+" is not on the private network yet: controllers talk over it")
		return
	}
	voters, err := s.voters(ctx)
	if err != nil {
		s.internalError(w, "list controllers", err)
		return
	}
	// The voters as they would be: without a majority of them running,
	// this controller would stop leading at once.
	voters = slices.DeleteFunc(voters, func(v controllerView) bool { return v.Node == node.Name })
	added := controllerView{Node: node.Name, Role: req.Role, Connected: true}
	voters = append(voters, added)
	live := 0
	var down []string
	for _, v := range voters {
		if v.live() {
			live++
		} else if v.Node != node.Name {
			down = append(down, v.Node)
		}
	}
	if len(voters) >= 3 && live*2 <= len(voters) {
		writeError(w, http.StatusConflict, CodeConflict, fmt.Sprintf("this would leave the leader without a majority: get %s running first", strings.Join(down, " and ")))
		return
	}
	if err := s.store.SetController(ctx, node.ID, req.Role, time.Now()); err != nil {
		s.internalError(w, "add controller", err)
		return
	}
	p, _ := principal(ctx)
	s.audit(r, p.User.ID, "controller:AddController", "srn:syncloud:controller/"+node.Name, map[string]any{"role": req.Role})
	warnings, command := []string{}, ""
	if req.Role == store.ControllerStandby {
		warnings = append(warnings, node.Name+" will hold every secret of this cluster: the master key, the certificate authority and the database.")
		if s.domains != nil && strings.HasSuffix(s.domains.Base(), ".sslip.io") {
			warnings = append(warnings, "The dashboard's address ("+s.domains.Base()+") points at this server's IP and will not move in a takeover: set your own domain under Settings → Domains.")
		}
		command = "curl -fsSL " + installScript + " | sudo bash -s -- --standby"
		if releaseVersion.MatchString(version.Version) {
			command += " --version " + version.Version
		}
	}
	s.control.Changed()
	writeJSON(w, http.StatusCreated, map[string]any{"node": node.Name, "role": req.Role, "warnings": warnings, "command": command})
}

// controller finds one of the other controllers by name; it answers the
// request when there is none.
func (s *Server) controller(w http.ResponseWriter, r *http.Request) (controllerView, bool) {
	voters, err := s.voters(r.Context())
	if err != nil {
		s.internalError(w, "list controllers", err)
		return controllerView{}, false
	}
	name := r.PathValue("node")
	for _, v := range voters {
		if v.Node == name {
			if v.Role == roleLeader {
				writeError(w, http.StatusConflict, CodeConflict, name+" leads: hand over to another controller first")
				return v, false
			}
			return v, true
		}
	}
	writeError(w, http.StatusNotFound, CodeNotFound, name+" is not a controller")
	return controllerView{}, false
}

func (s *Server) handleRemoveController(w http.ResponseWriter, r *http.Request) {
	v, ok := s.controller(w, r)
	if !ok {
		return
	}
	if v.live() {
		voters, err := s.voters(r.Context())
		if err != nil {
			s.internalError(w, "list controllers", err)
			return
		}
		// The voters that would stay: without a majority of them running,
		// this controller would stop leading, or not lead again.
		voters = slices.DeleteFunc(voters, func(x controllerView) bool { return x.Node == v.Node })
		live := 0
		var down []string
		for _, x := range voters {
			if x.live() {
				live++
			} else {
				down = append(down, x.Node)
			}
		}
		if len(voters) >= 3 && live*2 <= len(voters) {
			writeError(w, http.StatusConflict, CodeConflict, fmt.Sprintf("this would leave the leader without a majority: remove %s first, or get them running", strings.Join(down, " and ")))
			return
		}
	}
	n, err := s.store.NodeByName(r.Context(), v.Node)
	if err == nil {
		err = s.store.RemoveController(r.Context(), n.ID)
	}
	if err != nil {
		s.internalError(w, "remove controller", err)
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "controller:RemoveController", "srn:syncloud:controller/"+v.Node, nil)
	s.control.Changed()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleHandOverController(w http.ResponseWriter, r *http.Request) {
	v, ok := s.controller(w, r)
	if !ok {
		return
	}
	if v.Role != store.ControllerStandby || !v.Copy {
		writeError(w, http.StatusConflict, CodeConflict, v.Node+" cannot lead: it is not a standby with a copy of the database")
		return
	}
	p, _ := principal(r.Context())
	s.audit(r, p.User.ID, "controller:HandOverController", "srn:syncloud:controller/"+v.Node, nil)
	if err := s.control.HandOver(r.Context(), v.Node); err != nil {
		writeError(w, http.StatusConflict, CodeConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"node": v.Node})
}

package api

import (
	"net/http"
	"sort"

	"github.com/ridoysheikh/syncloud/internal/metrics"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// resourceUsage is what one service or database is using right now.
type resourceUsage struct {
	Kind        string  `json:"kind"` // service | database
	ID          string  `json:"id"`
	Project     string  `json:"project"`
	Environment string  `json:"environment"`
	Name        string  `json:"name"`
	Tasks       int     `json:"tasks"` // running
	Desired     int     `json:"desired"`
	CPU         float64 `json:"cpu"` // cores
	MemoryBytes uint64  `json:"memoryBytes"`
	RPS         float64 `json:"rps"`
	Errors5xx   float64 `json:"errors5xx"` // per second
	P95Ms       float64 `json:"p95Ms"`
	BytesOut    float64 `json:"bytesOut"` // per second
	// What its containers transfer, per second.
	NetIn     float64 `json:"netInBytesPerSec"`
	NetOut    float64 `json:"netOutBytesPerSec"`
	DiskRead  float64 `json:"diskReadBytesPerSec"`
	DiskWrite float64 `json:"diskWriteBytesPerSec"`
	// Databases: connections open now and queries (operations) per second.
	Connections int64   `json:"connections"`
	Queries     float64 `json:"queriesPerSec"`
}

// handleProjectUsage lists current usage per service and database, which
// the dashboard totals by project.
func (s *Server) handleProjectUsage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	items := []*resourceUsage{}
	byID := map[string]*resourceUsage{}
	add := func(u *resourceUsage) {
		items = append(items, u)
		byID[u.ID] = u
	}
	services, err := s.store.ListServices(ctx)
	if err != nil {
		s.internalError(w, "list services", err)
		return
	}
	for _, sv := range services {
		if s.can(r, "service:GetService", serviceSRN(sv.Project, sv.Environment, sv.Name)) {
			add(&resourceUsage{Kind: "service", ID: sv.ID, Project: sv.Project, Environment: sv.Environment, Name: sv.Name, Desired: sv.DesiredCount})
		}
	}
	tasks, err := s.store.ActiveTasks(ctx)
	if err != nil {
		s.internalError(w, "list tasks", err)
		return
	}
	for _, t := range tasks {
		if u := byID[t.ServiceID]; u != nil && t.State == store.TaskRunning {
			u.Tasks++
		}
	}
	dbs, err := s.store.ListDatabases(ctx)
	if err != nil {
		s.internalError(w, "list databases", err)
		return
	}
	for _, d := range dbs {
		if !s.can(r, "database:GetDatabase", databaseSRN(d.Project, d.Environment, d.Name)) {
			continue
		}
		u := &resourceUsage{Kind: "database", ID: d.ID, Project: d.Project, Environment: d.Environment, Name: d.Name}
		if s.databases != nil {
			v := s.databases.View(ctx, d).Usage
			u.Connections, u.Queries = v.Clients, v.OpsPerSec
		}
		members, err := s.store.DatabaseMembers(ctx, d.ID)
		if err != nil {
			s.internalError(w, "list database members", err)
			return
		}
		for _, m := range members {
			u.Desired++
			if m.State == store.TaskRunning {
				u.Tasks++
			}
		}
		add(u)
	}
	for _, m := range s.metrics.LatestAll() {
		if u := byID[m.GetServiceId()]; u != nil {
			u.CPU += m.GetCpuPercent() / 100
			u.MemoryBytes += m.GetMemoryBytes()
			r := s.metrics.Rates(m.GetTaskId())
			u.NetIn, u.NetOut = u.NetIn+r.NetIn, u.NetOut+r.NetOut
			u.DiskRead, u.DiskWrite = u.DiskRead+r.DiskRead, u.DiskWrite+r.DiskWrite
		}
	}
	traffic := false
	if s.metrics != nil {
		// Requests need the metrics database; the rest does not.
		if rows, err := s.metrics.TrafficSummary(ctx, metrics.TrafficScope{}, summaryWindow); err == nil {
			traffic = true
			for _, rt := range rows {
				if u := byID[rt.ServiceID]; u != nil {
					u.RPS += rt.RPS
					u.Errors5xx += rt.Errors5xx
					u.BytesOut += rt.BytesOut
					u.P95Ms = max(u.P95Ms, rt.P95Ms)
				}
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].MemoryBytes > items[j].MemoryBytes })
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "traffic": traffic})
}

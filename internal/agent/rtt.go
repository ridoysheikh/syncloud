package agent

import (
	"cmp"
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"time"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/geodns"
)

// Measured times (Phase 30e): a load balancer reads the round-trip times of
// its visitors' connections from the kernel and reports medians per area.

const (
	rttEvery     = 10 * time.Second
	rttReportOn  = 30 // every 30th reading: five minutes
	rttPort      = 443
	rttMaxConns  = 20_000 // connections remembered in a window
	rttMaxAreas  = 2_000  // areas in one report, the busiest first
	rttMaxMillis = 10_000
)

type rttConn struct {
	remote netip.AddrPort
	ms     uint32
}

// rttWindow holds the connections seen since the last report, each with its
// latest time.
type rttWindow struct{ conns map[netip.AddrPort]uint32 }

func newRTTWindow() *rttWindow { return &rttWindow{conns: map[netip.AddrPort]uint32{}} }

func (w *rttWindow) add(conns []rttConn) {
	for _, c := range conns {
		a := c.remote.Addr().Unmap()
		if !a.IsGlobalUnicast() || a.IsPrivate() {
			continue
		}
		key := netip.AddrPortFrom(a, c.remote.Port())
		if _, seen := w.conns[key]; !seen && len(w.conns) >= rttMaxConns {
			continue
		}
		w.conns[key] = c.ms
	}
}

// take is the medians per area, and empties the window.
func (w *rttWindow) take() []*agentv1.RttArea {
	areas := map[netip.Prefix][]uint32{}
	for c, ms := range w.conns {
		a := geodns.Area(c.Addr())
		areas[a] = append(areas[a], ms)
	}
	clear(w.conns)
	out := make([]*agentv1.RttArea, 0, len(areas))
	for a, times := range areas {
		slices.Sort(times)
		out = append(out, &agentv1.RttArea{Area: a.String(), MedianMs: times[len(times)/2], Count: uint32(len(times))})
	}
	slices.SortFunc(out, func(a, b *agentv1.RttArea) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Area, b.Area))
	})
	out = out[:min(len(out), rttMaxAreas)]
	slices.SortFunc(out, func(a, b *agentv1.RttArea) int { return cmp.Compare(a.Area, b.Area) })
	return out
}

// reportRTT reads the connections every few seconds and reports every five
// minutes, until ctx ends. A server with no visitors sends nothing.
func reportRTT(ctx context.Context, log *slog.Logger, report func(*agentv1.ConnectRequest)) {
	w := newRTTWindow()
	t := time.NewTicker(rttEvery)
	defer t.Stop()
	for i := 1; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		conns, err := socketRTTs(rttPort)
		if err != nil {
			log.Debug("connection times are not read on this server", "err", err)
			return
		}
		w.add(conns)
		if i%rttReportOn != 0 {
			continue
		}
		if areas := w.take(); len(areas) > 0 {
			report(&agentv1.ConnectRequest{Msg: &agentv1.ConnectRequest_RttReport{RttReport: &agentv1.RttReport{Areas: areas}}})
		}
	}
}

package dns

// DNS follows health (Phase 30c): a followed name holds the addresses of its
// load balancer that are healthy. Only records SynCloud made are removed.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/backup"
	"github.com/ridoysheikh/syncloud/internal/lbhealth"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const (
	// followTTL is short, so a dead address is forgotten quickly.
	followTTL = 60
	// followSettle is waited after a start: until the balancers have been
	// tested a few times, writing would put dead addresses back.
	followSettle = 30 * time.Second
	followRetry  = 30 * time.Second
	followCheck  = 10 * time.Minute // records changed elsewhere are put back
)

type follower struct {
	run sync.Mutex // one reconcile at a time

	mu     sync.Mutex
	down   map[string]bool
	status map[string]followStatus // by name
	kick   chan struct{}
}

type followStatus struct {
	addresses, out, byHand []string
	err                    string
	at                     time.Time
}

// FollowedView is a followed name as shown.
type FollowedView struct {
	Zone      string     `json:"zone"`
	Name      string     `json:"name"`
	Project   string     `json:"project,omitempty"`
	Proxied   *bool      `json:"proxied,omitempty"`
	Addresses []string   `json:"addresses"` // what the name holds
	Out       []string   `json:"out"`       // left out: they do not answer
	ByHand    []string   `json:"byHand"`    // in records SynCloud did not make and will not remove
	Error     string     `json:"error,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// FollowProblem is a followed name that could not be written.
type FollowProblem struct{ Zone, Name, Error string }

// Follow keeps a name equal to the healthy addresses of a load balancer.
func (s *Service) Follow(ctx context.Context, zone string, in PointInput) error {
	z, name, err := s.followName(ctx, zone, in.Name)
	if err != nil {
		return err
	}
	if z.ProviderID == "" {
		return invalid("%s cannot switch by itself: connect a DNS provider for it", z.Name)
	}
	_, p, err := s.zoneProvider(ctx, z.Name)
	if err != nil {
		return err
	}
	have, err := p.Records(ctx, z.ProviderZoneID)
	if err != nil {
		return err
	}
	in.Proxied = s.proxy(ctx, z, in.Proxied)
	managed := s.managedSet(ctx, z)
	for _, r := range have {
		if normType(r.Type) == "CNAME" && Fqdn(r.Name) == name && !managed[r.ID] {
			return &ConflictError{Msg: "a CNAME you did not make through SynCloud answers " + name + ": remove it first", Record: &r}
		}
	}
	err = s.st.PutFollowedName(ctx, store.FollowedName{Zone: z.Name, Name: name, Project: in.Project, Proxied: in.Proxied, CreatedAt: s.now().UTC()})
	if err != nil {
		return err
	}
	// A provider that fails now is retried; the name shows the error.
	s.follow.run.Lock()
	defer s.follow.run.Unlock()
	_ = s.syncName(ctx, store.FollowedName{Zone: z.Name, Name: name, Project: in.Project, Proxied: in.Proxied})
	return nil
}

// Unfollow stops following a name; its records stay as they are.
func (s *Service) Unfollow(ctx context.Context, zone, name string) error {
	z, name, err := s.followName(ctx, zone, name)
	if err != nil {
		return err
	}
	s.follow.run.Lock()
	defer s.follow.run.Unlock()
	if err := s.st.DeleteFollowedName(ctx, z.Name, name); errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	s.follow.mu.Lock()
	delete(s.follow.status, name)
	s.follow.mu.Unlock()
	return nil
}

func (s *Service) followName(ctx context.Context, zone, name string) (store.Zone, string, error) {
	z, err := s.st.Zone(ctx, Fqdn(zone))
	if errors.Is(err, store.ErrNotFound) {
		return store.Zone{}, "", ErrNotFound
	}
	if err != nil {
		return store.Zone{}, "", err
	}
	r := Record{Type: "A", Name: name, Content: "0.0.0.0"}
	if err := validateRecord(z.Name, &r); err != nil {
		return store.Zone{}, "", err
	}
	return z, r.Name, nil
}

// Following lists the followed names of a zone, or of all ("").
func (s *Service) Following(ctx context.Context, zone string) ([]FollowedView, error) {
	if zone != "" {
		zone = Fqdn(zone)
	}
	list, err := s.st.ListFollowedNames(ctx, zone)
	if err != nil {
		return nil, err
	}
	s.follow.mu.Lock()
	defer s.follow.mu.Unlock()
	out := make([]FollowedView, 0, len(list))
	for _, f := range list {
		st := s.follow.status[f.Name]
		v := FollowedView{Zone: f.Zone, Name: f.Name, Project: f.Project, Proxied: f.Proxied, Error: st.err,
			Addresses: append([]string{}, st.addresses...), Out: append([]string{}, st.out...), ByHand: append([]string{}, st.byHand...)}
		if !st.at.IsZero() {
			v.CheckedAt = &st.at
		}
		out = append(out, v)
	}
	return out, nil
}

// FollowProblems are the followed names that could not be written.
func (s *Service) FollowProblems() []FollowProblem {
	list, err := s.st.ListFollowedNames(context.Background(), "")
	if err != nil {
		return nil
	}
	s.follow.mu.Lock()
	defer s.follow.mu.Unlock()
	var out []FollowProblem
	for _, f := range list {
		if st := s.follow.status[f.Name]; st.err != "" {
			out = append(out, FollowProblem{Zone: f.Zone, Name: f.Name, Error: st.err})
		}
	}
	return out
}

// SetHealth takes the newest decisions about the balancers; RunFollow applies
// them. It never waits for a provider.
func (s *Service) SetHealth(states []lbhealth.State) {
	down := map[string]bool{}
	for _, st := range states {
		if !st.Healthy {
			down[st.IP.String()] = true
		}
	}
	s.follow.mu.Lock()
	s.follow.down = down
	s.follow.mu.Unlock()
	select {
	case s.follow.kick <- struct{}{}:
	default:
	}
}

// SyncHealth applies the decisions to every followed name now.
func (s *Service) SyncHealth(ctx context.Context, states []lbhealth.State) error {
	s.SetHealth(states)
	return s.Retry(ctx)
}

// Retry reconciles every followed name with the newest decisions. One that
// fails does not stop the others.
func (s *Service) Retry(ctx context.Context) error {
	if backup.StandbyError(s.Standby) != nil || s.Hold != nil && s.Hold() {
		return nil
	}
	s.follow.run.Lock()
	defer s.follow.run.Unlock()
	list, err := s.st.ListFollowedNames(ctx, "")
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range list {
		if err := s.syncName(ctx, f); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.Name, err))
		}
	}
	return errors.Join(errs...)
}

// RunFollow applies health decisions as they arrive, retries what failed and
// now and then checks the zones, until ctx ends.
func (s *Service) RunFollow(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(followSettle):
	}
	retry, check := time.NewTicker(followRetry), time.NewTicker(followCheck)
	defer retry.Stop()
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.follow.kick:
		case <-check.C:
		case <-retry.C:
			if len(s.FollowProblems()) == 0 {
				continue
			}
		}
		if err := s.Retry(ctx); err != nil {
			s.log.Warn("dns follow", "error", err)
		}
	}
}

// syncName reconciles one followed name and records how it went. The caller
// holds follow.run.
func (s *Service) syncName(ctx context.Context, f store.FollowedName) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := s.reconcileName(ctx, f)
	st.at = s.now().UTC()
	if err != nil {
		st.err = err.Error()
	}
	s.follow.mu.Lock()
	defer s.follow.mu.Unlock()
	if s.follow.status == nil {
		s.follow.status = map[string]followStatus{}
	}
	s.follow.status[f.Name] = st
	return err
}

func (s *Service) reconcileName(ctx context.Context, f store.FollowedName) (followStatus, error) {
	var st followStatus
	z, err := s.st.Zone(ctx, f.Zone)
	if err != nil {
		return st, err
	}
	if z.ProviderID == "" {
		return st, fmt.Errorf("%s cannot switch by itself: its DNS provider is not connected any more", z.Name)
	}
	var all []string
	if s.Balancers != nil {
		all = s.Balancers(ctx, f.Project)
	}
	if len(all) == 0 {
		return st, errors.New("no load balancer address is known")
	}
	s.follow.mu.Lock()
	down := s.follow.down
	s.follow.mu.Unlock()

	ttl := followTTL
	if f.Proxied != nil && *f.Proxied {
		ttl = 1 // the provider's own, behind its proxy
	}
	var wants []Want
	for _, a := range all {
		ip := net.ParseIP(strings.TrimSpace(a))
		if ip == nil {
			continue
		}
		if down[ip.String()] {
			st.out = append(st.out, ip.String())
			continue
		}
		typ := "A"
		if ip.To4() == nil {
			typ = "AAAA"
		}
		st.addresses = append(st.addresses, ip.String())
		wants = append(wants, Want{Type: typ, Name: f.Name, Content: ip.String(), TTL: ttl, Proxied: f.Proxied, Exclusive: true,
			Owner: Owner{Kind: "follow", ID: f.Name}})
	}
	// Never leave the name empty: with no healthy address its records stay.
	if len(wants) == 0 {
		return st, nil
	}
	_, p, err := s.zoneProvider(ctx, z.Name)
	if err != nil {
		return st, err
	}
	have, err := p.Records(ctx, z.ProviderZoneID)
	if err != nil {
		return st, err
	}
	managed := s.managedSet(ctx, z)
	pl := followPlan(have, wants, managed, f.Name)
	for _, r := range have {
		t := normType(r.Type)
		if Fqdn(r.Name) != f.Name || managed[r.ID] || (t != "A" && t != "AAAA") {
			continue
		}
		if ip := net.ParseIP(r.Content); ip != nil && !slices.Contains(st.addresses, ip.String()) {
			st.byHand = append(st.byHand, ip.String())
		}
	}
	_, err = Apply(ctx, p, z.ProviderZoneID, pl, false, &tracker{s: s, ctx: ctx, zone: z})
	return st, err
}

// followPlan is Plan for a followed name: record types no healthy address
// needs are cleared too, records made by hand are left exactly as they are,
// and new records are written before old ones go.
func followPlan(have []Record, wants []Want, managed map[string]bool, name string) PlanResult {
	pl := Plan(have, wants, managed)
	seen := map[string]bool{}
	var steps []Step
	for _, st := range pl.Steps {
		seen[st.Record.ID] = st.Record.ID != ""
		if st.Action == ActionUpdate && !managed[st.Record.ID] {
			continue
		}
		steps = append(steps, st)
	}
	for _, r := range have {
		t := normType(r.Type)
		if Fqdn(r.Name) == name && (t == "A" || t == "AAAA") && managed[r.ID] && !seen[r.ID] {
			steps = append(steps, Step{Action: ActionDelete, Reason: ReasonStale, Record: r, Detail: "no longer healthy"})
		}
	}
	// A CNAME must go before an address can be written; otherwise the name
	// is filled before anything is removed from it.
	if !slices.ContainsFunc(steps, func(s Step) bool { return s.Action == ActionDelete && normType(s.Record.Type) == "CNAME" }) {
		sort.SliceStable(steps, func(i, j int) bool { return steps[i].Action != ActionDelete && steps[j].Action == ActionDelete })
	}
	return PlanResult{Steps: steps}
}

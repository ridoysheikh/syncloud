package dns

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// Repoint moves the address records the platform made from one address to
// another, as when the controller was recovered on a new server (Phase 29c).
// Records anyone else made are left alone. manual says what a person has to
// change at DNS hosts without a connected provider.
func (s *Service) Repoint(ctx context.Context, from, to string) (changed, manual []string, err error) {
	zones, err := s.st.ListZones(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, z := range zones {
		if z.ProviderID == "" {
			domain := strings.TrimSuffix(z.Name, ".")
			manual = append(manual, fmt.Sprintf("at the DNS host of %s: change the records that point at %s to %s, and any _acme-challenge CNAME that names the old address", domain, from, to))
			continue
		}
		ours, err := s.st.ListManagedRecords(ctx, z.ProviderID, z.Name)
		if err != nil {
			return changed, manual, err
		}
		if !slices.ContainsFunc(ours, func(r store.ManagedRecord) bool { return r.Content == from && (r.Type == "A" || r.Type == "AAAA") }) {
			continue
		}
		p, err := s.provider(ctx, z.ProviderID)
		if err != nil {
			return changed, manual, fmt.Errorf("%s: %w", z.Name, err)
		}
		have, err := p.Records(ctx, z.ProviderZoneID)
		if err != nil {
			return changed, manual, fmt.Errorf("%s: %w", z.Name, err)
		}
		for _, m := range ours {
			if m.Content != from || (m.Type != "A" && m.Type != "AAAA") {
				continue
			}
			i := slices.IndexFunc(have, func(r Record) bool { return r.ID == m.RecordID })
			if i >= 0 && have[i].Content == from {
				next := have[i]
				next.Content = to
				if _, err := p.Update(ctx, z.ProviderZoneID, m.RecordID, next); err != nil {
					return changed, manual, fmt.Errorf("%s: %w", m.Name, err)
				}
				changed = append(changed, m.Type+" "+strings.TrimSuffix(m.Name, "."))
			}
			// One changed or removed by hand since keeps its note as it was.
			if i < 0 || (have[i].Content != from && have[i].Content != to) {
				continue
			}
			m.Content = to
			if err := s.st.PutManagedRecord(ctx, m); err != nil {
				return changed, manual, err
			}
		}
	}
	return changed, manual, nil
}

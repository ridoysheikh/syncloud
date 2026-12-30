package store

// Floating IPs (Phase 30c): addresses that are moved between the servers of a
// load balancer.

import (
	"context"
	"time"
)

// FloatingIP is one linked address.
type FloatingIP struct {
	ID, ProviderID, AddressID string
	IP                        string
	Project                   string // "" = the default load balancers
	Configure                 bool   // the holder sets it on its interface
	Holder                    string // node ID
	MovedAt, CreatedAt        time.Time
}

func (s *Store) ListFloatingIPs(ctx context.Context) ([]FloatingIP, error) {
	rows, err := s.R.QueryContext(ctx,
		`SELECT id, provider_id, address_id, ip, project, configure, holder, moved_at, created_at FROM floating_ips ORDER BY ip`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FloatingIP
	for rows.Next() {
		var f FloatingIP
		var moved, created int64
		if err := rows.Scan(&f.ID, &f.ProviderID, &f.AddressID, &f.IP, &f.Project, &f.Configure, &f.Holder, &moved, &created); err != nil {
			return nil, err
		}
		if moved > 0 {
			f.MovedAt = time.Unix(moved, 0).UTC()
		}
		f.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}

// PutFloatingIP links an address; ErrNameTaken when it is linked already.
func (s *Store) PutFloatingIP(ctx context.Context, f FloatingIP) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO floating_ips (id, provider_id, address_id, ip, project, configure, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, f.ID, f.ProviderID, f.AddressID, f.IP, f.Project, boolInt(f.Configure), f.CreatedAt.Unix())
	if isUnique(err) {
		return ErrNameTaken
	}
	return err
}

// SetFloatingHolder records who holds an address. A zero moved keeps the time
// of the last move.
func (s *Store) SetFloatingHolder(ctx context.Context, id, node string, moved time.Time) error {
	var at int64
	if !moved.IsZero() {
		at = moved.Unix()
	}
	_, err := s.W.ExecContext(ctx,
		`UPDATE floating_ips SET holder = ?, moved_at = CASE WHEN ? > 0 THEN ? ELSE moved_at END WHERE id = ? AND (holder != ? OR ? > 0)`,
		node, at, at, id, node, at)
	return err
}

// DeleteFloatingIP unlinks an address. It stays where the provider has it.
func (s *Store) DeleteFloatingIP(ctx context.Context, id string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM floating_ips WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CloudBalancer is a provider's load balancer linked to ours. IPs and
// Sources are space separated.
type CloudBalancer struct {
	ID, ProviderID, BalancerID string
	Project                    string
	Name, IPs, Sources         string
	ProxyProtocol, Forwards    bool
	Note                       string
	CreatedAt                  time.Time
}

func (s *Store) ListCloudBalancers(ctx context.Context) ([]CloudBalancer, error) {
	rows, err := s.R.QueryContext(ctx, `SELECT id, provider_id, balancer_id, project, name, ips, sources, proxy_protocol, forwards, note, created_at
		FROM cloud_balancers ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudBalancer
	for rows.Next() {
		var b CloudBalancer
		var at int64
		if err := rows.Scan(&b.ID, &b.ProviderID, &b.BalancerID, &b.Project, &b.Name, &b.IPs, &b.Sources, &b.ProxyProtocol, &b.Forwards, &b.Note, &at); err != nil {
			return nil, err
		}
		b.CreatedAt = time.Unix(at, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// PutCloudBalancer links a balancer; ErrNameTaken when it is linked already.
func (s *Store) PutCloudBalancer(ctx context.Context, b CloudBalancer) error {
	_, err := s.W.ExecContext(ctx, `INSERT INTO cloud_balancers (id, provider_id, balancer_id, project, name, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		b.ID, b.ProviderID, b.BalancerID, b.Project, b.Name, b.CreatedAt.Unix())
	if isUnique(err) {
		return ErrNameTaken
	}
	return err
}

// SetCloudBalancerSeen records what the provider says about a balancer.
func (s *Store) SetCloudBalancerSeen(ctx context.Context, b CloudBalancer) error {
	_, err := s.W.ExecContext(ctx, `UPDATE cloud_balancers SET name = ?, ips = ?, sources = ?, proxy_protocol = ?, forwards = ?, note = ? WHERE id = ?`,
		b.Name, b.IPs, b.Sources, boolInt(b.ProxyProtocol), boolInt(b.Forwards), b.Note, b.ID)
	return err
}

// DeleteCloudBalancer unlinks a balancer. Its targets stay as they are.
func (s *Store) DeleteCloudBalancer(ctx context.Context, id string) error {
	res, err := s.W.ExecContext(ctx, `DELETE FROM cloud_balancers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

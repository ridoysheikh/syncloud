package dns

import "context"

// standbyProvider reads a provider's records and changes none: this
// controller does not own the cluster (Phase 29c).
type standbyProvider struct {
	Provider
	err error
}

func (p standbyProvider) Create(context.Context, string, Record) (Record, error) {
	return Record{}, p.err
}

func (p standbyProvider) Update(context.Context, string, string, Record) (Record, error) {
	return Record{}, p.err
}

func (p standbyProvider) Delete(context.Context, string, string) error { return p.err }

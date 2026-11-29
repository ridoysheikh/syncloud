package nodepool

import (
	"context"

	"github.com/ridoysheikh/syncloud/internal/cloud"
)

// standbyCloud lists servers and creates or removes none: this controller
// does not own the cluster (Phase 29c).
type standbyCloud struct {
	cloud.Provider
	err error
}

func (p standbyCloud) CreateServer(context.Context, cloud.ServerSpec) (cloud.Server, error) {
	return cloud.Server{}, p.err
}

func (p standbyCloud) DeleteServer(context.Context, string) error { return p.err }

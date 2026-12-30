package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/ridoysheikh/syncloud/internal/registry"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
)

// PullTokens answers registry token requests from st, a standby's copy of
// the database, while no leader answers (Phase 30g). It grants pulls only:
// a standby changes nothing.
func PullTokens(st *store.Store, box *secrets.Box, issuer *registry.Issuer, log *slog.Logger) http.Handler {
	s := &Server{store: st, secrets: box, registry: issuer, log: log, now: time.Now, pullOnly: true,
		registryLimiter: newAttemptLimiter(100, 5*time.Minute)}
	return http.HandlerFunc(s.handleRegistryToken)
}

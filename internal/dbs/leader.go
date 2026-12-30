package dbs

// What agents need to find a database's primary while the controller is away
// (Phase 30a): the members to ask, and for Valkey a user that can only run
// ROLE and PING.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"

	agentv1 "github.com/ridoysheikh/syncloud/internal/gen/syncloud/agent/v1"
	"github.com/ridoysheikh/syncloud/internal/store"
)

const leaderUser = "syncloud-role"

// leaderPassword is derived from the administrator's password, so there is no
// new secret to store. Every node receives it; the admin password stays here.
func leaderPassword(sec Secrets) string {
	h := hmac.New(sha256.New, []byte(sec.AdminPassword))
	h.Write([]byte("leader-check"))
	return hex.EncodeToString(h.Sum(nil))[:40]
}

// leaderCheck is nil when there is nothing to choose between.
func (m *Manager) leaderCheck(d store.Database, members []store.DatabaseMember) *agentv1.LeaderCheck {
	port := Port
	if d.Engine == EnginePostgres {
		port = patroniPort
	}
	c := &agentv1.LeaderCheck{Kind: "valkey"}
	for _, mb := range members {
		if mb.Kind == KindData && mb.IP != "" {
			c.Members = append(c.Members, addr(mb.IP, port))
		}
	}
	if len(c.Members) < 2 {
		return nil
	}
	slices.Sort(c.Members) // an unchanged directory must compare equal
	if d.Engine == EnginePostgres {
		c.Kind = "patroni"
		return c
	}
	sec, err := m.secrets(d)
	if err != nil {
		return nil
	}
	c.Username, c.Password = leaderUser, leaderPassword(sec)
	return c
}

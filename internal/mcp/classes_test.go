package mcp_test

import (
	"strings"
	"testing"

	"github.com/ridoysheikh/syncloud/internal/api"
	"github.com/ridoysheikh/syncloud/internal/mcp"
)

func TestEveryOperationIsClassed(t *testing.T) {
	ops := mcp.NewCatalog(api.OpenAPISpec).All()
	if len(ops) < 400 {
		t.Fatalf("only %d operations read from the spec", len(ops))
	}
	known := map[string]bool{}
	for _, o := range ops {
		known[o.ID] = true
		if mcp.ClassOf(o.ID) == mcp.Unclassed {
			t.Errorf("%s has no class: add it to classes.go", o.ID)
		}
		if o.Method == "DELETE" && (mcp.ClassOf(o.ID) == mcp.Read || mcp.ClassOf(o.ID) == mcp.Change) {
			t.Errorf("%s deletes: it must always ask (confirm), or be refused", o.ID)
		}
	}
	for _, id := range mcp.ClassedOperations() {
		if !known[id] {
			t.Errorf("classes.go names %s, which the spec does not have", id)
		}
	}
}

func TestSecretsAreRefused(t *testing.T) {
	for _, id := range []string{
		"getDatabaseCredentials", "getDatabaseKey", "scanDatabaseKeys", "runPgQuery", "runDatabaseCommand", "getGitServerCredentials",
		"getRegistryToken", "exportCertificate", "downloadBackup", "downloadS3Object", "exportAuditEvents", "execTask", "nodeShell",
		"startShell", "createToken", "createAccessKey", "createUser", "updateUser", "approveDevice", "assumeRole", "createPgRole",
		"alterPgRole", "disableMFA", "putIAMSettings", "approveMcpRequest", "approveMcpAuthorization", "revokeMcpConnection",
	} {
		if c := mcp.ClassOf(id); c != mcp.Reveal && c != mcp.Self {
			t.Errorf("%s is %s: agents must not reach it", id, c)
		}
	}
}

// Not every change that destroys or opens something is a DELETE.
func TestDestructiveChangesAlwaysAsk(t *testing.T) {
	for _, op := range strings.Fields(`setDatabaseKey expireDatabaseKey changePgExtension changePgPrivileges alterPgDatabase
		cleanNodeDocker setFirewallSSH createDeployWebhook upgradeAgents`) {
		if mcp.ClassOf(op) != mcp.Confirm {
			t.Errorf("%s: %q, want confirm", op, mcp.ClassOf(op))
		}
	}
}

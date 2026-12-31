# AI agents (MCP)

SynCloud has a built-in [MCP](https://modelcontextprotocol.io) server, so an AI agent can look into your cluster and ask to change it.

- **Reading** is always allowed. It never shows variable values, credentials or data.
- **Changing** needs your approval in the browser, at the time of the change.

## Connect an agent

```sh
claude mcp add --transport http syncloud https://syncloud.example.com/mcp
```

Any MCP client that supports remote (HTTP) servers with OAuth works. The address is shown under **API & CLI → Connected agents**.

The first use opens SynCloud in your browser. After signing in you choose:

- everything you can use, or only some projects;
- whether the agent may read logs.

There is no token to copy. The agent acts as you: it can never do more than your policies allow.

Some clients, Claude Code among them, describe themselves with a document on their own website. The controller fetches it when you connect, so it needs outbound HTTPS.

## What an agent can read

Status, health, incidents, services, deployments, tasks, events, metrics, traffic, logs, and the inventory of databases, domains, certificates and jobs.

It never gets variable values (only their names), database credentials or rows, tokens and keys, private keys, backup or object downloads, or a shell.

**Logs can contain secrets your applications print.** Obvious patterns are masked, which cannot catch everything. Switch logs off when connecting if that matters.

## Approving changes

When an agent wants to change something, nothing happens yet. It gets a link, which you open (some clients open it for you). The page shows exactly what will be sent, with **Approve** and **Deny**. A request left alone expires after 15 minutes.

You can let the same agent, from the same address, make further changes without asking for 5 or 10 minutes. **Connected agents** shows such a window and can end it.

Some changes are **always asked**, window or not: anything that deletes or overwrites data, changes to who can access what, moving or upgrading the controller or agents, running a one-off command, and other changes that are hard to undo.

A change that creates a secret shows it to you on the approval page, not to the agent.

**Never possible through an agent,** even with approval: approving requests, your password and MFA, creating users, tokens or access keys, `synctl login` approval, assuming roles, and managing agent connections.

## Ending access

- **Connected agents → Disconnect** stops an agent at once.
- Changing your password, disabling the account or `syncloud-controller user reset-password` / `reset-mfa` disconnects all of them.
- A connection unused for 30 days ends by itself.

## In policies and the audit log

Calls made for an agent carry `syn:CredentialType` = `mcp`, so a policy can deny what agents do even when you are allowed to:

```json
{
  "Version": "2026-01",
  "Statement": [
    {
      "Effect": "Deny",
      "Action": "*",
      "Resource": "srn:syncloud:project/shop/env/production/*",
      "Condition": { "StringEquals": { "syn:CredentialType": "mcp" } }
    }
  ]
}
```

Audit entries for them show `via: mcp`, the client and the approval.

## What this does not protect

The limits hold for an agent that reaches SynCloud **through MCP**. An agent with a shell where `synctl` is signed in, or with SSH to a node, is not held by them. An agent that controls your signed-in browser can press **Approve** itself.

# Monitoring and alerts

Metrics (VictoriaMetrics) and logs (VictoriaLogs) are collected for every task, service and node. There's nothing to install.

## Where to look

| To see… | Dashboard | CLI |
| --- | --- | --- |
| the whole cluster | **Overview** | `synctl status` |
| a service's CPU, memory, network, disk | service → **Metrics** | `synctl metrics web -p shop` |
| requests, errors and latency per route | service → **Traffic**, **Network → Traffic** | `synctl traffic`, `synctl requests` |
| logs of every task, merged | service → **Logs**, **Logs** | `synctl logs -f web -p shop` |
| a node's usage history | **Compute → Nodes → (node)** | `synctl nodes metrics w1 --range 6h` |
| health and uptime | **Health** | `synctl health services` |
| any metric (PromQL) | **Monitoring → Metrics** | `synctl metrics query '…'` |

Charts cover 15 minutes to 7 days. Logs can be searched (`--grep`), followed live, and paged back in time.

```sh
synctl logs -A --since 15m --grep timeout          # every service
synctl metrics query 'sum by (service) (rate(traefik_service_requests_total[5m]))' --range 6h
```

The metrics explorer can read every project's series, so it needs `metrics:ExploreMetrics`. Per-service charts are visible to project members.

## What uses how much

- **Databases** lists each database's memory, CPU, open connections, queries per second, network traffic and data size. A database's **Overview** and **Metrics** tabs show the same, with history.
- A project's page shows the environment's CPU, memory, requests, network, disk, database connections and queries. **Overview** and **Projects** compare projects, and `synctl usage live` prints it.

For PostgreSQL, connections and queries are the clients' own: SynCloud's connections and statements aren't counted. Network traffic is all members together, replication and backups included.

## Health and incidents

A service is **healthy** when all its tasks run and pass their health checks. The controller also probes each task over the private network and routes around unreachable ones. When a service turns degraded or down, an **incident** opens under **Health → Incidents**, and closes when the service recovers.

## Alerts

### Built-in System alerts

A new install starts with a set of **System** rules that email the root user, through the **Admins** channel:

| Rule | Fires when |
| --- | --- |
| Node offline | a node stops reporting, or its private network fails, for 2 minutes (the message says how many tasks moved to other nodes) |
| Node CPU / memory overload | above 90 % for 10 / 5 minutes |
| Node disk almost full | above 85 % |
| Database failover | a managed Valkey or PostgreSQL database gets a new primary |
| Database down or degraded | for 2 minutes |
| System component down | Traefik, the registry, metrics, logs or the Git server stop for 2 minutes |
| Backups failing | a backup fails, or none succeeds for 26 hours |
| Certificate expiring | within 14 days, or its renewal fails |
| Controller disk almost full | above 85 % |
| Service down or degraded | for 2 minutes |
| Availability at risk | a new [weak point](#readiness-weak-points-before-they-fail) that would cause an outage lasts 10 minutes (no reminders) |

They can be edited, turned off or deleted. **Restore defaults** on the Rules tab (or `synctl alerts rules restore-defaults`) brings back missing ones. While an alert stays active, a reminder goes out every 12 hours.

**Nothing is emailed until email is set up.** Do that next.

### 1. Set up email

**Settings → Email**: the SMTP server alert emails go through. Your mail provider, Amazon SES, Postmark, Mailgun or SendGrid all work.

```sh
SYNCLOUD_SMTP_PASSWORD=… synctl settings smtp set --host smtp.example.com --username alerts \
    --from alerts@example.com
synctl settings smtp test you@example.com
```

Security is **STARTTLS** (port 587, the default), **TLS** (465) or **none** (25, not recommended). Emails carry your workspace's logo and name ([branding](#workspace-branding)).

### 2. Add more notification channels

Alerts can also go to webhooks, Slack, Discord or Telegram. An email channel needs only recipients. Add a channel under **Monitoring → Alerts → Channels**, or:

```sh
synctl alerts channels add ops --type slack --url https://hooks.slack.com/services/…
synctl alerts channels add oncall --type telegram --bot-token 123:ABC --chat-id -100200300
synctl alerts channels add team --type email --to dev@example.com,ops@example.com
synctl alerts channels test ops
```

An email channel can still use its own SMTP server (`--smtp-host`, `--from`); channels created before 0.2.0 keep theirs.

### 3. Create a rule

Choose what to watch:

| Type | Fires when |
| --- | --- |
| **Service metric** | error rate, latency, request rate, CPU or memory crosses a threshold |
| **Log pattern** | too many lines contain a text, or have a level |
| **Service health** | a service turns degraded or down |
| **Failed deployment**, **build** or **job** | it fails or is rolled back |
| **Node down** | a node stops reporting, or its private network fails, for a minute |
| **PromQL** | any query crosses a threshold |
| **Node overload** | a node's CPU, memory or disk is above a percentage |
| **Database failover** / **health** | a managed database gets a new primary / is degraded or down |
| **System component** | a platform component stops |
| **Backups** | a backup fails, or none succeeds for N hours |
| **Certificates** | a certificate expires within N days, or can't be renewed |
| **Controller disk** | the controller's data disk is above a percentage |

```sh
echo '{"name":"web 5xx","type":"metric","metric":"error_rate","op":">","threshold":5,
       "project":"shop","service":"web","forSeconds":120,"channels":["ops"]}' | synctl alerts rules apply -f -
synctl alerts active
```

Rules are checked every 30 seconds. They notify when they fire, again every **Remind every** hours while they stay active (0 = never), and when they resolve. Failovers notify once each.

A failed deployment, build or job run opens an alert. More failures meanwhile don't notify again.

| Alert | Resolves when |
|---|---|
| Deployment | a later deployment succeeds, or the version it rolled out is fully serving and has been for a minute (for example, once something the app depends on is back) |
| Build | a later build of the service succeeds |
| Job | a later run of the job succeeds |

All three also resolve 24 hours after the last failure, and when the service or job is deleted. A deployment alert resolves when the service is stopped, and a build alert when the service no longer builds from git. A deployment stopped by a failed pre-deploy job doesn't count as recovered just because the old version still serves: the new one never shipped.

A log rule with `<` watches only a service that exists and isn't stopped. A certificate alert clears when nothing uses the domain any more.

History is under **Alerts → History** (`synctl alerts events`), with each channel's delivery result.

## When the whole platform dies

Alerts come from the controller, so a dead cluster sends none. Let something outside it notice the silence.

**Settings → Watchdog → Heartbeat** takes an address that the controller calls every minute while it is healthy: its database takes writes, services are being reconciled and no restore is under way. A standby calls only once it leads.

1. At a free ping service (Healthchecks.io, Cronitor, Uptime Kuma and others), create a check that expects a call every **1 minute** and waits **5 minutes** before it alerts. The wait covers upgrades and take-overs.
2. Paste its address into the card and save.
3. Press **Send test**.

The address is a secret, because knowing it is enough to fake a call: SynCloud stores it encrypted and shows only its host.

```sh
SYNCLOUD_HEARTBEAT_URL=https://ping.example.com/your-check synctl settings heartbeat set
synctl settings heartbeat test
synctl settings heartbeat get
```

### The watchdog program

SynCloud has its own watcher too. It must run **outside** the cluster, on any other server, a home machine or a Raspberry Pi with systemd.

1. **Settings → Watchdog → Watchdog program**: check the address to watch (your cluster's `/api/v1/system/health`), pick a channel and type its settings.
2. Run the command the card shows on the other machine. It installs `syncloud-watchdog`, sends a test message and starts it.

It asks every 30 seconds and tells you after 3 minutes without a good answer, and again when the address is back. When neither the addresses nor any public DNS resolver answer, its own internet is down and it says nothing.

One watchdog can watch several clusters and any other web address, so two SynCloud clusters can each have one on a server of the other.

When no address answers, the watchdog first checks that it is online itself: an outside DNS server (1.1.1.1, 8.8.8.8 or 9.9.9.9 on UDP 53) or the server of one of its channels must answer. If neither does, it says nothing and writes a warning to its log. It also checks this when it starts and in `--test`.

The watchdog runs as its own user, `syncloud-watchdog`. The configuration is `/etc/syncloud-watchdog.json`, readable by root and that user only. To change it, edit the file and run `sudo systemctl restart syncloud-watchdog`. To remove the watchdog, run the installer with `--uninstall`.

```json
{
  "targets": [{ "name": "production", "url": "https://cloud.example.com/api/v1/system/health" }],
  "channels": [{ "type": "telegram", "botToken": "…", "chatId": "…" }],
  "after": "3m"
}
```

Channel types are `webhook`, `slack`, `discord`, `telegram` and `email`, with the fields of [alert channels](#2-add-more-notification-channels). An email channel needs its own `smtpHost` and `from`, because the platform's mail server is part of what may be down.

## Readiness: weak points before they fail

**Monitoring → Readiness** (`synctl readiness`) lists what would fail badly, worst first, with what to do about each.

| Finding | Severity |
|---|---|
| A service with one task, or all its tasks on one server or in one zone | outage |
| A database without a replica, or with every member in one zone | outage |
| One load balancer server in front of public services | outage |
| A domain that cannot move to another load balancer by itself | outage |
| No standby controller, or no third vote | outage |
| Data with no usable backup | outage |
| Too little free memory to take over the tasks of the fullest server | degraded |
| Two servers; a project without a home region in a cluster with several; a dashboard on an `sslip.io` name; no heartbeat or watchdog | advice |

A cluster of one server gets one line instead of the list, plus any data that is not backed up. You see the findings about what you may read.

A domain counts as able to move when it follows the load balancers (**Domains → Point**), is under your global DNS subdomain or an alias of a name that is, or points only at a floating IP or a provider's load balancer. A watchdog counts when it has asked within the last 10 minutes. A name that does not resolve is left out.

### Alerts and accepted risks

The System rule **Availability at risk** tells you when a new finding that would cause an outage has lasted 10 minutes, and when it is fixed. What is already weak when the rule first runs arrives as one summary message.

**Accept this risk** on a finding (`synctl readiness accept KEY`, with the key from `synctl readiness`) keeps it listed as accepted and stops its alerts, until it is one of a worse severity or you choose **Stop accepting** (`synctl readiness unaccept KEY`). An acceptance also ends an hour after its finding has gone: should the same weakness come back, you are told again. Accepting takes more than seeing: administrators can accept any finding, a project owner the findings of their project.

## Workspace branding

**Settings → General**: the workspace name (header, sign-in page, alert emails), the browser tab title, and a square logo. A PNG, JPEG or WebP up to 512 KB works; the browser icon is made from it. Setup asks for them too, and every one is optional: the defaults are SynCloud's name and logo.

```sh
synctl settings branding set --name "Acme Cloud" --title "Acme Console" --logo acme.png
synctl settings branding set --remove-logo
```

# Changelog

All notable changes are listed here. Versions follow [semantic versioning](https://semver.org): from 1.0, breaking changes come only in a new major version. Releases before 1.0 could break things in a minor version, and each entry says how to upgrade.

## [Unreleased]

## [1.6.2] - 2026-12-31

### Upgrading

- Upgrade the controller **and the agents**.
- **Valkey databases with AOF restart once,** one member at a time.

### Changed

- **Authenticator entries carry your workspace name,** not “SynCloud”, and you can give your own title when setting up MFA. Entries you already added keep their old name until you set MFA up again.

### Fixed

- **A reboot no longer leaves a server without its private network.** When the controller started before the agent, the challenge server could take the address the agent's DNS needs; the server then took no tasks, and every service on it stayed down. It now keeps off Docker's and SynCloud's interfaces.
- **A DNS failure on a server no longer stops its firewall and tasks.** The error is reported and retried.
- **A Valkey database starts again after a crash or power cut** left a half-written end on its append-only file. Up to 1 MiB is cut, and the cut bytes are kept in the volume.
- **The node alert fires for a server whose private network is failing,** and a service that cannot be placed says why.

## [1.6.1] - 2026-12-31

### Added

- **A storage URL may have a path,** such as `https://<project>.supabase.co/storage/v1/s3`, for S3 connections and for backup storage.

## [1.6.0] - 2026-12-31

### Upgrading

- **Everyone without MFA is asked to set it up** at their next page load, and can do nothing else first. To make it optional again: **IAM → My security → Account settings**. Access keys, tokens and service accounts keep working.
- **The `ReadOnly` policy no longer reads database passwords or git server credentials.** Grant `database:GetDatabaseCredentials` separately to whoever needs it.
- A script that creates the first account and then uses its session must send `"requireMfa": false` with the setup request.

### Added

- **AI agents over MCP.** Connect Claude Code or another MCP client to `https://<your domain>/mcp` and allow it in the browser. It can read status, metrics and logs, never variable values, credentials or data; every change is approved by you, as with `npm publish`. See [AI agents](docs/guides/agents.md).
- **Account recovery on the controller host:** `syncloud-controller user list|unlock|reset-mfa|reset-password`.
- A QR code when setting up MFA.
- `ExceptAction` in policy statements, which takes actions out of `Action` without denying what other policies allow.

### Security

- **Five wrong passwords or codes lock an account for 15 minutes,** whatever address they come from. The limit per address stays.
- **An authenticator code works once.**
- **Listing all jobs and checking reachability follow your policies.** Both answered about every project to anyone allowed the action on one.
- **Requiring MFA now covers tokens, access keys, `synctl login` approval and Cloud Shell.** A person who had not set it up could use these to get round it.

### Changed

- **The dashboard offers what it already knows instead of asking you to type it.** Allowed addresses are picked from the address book, and fields such as host names, DNS records, emails, IAM resources, environment names and buckets suggest values. A new value can still be typed.
- **Richer form controls.** Suggestion fields look and search like selects, number fields have − / + buttons, units and one-click values, filter boxes have a clear button, and S3, email and certificate authority forms can be filled in by choosing the provider.

### Fixed

- **Commit statuses are named `syncloud/<project>/<environment>/<service>` again.** Every release so far sent them as `github.com/ridoysheikh/syncloud/…`. If a branch protection rule requires the long name, change it to the short one.
- **Alerts no longer outlive what they are about.** A certificate alert for a domain nothing uses any more clears, a “fewer than N log lines” rule ignores stopped and deleted services, a failed deployment's alert resolves when the service is stopped, and a failed build's when the service no longer builds from git.
- **Failed deploy, build and job alerts clear after 24 hours without a new failure.** They used to stay until a later success. Expect one “resolved” message for each older one right after upgrading.

## [1.5.0] - 2026-12-30

### Upgrading

- Upgrade the controller **and the agents**: everything below about a node working on its own needs the new agent. Older agents keep working as before.
- **Each edge's Traefik restarts once** after its agent is upgraded, one server at a time. No service or database container is recreated.
- A cluster without standby controllers, regions or new DNS settings keeps behaving as before.

### Added

- **Standby controllers.** Another server keeps a live copy of the controller and leads when it dies; with a third voter (a second standby, or a witness that holds no secrets) this happens by itself, unless its copy is more than 5 minutes old. Add them under **Settings → Controllers** or with `synctl controllers`, then run `install.sh --standby` on a standby. With only two controllers, `syncloud-controller take-over` does it by hand. See [Controller failover](docs/operations/controller-ha.md).
- **A change is reported as done once a standby has it.** The wait is at most 2 seconds; a standby that falls behind stops being waited for, and the new alert **The standby is behind** fires.
- **Standbys upgrade before the leader,** which hands over to one of them when there are three voters.
- **With the controller away, a load balancer stops using copies it cannot connect to.** Its saved routes list every copy of a service, in every region; a copy on a dead server no longer takes a share of the requests. Calls between services do the same.
- **A dead load balancer stops receiving visitors.** Nodes elsewhere test every load balancer, and a name set to **follow the load balancers** drops the address that stops answering (TTL 60 s) and takes it back when it answers again.
- **Floating IPs move to a healthy load balancer** at Hetzner, DigitalOcean, AWS, Contabo (not yet tried with a real account) and through a webhook. Link an address under **Compute → Node pools**.
- **Hetzner and DigitalOcean load balancers can be linked:** their targets stay equal to your healthy load balancer servers.
- **More DNS providers:** Amazon Route 53, DigitalOcean, Hetzner and a signed webhook for any other, next to Cloudflare.
- **Global DNS.** Hand SynCloud one subdomain (**Domains → Global DNS**, `synctl global-dns`) and your load balancer servers answer for it: each visitor goes to the nearest region by location and measured round trips, and away from a load balancer that stops answering, without the controller. Certificate challenge names move under the subdomain; older ones keep working. See [Global DNS](docs/guides/global-dns.md).
- **Regions and zones.** Label servers by hand, per node pool, from the provider's metadata, or from suggestions based on measured round trips. Projects have a home region, services spread over its zones, and a service can run in several regions. A service running outside its region says whether it will be moved back or is waiting for room. Service addresses and edge load balancers use the nearest healthy tasks first. Existing projects have no home region, so nothing moves on upgrade.
- **Databases across regions.** A PostgreSQL or Valkey database has a home region and can keep a copy in others. A new database gets its first primary at home. A copy far away takes over when the home region has none left (on by default, a switch per database). See [PostgreSQL](docs/guides/postgres.md) and [Valkey](docs/guides/valkey.md).
- **Replace one member of a database** (**Move** on its members, or `synctl db replace-member`), and, if you set it, restore a database on another server once all of its own have been gone for a chosen time.
- **A registry on every control server** when its images are in S3, so that images can be pulled while the leader is down. A standby then gives out pull tokens itself.
- **Heartbeat.** The controller calls an address of your choice every minute while it is healthy, so that a ping service tells you when the whole platform is gone (**Settings → Watchdog**, `synctl settings heartbeat`).
- **A watchdog program** for a machine outside the cluster: it asks your clusters and any web address, and tells you by Telegram, Slack, Discord, email or webhook after 3 minutes of silence. The card under **Settings → Watchdog** writes its install command.
- **Readiness** (**Monitoring → Readiness**, `synctl readiness`): a list of weak points, such as a service with one task, a database without a replica, one load balancer, a domain that cannot switch, or no standby controller, each with its fix. A new alert rule, **Availability at risk**, fires when a new one that would cause an outage lasts 10 minutes, and **Accept this risk** (`synctl readiness accept KEY`) keeps one quiet until you stop accepting it, it gets worse, or it has been gone for an hour.
- **A standby keeps a copy of the metrics and logs,** so they are still there after it takes over. It starts empty when added, and costs that much extra traffic between the two servers. **Settings → Controllers** shows which standby has them and since when.

### Changed

- **At most about 5 minutes of data is lost** when the only copy goes: Valkey snapshots every 5 minutes (more often where it is cheap), Git repositories are dumped a few minutes after a push, and the controller backs up its changes every 4 minutes. This adds requests to your S3 storage.

- **Agents notice a lost connection sooner** (within about 17 seconds instead of 40).
- **A move to a new server is refused while there are standbys or witnesses,** and a restored cluster starts without any.
- **Most servers going silent together no longer moves everything.** With more than half of the nodes silent at once, their tasks and database members are kept while the controller checks whether it is the one cut off; one alert replaces the per-node ones.
- **A node that reboots while the controller is down comes back as it was:** private network, service addresses, DNS names, firewall, containers and their addresses.
- **An edge's Traefik that restarts while the controller is down still has its routes and certificates.**
- **A database's `url` follows a failover while the controller is down**, and public database ports go through the database's own address.

### Fixed

- **A database failover is seen at once when other members do not answer.** The controller asked them one after another under one time limit, so dead or cut-off servers could hide the new primary for minutes and `url` kept pointing away from it.

- **Connections from a server itself to a service address now reach backends on other servers.** They carried the server's public address, which the private network drops.

- **The agent keeps the private network's port for itself.** UDP 51820 is among the ports the system gives to any program asking for a free one, and a program holding it kept the server out of the private network. It is now reserved, and the node's error names whoever holds it.

- **Right after a controller start, services are not placed before node pools are known.**

- **A Valkey primary is what most Sentinels say,** not what the first one to be read says.

- **The overview no longer reports closed incidents as open.** It asked for open incidents in a form the API ignores, so old, closed ones showed under *Needs attention*.

## [1.4.3] - 2026-12-13

### Upgrading

- Upgrade the controller **and the agents**. Keeping the old container when an image cannot be pulled needs the new agent.
- **Every server that runs PostgreSQL now needs to reach Docker Hub.** Databases that are running are not restarted: they keep their containers. A new or replaced member pulls the image from Docker Hub (about 500 MB, once per server).
- Servers without access to Docker Hub: set `SYNCLOUD_POSTGRES_IMAGE=18=<image>,17=<image>` in `/etc/syncloud/controller.env` to images they can reach. A cluster that already has databases has them in its built-in registry, as `@registry/syncloud-system/postgres:18-r4` and `:17-r5`.

### Changed

- **The PostgreSQL images are public on Docker Hub** (`ridoysheikh778/syncloud-postgres`), pinned by digest. Releases no longer carry them as files, and the controller no longer downloads them and loads them into its registry. These are the same builds as in 1.4.2.
- **Auto-deploy of images in the built-in registry follows a record of pushes.** SynCloud keeps what each tag points to in its own database, written when the registry reports a push, and services deploy from that. Before, it asked the registry every 15 seconds for every watched service, and with the registry on S3 each question was billed storage requests: one server with 7 watched services made about 160,000 reads a day doing nothing.
- **The registry is asked only as a backstop:** for a tag with no record yet, once an hour per tag in case a notification was lost, and when you redeploy or check by hand.

### Fixed

- **A failed image pull no longer takes a running container down.** A server pulls the new image first and replaces the container only after that.
- **Controller backups no longer carry `upgrade/`**: the downloaded releases and previous binaries of the last upgrades, which made each backup much larger.

## [1.4.2] - 2026-12-12

### Upgrading

- Only the dashboard changes, so upgrading the controller is enough. The agents have no changes.

### Changed

- **Service pages are open, with one card per group.** The Spec page, the Networking tab and the new-service steps no longer sit in one big card. Each group (image, command, every port, health check, resources) is its own card with its title on top, and the label column on the left is gone. Other settings pages that use the same form layout get the same cards.
- **A port that already has a URL lists its domains** with an **Add another domain** button. The DNS form opens only when you click it.

### Added

- **Several domains per port in the new-service steps.** Add them one at a time; they are attached when the service is created.

### Fixed

- **The domain picker no longer picks a domain for you.** It used to choose the first domain, forget your choice when you went back a step, and lose the host when you switched between your domains and a custom hostname.

## [1.4.1] - 2026-12-12

### Upgrading

- Upgrade the controller **and the agents**: the firewall changes below are in the agent.
- **On a server with `ufw` on**, the upgraded agent adds SynCloud's ports to it (all but SSH).
- **Ports on a server's IP were open to anyone**, whatever the firewall said. They still are until you give them an **Allowed clients** list.

### Added

- **Another port number on the server** for server-IP ports, such as `3000:80`.
- **Allowed clients for server-IP ports**, enforced by each server's firewall and listed there under the service's name.
- **Used ports are shown** as you type a server port (and `synctl ports check --server`). Tasks are not placed on a server where another program holds it.

### Fixed

- **A port on the load balancer never opened on a server running `ufw`**, which dropped what SynCloud's firewall accepted.
- The firewall let every client reach a port published on a server's IP, because its rule sat where Docker's forwarded traffic never passes.
- While a new server port rolled out, the service showed the old server's address with the new number.

## [1.4.0] - 2026-12-11

### Upgrading

- Only the dashboard changes, so upgrading the controller is enough. The agents have no changes.

### Changed

- **No more cards inside cards.** A page's sections are still cards, and what sits inside one is grouped by headings, dividers and spacing.
- **Project Settings and a service's Spec** are each one card of titled groups, and so are the other long forms.
- **Ports** are easier to tell apart: each has its own heading, with its settings under **The port**, **How it is reached** and **Its web address**. The health check is a group of its own.
- **Three levels of text contrast** (WCAG), so values and headings stand out from labels, and labels from hints. Field borders and the keyboard focus outline are easier to see.
- Form columns and choice cards now fit the room they have, not the width of the screen.

### Fixed

- On Overview, the Nodes card could touch the card above it.

## [1.3.1] - 2026-12-11

### Upgrading

- Upgrade the controller **and the agents**: ports on a server's own IP need the new agent's firewall rule.

### Added

- **One port list.** A service's ports are edited in one place: name, type, container port and how it's reached (URL, load balancer IP, server IP or private), each with its settings. The project's **Load Balancer** tab edits the same list for every service.
- **Server IP per port.** One TCP or UDP port, or a range, can be opened on the server's IP while the service's other ports keep their URLs and load balancer ports.
- **HTTP ports on the load balancer's IP**, with or without a URL.
- **Database figures**: PostgreSQL connections, queries, transactions, size and cache hits, and CPU and network for every database, with history.
- **Project figures**: network, disk, database connections and queries on project pages, project cards and the usage table.

### Fixed

- PostgreSQL databases showed 0 memory, operations and clients in the database list.
- `synctl services apply -f` dropped spec fields it didn't know, such as `network` and port ranges.
- A metrics error printed the whole query.

## [1.3.0] - 2026-12-11

### Upgrading

- Upgrade the controller **and the agents**. Health checks of services on **Node IP** need the new agent.
- **If you publish TCP or UDP ports or public databases, Traefik restarts once** during the upgrade, as those ports move to a port proxy of their own.
- **PostgreSQL databases with backups restart once**, one member at a time, replicas first and with a switchover before the primary, so a database with one server is unavailable while it restarts. This applies the quieter archive settings below.

### Added

- **Node IP services.** A service can run directly on a server's address, for TURN, SIP and other protocols that need it, with port ranges and a TURN (coturn) preset. Such a service has no domains, security groups, private service name or load balancer ports, and one copy runs per server.
- **Usage by project.** Overview and Projects show the tasks, CPU, memory, requests, errors and traffic of every project, and of each service and database. Also `synctl usage live`.
- **Graphical spec editing.** A service's spec has a **Form** view next to JSON.
- **One setup page per domain**: the DNS records it needs, every name in use under it across projects, and its certificates. Also `synctl domains names DOMAIN`.
- **PostgreSQL memory and CPU**: a **Metrics** tab, and both figures for each member and the leader.

### Changed

- The menu no longer lists certificate authorities, DNS providers, the challenge server and DNS lookup on their own; they are reached from **Domains**.

### Fixed

- **A PostgreSQL replica that stopped streaming still showed healthy**, so no alert fired. The primary now says which replicas stream, and the **Database down or degraded** alert names the one that doesn't.
- **S3 request costs.** The registry tested its storage every 10 seconds, about 260,000 billed requests a month with nothing happening. A replica that couldn't stream asked S3 for WAL about 20 times a second; it now asks about 95% less, and may take up to 30 seconds longer to reconnect. The database **Backups** tab downloads only new backup records and lists only new WAL.
- **Publishing or removing a public TCP or UDP port restarted Traefik**, cutting HTTP traffic, the dashboard, the registry and agents connected through it for a moment. Public ports now have their own port proxy. Adding one still briefly drops the other public TCP and UDP connections.

## [1.2.0] - 2026-12-01

### Upgrading

- **Databases move to shared memory.** Their members no longer reserve it, so idle databases stop filling servers. Nothing restarts. To keep a database's memory set aside, run `synctl db update NAME --memory-mode reserved` after the upgrade.

### Added

- **Valkey backup settings.** A Valkey database has a **Backups** tab: its snapshots, **Back up now**, restore into a new database, and where they go (the recovery storage or a bucket of its own), how often, how many are kept, or off. `synctl db backup config` and `synctl db backup now` work for Valkey too. An S3 connection a database backs up to can't be deleted.

### Changed

- **Database memory is shared by default**, as for services: placement and Valkey memory autoscaling go by what a server really uses, and **reserved** is a choice per database. With shared memory, many databases growing at once can leave a server out of memory.

### Fixed

- **Node pool scale-in could delete a server that held a database.** It counted only services, so an underused server could be removed with a database's data on its disk. A server holding a database member is now kept.
- The new-database wizard no longer rules servers out by CPU, which is shared, and no longer calls it reserved.

## [1.1.0] - 2026-11-29

### Upgrading

- Upgrade the controller **and the agents** as usual. Workers can follow a moved controller only with the new agent, and daily Git server dumps need it on the controller's server.
- **PostgreSQL databases restart after the upgrade**, to move to the new images (`17-r5`, `18-r4`). Members move one at a time, replicas first, with a switchover before the primary, so a database with one server is unavailable while it restarts. The platform etcd moves to the new image too.
- If controller backups are set up, databases without backups get them one at a time after the upgrade (a single-server PostgreSQL database restarts for this), and the registry's images move to that storage. Turn it off per database with `synctl db backup config NAME --off`.

### Added

- **Automatic recovery.** `install.sh --restore` with the S3 access and the recovery key rebuilds a lost cluster on a new server: the controller, PostgreSQL and Valkey under the same names and passwords, the Git server, images, services and DNS, and it makes new backups afterwards. **Settings → Recovery** (`synctl recovery`) shows progress. `--drill` rehearses it without changing anything outside the new server.
- **Workers find a moved controller** through a signed file in the backup storage.
- **Move to a new server.** **Settings → Move to a new server** (`synctl cluster move`) gives one command (`install.sh --move-from`) that moves a running cluster without losing data. The new server first copies the PostgreSQL databases while everything keeps running, so the downtime does not grow with their size. Then only what writes on the old server stops; the new server verifies its copy before taking over, and you can cancel until then.
- **One controller owns the backup storage.** A replaced one goes on standby and writes nothing outside. `syncloud-controller take-ownership` undoes it.
- **Recovery storage.** The controller's backup destination, which can now be given at setup, is where everything is backed up by default: PostgreSQL (on for new databases, switched on one at a time for existing ones), Valkey snapshots every 6 hours, daily dumps of the built-in Git server, and the registry's images.
- **Disaster recovery page** (**Settings → Disaster recovery**, `synctl protection`): what is protected and what is at risk, why, and what to keep off the servers. New **Data at risk** alert rule.
- **Deleted databases are kept.** Their backups and keys stay until purged (`synctl db kept`), and can be restored.
- Controller backups also keep the newest copy of each of the last 30 days, carry the controller's settings and release, and run soon after databases or storage change.

### Fixed

- **After-build checks ran in the previous image.** For a service that had been deployed before, the checks tested the image already running, not the one just built, so a broken build could pass them and deploy, and a good one could fail.
- **Command output sent without a terminal could be damaged.** When a command in a container printed more than a few kilobytes (`synctl exec` without a terminal, for example), Docker's internal framing bytes could end up in the output. Agents now remove them correctly; upgrade the agents too.
- **PostgreSQL databases could not start after a server was wiped and the controller restored.** The controller assumed the platform etcd still had authentication on, so it could not use the new, empty one, and no database or restore could start.
- **A PostgreSQL database that lost its data could start empty.** It now shows as **data-missing** and is never initialised again; restore it from its backups. Without this, the empty database could overwrite WAL in its own backup archive.
- **A database's first base backup could wait an hour.** It often started while the database restarted to turn backups on, and failed. A database without any backup now tries again after a minute.
- **Archived WAL can no longer be overwritten.**
- **Volumes of replaced etcd members were never removed.**

## [1.0.0]

### Upgrading

- Upgrade the controller as usual, from 0.6.0 or earlier. There are no new settings, and the API is unchanged.

### Added

- **Deploy settings in the new-service wizard.** A new **Deploy** step has what the service's Deploy tab has:
  - **Deploy new pushes automatically.** For an image, SynCloud follows its tag, and you choose how often registries other than the built-in one are checked. An image pinned to a digest has nothing to follow. For a Git service it deploys every successful build; this switch was on the Source step before.
  - **Release commands before and after each deployment.** Any number of each, in order, with a timeout and retries. The wizard had only one command before the deployment.
  - **The command** the containers run, which was on the Variables step.

### Fixed

- **A new Git service ran its release commands before it had an image.** The empty deployment it starts with succeeds at once, which started the commands after the deployment in an image that didn't exist yet. The job failed and raised an alert. Release commands now run starting with the first build's deployment.

## [0.6.0]

### Upgrading

- Upgrade the controller as usual. There are no new settings.
- An etcd or database member that is stopped or failed is started again by itself after the upgrade, once its node is connected.
- Failed-deployment alerts that are still open for services that are healthy now resolve within a couple of minutes, and their channels get the "resolved" notification.

### Fixed

- **The platform etcd and database members did not recover after they stopped.** The controller sent a member to its node again only while it had not started. One reported as `exited` or `failed` stayed that way until someone stepped in: new PostgreSQL databases waited on "no member answers yet: e0 on … exited", and running ones lost their etcd. Such a member is now sent again every 30 seconds while its node is connected. The node starts the existing container, with its data, or reports that it is already running.
- **Failed-deployment alerts stayed active on healthy services.** They resolved only when a later deployment succeeded. A service that recovered by itself, for example once a database it depends on was back, deploys nothing new, so its alert never cleared. It now also resolves when the version that deployment rolled out is fully serving and has been for a minute. If a pre-deploy job failed, the new version never shipped, so the alert stays until a deployment succeeds. Build and job alerts still resolve on the next successful build or run.
- The monitoring guide and the rule editor said deployment, build and job alerts notify once each. They stay active until resolved, and the text now says so.

### Added

- `test/e2e/recovery.sh` breaks services, system components, Valkey, PostgreSQL, etcd and nodes on a test cluster, then checks that they come back and that no alert stays active. It takes a long time and isn't part of `make e2e`.

## [0.5.5]

### Fixed

- **The challenge server could not start on hosts with systemd-resolved** (Ubuntu, Debian): "cannot listen on :53: address already in use". systemd-resolved holds port 53 only on 127.0.0.53 and 127.0.0.54, but that is enough to make a bind to every address fail. When the port is taken like this, the server now listens on each address that is not loopback, which is where the internet reaches it. The page, `synctl domains challenge-server show` and the API (`addresses`) list where it listens. The installer no longer warns about a resolver on loopback only.

## [0.5.4]

### Upgrading

- **SynCloud's challenge server now turns on with one click and needs no DNS records of its own.** Its zone is `_acme-challenge.<public ip>.sslip.io`, which sslip.io already delegates to the controller. The challenge-zone, name-server and "records to create" steps are gone. A server set up before keeps its zone until you press **Switch to sslip.io**; each domain's CNAME then changes once.
- API: `PUT /api/v1/domains/challenge-server` takes `{"enabled": true|false, "ip"?}` instead of `{"zone", "ns", "ip"}`. `POST /api/v1/domains/challenge-server/records` is removed. The `needed` field is removed and `sslip` is added. `synctl domains challenge-server set/records` become `on/off`. The SDK's `setChallengeServer(zone, …)` becomes `setChallengeServer(enabled, { ip })`.

### Added

- **One-click challenge server.** On the Challenge server page, on any domain's Challenge tab, or in the Add-domain wizard. Each domain then needs one CNAME, once, and every wildcard certificate and renewal after it is automatic.
- The zone follows the controller's public address (checked every 10 minutes). An address given by hand, for NAT, is kept.
- A real wildcard certificate for the controller's own `*.<ip>.sslip.io`, validated by the challenge server with no CNAME.

## [0.5.3]

### Upgrading

- Nothing to do. Backups set up with keys typed into Settings → Backups move to the matching S3 connection by themselves: at the first start when the address and access key ID match a registered connection, or at the next backup when their own key is refused and exactly one connection points at the same S3. The separate copy of the secret is then deleted.
- If a registry storage switch failed with "the temporary registry did not start in time", start it again from Docker Storage.

### Added

- **Backups can use an S3 connection.** Settings → Backups → Edit offers **S3 connection** (recommended) or **Keys entered here**. With a connection, only a reference is stored and its keys are read at every backup, so a key rotated on the connection applies to backups, the registry and PostgreSQL at once. A connection used by backups can't be deleted. API: `endpointId` on `PUT /api/v1/backups/config`.

### Fixed

- **Backups failed with "the request signature we calculated does not match" after an S3 key rotation.** They kept their own copy of the keys, taken when the settings were saved, while PostgreSQL read the connection's current key. They now use the connection, see above. The error now names the refused access key ID and where to enter the current one.
- **Saving the backup settings now tests an upload**, so a key that can reach the bucket but not write to it is refused when saving. A pasted secret has stray spaces and newlines removed.
- **Switching registry storage failed with "the temporary registry did not start in time".** The temporary registry's debug server used `127.0.0.1:5003`, which Traefik's registry entrypoint has used since 0.4, so it exited at once. It now uses `127.0.0.1:5004`, and a test checks that no two platform components listen on the same address.

## [0.5.2]

### Upgrading

- **The recovery key can no longer be shown in the dashboard, the API or `synctl`.** It is managed only on the controller host, as root. If nobody saved the current key offline, run `sudo syncloud-controller recovery-key rotate` once after upgrading: it shows a new key and re-keys the stored backups.
- `synctl backups recovery-key show|create` and `GET/POST /api/v1/backups/recovery-key` are removed. At its first start the controller deletes the copy of the key that older releases kept.
- Deployment, build and job alert rules now open an alert that resolves later, instead of sending a one-off notice. Their notifications are now *firing* and *resolved* instead of *event*.

### Added

- **`syncloud-controller recovery-key rotate|verify|rekey`**, run on the controller host. `rotate` asks you to type ROTATE, shows the new key once (it is not stored), and re-keys the backups in S3 so only the new key opens them. The running controller uses the new key from its next backup on, with no restart. `verify` checks an offline copy (input is not echoed), and `rekey` retries the re-keying after a rotation that couldn't reach S3. Each rotation is audited. **Settings → Backups** shows when the key was last set, never the key itself.

### Fixed

- **Backups failed after a recovery key change.** The re-keying ran inside a single web request, and when the request timed out (after about 60 s with many backups), the rest of the re-keying and the fresh backup were cancelled. That left backups that only opened with the old key, and marked backups as failing. The re-keying now runs on the host, with a second pass for any backup taken while it ran. Backups that already have the current key are not uploaded again.
- **Backups failed when a file in the data directory changed during the backup.** Temporary files (atomic replaces, unpacked image layouts) and the `images/` work folder (system image archives, hundreds of MB) are no longer put in the bundle, and a file that disappears during the backup no longer fails it.
- **Alerts for failed deployments, builds and job runs never cleared.** They now stay active until a later deployment, build or run of that service or job succeeds, or the service or job is deleted, and then resolve. Repeated failures update the open alert without sending a new notice. Reminders follow the rule's repeat setting.
- Disabling an alert rule now clears its active alerts.
- The Overview's failed-builds item only counts services whose latest build failed.

### Security

- The recovery key is no longer written to the controller log. At first start the setup message shows it only on a terminal; `install.sh` still shows it once from its file.

## [0.5.1]

### Upgrading

- Nothing to do. The new firewall rule reaches the controller at the next firewall sync after the upgrade.

### Changed

- **Port 53 is open by default** on the controller (UDP and TCP, built-in firewall rule `builtin:dns-*`, following `--acme-dns-listen`), so SynCloud's own challenge DNS server is reachable the moment it is set up. The installer's preflight warns when another resolver already holds port 53. Existing clusters get the rule at the next firewall sync after upgrading; cloud-provider firewalls are still yours to open.

### Tests

- A worker's firewall is checked end to end: it keeps address assignment (DHCP, DHCPv6), the mesh, replies, pings, loopback and the bridges its agent's DNS uses, and opens no port 53, 80 or 443 to the world.

## [0.5.0]

### Upgrading

- Nothing to do. At its first start the controller migrates its database (migrations 00048 to 00050). Every existing certificate becomes "Let's Encrypt, automatic" and keeps renewing; custom domains, routes, generated addresses and IAM policies are unchanged. No domain, DNS provider or authority needs to be set up: everything new is optional.
- Existing `GET /api/v1/certificates`, `POST /api/v1/certificates/{host}/renew`, `GET /api/v1/domains/check` and the `settings:` actions keep their meaning. The certificate list gained fields and also lists certificates somebody asked for (`managed: true`); the old settings page still shows only the automatic ones.

### Added

- **Domains.** A new **Domains** section registers domains, with or without a DNS provider. **Cloudflare** (an API token, sealed and write-only) is optional: with it SynCloud writes the records; without it a domain is *manual* and SynCloud shows the records to create and checks them live. It is not a name server. A new domain is usable by all projects, wildcards included; narrow it to chosen projects any time.
- **DNS records, without duplicates.** List, add, edit and delete A, AAAA, CNAME, TXT, MX, SRV, CAA and NS records. **Point at the cluster** works out the records a name needs: it keeps the ones that are right, creates what is missing, collapses exact duplicates, and removes records SynCloud created earlier that are no longer needed. A record it did not create that is in the way is only listed, and removed only when you confirm. **Clean up** removes duplicates and leftover challenge records, and a DNS lookup tool asks public resolvers and the zone's servers.
- **Wildcard hosts on services.** A service can serve `*.example.com` and `*.sub.example.com` (one label each, as their certificates cover). An exact host always beats a wildcard. Names under a registered domain need a grant for the project; the platform's own names are never available. A custom hostname typed by hand works as before.
- **Wildcard certificates (DNS-01).** With a provider on the domain SynCloud writes the `_acme-challenge` TXT records, waits for DNS, finishes the order and removes them, and renews by itself. Without one, the certificate's **Challenge** page shows each record (`_acme-challenge.sub.example.com` for `*.sub.example.com`), what resolvers answer and **Verify now**, and the order survives a restart. A domain can keep one wildcard certificate; the generated addresses can use `*.<base domain>`.
- **SynCloud's own challenge server.** SynCloud can answer `_acme-challenge` itself (acme-dns style), so a domain at **any** registrar renews wildcard certificates by itself with one CNAME and **no DNS provider**. Set it up once under **Domains → Challenge server**: a challenge zone below a domain you own (`acme.example.com`), two records that hand the zone to the controller (created for you when that domain has a provider) and UDP/TCP port 53; a **Check it works** button tests the NS record, the address and a probe value through public resolvers. It answers TXT for that zone only and refuses everything else: it is not a general name server. A domain without a provider uses it automatically once it is on; a domain at a provider can choose it. The external ways (Cloudflare, or delegating to another domain you own) stay available. New: flag `--acme-dns-listen` (default `:53`), `synctl domains challenge-server show|set|records|check`, `--builtin-challenge`, `GET/PUT /api/v1/domains/challenge-server` (+ `/records`, `/check`), `challengeBuiltin` on a domain, `domain:GetChallengeServer`, `domain:UpdateChallengeServer`, `domain:CreateChallengeServerRecords`, `domain:CheckChallengeServer`, and SDK methods.
- **`_acme-challenge`, fully.** Every DNS-01 challenge is answered one of four ways, shown on a domain's new **Challenge** tab: SynCloud's own server, *through the provider*, **delegated to another domain you own**, or *by hand*. Delegation lets a domain at any registrar or DNS host renew its wildcard certificates by itself: pick a *validation domain* that has a provider, create one CNAME (`_acme-challenge.example.org → <id>.acme.example.com`) once, and SynCloud writes and removes the TXT record there at every issuance and renewal. With a provider on the domain the CNAME is created for you. The certificate's Challenge page shows the CNAME to add, what resolvers answer, and finishes the order the moment it is visible. A name that is already a CNAME is followed instead of getting a TXT beside it (which DNS forbids). New: `synctl domains challenge|delegate`, `--challenge-zone`, `GET /api/v1/domains/{zone}/challenge`, `POST …/challenge/delegation`, `challengeZone` on a domain, `domain:GetDomainChallenge` and `domain:DelegateDomainChallenge`, and SDK methods.
- **Full certificate management.** One **SSL certificates** list for every certificate, with a page each (overview, challenge, details, history, settings). Let's Encrypt stays the default; other authorities (ZeroSSL, Google Trust Services, SSL.com, Buypass, any ACME directory with external account binding, Cloudflare's origin CA) are added under **Authorities**, chosen per domain or certificate, with a fallback authority for rate limits. Import a provider's certificate (PEM or PKCS#12) or make a CSR for them to sign; request self-signed ones for private names (under Advanced). Renew, reissue with other names, revoke, delete, key type (ECDSA or RSA), auto-renew, pinned hosts, alert days, and a year of history.
- **Domain picker.** In a service's **Networking → Custom domains**, choose a domain and subdomain from your registered domains, with a Wildcard switch, whether the project may use it and how its certificate is had; "Custom hostname" is still there.
- **API, SDKs, CLI and IAM for your apps.** `domains`, `dns` and `certificates` endpoints; `synctl domains`, `synctl dns`, `synctl certs …` (import, csr, authorities, export); typed methods in the Go and TypeScript SDKs. New actions `domain:*`, `dns:*`, `certificate:*`, resources per record (`srn:syncloud:domain/<zone>/record/<name>`) and certificate, a condition `syn:DnsRecordType`, and managed policies `DomainAdministrator`, `DomainEditor:<domain>` and `AcmeChallengeWriter:<domain>`. Exporting a private key (`certificate:ExportCertificate`) is off until granted, audited and limited to 10 an hour.
- **Alerts** for certificates somebody asked for: each has its own alert days, and one that does not renew by itself (imported, auto-renew off, a manual DNS order) alerts before it expires.

### Fixed

- **Verify now** ran the whole issuance on the request's context, so closing or reloading the page in the middle cancelled it: the certificate failed, the TXT record stayed in DNS and a finished order stayed stored. It now finishes whatever the page does.
- A certificate authority's rate limit was not recognised when the error was wrapped ("new order: …"), so a rate-limited request was retried as an ordinary failure. It is recognised now and waits as the authority asks.

### Tests

- Unit tests for the Cloudflare client, the three ways a challenge is answered (a local DNS server shows whether the delegating CNAME is visible, a manual and a managed domain delegating, an existing CNAME followed, somebody else's records kept until confirmed, a delegated order that waits for its CNAME and then renews by itself), record reconciliation (duplicates, stale records, conflicts, idempotence), the domain service and grants, the certificate manager against a fake ACME server (DNS-01 with and without a provider, restart in the middle of an order, authorities with external account binding, fallback, revoke, import, CSR, origin CA, self-signed, renewal windows and which certificate serves a name), IAM scoping of one record, the wildcard route rule and its priority band.
- `test/e2e/domains.sh` drives the dashboard in a real browser against `domainsim`, a fake Cloudflare, DNS server and ACME CA that agree with each other: connecting Cloudflare, registering domains, pointing names, wildcard certificates (written by SynCloud and by hand), importing a certificate, adding an authority, choosing a domain for a service, and a teammate who cannot export keys. `test/e2e/wildcard.sh` checks on real nodes, through Traefik, that wildcard hosts match one label and an exact host wins. Both are described in `docs/development/testing.md`.

## [0.4.0]

### Upgrading

- Nothing to do. At its first start the controller migrates its database and fills the new port table from the public ports that exist. No port, URL, address, Traefik route or host firewall rule changes, and tasks aren't rescheduled. Agents can be upgraded afterwards as usual: the controller works with 0.3.x agents (checked by upgrading a running 0.3.7 cluster).
- Services made before keep their resources: their CPU weight, the memory placement keeps free for each task, and their memory limit (twice `memory` unless set) don't change until you save the resources. The dashboard shows an old shared amount as a note with a **Reset** button.
- `PUT /api/v1/databases/{name}/network` now honours `public.port` and `public.readPort` when they differ from the current ones. A value left out, `0`, or the current number keeps the port, so the dashboard and synctl keep working as before.

### Added

- **Public TCP/UDP services.** The new-service wizard has a fourth choice next to Public HTTP, Internal only and Worker, for apps clients reach on their own port: mail, MQTT, game servers. Each port has its protocol, container port and public port: the same as the container port, a number of your choice, or an automatic one. The port is checked live while you type. Presets fill in a mail server (25, 587, 465, 993), an MQTT broker (1883, 8883) and Minecraft Java and Bedrock. Websites and APIs stay on Public HTTP: they share 80/443 through Traefik and need no port of their own.
- **Choose a public port.** A service's TCP or UDP port, and a public database's read-write and read-only ports, can take a number of your choice instead of one from the automatic range, ports below 1024 included. The automatic ranges stay the default. Use Service → Networking, Database → Connectivity → Public ports, `synctl services expose SERVICE PORT --public-port 25` (`0` goes back to automatic), or `synctl db network NAME --port 15432 --read-port 15433` (`--auto-ports`).
- **The port table.**
  - **No duplicates:** every public port is recorded on every load-balancer node that serves it, and a port has one holder per node, so it can never be given out twice there. Two projects with their own load balancers can both use 25.
  - **Reserved ports:** Traefik's 80, 443 and 443/udp, SSH, WireGuard, the agent's DNS and gateway ports, Traefik's admin port, 5432/6379 (databases by name) and the automatic ranges can never be chosen. Nor can a port another program already listens on, on one of those nodes.
  - **Where to see it:** **Network → Ports** shows the table and the reserved list; `GET /api/v1/ports` and `synctl ports list [--reserved]` return the same. `GET /api/v1/projects/{project}/ports/check` and `synctl ports check 25 -p shop` say whether a port is free for a project.
  - **Load balancer changes:** a project's load-balancer change is refused (409) when one of its ports is taken on a new node.
- **Real client IP for TCP ports (PROXY protocol).** Optional per port and off by default. Traefik then sends the client's address first (PROXY protocol v2), so mail servers and other apps see who connects. The app must support it. Turn it on with `--proxy-protocol on`.
- **TLS at the load balancer for TCP ports.** Optional per port and off by default. Traefik handles TLS with the platform's certificate and sends plain TCP to the app, for ports such as 465, 993 or 8883. Turn it on with `--tls terminate`. It needs the platform's base domain, for the certificate.
- **Project → Load balancer** lists the project's public ports.
- **A richer new-service wizard.** Six steps (Source, Basics, Network, Resources, Variables, Review) instead of four.
  - **Network:** ports are rows, so one service can have an HTTP page and raw TCP/UDP ports together, and the health check (HTTP, TCP connect, a command or none) is chosen with them. A public port that is taken or reserved is shown as soon as you type it, and the wizard won't go on until you change it.
  - **Resources:** autoscaling and placement can be set at creation. Autoscaling on CPU or memory is offered only for a reserved resource, and requests or latency only with an HTTP port.
  - **Review:** it lists every address the service will have, the ports to be opened and on which load balancer, and the resources in words.
  - **No half-made service:** if a step after creation is refused, the service is removed again.
- **Shared CPU and memory ask for no amount.** A shared resource shares the node, so only an optional **limit** is asked for. A reserved one asks for the amount to set aside, plus the optional limit. New services have **no memory limit** by default. `resources.memoryLimit: -1` means no limit, `synctl services run` gained `--cpu-limit` and `--memory-limit` (a number of MiB, or `none`), and the service page says "Shared CPU, shared memory, no limit" instead of amounts.

### Changed

- Automatic public ports are picked exactly as before: unique across the cluster, from the same ranges. Only a chosen number can repeat, and only on a different load balancer.

### Tests

- **Real-user tests.** `test/e2e/ui.sh` drives the dashboard in a real browser on a lab cluster: sign-in, a project, a web service and a public TCP service made with the wizard (they run and answer), a taken port refused, **Network → Ports**, deleting a service, and a developer's live port check. `test/e2e/upgrade-ports.sh` upgrades a running v0.3.7 cluster to this build and checks that nothing that exists changes. Both are described in `docs/development/testing.md`.
- `test/e2e/databases.sh` expected the shared port and a "planned" PostgreSQL engine from before Phase 13 and 18; it now checks the database's own ports, chosen ports and both engines.

## [0.3.7]

### Upgrading

- Traefik restarts once after the upgrade to pick up the new connect timeout.

### Fixed

- **Connecting to a task no longer gives up after 2 seconds.** Over the private network a slow handshake or a lost packet can take longer, and each timed-out connect counted as a failure against the task. The connect timeout now defaults to 5 seconds. A value you set yourself on **Network → Traefik** is kept.

## [0.3.6]

### Fixed

- **"no available server" on services with tasks on several nodes.** Traefik probed every task itself every 2 seconds and dropped it on one failed probe, with only 1 second to answer. A task on another node answers over WireGuard, so one slow answer pulled it out of rotation, and when a service's tasks missed together Traefik answered 503 with nothing in the logs. Traefik no longer probes tasks. It stops sending a task traffic only after 10 requests to it fail in a row (for 10 seconds), and the controller's own probes (three in a row) still remove a task that is down. The number is the new **Failed requests before a task is taken out** setting on **Network → Traefik** (`unhealthyAfter`).

## [0.3.5]

### Upgrading

- **Upgrade the PostgreSQL databases** to pick up the new images (`17-r4`, `18-r3`). Members move one at a time, replicas first, with a switchover before the primary. `CREATE EXTENSION` as `app` works once every member runs the new image.

### Fixed

- **`CREATE EXTENSION` works for `app`.** The platform's superuser is never exposed, so installing vector, PostGIS, pg_cron, pg_partman, hypopg, pg_stat_statements and the rest failed with "must be superuser" in the Console and in any client. The image now marks the extensions the platform offers as trusted, so the database's owner can create, update and drop them directly, as with a hosted database's master user. Extensions that aren't offered, such as `file_fdw`, still need the superuser. The **Install** button under Explorer → the database → Extensions keeps working.

## [0.3.4]

### Upgrading

- **Upgrade the agents** (Settings → Updates) so nodes apply the new firewall rules: DHCP replies are accepted again.

### Fixed

- **Hosts that get their address by DHCP keep it.** The host firewall's default deny dropped DHCP replies (a lease at boot, after a link flap or a rebind could never complete). It now accepts DHCPv4 replies (UDP 67→68) and DHCPv6 replies from link-local servers (UDP 547→546). Nothing else is opened; both rules show in a node's firewall view as `builtin:dhcp` and `builtin:dhcpv6` with their hit counters.

### Added

- **Pick, don't type.** Firewall sources (SSH access and exemptions, policy rules, the block dialog, a project's block list and bypass addresses) are chosen from a searchable list of addresses the platform already knows: yours, the controller's, those trusted for SSH or in policies, recent unauthorized sources, and `cluster`. Ports offer common services. Security-group peers and the reachability check offer services and peers. A value of your own is still possible through **Custom value…**, never by accident. Behind it, `GET /api/v1/firewall/address-book`.
- **Image picker.** A new service picks its image from what already runs, the private registry and common Docker Hub images, then a tag from the registry's tags; anything else goes through **Custom value…**.
- **Registry repositories, in full.** Registry → Repositories opens on a table of every repository (images, tags, size and what only it holds, last push and pull, cleanup policy, the services that run it) with search, filters (in use, unused, no policy) and sorting. A repository can be **deleted whole**: every tag, the build cache and its lifecycle policy, after typing its name, and refused with 409 while a service runs it unless forced (`synctl registry delete-repo REPOSITORY [--force]`, `DELETE /api/v1/registry/repositories`). Layers stay on disk until the next cleanup.

## [0.3.3]

### Upgrading

- **Upgrade the agents** (Settings → Updates): the node Docker tab times out on 0.3.2 agents when a node has a big volume.

### Fixed

- **The node Docker tab no longer times out.** Measuring a large volume (a registry's, with millions of files) took minutes inside one Docker call, longer than the controller waited. The agent now answers at once from quick Docker calls and measures volume and container-layer sizes in the background; the tab shows "measuring…" and fills the sizes in as they finish. The timeout message no longer blames the agent's version when the node was merely slow.

## [0.3.2]

### Upgrading

- **Upgrade the agents** (Settings → Updates) to use the new node **Docker** tab: older agents cannot answer it.
- Registry repositories **without a saved lifecycle policy were never cleaned**. The "keep the newest 10" row shown on an unsaved Lifecycle tab was only a suggestion. Set a **default policy** (Registry → Cleanup → Default policy) to cover every repository that has none; the next cleanup lists, per repository, what it did.

### Added

- **Default lifecycle policy.** One policy for every repository without its own (`synctl registry lifecycle set '*' …`). Repositories show whether their own or the default applies, and a repository with neither is marked as never cleaned.
- **Docker on each node.** **Nodes → a node → Docker** (or `synctl nodes docker usage NODE`) shows where the node's disk goes (images, volumes, containers, container logs, build cache, and what is not Docker's) and what each app consumes: every container, image and volume is tied to its service, platform component or "outside SynCloud". Clean it with one click: untagged images, every unused image, stopped containers, anonymous volumes or the build cache (`synctl nodes docker prune NODE KIND`), each showing how much it frees. SynCloud's own containers and named volumes (databases, the registry, service data) are never removed in bulk; remove them one by one, with a typed confirmation for volumes.

### Fixed

- A cleanup run now records a line for every repository: how many images it looked at, how many it deleted, and why the rest were kept (in use, no rule matches, or no policy at all). Open a run under **Registry → Cleanup**.

## [0.3.1]

### Fixed

- **Registry lifecycle policies now clean up builds.** Every build pushes a commit-id tag and a `latest-<branch>` tag to one image, and the next build moves the branch tag away, leaving the old image with its id alone. Rules judged each tag separately, so id-only images matched no rule and were kept forever, and every build counted twice towards "keep the newest N". Rules now judge whole images: an image matches a prefix through any of its tags or the branch it was built from (`latest-main`), and counts once. The builders' `buildcache` tag is left alone. Images kept so far are re-evaluated on the next cleanup; preview your policy first.
- **"Expire after N days" counts from the last push**, not the image's build time, so pushing an old base image no longer makes it look expired at once.
- **Deleting is no longer silent.** The dashboard shows why a delete failed (the registry's refusal, a missing permission, deletes switched off in the registry) and checks that the image is really gone. Deleting an image a service runs asks first (`synctl registry delete --force` skips it). A cleanup run now records every image it looked at: deleted, failed with the reason, or kept because a service uses it. Open a run under **Registry → Cleanup**.

### Added

- **Registry storage breakdown.** **Registry** shows where the space goes: tagged images, the build cache, and what no tag reaches (untagged images and orphaned layers a cleanup frees), per repository with the layers it alone holds and the ones it shares. Each image shows how much deleting it frees (`synctl registry usage`).
- **Richer registry pages.** Images are listed once with all their tags, the build and commit they came from, search and in-use filters; **Details** shows layers with the Dockerfile step behind each, platforms and settings (`synctl registry inspect`); **Add a tag** names an existing image without copying it (`synctl registry tag`). The policy preview shows whole images, what would be freed, and suggests prefixes from real tags and branches.

## [0.3.0]

### Upgrading

- A database migration adds each project's load-balancer setting. Nothing changes until a project chooses its own nodes.
- **Upgrade the agents** (Settings → Updates) for the locked-down firewall: older agents ignore its new rules (blocks, rate limits, the forward seal).
- **SSH is now built in.** The original `default` firewall policy, which only allowed SSH, is removed, and its sources move to **Network → Firewall → SSH access**. If you edited that policy, it stays as it is.
- **Ports published outside SynCloud are closed.** Anything a node forwards from a public interface (for example `docker run -p` by hand) is now dropped. Open such a port with a host policy, or run it as a SynCloud service.

### Added

- **Projects can have their own load balancers.** Under **Project → Load balancer** (or `synctl projects ingress PROJECT --nodes n1,n2`), choose any nodes to serve a project's public traffic. They run Traefik for that project only, so its traffic goes straight to them and never passes through the controller. It also keeps flowing while the controller is down. Generated addresses move to the first node's `sslip.io` name. Custom domains need an A record for each node, and their DNS check lists the missing ones. When you switch, the previous load balancer keeps serving each custom domain until its DNS has moved, so there is no downtime. **Cut over now** ends this at once. An alert fires when every load balancer of a project is down.
- **Network → Load balancers** (formerly Edge nodes) lists every Traefik replica and the projects it serves.
- **Load-balancer protection.** **Project → Load balancer → Protection** (or `synctl projects protection`) adds Traefik-managed protection to every route of the project:
  - a per-client rate limit, a cap on concurrent requests and a request body limit;
  - a block list (answered with 403) and bypass rules (IPs, a secret header, paths), plus an off switch that keeps the settings;
  - shared counters in a Valkey, created in one click or picked from the project's own. If it goes down, each load balancer counts on its own until it is back;
  - on the project's own load-balancer nodes, a network guard that drops connection floods per source in the host firewall, with auto-ban.

  The tab shows the last hour's limited and blocked requests.
- **Locked-down host firewall.** Every node and the controller now accept only what SynCloud needs, SSH, and the ports SynCloud opens for services. Changes made by other tools are undone, and ports published outside SynCloud are closed.
  - **SSH** is always open on 22 and on sshd's own ports. It is rate limited per source, and sources over the limit are auto-banned. Restrict who may connect under **Network → Firewall → SSH access** (or `synctl firewall ssh`).
  - **Block list:** block an IP or CIDR on every node or on one, for a while or for good, from the drop log or a node's attempts (`synctl firewall block`). Blocked sources are dropped before connection tracking.
  - **Firewall tab on each node:** open ports and why each is open, every listening socket with whether it can be reached, unauthorized attempts with source and port, and the node's blocks. The nodes list shows each node's attempts in the last hour.
  - SYN cookies are on, and pings are rate limited per source. Drops are now recorded for IPv6 as well.

### Changed

- Removing a node that is a project's only load balancer is refused unless forced (`synctl nodes delete ID --force`).

## [0.2.9]

### Added

- **Edit variables as a `.env` file.** **Edit as .env** next to **Paste .env** opens all of a service's or environment's variables as `KEY=VALUE` lines. **Apply** replaces the variables with what's in the text, so you can add, change, rename and remove several at once. Values with line breaks still need to be edited one by one.

### Fixed

- **The variables editor uses the full width of the page.** It was capped at a fixed width, so long names and values were cut off on wide screens.

## [0.2.8]

### Upgrading

- Traefik restarts once after the upgrade to pick up the new entrypoint and timeouts.

### Fixed

- **Pushes of large image layers no longer fail with `499`.** Traefik stops reading a request after 60 seconds by default, and a push sends each image layer in one request. So a large layer over a slow link failed partway through, in Git builds and in `docker push`. Connections to the registry host on 443 now go to a registry-only Traefik entrypoint with a 30 minute read timeout. Other routes get a 180 second read timeout (it was 60 seconds). If a push still fails during a build, the build tries the push again up to 2 more times; the layers are already built, so a retry only pushes.

## [0.2.7]

### Fixed

- **Deploying or redeploying a build that's already running now rolls it out.** Before, deploying the running build applied an unchanged spec, so nothing happened and no revision was made. Now it makes a new revision, restarts the tasks and resolves the image tag again.
- **Registry logins are no longer rate limited after they succeed.** The registry token endpoint shared the dashboard's login limit of 10 requests per 5 minutes per IP, and it counted successful logins too. Docker asks for a token for each repository and action, so a CI job pushing a few images hit `429 Too Many Requests`. Now only failed registry logins count, with an allowance of 100 per 5 minutes per IP. Authenticated pulls and pushes are never limited.
- **In a monorepo, one push webhook builds every service.** A webhook for any service now checks every service built from the same repository, so services you didn't add a webhook for no longer wait for their next poll. Path filters still decide which services build.

### Added

- **Rebuild any commit.** **Rebuild** on the Builds tab (or `synctl builds run`) builds a commit again, even if it has built successfully before. Use it after you change build settings or variables. Each rebuild gets its own image tag (`<commit>-r1`, `-r2`, …), so earlier images can still be deployed. Polls and webhooks still build each commit only once.

## [0.2.6]

### Added

- **Tasks are rebalanced across nodes all the time, not only when they start.** Every 20 seconds the controller checks what each node really uses, and the number of tasks it runs. It moves one service task at a time:
  - off a node that has stayed busy for a minute (75% of its CPU or 85% of its memory) to a node with room;
  - from the node with the most tasks to the one with the fewest, while they differ by two or more. A new node takes its share of tasks without a redeploy.

  A move starts the replacement first and stops the old task once the replacement serves, so there's no downtime. A move never puts more of one service's tasks on a node than before, and never makes the target node busy. Services that are deploying, pinned to nodes or placed with `binpack` aren't moved. There's at most one move a minute, and each service waits 10 minutes between moves. If a replacement doesn't serve within 10 minutes, the task stays where it was. The controller log records each move and why it was made.
- **Database members show in the Tasks page and on node pages.** Each member is listed with its database, member name and role, and counts toward the node's tasks. Database members count as load when rebalancing but are never moved, because their data lives on their node.

## [0.2.5]

### Fixed

- **Tasks are spread evenly across nodes.** With the `spread` placement, once each node had the same number of the service's tasks, the node with the lowest CPU load won. On an idle cluster that was always the same node: idle nodes differ in their baseline load, since the controller runs the platform and a bigger node shows a lower share. So every new service's first task, and every job run, build and database member, went to one node. Spreading now evens out the number of tasks on each node, and CPU load only breaks ties. A node using 75% of its CPU or 85% of its memory is busy and takes new tasks only when every other node is busy too.

### Upgrading

- Tasks already running stay where they are. Redeploy a service to spread its tasks again.

## [0.2.4]

### Fixed

- **WireGuard tunnels are no longer torn down every 30 seconds.** Each agent re-applied its mesh config every 30 seconds and whenever a container started, replacing every WireGuard peer. That dropped each tunnel's session and any endpoint WireGuard had learned behind NAT. On a LAN the re-handshake is instant. Over the internet it cost a round trip, and packets sent meanwhile were lost: the controller's probes of tasks on other nodes timed out, and those tasks dropped out of Traefik's routes. Peers are now updated in place, and an endpoint is only set when the controller's value changes.

### Added

- **Detailed deployment logs, kept with each deployment.** Besides the deployment's own steps, the log now records each task's steps. Agents report which node a task was scheduled on, the image pull (digest, layers, size, time, or that the image was already there), the container start and its address, and each health check result with its exact error. A crashed container adds its exit code, an out-of-memory note and its last 15 lines of output. The controller adds its own probe of each task over the private network. When that probe fails, the log says whether the WireGuard tunnel to the node works, so a closed UDP 51820 is told apart from a port the app doesn't listen on. Git deployments start with the build's steps, and the deployment page shows the build output. Placement failures, backoff and lost nodes are logged once each. The log can be filtered to problems or to one node, and `synctl` prints node, task and level for each step.
- The task tables show why a task's last health check failed, and the controller probe's error while it is failing, not only once the task is unreachable.

## [0.2.3]

### Fixed

- **The platform etcd no longer hangs when nodes join.** When a cluster grew to three nodes, etcd added its second member with a vote before the member had a node or was running. A one-member etcd that adds a voter loses its quorum until the new member starts. If the member couldn't be placed (a node that takes no tasks, or whose network wasn't ready yet), etcd stayed stuck for good, and every PostgreSQL leader lost its lock. etcd now starts with one member. Each new member gets its node first, joins as a learner without a vote, and is promoted once it has caught up. A learner that doesn't catch up within 15 minutes is removed with its data and tried again, and members left over from an interrupted change are cleaned up.
- **New PostgreSQL databases no longer wait forever for the platform etcd.** They stayed on "waiting for the platform etcd: the platform etcd is starting" while etcd was running, because etcd authentication was only turned on once etcd had all its members. It's now turned on as soon as etcd answers. The waiting message says what etcd is doing, for example which member is still pulling its image.
- While etcd doesn't answer, the database operator no longer calls it for every PostgreSQL database. Its timeouts were holding up every other database too, Valkey included, so their members weren't created.
- The controller now signs in to each etcd member separately. A sign-in token is only valid on the member that issued it, so calls that moved on to another member failed.
- etcd's logs show under the platform's system logs as `etcd`, and base backup logs show in their database's logs. Both were filed as `unknown` before.
- **The database wizard's capacity step accepts real sizes.** PostgreSQL sizes above 1 GiB were refused with "The memory maximum is below the minimum", from a hidden Valkey setting. The step now shows what each node can give one member and whether all members fit on separate nodes. It refuses a size no node can fit. Sizes of 1.5, 3, 6, 12, 24 and 32 GiB are offered, and Valkey's maximum follows its minimum up.

### Upgrading

- PostgreSQL members now start from a fixed list of etcd addresses, so they're no longer restarted when etcd grows or a member moves. Each existing member restarts once after the upgrade, one at a time: replicas first, then the primary after a switchover.
- An etcd that lost its quorum under an earlier version can't recover by itself, because removing the stuck member needs a quorum too. On the node running `syncloud-etcd-e0`, after upgrading the controller:

  ```sh
  docker stop syncloud-etcd-e0
  timeout 20 docker run --rm --user postgres -v syncloud-etcd-e0:/data --entrypoint etcd \
    "$(docker inspect -f '{{.Config.Image}}' syncloud-etcd-e0)" --name=e0 --data-dir=/data/etcd \
    --force-new-cluster --listen-client-urls=http://127.0.0.1:2379 --advertise-client-urls=http://127.0.0.1:2379
  docker start syncloud-etcd-e0
  ```

  The controller then removes the stale members and adds them back as learners.

## [0.2.2]

### Changed

- **Nodes connect through port 443.** Agents now reach the controller through Traefik at `agent.<your domain>:443`, then the controller's IP on 443, and only then on port 7443. A firewall or provider that blocks 7443 no longer stops a node from joining: the port that serves the dashboard is enough. Traefik passes the connection through without decrypting it, so agents still prove who they are with their own certificates. Nodes that already joined get the new addresses the next time they connect, without re-joining. The controller's own agent keeps connecting directly, so a Traefik problem can't cut it off. Without a base domain, agents use 7443 as before.
- The join script's step 5 tries every address and shows which answer. `syncloud-agent check-gateways` does the same on a node at any time.
- The join script shows the agent's full error lines, and when the agent doesn't connect, it names the likely cause: a blocked port, nothing listening, or a certificate problem.

### Upgrading

- `agent` under your base domain is now reserved for the platform. A service already using `agent.<your domain>` stops receiving HTTPS traffic on it; move it to another name.
- Upgrade the controller first. Nodes pick up the new addresses once their agent is upgraded and reconnects.

## [0.2.1]

### Changed

- **Adding a node shows what's happening.** The join script now runs in six numbered steps, each with its time: it checks the controller, installs Docker (showing its output), installs nftables, downloads the agent with a progress bar, joins, and checks that the controller's agent port is reachable. It then streams the agent's log until the agent connects. Downloads have timeouts and retries, so an unreachable controller fails fast with a reason instead of hanging. If the agent doesn't connect within 90 seconds, the script says which ports to open. `--quiet` shows only the steps. The **Add node** dialog follows the new server live, from joined to connected to **Ready**, with a timer and hints when it takes long.
- **A new setup page.** First-run setup is now a wide, four-step wizard: verify the server, the workspace, the root account, and a review. A step rail shows progress, and a preview shows the header and browser tab. The password field shows its strength and what it still needs. The review sums up every step, with links back to edit it. An error from the server sends you back to the step it belongs to. On phones, the rail becomes a row of step numbers.

## [0.2.0]

### Added

- **Workspace branding.** Setup asks for a workspace name, and optionally a browser title and a logo. **Settings › General** changes them later. The name shows in the header, on the sign-in page and in alert emails. The logo is a square PNG, JPEG or WebP up to 512 KB, and the browser icon is made from it. Unset values keep SynCloud's name and logo. From the CLI: `synctl settings branding get|set`.
- **Email settings.** **Settings › Email** holds one SMTP server (STARTTLS, TLS or none) with a test button. Email channels now need only recipients. Alert emails come in HTML with your logo and name, plus plain text. From the CLI: `synctl settings smtp get|set|test|disable`.
- **System alerts, on by default.** New rule types: node overload (CPU, memory or disk), database failover, database health, system component down, backups failing, certificate expiring, and controller disk filling up. A new install, or an existing one on upgrade, gets a set of System rules that email the root user through an **Admins** channel once email is set up. They can be edited or disabled, and **Restore defaults** brings back deleted ones. Node-offline alerts say how many tasks moved to other nodes.
- **Reminders.** A firing alert is sent again every **Remind every** hours (the System rules default to 12, 0 = never).
- **The recovery key is kept on the controller.** The root user can open it at any time under **Settings › Backups › Recovery key**, or with `synctl backups recovery-key show`. Installs from before can't show their old key: **Create recovery key** (`synctl backups recovery-key create`) makes a new kept key and re-keys the backups in S3 so it opens them all. Nothing is re-encrypted, so services and data aren't affected.

### Changed

- Email channels created before this release keep their own SMTP server. New ones use **Settings › Email**.

### Upgrading

- On first start, the System alert rules and the **Admins** email channel (the root user's address) are created. Add an SMTP server under **Settings › Email** to receive them.

## [0.1.9]

### Added

- **Registry images in S3.** The built-in registry can keep its images in an S3 bucket instead of on the controller's disk. Switching copies every image through a temporary registry and checks the copy before the registry moves. Pushes pause during the copy; pulls keep working. After leaving the controller's disk, the images are deleted from it. Nodes download layers from the bucket directly. Switching back to disk works the same way, and an old S3 location is kept for you to delete. In the dashboard: **Registry › Storage**. From the CLI: `synctl registry storage get|set`.

### Changed

- Registry garbage collection now runs a dry run first. It refuses to delete anything if the dry run would keep no images while repositories still have tags, which protects against storage that lists objects wrongly.
- An S3 endpoint the registry uses can't be deleted. Editing its credentials restarts the registry with the new ones.

## [0.1.8]

### Added

- **Restore PostgreSQL from another server's WAL-G archive.** A new managed database can be built from an archive a server outside SynCloud wrote to S3: point it at the endpoint, bucket and prefix (plus the server's `WALG_LIBSODIUM_KEY` if the archive is encrypted) and restore to the archive's end or to a moment. The new database runs the archive's PostgreSQL version, gets SynCloud's own superuser, replication and app passwords, makes the app user the owner of its app database, and archives under its own prefix. The source archive is only read. The old server's configuration files are set aside, so libraries and paths only it had don't stop the restore. In the dashboard: **Databases › Restore from another server**. From the CLI: `synctl db archive` and `synctl db restore-archive`.

### Fixed

- Restoring a SynCloud database whose backups use a different S3 endpoint than the restored database's own no longer mixes up the two endpoints' credentials.

### Upgrading

- The managed PostgreSQL images are now `17-r3` and `18-r2` (new restore scripts). PostgreSQL members move to them one at a time, replicas first, with a switchover before the primary, as for any setting that needs a restart.

## [0.1.7]

### Added

- **Image updates for services that run a ready-made image** (**Deploy › Image updates**):
  - **Deploy new pushes automatically** watches the image's registry and deploys a new push of its tag: within seconds for the built-in registry, every 5 minutes (or 1 minute to 1 hour) for others. **Check now** checks at once.
  - **Deploy webhook:** a secret URL for CI to call after `docker push`, with any registry. It answers `202` when a deployment starts and `200` when the tag hasn't changed.
  - Deployments started this way show **New image push** as their trigger. A locked environment, or one that deploys by hand, isn't deployed to.
  - From the CLI: `synctl services auto-deploy on|off|check|webhook|get`.

### Fixed

- **Redeploy now deploys the newest push of the image's tag.** Before, nodes pulled an image only when they didn't have it yet, so after the first deploy a moved tag (`:latest`, `:main`, `:v2`) was never pulled again: a redeploy restarted the old image, and nodes could run different builds under the same tag. Each revision now records the exact image its tag pointed to (its digest), and every node runs exactly that. Changing a variable or setting keeps the image; a new image, a redeploy or an image update moves to the newest push. A rollback returns to the exact old image. The service page shows the digest next to the image.
- A new image that doesn't exist in its registry is refused when it's set, instead of failing on the nodes.

### Upgrading

- Running services keep their image until their next redeploy, image change or image update; from then on they're pinned to a digest. If a registry can't be reached, deploys go ahead with the image as it is on the nodes.
- Private registries need their credentials under **Registry › Upstreams** for checking tags, as for pulling.

## [0.1.6]

### Added

- **Override a service's command in the dashboard.** The service's **Deploy** tab and the New Service wizard have a **Command** setting: the image's own (default), a shell line (`node worker.js`), or exact arguments with an optional entrypoint. One image can now run several services — a web server, a worker, a scheduler — each with its own command. Saving rolls out a new revision.

## [0.1.5] - 2026-10-10

### Changed

- **CPU and memory are shared by default; reserving is a choice.** Before, every task's CPU and memory were set aside on its node, used or not. A node whose apps used 6% CPU could still count as full and refuse new tasks (`cannot place task: no node fits (1 not enough CPU)`), leaving services degraded and deploys stuck. Now each task's CPU and memory are either:
  - **Shared** (the default): what the task is expected to use. CPU never stops a task from being placed; when a node is busy, tasks get CPU in proportion to their `cpu`. Memory goes to a node with that much really free.
  - **Reserved**: set aside on the node as before, and kept for the task when the node is busy or memory runs low.

  Choose under the service's **Placement › Resources**, in the spec (`"cpuMode": "reserved"`, `"memoryMode": "reserved"`), or with `synctl services run … --reserve-cpu --reserve-memory`. Database members reserve their memory and share their CPU.
- A rollout no longer waits for room its old tasks are about to free.
- Node pool autoscaling and the pool view count a node's CPU and memory as reserved or really used, whichever is more.
- Tab rows stay on one row. When the tabs don't fit, arrows appear at the clipped end, a mouse wheel scrolls the row sideways, and the selected tab stays in view without the page jumping. Arrow keys move between tabs.

### Fixed

- Some tabs crashed with "Cannot read properties of null (reading 'map')" when a list was empty (for example a group with no members). The API now always sends empty lists as `[]`.
- A tab or page that fails to load now shows the error with **Try again** in its place. Before, the whole page went blank; now the tabs and the rest of the dashboard keep working, and switching tabs clears the error.

### Upgrading

- Existing services become **shared** with the CPU and memory they had. Services waiting with "not enough CPU" are placed once the controller is upgraded. To keep a service's old guarantee, set it to **Reserved** (this rolls out a new revision).
- Running containers are not restarted. Service tasks get their CPU weights in place when their agent reconnects after the upgrade; database members get theirs the next time they're updated.

## [0.1.4] - 2026-10-10

### Changed

- **Every dialog looks and works the same.** Each dialog has a title bar, a body that scrolls on long content, and its buttons in a footer that stays in place. An **Esc** button in the top-right corner closes it, as the Esc key does.
- **Themed dropdowns instead of the browser's own.** Every select in the dashboard now matches the rest of the UI and works from the keyboard (arrows, Enter, Esc, type to jump). Lists longer than ten get a search box. Fields that suggest values (IAM actions, branches, registry hosts, security group peers, database access) show a themed suggestion list that filters as you type.
- Traffic charts, the Overview, the traffic map and the request list show your services' traffic only. The platform's own requests, most of them the dashboard polling its API, are left out. To see them, choose **syncloud (platform)** in the request log, or use the Metrics Explorer.

### Fixed

- **Request counts were wrong.** The uptime monitor checks each service through Traefik every 15 seconds, and those checks were counted as the service's requests. An idle service showed about 0.07 req/s, its latency was the checks' latency, and an app without a `/` page showed nearly 100% 4xx. The checks now take a separate route to the app, so they're no longer counted in charts, alerts, autoscaling or the request log.
- **Requests through custom domains were missing** from the traffic charts, alerts and request-rate autoscaling. In the request log they were filed under the platform (`syncloud/system/dom-…`). They now count for the service the domain points to.
- Hover cards and dropdowns opened from a dialog appeared behind it.

### Upgrading

- Metrics already stored keep the old counts, so charts are accurate from the time the upgraded controller starts.
- Traefik's generated configuration (**Network › Traefik**) lists a `…_probe` router and service next to each service route. These carry the uptime checks; leave them alone.

## [0.1.3] - 2026-10-09

### Fixed

- The first PostgreSQL database never started on an installed server ("waiting for the PostgreSQL image: … read-only file system"): the controller downloaded the image into `/usr/local/lib/syncloud/downloads/images`, which its systemd sandbox makes read-only. It now downloads and unpacks under `/var/lib/syncloud/images`; archives placed by hand in either directory are used.
- On a single-server cluster, a Valkey or PostgreSQL database with replicas stayed **degraded** forever (`cannot place data 1: no node fits`): replicas had to go on another node, and there was none. They now share the node when no other may run them, as Sentinels already did, and the database page and `synctl db get` note that all members are on one node.

## [0.1.2] - 2026-10-09

### Added

- **Public databases take TLS and plain connections.** A public Valkey or PostgreSQL database gets two ports of its own, from 21000–21999 (`--public-db-ports`): read-write and read-only. Each takes TLS (`rediss://`, `sslmode=require`) and plain (`redis://`, `sslmode=disable`) connections, so a plain connection now reaches the right database too.
- **Require TLS**, per database (**Connectivity**, or `synctl db network NAME --require-tls on`), refuses plain connections.
- The **Connect** panel and `synctl db credentials` show the TLS and plain URLs with the database's ports, and a ready `redis-cli` or `psql` command.

### Changed

- Clients that send no host name (SNI) now get the platform's Let's Encrypt certificate instead of Traefik's self-signed one. `redis-cli --tls` works without `--sni`, and so do older PostgreSQL clients.
- The shared ports 6379 and 5432 still work as before: TLS only, for clients that send SNI.

### Fixed

- After a controller restart, public database endpoints served Traefik's self-signed default certificate (`certificate verify failed`) until a database's network settings changed: the certificate list was built before the database manager started. Their firewall ports had the same start-up gap.
- PostgreSQL clients built on libpq 17 or later couldn't connect over TLS through Traefik (`SSL error: no application protocol`): Traefik didn't accept their `postgresql` ALPN protocol.

### Upgrading

- Public databases get their two ports when the upgraded controller starts. Their old addresses keep working.
- If a cloud firewall sits in front of your servers, allow **21000–21999/tcp** from your clients. SynCloud opens the ports in the servers' own firewall.
- Turning a public endpoint on or off restarts Traefik for a moment, because ports are added or removed (as for public service ports).

## [0.1.1] - 2026-10-08

### Fixed

- The Valkey guide's `redis-cli` command for public endpoints failed with `certificate verify failed`: redis-cli sends the host name (SNI) only with `--sni`. The docs and the dashboard now show a working command, and say that public endpoints need TLS with SNI.
- Setup's recovery key check didn't say that dashes aren't counted, so typing the last group with its dash never matched. The check now accepts the characters with or without dashes, or the whole key, and the installer prints the 6 characters to type.
- The installer ignored `--version` (and failed to find the latest release) because reading `/etc/os-release` replaced its `VERSION` setting. The `install.sh` of the 0.1.0 release has been replaced with the fixed one.

## [0.1.0] - 2026-10-08

The first public release.

### Platform

- One controller (Go, SQLite, embedded dashboard) and an agent per node. Nodes join with a one-line command, talk to the controller over mutual TLS, and share a WireGuard private network with a managed nftables firewall.
- Installer with preflight checks, Docker setup, checksum-verified downloads from GitHub releases, and an sslip.io domain with Let's Encrypt certificates out of the box.
- In-place controller and agent upgrades with automatic rollback; encrypted controller backups to S3; restore and move to a new host.

### Apps

- Projects, environments and services from an image or a Git repository (Dockerfile, Nixpacks or static), with the built-in registry and BuildKit.
- Rolling deploys with health checks, draining and a circuit breaker; a deployment history with changes, timelines and triggers; rollbacks (optionally with pre-deploy jobs), redeploy and cancel; a rollback window.
- Release commands before and after each deploy (migrations, smoke tests); after-build checks; build commands and encrypted build variables.
- Scheduled and one-off jobs, `synctl run` and `synctl exec`.
- Generated addresses with labels, custom domains (shared by path, prefix stripping, redirects), and public TCP/UDP ports with allow-lists.
- Target-tracking autoscaling (CPU, memory, requests, latency), placement, node pools with Hetzner, DigitalOcean or webhook autoscaling, and edge nodes.
- Environment deploy locks, auto-deploy switches, cloning, and deleting everything in an environment or project.

### Data

- Managed PostgreSQL 18 and 17: Patroni failover, replicas, replication modes, add-ons (pgvector, TimescaleDB, PostGIS, pg_duckdb, pg_cron…), curated parameters, WAL-G backups with point-in-time restore, and a pgAdmin-like explorer, console, roles and privileges editor. The images ship inside the release.
- Managed Valkey (Redis-compatible) with Sentinel failover and memory and replica autoscaling.
- S3 endpoints, a bucket browser, and bucket bindings for services.

### Observability and security

- Metrics, logs, traffic insights, health checks and incidents for every service and node; alert rules to webhooks, Slack, Discord, Telegram and email.
- IAM: users, service accounts, groups, roles, JSON policies, MFA, access keys and an audit log.
- Security groups between containers, Traefik middlewares, and host firewall policies.

### Install

```sh
curl -fsSL https://github.com/ridoysheikh/syncloud/releases/download/v0.1.0/install.sh | sudo bash -s -- --version 0.1.0
```

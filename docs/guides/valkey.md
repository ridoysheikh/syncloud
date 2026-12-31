# Valkey (Redis-compatible)

[Valkey](https://valkey.io) is the BSD-licensed continuation of Redis: same protocol, same commands, same client libraries. Each database gets its own containers, volumes and password.

## Create one

**Databases → New database → Valkey**, or:

```sh
synctl db create cache -p shop --replicas 1 --max-replicas 3
synctl db create sessions --memory 256 --max-memory 2048 --access project:shop --public   # standalone, public
synctl db credentials cache
```

The wizard's steps are Engine, Database (name, standalone or project), Capacity (memory and replicas, both can autoscale), Data (persistence, eviction, nodes) and Network.

## Connect

| Database | Read-write (the primary) | Read-only (the replicas) |
| --- | --- | --- |
| in a project | `<db>.<env>.<project>.syncloud.internal:6379` | `<db>-ro.<env>.<project>.syncloud.internal:6379` |
| standalone | `<db>.db.syncloud.internal:6379` | `<db>-ro.db.syncloud.internal:6379` |

The user is `default`. Find the password under **Connect → Show password** or with `synctl db credentials` (which is audited). Administration commands (`CONFIG`, `ACL`, `SHUTDOWN`, …) are reserved for the platform.

### Who may connect

The **access list** works like a cloud security group for the database. Its entries are:

- `project:shop`: every service of a project;
- `environment:shop/production`: every service of one environment;
- `service:shop/production/api`: one service;
- `group:shop/backend`: the members of a security group;
- an IP address or CIDR, or `cluster` (every node).

```sh
synctl db network sessions --add-access environment:billing/production
```

Changes apply within seconds, without restarts.

### From outside the cluster

Turn on the **public endpoint**, and the database gets two ports of its own on the controller and the edge nodes, from 21000–21999: one read-write (the primary) and one read-only (the replicas, or the primary when there are none).

```sh
synctl db network sessions --public on --allow 203.0.113.0/24
synctl db credentials sessions        # publicUrl, publicPlainUrl, … with the ports
redis-cli --tls -u 'rediss://default:<password>@sessions.db.<base-domain>:21000'   # TLS
redis-cli -u 'redis://default:<password>@sessions.db.<base-domain>:21000'          # plain
```

Each port takes **TLS and plain** connections. The dashboard's **Connect** panel lists both URLs and a `redis-cli` command to copy.

- **TLS:** Traefik terminates TLS with the database's Let's Encrypt certificate. A client that sends no host name (SNI), such as `redis-cli` without `--sni`, gets the platform's certificate instead, which still verifies, so no extra flags are needed.
- **Plain:** a plain connection sends the password and your data unencrypted. Use it only from networks you trust, and limit the allowed addresses. To refuse plain connections, turn on **Require TLS** under **Connectivity**, or run `synctl db network sessions --require-tls on`.
- **Shared port:** the older address `<db>.db.<base-domain>:6379` still works for TLS clients that send SNI.
- **Traefik restart:** turning the endpoint on or off restarts Traefik for a moment, because the ports are added or removed.
- **Choose the ports:** under **Connectivity → Public ports**, or `synctl db network sessions --port 16379 --read-port 16380`. Any free port outside the automatic ranges works, apart from the [reserved ones](domains-and-ports.md#which-ports-can-be-chosen). `--auto-ports` goes back to automatic ones.

If a cloud firewall sits in front of your servers, allow 21000–21999/tcp from the client addresses. With your own base domain, point `*.db.<your-domain>` at the controller or the edge nodes.

- **`certificate verify failed`**: the certificate is still being issued, in the first minute after turning the endpoint on.
- **`Protocol error, got "H"`** or **`I/O error`** with `redis://`: you used the shared port 6379, which is TLS only, or the database requires TLS. Use its own port, or `rediss://`.

## Failover and autoscaling

- **Failover:** with replicas, three Sentinels on different nodes watch the primary. If it stops answering for 5 seconds, the most up-to-date replica is promoted, and clients only need to reconnect.
- **One server:** members go to different nodes when there are enough. On a single-server cluster they share the node: replicas still serve reads and take over when a container fails, but not when the server is lost. The database page says so.
- **Memory** (`maxmemory`) scales online: +50% above 85% used, −25% after 30 minutes under 40%.
- **Memory is shared** by default: members take what their node really has free, and memory grows only while it has room. [Reserve it](scaling.md#size) for a database that must always be able to use its size. CPU is always shared.
- **Read replicas** follow read CPU (60% of a core by default): one more after a minute above, one fewer after 10 minutes under half.

The **Autoscaling** tab lists every change with its reason.

## Across regions

When servers are in [regions](../operations/nodes-and-pools.md), the primary and a replica live in the home region, in different zones, and further replicas go to the regions you choose (`--home-region`, `--regions`).

- A replica at home is promoted first; one elsewhere only when home has none left. Turn that off with `--failover-across-regions=false`.
- A takeover needs two of the three Sentinels alive. With servers in three regions, one Sentinel goes to each; with two regions, losing the home region cannot be survived, and the database page says so.
- A takeover elsewhere loses the writes the distant replica had not received.
- Adding regions moves nothing. The database page offers **Move to** for a replica or Sentinel that is elsewhere than asked (`synctl db replace-member NAME m2`).

## A lost server

By default a database whose servers are all lost waits for them. With `synctl db update NAME --restore-after 15` it is loaded from its last snapshot on another server after that long: writes of about the last 5 minutes are lost, and a cache starts empty. The old server's data is kept.

## Persistence

| Setting | A crash loses |
| --- | --- |
| `aof` (default): append-only file, fsync every second | at most about 1 second of writes |
| `rdb`: snapshots every 1–60 minutes | writes since the last snapshot |
| `none`: memory only, a pure cache | everything on that member |

After a crash or power cut, a half-written end of the append-only file (at most 1 MiB) is cut before the member starts, and the cut bytes are kept in its volume as `aof-cut-<time>`. Larger damage keeps the member stopped: its logs name the file.

Data lives in node-local volumes, and deleting the database deletes them.

## Snapshots

With [recovery storage](../operations/backup-restore.md#recovery-storage) set up, every database with persistence is copied there within 5 minutes of a write; nothing is copied while nothing is written. The newest 12 copies are kept, and older ones thinned to one per 6 hours, each encrypted with the database's own key. If a copy takes more than a minute, the next waits ten times as long; the **Backups** tab shows the interval. A cache with persistence `none` is not copied.

The database's **Backups** tab lists the snapshots, takes one now, loads one into a new database, and changes the settings:

| Setting | Choices |
| --- | --- |
| **Store snapshots in** | the recovery storage (default), or an S3 connection and bucket of the database's own, in `syncloud-valkey/<database id>/` |
| **Keep one older copy per** | 1–168 hours (default 6) |
| **Older copies to keep** | 1–500 (default 28), besides the newest 12 |
| **Off** | no new snapshots. Those taken stay, and you can load them by hand |

- **A new place** gets a snapshot right away. The earlier ones stay where they were; the new database restore and the list use the new place once it has one.
- **Disaster recovery** finds a bucket of its own too: its S3 connection is in the controller backup. With backups off, a recovery loads no old snapshot by itself.
- With backups off, the database shows as **at risk** under disaster recovery, and a [planned move](../operations/backup-restore.md) can't start until backups are on again.
- An S3 connection a database backs up to can't be deleted.

```sh
synctl db snapshots cache                       # what there is
synctl db backup now cache                      # take one now (also: synctl db snapshot cache)
synctl db backup config cache --endpoint offsite --bucket valkey-copies --every 2 --keep 84
synctl db backup config cache --recovery-storage
synctl db backup config cache --off
synctl db create cache-copy --from-snapshot cache                       # the newest
synctl db create cache-then --from-snapshot cache --snapshot snap-20261129T060000Z.svk
```

A snapshot holds every logical database (`SELECT 0`–`15`). It loads into a **new** database once it runs. A key expires at the moment it would have expired in the original, so one that has expired by then isn't loaded. The copy reads keys one after another, so it is **not one instant across keys**: a key written while the copy runs may be from before or after the change. Loading is tried again for a while if it fails, and the database's events say how many keys were loaded.

## Explorer and console

On the database's page:

- **Explorer:** browse keys by pattern and type; view and edit strings, hashes, lists, sets and sorted sets; set TTLs.
- **Console:** run commands. They're audited; blocking and administration commands are refused.
- **Metrics:** ops/s, memory, hit rate, evictions, replication lag.

```sh
synctl db keys cache 'user:*'
synctl db cmd cache HGETALL user:1
synctl db metrics cache --range 6h
```

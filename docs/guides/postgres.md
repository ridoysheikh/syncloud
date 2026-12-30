# PostgreSQL

Managed PostgreSQL 18 or 17, each database on its own containers and volumes, with replicas, automatic failover ([Patroni](https://patroni.readthedocs.io)), optional extensions, backups and point-in-time restore.

## Create one

**Databases → New database → PostgreSQL**, or a project's **Databases** tab. Or:

```sh
synctl db create orders --engine postgres -p shop --memory 1024 --replicas 1
synctl db credentials orders          # URLs, user and password
```

A database is either:

- **in a project environment:** it follows the project's allowed nodes, and its environment can connect by default;
- **standalone** (`--standalone`): not tied to a project. You choose who may connect, like a cloud-managed database.

Names are unique in the cluster.

> **Where the image comes from.** Nodes pull the managed PostgreSQL image from Docker Hub ([`ridoysheikh778/syncloud-postgres`](https://hub.docker.com/r/ridoysheikh778/syncloud-postgres)), pinned by digest, so every node that runs a database needs to reach Docker Hub. The first database on a node takes a little longer while it downloads about 500 MB. For servers without access, copy the images into a registry they can reach and name them in `/etc/syncloud/controller.env`: `SYNCLOUD_POSTGRES_IMAGE=18=<image>,17=<image>`. The image is built for x86-64 nodes.

## Connect

| URL | Goes to |
| --- | --- |
| `url`: `orders.<env>.<project>.syncloud.internal:5432` | the primary (reads and writes) |
| `readUrl`: `orders-ro.…:5432` | the replicas, or the primary when there are none |
| `haUrl`: every member, with `target_session_attrs=read-write` | whichever member accepts writes; the driver finds it itself, so it reconnects faster |

Apps connect as `app`, which owns the database `orders` (a `-` in the name becomes `_`). `app` isn't a superuser, but it has `pg_monitor`. Paste the URL from `synctl db credentials` into the service's variables, for example as `DATABASE_URL`.

**Who may connect** is the database's **access list**, under **Connectivity**: projects, environments, services, security groups, IPs or CIDRs. A project database starts with its own environment on the list ([Valkey › access list](valkey.md#who-may-connect) explains the entries; they're the same).

```sh
synctl db network orders --add-access environment:billing/production
synctl db network orders --public on --allow 203.0.113.0/24     # a public endpoint
```

The public endpoint gives the database two ports of its own, from 21000–21999: read-write and read-only. `synctl db credentials orders` prints the URLs. Each port takes:

- **TLS:** `sslmode=require`, `verify-full`, and PostgreSQL 17's direct TLS (`sslnegotiation=direct`). Clients that send no host name (SNI) work too.
- **Plain:** `sslmode=disable`. It sends the password and data unencrypted, so use it only from trusted networks. **Require TLS** under **Connectivity** (`synctl db network orders --require-tls on`) refuses plain connections.

The older shared address `orders.db.<base-domain>:5432` still works for TLS clients that send SNI (libpq 14 or later). Turning the endpoint on or off restarts Traefik for a moment. If a cloud firewall sits in front of your servers, allow 21000–21999/tcp.

To use ports of your own choice instead, set them under **Connectivity → Public ports**, or run `synctl db network orders --port 15432 --read-port 15433`. Any free port outside the automatic ranges works, apart from the [reserved ones](domains-and-ports.md#which-ports-can-be-chosen). `--auto-ports` goes back to automatic ones.

## Size and replicas

| Setting | Notes |
| --- | --- |
| **Memory** | sets `shared_buffers` (25%), `effective_cache_size` (75%) and `max_connections` (about one per 8 MiB, 50–500) |
| **Memory mode** | **shared** (default): members use what their node really has free. **reserved**: their memory is set aside ([Size](scaling.md#size)) |
| **Read replicas** | 0–5. They stream from the primary on other nodes and serve `readUrl`. |
| **CPU** | per member, shared: it weights the member under contention but never blocks placement |

Members run on different nodes when there are enough. On a single-server cluster they share the node, which protects against a failed container but not a lost server; the database page says so. A database without replicas is a single server: if its node goes down, the database is down until the node returns. Its data stays on the node.

## Failover

Patroni holds its leader lock in an etcd that SynCloud runs for all databases. When the primary stops responding, the most up-to-date replica is promoted, usually within about 30 seconds, **without needing the controller**. The `url` and `readUrl` addresses follow, also while the controller is down (each node then asks the members which one is the primary, and moves the address after about 15 seconds without the controller), and the old primary rejoins as a replica. Drivers that accept several hosts can use `haUrl` to reconnect a little faster.

**Failover** on the database page performs a planned switchover, for example before node maintenance.

### Replication modes

Set these in the wizard or on the **Configuration** tab. Changes apply without restarts.

| Mode | A failover can lose… |
| --- | --- |
| **Asynchronous** (default) | the last moments of writes |
| **Synchronous** | nothing; with no replica left, writes continue unprotected |
| **Synchronous, strict** | nothing; writes stop rather than continue without a replica |

```sh
synctl db replication orders                                   # what the primary sees: lag, slots
synctl db replication set orders --mode sync --sync-replicas 1
```

## Across regions

When servers are in [regions](../operations/nodes-and-pools.md), the primary and a replica live in the home region, in different zones, and further replicas go to the regions you choose (`--home-region`, `--regions`). `readUrl` uses the nearest replica.

The first primary of a new database is in the home region too: copies elsewhere start once it runs, or after 10 minutes if the home region never comes up.

- Copies outside the home region are never synchronous, and a replica at home is promoted first. A distant one takes over only when home has none left; turn that off with `--failover-across-regions=false`. These change without restarting anything.
- A takeover needs etcd to keep its majority: with its three members in three regions, losing one region is survived. With two, the database page says when it would not be.
- A takeover elsewhere loses the writes the distant replica had not received. When the old primary returns, it rejoins as a replica and its extra writes are discarded; the failover event says how far behind the new primary was.
- Adding regions moves nothing. The database page offers **Move to** for a replica that is elsewhere than asked (`synctl db replace-member NAME m2`).

## A lost server

A database with no replica left is down while its server is. By default SynCloud waits for it, and nothing is lost if it returns. With `synctl db update NAME --restore-after 15` it is restored on another server from the archive once the server has been gone that long: writes of about the last minute are lost. The old server's data is kept, and its copy stays stopped when it returns.

## Add-ons

A new database is plain PostgreSQL. Enable extensions when you need them, in the wizard, on the **Configuration** tab, or with `synctl db addon enable orders vector`. Then run `CREATE EXTENSION` in the databases that use them: as `app` in the **Console** or any client, or with the **Install** button under **Explorer** → the database → **Extensions** (`synctl db extension install`). `app` can create every extension in the table below and PostgreSQL's own contrib modules the platform offers; anything else needs the superuser, which the platform keeps.

| Add-on | For |
| --- | --- |
| `vector` | pgvector: embeddings and similarity search |
| `timescaledb` | TimescaleDB (Apache edition): hypertables and time functions |
| `postgis` | geospatial types and indexes |
| `pg_duckdb` | DuckDB for analytical queries and Parquet files |
| `pg_cron` | scheduled SQL |
| `pg_partman` | partition management |
| `hypopg` | hypothetical indexes |

The contrib modules (`pg_trgm`, `pgcrypto`, `citext`…) are always available. Add-ons with a library (`timescaledb`, `pg_duckdb`, `pg_cron`) restart the members one at a time when enabled.

## Parameters

About 50 curated settings (memory, parallelism, planner, WAL, timeouts, autovacuum, logging…) can be changed. Values are checked before they're saved. Settings that need a restart roll through the members, replicas first.

```sh
synctl db settings orders                          # every parameter with its live value
synctl db config set orders work_mem=64MB statement_timeout=30s
```

---

More: [Administration: roles, privileges, SQL console](postgres-admin.md) · [Backups and point-in-time restore](postgres-backups.md)

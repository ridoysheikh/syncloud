# Backup and restore (the controller)

The controller's state (projects, services, secrets, certificates, users, history) lives in one SQLite database. Back it up to S3; a restore brings the whole cluster's control plane back, on the same server or a new one.

Databases you create are backed up separately ([PostgreSQL backups](../guides/postgres-backups.md)).

## Recovery storage

The controller's backup destination is also the **recovery storage**: once it is set up, everything is backed up there by itself.

| Data | Where, under your folder | When |
| --- | --- | --- |
| Controller | `syncloud-<time>.synbak` | hourly, and soon after a database is created or deleted or an S3 connection changes. Without a standby, also within 5 minutes of any change in the audit log (`…-change.synbak`, the newest 12 kept) |
| PostgreSQL | `syncloud-pg/<database id>/` | continuously ([PostgreSQL backups](../guides/postgres-backups.md)) |
| Valkey with persistence | `syncloud-valkey/<database id>/` | within 5 minutes of a write; the newest 12 kept, and 28 older ones, one per 6 hours; each database can change this, use a bucket of its own or turn it off ([Valkey](../guides/valkey.md#snapshots)) |
| Built-in Git server | `syncloud-git/` | daily, the newest 7 kept; and within 5 minutes of a push, the newest 6 of these kept |
| Registry images | `syncloud-registry/` | moved there once ([S3 storage](../guides/storage.md#registry-images-in-s3)) |

Metrics and log history are not backed up.

Give it at setup (the **Recovery** step), or later under **Settings → Backups**. Use storage **outside these servers**: SynCloud warns when it runs on the cluster, and doesn't move the registry there. Give each cluster **its own folder**: one that already holds another cluster's backups is refused, because they would be deleted over time. Keys entered by hand are saved as an S3 connection named `recovery`.

After you upgrade, databases that had no backups get them one at a time. A PostgreSQL database with a single server **restarts once** for this. Databases with their own backup settings keep them. A database you turned backups off for stays off (`synctl db create … --no-backup`, or `synctl db backup config NAME --off`) and is shown as at risk. The registry's images move to the recovery storage once; if you move them back to disk, they stay there.

**Settings → Disaster recovery** (`synctl protection`) lists everything that holds data as **protected**, **at risk** (with the reason) or **not needed** (a Valkey cache without persistence). The **Data at risk** alert tells you when something stays at risk for an hour.

### What to keep off the servers

Write these down and keep them somewhere else. The Backups and Disaster recovery pages list them:

- the S3 address, region, bucket and folder;
- the access key ID **and its secret** (the secret isn't shown again);
- the recovery key.

Every other key is inside the encrypted controller backup, which only the recovery key opens.

### Deleted databases

Deleting a database keeps a record of where its backups are, with its key (sealed), until you purge it. Places it backed up to earlier (after you turned its backups off, moved them, or changed the recovery storage) are listed too. An S3 connection that holds kept backups can't be deleted until they are purged.

Restoring one takes the right to read that database's credentials (`database:GetDatabaseCredentials`).

```sh
synctl db kept                                  # what is kept
synctl db kept restore kept_abc123 orders -p shop          # PostgreSQL
synctl db create sessions-back --from-kept kept_def456     # Valkey
synctl db kept purge kept_abc123 --yes          # forget the key; its S3 objects can't be opened any more
```

## Configure backups

**Settings → Backups**. Choose an **S3 connection** registered under **Storage** (recommended): backups read its keys at every run, so when you rotate the key on the connection, backups, the registry and PostgreSQL all use the new one. A connection used by backups can't be deleted. Or enter an endpoint and keys only for backups. A key rotated at the provider must then be entered again here, and until it is, every backup fails with "the secret access key does not belong to access key ID …".

With keys entered by hand, from the CLI:

```sh
synctl backups config set --endpoint https://s3.example.com --region eu-central-1 \
  --bucket backups --prefix syncloud/prod --access-key-id AK… --secret-access-key …
```

- **Requests:** a cluster where nothing changes sends no more than before: copies are made only when something was written.
- **Schedule:** hourly by default (`--interval`). The newest 48 are kept (`--retain`), and also the newest backup of each of the last 30 days (`--retain-days`, `-1` for none).
- **Contents:** one encrypted bundle holding a consistent database snapshot, the cluster CA, the registry and Traefik keys, the controller's settings (`/etc/syncloud/controller.env`), the release that made it, and the master key wrapped by your **recovery key**.
- **Registry images are not in the bundle.** On the controller's disk, they are lost with the server. Rebuild or re-push them after a restore. [Keep them in S3](../guides/storage.md#registry-images-in-s3) and the restored registry has them all.
- **On demand:** `synctl backups run` backs up now. `synctl backups download -f file.synbak` saves a copy without S3.

The header warns until backups run, and again when they fail.

> Without the recovery key (`SYNRK-…`), a backup can't be opened. It is shown once, at install, and isn't stored on the controller, so keep it offline. No dashboard page, API call or `synctl` command can show or change it: it is managed only on the controller host, as root.

### Rotate the recovery key

Run this on the controller host. The controller keeps running:

```bash
sudo syncloud-controller recovery-key rotate
```

It makes a new key and shows it once. Save it before you close the terminal. It then re-keys the backups in S3 so the new key opens them all, and the old key no longer does. Nothing is re-encrypted, and services and data aren't affected. The next backup uses the new key without a restart. Downloaded `.synbak` files still need the key that was current when they were made.

- `sudo syncloud-controller recovery-key verify` checks that a key (typed, not echoed) opens this install. Use it to test an offline copy.
- `sudo syncloud-controller recovery-key rekey` retries the re-keying if S3 couldn't be reached during a rotation. It needs no key.
- **Settings → Backups** shows when the key was last set, never the key itself.

## Recover a lost cluster

When the controller's server is lost, one command on a new server brings the cluster back. You need only the **S3 access** (address, bucket, access key ID and secret) and the **recovery key**.

```sh
curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install.sh | sudo bash -s -- \
  --restore --s3-endpoint https://s3.example.com --s3-bucket backups --s3-access-key-id AK…
```

It asks for the S3 secret and the recovery key (neither is shown), finds the newest backup the key opens, shows its date and origin, and asks you to confirm. Then it restores the controller and starts it. Sign in as before; there is no setup.

| Option | Meaning |
| --- | --- |
| `--s3-prefix FOLDER` | only when the bucket holds more than one cluster (the installer says so) |
| `--s3-secret-key-file`, `--recovery-key-file` | unattended runs (or `$SYNCLOUD_BACKUP_SECRET_ACCESS_KEY`, `$SYNCLOUD_RECOVERY_KEY`) |
| `--restore-file FILE.synbak` | start from a downloaded backup; the storage access inside it is used |
| `--yes` | don't ask to confirm |
| `--take-over` | needed when the old controller was still active in the last 5 minutes |
| `--drill` | rehearse (below) |

Use a server that isn't already part of a cluster: a former worker is refused until you remove its agent (`syncloud-agent uninstall --purge`). A failed restore leaves the server without a controller, so you can run the command again. Running it again after a crash carries on.

### What happens by itself

The controller first takes over the storage, so the old one can no longer write to it. Everything that acts on data or on the outside world is held, and released as it comes back:

1. The new address is written to the storage. Workers that can no longer reach the old controller read it there and switch, usually within a few minutes.
2. DNS records that SynCloud made at a connected provider move to the new address.
3. Databases come back **under the same names, hosts and passwords**. Where a worker still has a database's data, it is used. Otherwise PostgreSQL is restored from its archive into a new folder (`g2`, `g3`, …), and the old archive is never written again; Valkey loads its newest snapshot. A server that may hold the only copy is waited for up to 10 minutes (`SYNCLOUD_RECOVERY_NODE_WAIT`).
4. The built-in Git server loads its newest dump. Images missing from the registry are built again from the same commit.
5. Services start once the databases they use are up: those of their environment, and those their variables name. A service also waits up to 3 minutes for the servers that run it to find the new controller, so its running containers are kept.
6. Each database and the Git server count as recovered only after a **new backup** succeeds. Then schedules and cleanups resume. Alerts are sent throughout.

**Settings → Recovery** (`synctl recovery`) shows the progress, the moment each database was restored to, and what needs you:

- an item that keeps failing. It is retried by itself, and you can retry it (`synctl recovery retry ID`), for PostgreSQL also up to an earlier moment (`--to`). SynCloud never uses older data without being asked.
- an item marked **lost**: the storage holds nothing to bring it back from (backups were off, or none was taken yet). It doesn't hold the recovery open. A PostgreSQL database then shows **data-missing** and is not started empty; a Valkey database or the Git server starts empty;
- servers that didn't return. The report names them and the volumes that may hold newer data, which are left as they are. Their old database containers are stopped when they come back;
- DNS records at a host SynCloud doesn't manage, including `_acme-challenge` CNAMEs that name the old address;
- images that were pushed by hand and are gone: push them again.

### What is lost

| Data | Back to |
| --- | --- |
| PostgreSQL | the last archived WAL, about a minute before the loss |
| Platform settings, projects, users | with a [standby](controller-ha.md), nothing it had copied; else about 5 minutes |
| Valkey with persistence, Git server | their last snapshot or dump, about 5 minutes. A Valkey copy or Git dump that takes over a minute is followed by a pause ten times as long; for Valkey the database's Backups tab shows it |
| Metrics and log history | nothing: they start empty |

Workers that joined, or renewed their certificate, after the restored backup have to join again. A worker that was offline when it should have received the link to the address file needs [`set-controller`](#move-a-controller-by-hand) once.

### The old controller

If the old server comes back, it finds that another controller owns the storage and goes **on standby**: it writes nothing to the storage, DNS, certificate authorities, cloud providers or notification channels. A controller also holds back when it can't confirm that it still owns the storage, because the storage refuses its key, or because it has been away for over an hour and can't reach it. It still sends alerts then. Its databases keep running and archive only to their own old folders. If you took over by mistake, run `sudo syncloud-controller take-ownership` on the old server and restart it.

### Rehearse

`--drill` restores onto a spare server without changing anything outside it: no write to the storage or DNS, no workers, no services or jobs, no notifications. **Settings → Recovery** reports for each item whether it would have come back. Remove the server afterwards.

## Move to a new server

While the cluster runs, you can move its controller to another server without losing data. Workers stay where they are.

1. On the dashboard, open **Settings → Move to a new server** (`synctl cluster move start`). Fix anything it lists first: every server connected and on the current agent, every database healthy, everything backed up to storage outside this server, and no deployment, build or job running.
2. **Start a move.** It shows one command and a token. The token is shown once and is valid for 1 hour.
3. Run the command on the new server, which must not already be part of a cluster:

   ```sh
   curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install.sh | sudo bash -s -- \
     --move-from https://dashboard.example.com
   ```

   It asks for the token and the recovery key (neither is shown). Before anything stops, it checks that the key opens the old controller's backup and that it can read the storage, then asks you to confirm.

The rest happens by itself. First, **while the old cluster keeps running**, the new server copies every PostgreSQL database that has to move: the newest base backup and then the archive, which it keeps following. The command and the move page show how far each copy is. Nothing stops until the copies are close behind, so this takes as long as it takes. Then:

1. A database on the old server with an up-to-date replica elsewhere **switches over** to it.
2. Services that use a database still on the old server stop. That database stops taking writes (PostgreSQL applications are signed out; Valkey pauses writes), puts everything it has in the storage and notes where it stopped. The Git server is restarted and dumped. Then the controller is backed up.
3. The new server finishes each copy to the noted position, restores that backup and whatever was not copied ahead (Valkey, the Git server), and **verifies** that all of it reaches the noted positions. It writes nothing outside itself.
4. The new server takes the cluster over: workers, DNS and backups move to it, services start, and each database and the Git server is backed up again.

**What is down meanwhile:** the services that use a database on the old server, and the Git server, from the first of these steps until the switch. That is usually a few minutes and does not grow with the size of the PostgreSQL databases; Valkey data and Git repositories are copied during it, so they do add to it. Changes (deploys, settings, new servers) are paused for the same time. Other services keep running, with a short pause for their databases at the switch.

A copy that cannot be made or trusted (no room, the image cannot be fetched, no progress for 10 minutes, the database failed over while it was copied) is reported, and that database is restored during the switch instead, which makes the downtime longer. The new server needs room for the databases and pulls the PostgreSQL image from Docker Hub before copying. Copies are removed when a move is cancelled or the command is run again.

If something on the old server is busy when the copies are ready (a deployment or a build, for example), the command waits and asks again.

**Cancel** at any time before the switch (**Cancel the move**, or `synctl cluster move cancel`): the old cluster carries on and everything stopped starts again. If a step fails on the old server, that happens by itself. If the new server cannot verify the data, it reports why and waits; cancel and start over. Run the command again on the new server after an interruption.

After the switch the old controller writes nothing and takes no workers. Check the new one, then remove SynCloud from the old server. If the old controller must be used again, run `sudo syncloud-controller take-ownership` on it and restart it. **Anything written on the new server since the switch is not on the old one.**

| Note | |
| --- | --- |
| Caches without persistence on the old server | start empty on the new one |
| Metrics and log history | stay behind |
| PostgreSQL roles | while stopped, no application role can sign in. They are let in again after the switch or a cancel. A job running inside the database (for example `pg_cron`) is not stopped; pause it first |
| DNS records at a host SynCloud does not manage | change them yourself; **Settings → Recovery** lists them |
| A self-signed dashboard certificate | the command includes `--move-pin` with its key |
| A dashboard reachable only over plain HTTP, on a private network | set `SYNCLOUD_MOVE_ALLOW_HTTP=1` for the command |

## Move a controller by hand

To move the controller while the old server still works, without the automatic recovery:

1. Install the binaries on the new server with [install.sh](../getting-started/install.md), or copy them. Don't start the controller yet.
2. Stop the old controller, then restore a fresh backup on the new server, giving the recovery key when asked:

   ```sh
   sudo syncloud-controller restore --file backup.synbak     # or --s3-endpoint … --s3-bucket …
   ```

3. Start it: `sudo systemctl start syncloud-controller`. It takes over the backup storage.
   - An sslip.io/nip.io base domain follows the new public IP automatically.
   - With your own domain, point its DNS records at the new server.
4. Re-join the controller's own agent with the command `restore` printed:

   ```sh
   sudo syncloud-agent join --controller http://127.0.0.1:7070 \
     --token-file /var/lib/syncloud/local-rejoin.token --name ctl-0
   ```

5. If the address changed and the workers don't follow by themselves, point them at it:

   ```sh
   sudo syncloud-agent set-controller --gateway NEW-IP:7443 --controller https://NEW-DASHBOARD
   sudo systemctl restart syncloud-agent
   ```

Databases whose data was on the old controller's server are **not** brought back this way: they show as data-missing. Use the recovery above, or restore them one by one.

# Controller failover

One server runs the control plane: the dashboard, the API, the registry and every decision about your services. Services and databases keep running when it dies, but nothing can be changed or repaired until it is back. **Standby controllers** remove that single point: another server takes over by itself.

## What you need

| Server | What it does | What it holds |
| --- | --- | --- |
| **Leader** | runs the cluster | everything |
| **Standby** | keeps a live copy and can lead | everything, secrets included |
| **Witness** | only votes | nothing |

**Automatic failover needs three voters:** the leader, a standby, and a witness or a second standby. Two controllers cannot tell a dead leader from a broken link, so with two you order the take-over yourself.

Put them in different zones, or at different providers. Any joined server can be a witness, including a small one.

> A standby holds the master key, the certificate authority, the database and the settings of the cluster. Choose a server you trust as much as the first one, and secure it the same way. It never holds or accepts the recovery key.

## Set it up

1. Join the servers to the cluster as usual (**Compute → Nodes → Add node**).
2. **Settings → Controllers**, choose a server and **Standby**, or:

   ```sh
   synctl controllers add w-01
   ```

   The controller restarts once, for a few seconds. Services are not touched.
3. Run the command it shows **on that server**:

   ```sh
   curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install.sh | sudo bash -s -- --standby --version <the cluster's version>
   ```

4. Add the third voter. A witness needs no command:

   ```sh
   synctl controllers add w-02 --witness
   ```

5. Check:

   ```sh
   synctl controllers list
   ```

   `Automatic failover: on` means you are done. Anything still missing is listed under it.

The first standby has to be running before you add a second one. SynCloud refuses a change that would leave the running controllers without a majority.

Voters change one at a time: after several changes the controller restarts once for each, and each step waits until enough of the voters have the new list.

## What happens when the leader dies

1. The other voters notice and elect a standby that has a complete copy.
2. It starts the control plane: the dashboard, API, registry, Git server and Traefik.
3. Every server is already connected to the list of control servers and moves to the new leader.

A leader that is cut off stops by itself before another may start. A leader that comes back finds it was replaced and becomes a standby. Servers refuse instructions from a leader older than the newest they have seen.

**An old copy waits for you.** A standby that was last in step with the leader more than 5 minutes ago does not lead by itself, because everything changed since would be lost. When the standby with the newer copy comes back, it leads. If the old copy is all you have, [order the take-over](#take-over-by-hand) on that server.

**Confirmed changes survive.** The dashboard and API report a change as done once a standby has it. If the standby is too slow (more than 2 seconds), changes stop waiting until it catches up, and the alert **The standby is behind** fires. During that time the newest changes would be lost with the leader.

## Addresses that move

Standby controllers run a load balancer and pass the dashboard, API, registry and Git to the leader.

- With **your own domain** set to [follow the load balancers](../guides/domains-dns-certificates.md), its address moves to a server that answers.
- With the default **sslip.io** address, the name is the first server's IP and does **not** move. Set your own domain before you rely on failover.

## Pulling images while the leader is down

With the registry's images [in S3](../guides/storage.md), every control server runs a registry on the same bucket. Point `registry.<your domain>` at all of them (or let it follow the load balancers).

- A standby serves pulls itself. While no leader answers, it gives out **pull** tokens from its copy of the database. Pushing and signing in as before work again once a controller leads.
- A cleanup or storage change first makes every registry read-only. If one does not confirm it, nothing is deleted or moved, pushes are turned back on, and the run names the server. Remove a standby that is gone for good.
- Keep `--data-dir` and `--listen` the same on every controller: the registries are configured alike, so that a take-over restarts none of them.

With images on the leader's disk there is one registry, as before, and **Settings → Controllers** says so.

## Metrics and logs

The leader writes metrics and logs to its own stores and to one standby's, over the controllers' connection on port 7445. **Settings → Controllers** (and `synctl controllers list`) shows which standby has them and since when. A new standby starts empty.

- A slow or unreachable standby never slows the leader. Up to 64 MB waits in memory; past that the oldest is dropped and "since" moves forward.
- After a take-over, what was recorded while the former leader was away is missing on it: nothing is filled in afterwards.
- This is extra traffic between the two servers, about as much as the metrics and logs the cluster collects.

## Planned hand-over

To take the leader out of service (maintenance, a smaller server):

```sh
synctl controllers hand-over w-01
```

This needs three voters and a standby that is up to date. The dashboard is away for a few seconds.

## Take over by hand

This is for a cluster with two controllers, and for a standby whose copy is old. With three or more voters, a majority of them has to be running.

On the **standby**, once you are sure the leader is down or cut off for good:

```sh
sudo syncloud-controller take-over
sudo systemctl restart syncloud-controller
```

If the old leader still runs elsewhere, what is changed on it is lost when it returns.

## If most controllers are gone

With two of three voters down, nothing leads, by design: the one left cannot know whether the others are running without it. Bring one back, or [restore the cluster from its backup](backup-restore.md). Services keep running meanwhile.

## Upgrades

Start the upgrade as usual (**Settings → Updates**, or `synctl system upgrade`). The standbys upgrade first. With three voters the leader then hands over to an upgraded standby and upgrades afterwards as a standby; with two, it upgrades itself as before. If a standby does not come back with the new release within 5 minutes, the upgrade is not started.

`syncloud-controller upgrade` on the host is refused when there are three or more voters: it cannot upgrade the standbys.

A controller never leads on data that a newer release has written.

## Remove a standby or witness

```sh
synctl controllers remove w-01
```

Removing a running controller while others are down is refused when those left would have no majority: remove the ones that are down first.

The server stays in the cluster. A removed **standby keeps its copy of the secrets**: stop its controller and delete the data there.

```sh
sudo systemctl disable --now syncloud-controller
sudo rm -rf /var/lib/syncloud /etc/syncloud
```

## Moving and restoring

A [move to a new server](backup-restore.md) is refused while there are standbys or witnesses: remove them, move, and add them again. A restored cluster starts without any.

## Network

| Port | From | To | Why |
| --- | --- | --- | --- |
| 7443/tcp | every server | every control server | the agents' connection; also the standby's copy |
| 7445/tcp | controllers, over the private network only | controllers | the vote (`--ha-port`) |

SynCloud opens these in its own firewall. A firewall at your provider must allow 7443 to every control server.

## Limits

- Without [S3 storage for the registry](../guides/storage.md), images are on the leader's disk: there is one registry, and after a take-over images built or pushed here are gone until built again. Running containers are not affected.
- Metrics and logs are copied to one standby, from when it was added: history before that stays on the first server.

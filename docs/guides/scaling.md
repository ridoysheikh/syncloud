# Scaling and placement

## Scale by hand

Use the **±** buttons on a service's page, or:

```sh
synctl services scale web=4 -p shop
```

## Autoscaling

Autoscaling keeps one metric near a target by adding and removing tasks between a minimum and a maximum. Set it on the **Autoscaling** tab, or:

```sh
synctl autoscale set web -p shop --min 2 --max 10 --cpu 60       # average CPU, % of the task's cpu
synctl autoscale set api -p shop --min 1 --max 20 --rps 50       # requests per second per task
synctl autoscale set api -p shop --min 2 --max 8 --latency 250   # p95 latency in ms
synctl autoscale history web -p shop                              # what changed and why
synctl autoscale off web -p shop
```

| Behavior | Default |
| --- | --- |
| checked every | 15 s |
| scale out at most every | 60 s (`--scale-out-cooldown`) |
| scale in after | 4 checks below target (`--scale-in-checks`) and 300 s since the last change (`--scale-in-cooldown`) |

The tab shows the latest measurement, the target, and each change with its reason. `--paused` saves the policy without acting on it.

To add **servers** automatically when tasks don't fit, see [node pool autoscaling](../operations/nodes-and-pools.md#provider-backed-pools-and-autoscaling).

## Size

Each task's CPU and memory is **shared** (the default) or **reserved**. Set this in the new-service wizard (**Resources** step), under an existing service's **Placement › Resources**, with `"cpuMode": "reserved"` / `"memoryMode": "reserved"` in the spec, or with `synctl services run … --reserve-cpu --reserve-memory`.

| | Shared (default) | Reserved |
| --- | --- | --- |
| **CPU** | No amount to give. The task shares the node's cores with the other shared tasks, and it never stops a task from being placed: a busy node is slower, not full. | You give the cores. They are set aside on the node: a task goes only where that many cores are not reserved by others, and keeps them when the node is busy. |
| **Memory** | No amount to give. A task goes to a node with memory really free, and memory it doesn't use stays free for others. | You give the MiB. They are set aside on the node whether used or not, and kept for the task when memory runs low. |

A node's free memory is its memory minus whichever is larger: what's reserved on it, or what it really uses. Database members' memory is **shared** by default too, and their CPU always is. Set a database's memory to **reserved** in the new-database wizard, under a PostgreSQL database's **Settings** or a Valkey database's **Autoscaling** tab, or with `synctl db update NAME --memory-mode reserved`. Reserved sets aside each member's size (for Valkey, a little over its `maxmemory`). A database's memory size and limits are the same in both modes. With shared memory, many databases growing at once can leave a node out of memory, and then a database process can be killed; reserve the memory of the ones that must not be. During a rollout, the old revision's reservations don't count against the new one, so a deploy never waits for room it is about to free.

Each resource also has an optional **limit**, for shared and reserved alike:

- **Memory limit** (`resources.memoryLimit`, MiB): the most a task may use. A task above it is killed and replaced. `-1` means no limit, which is what the new-service wizard sets by default, and `synctl services run … --memory-limit none` does the same. When it is left out of a spec, it is twice `memory`, as it always was.
- **CPU limit** (`resources.cpuLimit`, cores): an optional cap on the cores a task may use (`--cpu-limit`).

For a shared resource the spec still stores `cpu` and `memory` (0.1 and 128 by default), only as the amount placement and quotas count. You don't need to set them. A service made before this keeps what it had, and the dashboard shows it as a note with a **Reset** button.

Autoscaling on CPU or memory is a percentage of the **reserved** amount, so the wizard offers those two only for a reserved resource. Requests per task and latency need an HTTP port.

A task's real use is on the **Metrics** tab. Shared suits most services. Reserve for latency-sensitive work that must keep its CPU or memory when a node is busy.

## Placement

| Setting | Effect |
| --- | --- |
| **Spread** (default) | tasks go to different nodes, so losing a node costs as few as possible |
| **Pack** | tasks fill as few nodes as possible, leaving room for big services |
| **Only these nodes** | the service runs on the nodes you pick, within its project's allowed nodes |
| **Pools** | `"placement": {"pools": ["gpu"]}` runs it only in those [node pools](../operations/nodes-and-pools.md#node-pools) |

Set these on the service's **Placement** tab. Changing them moves tasks with a rolling update. A project can also be limited to some nodes ([Which nodes a project may use](../operations/nodes-and-pools.md#which-nodes-a-project-may-use)).

### Regions and zones

Every server has a **region** (such as `eu-central`) and a **zone** (one data center or provider). SynCloud takes them from what you set on the node, then the node pool's labels, then the provider's metadata. It can also suggest them from the round trips between your servers: see [Regions and zones](../operations/nodes-and-pools.md#regions-and-zones). Without them, placement is as described above.

- Each project has a **home region** (project **Settings**, or `synctl projects update NAME --home-region eu-central`). A new project gets the region with the most ready servers. A project made before this has none until you choose one.
- Services run in the home region, spread over its zones and then over its servers. Pack keeps packing, inside that region.
- To run one service in more regions, tick them on its **Placement** tab (`"placement": {"regions": ["eu-central", "us-east"]}`). Each gets at least one task, so give the service at least that many.
- If those regions have no room, tasks run in another region and the service's status says why. They move back one at a time once there is room again.
- A service pinned to named nodes runs on them, whatever the home region.

## Quotas

Administrators can cap a project's CPU, memory, tasks and more under **Projects → Quotas & usage**, or with `synctl quota set`. A change that would exceed a quota is refused, and says which limit it hit. Daily usage per project is under the same page and in `synctl usage`.

---

Next: [PostgreSQL](postgres.md)

#!/usr/bin/env bash
# Shared setup for end-to-end tests: a controller node and two workers in
# Docker-in-Docker containers on an isolated network. Source it, then call
# setup_cluster. Helpers: x (docker exec), api (controller API as root),
# mesh, fail.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# E2E_PREFIX names the network and nodes (default sc-e2e), so a test can
# run beside a kept cluster; scripts that use it say $E2E-ctl.
E2E=${E2E_PREFIX:-sc-e2e}
NET=$E2E
# WORKERS: the worker nodes (WORKERS= for a single node); CTL_NETWORK: the
# controller node's private network (off = a node outside the mesh, like
# single-node development).
WORKERS=${WORKERS-w1 w2}
CTL_NETWORK=${CTL_NETWORK:-on}
NODES=($E2E-ctl)
for w in $WORKERS; do NODES+=("$E2E-$w"); done
BIN=$(mktemp -d)
# CACHE keeps large saved images between runs and for suites running side by
# side; nodes see it read-only as /opt/cache.
# NET_PREFIX (e.g. 10.213.77): the nodes get fixed addresses in that /24 and
# keep them across a restart, as a server keeps its public address. Unset,
# Docker may hand a restarted node another one.
NET_PREFIX=${NET_PREFIX:-}
CACHE=${E2E_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/syncloud-e2e}
mkdir -p "$CACHE"

cleanup() {
  [ "${KEEP:-0}" = 1 ] && { echo "nodes kept: ${NODES[*]}"; return; }
  # -v: each node's Docker data root is an anonymous volume (GBs of images).
  docker rm -fv "${NODES[@]}" >/dev/null 2>&1 || true
  docker network rm "$NET" >/dev/null 2>&1 || true
  rm -rf "$BIN"
}
trap cleanup EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
x() { docker exec "$@"; }

# cached_images NAME IMAGE...: saves the images once and prints the archive's
# path inside the nodes. The file is named after the images' names and IDs, so a
# rebuilt image is saved again, and so is one under a new tag.
cached_images() {
  local name=$1 id f tmp; shift
  id=$({ echo "$@"; docker image inspect -f '{{.Id}}' "$@"; } | sha256sum | cut -c1-16)
  f=$name-$id.tar
  if [ ! -s "$CACHE/$f" ]; then
    tmp=$(mktemp "$CACHE/.saving-XXXXXX")
    docker save "$@" -o "$tmp"
    chmod 644 "$tmp" && mv "$tmp" "$CACHE/$f"
    find "$CACHE" -maxdepth 1 -name "$name-*.tar" ! -name "$f" -mtime +1 -delete
  fi
  echo "/opt/cache/$f"
}

# prepare_node NODE: waits for its Docker and hands it the images.
prepare_node() {
  local n=$1
  for _ in $(seq 1 120); do x "$n" docker info >/dev/null 2>&1 && break; sleep 0.5; done
  x "$n" docker load -q -i /opt/sc/busybox.tar >/dev/null
  [ -z "${PG_TAR:-}" ] || x "$n" docker load -q -i "$PG_TAR" >/dev/null
}

# switch_wal DATABASE: closes the primary's current WAL segment, so it is
# archived now rather than after archive_timeout (60 s).
switch_wal() {
  local n
  sleep 2 # so the segment is archived after any moment noted just before
  for n in "${NODES[@]}"; do
    x "$n" sh -c "for c in \$(docker ps -q --filter label=syncloud.database=$1 --filter label=syncloud.db_member); do docker exec \$c psql -h /tmp -U syncloud_admin -d postgres -qAtc 'select pg_switch_wal()' >/dev/null 2>&1 || true; done" || true
  done
}

setup_cluster() {
docker rm -fv "${NODES[@]}" >/dev/null 2>&1 || true
docker network rm "$NET" >/dev/null 2>&1 || true
echo "== build"
for c in controller agent synctl; do
  name=syncloud-$c; [ $c = synctl ] && name=synctl
  CGO_ENABLED=0 GOOS=linux go build -o "$BIN/$name" ./cmd/$c
done
docker build -q -t syncloud-e2e-node -f test/e2e/node.Dockerfile test/e2e >/dev/null
docker image inspect busybox:1.37 >/dev/null 2>&1 || docker pull -q busybox:1.37 >/dev/null
docker save busybox:1.37 -o "$BIN/busybox.tar"
if [ "${WITH_REGISTRY:-0}" = 1 ]; then
  docker image inspect registry:3.1.2 >/dev/null 2>&1 || docker pull -q registry:3.1.2 >/dev/null
  docker save registry:3.1.2 -o "$BIN/registry.tar"
fi
if [ "${WITH_BUILDS:-0}" = 1 ]; then
  CGO_ENABLED=0 GOOS=linux go build -o "$BIN/gitserver" ./test/e2e/gitserver
  docker image inspect moby/buildkit:v0.25.1 >/dev/null 2>&1 || docker pull -q moby/buildkit:v0.25.1 >/dev/null
  docker save moby/buildkit:v0.25.1 -o "$BIN/buildkit.tar"
fi
if [ "${WITH_ALERTS:-0}" = 1 ]; then
  CGO_ENABLED=0 GOOS=linux go build -o "$BIN/hooksink" ./test/e2e/hooksink
fi
if [ "${WITH_DOMAINSIM:-0}" = 1 ]; then
  CGO_ENABLED=0 GOOS=linux go build -o "$BIN/domainsim" ./test/e2e/domainsim
fi
if [ "${WITH_METRICS:-0}" = 1 ]; then
  docker image inspect victoriametrics/victoria-metrics:v1.153.0 >/dev/null 2>&1 || docker pull -q victoriametrics/victoria-metrics:v1.153.0 >/dev/null
  docker save victoriametrics/victoria-metrics:v1.153.0 -o "$BIN/vmetrics.tar"
fi
if [ "${WITH_TRAEFIK:-0}" = 1 ]; then
  docker image inspect traefik:v3.7.13 >/dev/null 2>&1 || docker pull -q traefik:v3.7.13 >/dev/null
  docker save traefik:v3.7.13 -o "$BIN/traefik.tar"
  docker image inspect victoriametrics/victoria-logs:v1.53.0 >/dev/null 2>&1 || docker pull -q victoriametrics/victoria-logs:v1.53.0 >/dev/null
  docker save victoriametrics/victoria-logs:v1.53.0 -o "$BIN/vlogs.tar"
fi

if [ "${WITH_POSTGRES:-0}" = 1 ]; then
  # PG_VERSIONS: the major versions whose images the nodes get (the first
  # one is $PG_IMAGE); the platform etcd runs from the default version's.
  # Releases load these into the registry; the tests hand the local builds
  # to the nodes and name them with --postgres-image.
  PG_IMAGES=() PG_FLAG=""
  for v in ${PG_VERSIONS:-18}; do
    img=syncloud-postgres:$(sed -n "s/.*PostgresTag$v *= *\"\(.*\)\"/\1/p" internal/system/manifest.go)
    docker image inspect "$img" >/dev/null 2>&1 || make -s "postgres-image-$v" >/dev/null
    PG_IMAGES+=("$img")
    PG_FLAG+="${PG_FLAG:+,}$v=$img"
  done
  PG_IMAGE=${PG_IMAGES[0]}
  # etcd runs from the default version's image, which must be listed too.
  case ",$PG_FLAG" in *,18=*) ;; *) PG_FLAG+=",18=$PG_IMAGE" ;; esac
  CTL_FLAGS="${CTL_FLAGS:-} --postgres-image $PG_FLAG"
  PG_TAR=$(cached_images postgres "${PG_IMAGES[@]}")
fi

echo "== nodes"
# FREE_MEMORY_PERCENT: the nodes report this much memory free. A container
# otherwise reports this computer's use, and the platform keeps tasks off
# servers that are nearly full.
local meminfo=()
if [ -n "${FREE_MEMORY_PERCENT:-}" ]; then
  awk -v p="$FREE_MEMORY_PERCENT" '/^MemTotal:/{t=$2; a=int(t*p/100); printf "MemTotal: %d kB\nMemFree: %d kB\nMemAvailable: %d kB\n", t, a, a}' /proc/meminfo >"$BIN/meminfo"
  meminfo=(-v "$BIN/meminfo:/proc/meminfo:ro")
fi
docker network create ${NET_PREFIX:+--subnet "$NET_PREFIX.0/24"} "$NET" >/dev/null
local addr=10 # below that: whatever Docker hands to a test's own containers
for n in "${NODES[@]}"; do
  docker run -d --privileged --name "$n" --hostname "${n#"$E2E"-}" --network "$NET" ${NET_PREFIX:+--ip "$NET_PREFIX.$addr"} -v "$BIN:/opt/sc:ro" -v "$CACHE:/opt/cache:ro" ${meminfo[@]+"${meminfo[@]}"} \
    syncloud-e2e-node dockerd -H unix:///var/run/docker.sock >/dev/null
  addr=$((addr + 1))
done
# All nodes at once: loading images is the slowest part of the setup.
local pids=() p
for n in "${NODES[@]}"; do prepare_node "$n" & pids+=($!); done
for p in "${pids[@]}"; do wait "$p" || fail "preparing a node"; done
CTL_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $E2E-ctl)

echo "== controller on $CTL_IP"
x -d $E2E-ctl sh -c "/opt/sc/syncloud-controller --dev --data-dir /data --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $CTL_IP:7443 --system-tasks=false --base-domain off ${CTL_FLAGS:-} > /var/log/controller.log 2>&1"
for _ in $(seq 1 30); do x $E2E-ctl curl -fs localhost:7070/api/v1/system/status >/dev/null 2>&1 && break; sleep 1; done
x $E2E-ctl /opt/sc/syncloud-agent join --controller http://127.0.0.1:7070 --token-file /data/local-join.token --name ctl-0 --data-dir /agent >/dev/null
x -d $E2E-ctl sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network $CTL_NETWORK > /var/log/agent.log 2>&1"

# Root account and a join token for the workers. A test may define
# before_setup (run now) and set SETUP_EXTRA (more fields of the request).
if declare -F before_setup >/dev/null; then before_setup; fi
TOK=$(x $E2E-ctl cat /data/setup-token)
SUF=$(x $E2E-ctl cat /data/recovery-key | tr -d '-' | tail -c 7 | tr -d '\n')
x $E2E-ctl cp /data/recovery-key /root/recovery-key # setup deletes it; restore drills need it
x $E2E-ctl curl -fs -c /tmp/jar -H 'content-type: application/json' localhost:7070/api/v1/setup \
  -d "{\"setupToken\":\"$TOK\",\"email\":\"e2e@example.com\",\"name\":\"E2E\",\"password\":\"e2e-password-123\",\"recoveryKeySuffix\":\"$SUF\"${SETUP_EXTRA:-}}" >/dev/null
JOIN=$(x $E2E-ctl curl -fs -b /tmp/jar -H 'content-type: application/json' localhost:7070/api/v1/nodes/join-tokens -d '{"singleUse":false,"ttlMinutes":30}' | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
[ -n "$JOIN" ] || fail "no join token"
for w in $WORKERS; do
  x $E2E-$w /opt/sc/syncloud-agent join --controller "http://$CTL_IP:7070" --token "$JOIN" --name "$w" --data-dir /agent >/dev/null
  # w2 uses userspace WireGuard, so both implementations are tested together.
  mode=kernel; [ $w = w2 ] && mode=userspace
  x -d -e SYNCLOUD_WIREGUARD_MODE=$mode $E2E-$w sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on > /var/log/agent.log 2>&1"
done

}
api() { x $E2E-ctl curl -fsS -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' "$@"; }
mesh() { x $E2E-ctl curl -fs -b /tmp/jar localhost:7070/api/v1/network/mesh; }
# wait_mesh [HANDSHAKES]: until every node applied the mesh and the peers
# have shaken hands (by default every pair, from both sides).
wait_mesh() {
  echo "== waiting for the mesh"
  local ok=0 m applied handshakes want=${1:-$((${#NODES[@]} * (${#NODES[@]} - 1)))}
  for _ in $(seq 1 60); do
    m=$(mesh || true)
    applied=$(echo "$m" | grep -o '"appliedGeneration":[1-9]' | wc -l || true)
    handshakes=$(echo "$m" | grep -o '"lastHandshake":"' | wc -l || true)
    if [ "$applied" -eq ${#NODES[@]} ] && [ "$handshakes" -ge "$want" ]; then ok=1; break; fi
    sleep 2
  done
  [ $ok = 1 ] || { echo "$m"; mesh_holders >&2; fail "mesh did not converge (applied=$applied handshakes=$handshakes)"; }
}

# mesh_holders: per node, the UDP sockets and their programs, and what the
# agent last said (the nodes are removed after a failure).
mesh_holders() {
  local n
  for n in "${NODES[@]}"; do
    echo "--- $n UDP sockets"; x "$n" netstat -lnup 2>/dev/null || true
    echo "--- $n agent"; x "$n" tail -n 8 /var/log/agent.log || true
  done
}

# start_vlogs runs VictoriaLogs on the controller node like the system task.
start_vlogs() {
  x $E2E-ctl docker load -q -i /opt/sc/vlogs.tar >/dev/null
  x $E2E-ctl docker run -d --name vlogs -p 127.0.0.1:9428:9428 victoriametrics/victoria-logs:v1.53.0 -storageDataPath=/vlogs >/dev/null
}

# start_vmetrics runs VictoriaMetrics on the controller node like the system task.
start_vmetrics() {
  x $E2E-ctl docker load -q -i /opt/sc/vmetrics.tar >/dev/null
  x $E2E-ctl docker run -d --name vmetrics -p 127.0.0.1:8428:8428 victoriametrics/victoria-metrics:v1.153.0 -storageDataPath=/vm -search.latencyOffset=0s >/dev/null
}

# start_domainsim runs the fake Cloudflare, DNS server and ACME CA beside the
# controller (CTL_FLAGS must point the controller at them: DOMAINSIM_FLAGS).
DOMAINSIM_FLAGS="--cloudflare-api http://127.0.0.1:9100/client/v4 --dns-resolvers 127.0.0.1:9153 --acme-directory http://127.0.0.1:9101/directory"
start_domainsim() {
  x -d $E2E-ctl sh -c "/opt/sc/domainsim --control 0.0.0.0:9102 > /var/log/domainsim.log 2>&1"
  for _ in $(seq 1 20); do x $E2E-ctl curl -fs 127.0.0.1:9102/sim/records >/dev/null 2>&1 && return 0; sleep 1; done
  fail "domainsim did not start"
}

# start_traefik runs Traefik on the controller node like the system task does,
# polling the controller's dynamic config (§5.7).
start_traefik() {
  x $E2E-ctl docker load -q -i /opt/sc/traefik.tar >/dev/null
  local tok; tok=$(x $E2E-ctl cat /data/traefik.token)
  x $E2E-ctl docker run -d --name traefik --network host traefik:v3.7.13 \
    --entrypoints.web.address=:8080 --entrypoints.websecure.address=:8443 --entrypoints.valkey.address=:6379 \
    --providers.http.endpoint=http://127.0.0.1:7070/internal/traefik/config --providers.http.pollInterval=2s \
    "--providers.http.headers.X-Syncloud-Token=$tok" >/dev/null
}

# start_registry runs the private registry on the controller node like the
# system task: token auth against the controller (§5.9).
start_registry() {
  x $E2E-ctl docker load -q -i /opt/sc/registry.tar >/dev/null
  # Host networking on loopback, like the system task, so notifications
  # reach the controller's loopback API.
  local tok notify
  tok=$(x $E2E-ctl cat /data/traefik.token)
  notify="[{\"name\":\"syncloud\",\"url\":\"http://127.0.0.1:7070/internal/registry/events\",\"headers\":{\"X-Syncloud-Token\":[\"$tok\"]},\"timeout\":\"3s\",\"threshold\":5,\"backoff\":\"10s\"}]"
  x $E2E-ctl docker run -d --name registry --network host -v /data/registry/registry-token.crt:/etc/syncloud/registry-token.crt:ro \
    -e REGISTRY_HTTP_ADDR=127.0.0.1:5000 -e REGISTRY_HTTP_DEBUG_ADDR=127.0.0.1:5001 -e "REGISTRY_NOTIFICATIONS_ENDPOINTS=$notify" \
    -e REGISTRY_AUTH_TOKEN_REALM=http://127.0.0.1:7070/api/v1/registry/token -e REGISTRY_AUTH_TOKEN_SERVICE=syncloud-registry \
    -e REGISTRY_AUTH_TOKEN_ISSUER=syncloud -e REGISTRY_AUTH_TOKEN_ROOTCERTBUNDLE=/etc/syncloud/registry-token.crt \
    -e REGISTRY_STORAGE_DELETE_ENABLED=true -e OTEL_TRACES_EXPORTER=none registry:3.1.2 >/dev/null
}

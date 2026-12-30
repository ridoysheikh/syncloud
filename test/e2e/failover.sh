#!/usr/bin/env bash
# End-to-end test of controller failover (Phase 30d): the leader (ctl), a
# standby (s1), a witness (wt) and two workers.
#
#   1. the leader's server dies: a standby leads within 60 s, and a change
#      confirmed just before is there;
#   2. the old leader comes back: it follows, and does not lead;
#   3. the leader is cut off: it stops by itself and another leads;
#   4. two of the three voters die: nothing leads, services keep running, a
#      server still pulls images, and one voter coming back is enough.
#
# The platform services run on both controllers, the registry's images are on
# S3 outside the cluster, and the standby has a copy of the metrics and logs
# (Phase 30g).
#
# Every scenario runs even when an earlier one fails.
#
#   test/e2e/failover.sh          # run and clean up
#   KEEP=1 test/e2e/failover.sh   # leave the nodes running for inspection
#   SOAK=24 test/e2e/failover.sh  # then 24 hours of changes with the leader
#                                 # killed every 20 minutes (by hand only)
WITH_REGISTRY=1
WITH_TRAEFIK=1
WITH_METRICS=1
WORKERS="s1 wt w1 w2"
S3IMG=versity/versitygw:v1.8.0
SYSTEM_FLAGS="--system-tasks=true --registry-pull-host 127.0.0.1:5000"
# A restarted server keeps its address, like a VPS after a reboot.
NET_PREFIX=${NET_PREFIX:-10.213.77}
. "$(dirname "$0")/lib.sh"
CTL_FLAGS="--agent-data-dir /agent $SYSTEM_FLAGS"
S3=$E2E-s3 SECRET=minio-secret-123
trap 'status=$?; [ "${KEEP:-0}" = 1 ] || docker rm -fv $S3 >/dev/null 2>&1 || true; cleanup; exit $status' EXIT
docker image inspect $S3IMG >/dev/null 2>&1 || docker pull -q $S3IMG >/dev/null
docker rm -fv $S3 >/dev/null 2>&1 || true

before_setup() {
  echo "== S3 outside the cluster, given at setup"
  docker run -d --name $S3 --network $NET $S3IMG --access syncloud --secret $SECRET --port :9000 posix /tmp >/dev/null
  S3IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $S3)
  docker exec $S3 mkdir /tmp/recovery
  for _ in $(seq 1 30); do x $E2E-ctl curl -s -o /dev/null "http://$S3IP:9000/" && break; sleep 1; done
  SETUP_EXTRA=",\"recovery\":{\"url\":\"http://$S3IP:9000\",\"accessKeyId\":\"syncloud\",\"secretAccessKey\":\"$SECRET\",\"pathStyle\":true,\"bucket\":\"recovery\",\"prefix\":\"prod\"}"
}
setup_cluster
# The platform services' images, on both servers that run a controller.
for n in ctl s1; do
  for t in registry traefik vlogs vmetrics; do x $E2E-$n docker load -q -i /opt/sc/$t.tar >/dev/null; done
done
wait_mesh

# logs: what each controller and the voters said, printed on any failure
# (the nodes are removed afterwards).
logs() {
  local n
  for n in ctl s1; do
    echo "--- $n controller"
    x $E2E-$n sh -c 'grep -v "cannot follow the leader yet" /var/log/controller.log | tail -n 40' || true
  done
  for n in ctl s1 wt; do echo "--- $n agent"; x $E2E-$n tail -n 15 /var/log/agent.log || true; done
}
fail() { logs >&2; echo "FAIL: $*" >&2; exit 1; }

FAILED=()
ok() { echo "  ✓ $*"; }
bad() { echo "  ✗ $*"; FAILED+=("$*"); }
# until_true SECONDS CONDITION: polls every second.
until_true() {
  local end=$((SECONDS + $1))
  while ! eval "$2" >/dev/null 2>&1; do
    [ $SECONDS -lt $end ] || return 1
    sleep 1
  done
}
json() { python3 -c "import json,sys; d=json.load(sys.stdin); print($1)"; }

P=localhost:7070/api/v1
ip_of() { docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$E2E-$1"; }

# ctl_run NODE: its controller, started again when it exits, like the service.
ctl_run() {
  x -d "$E2E-$1" sh -c "while true; do /opt/sc/syncloud-controller --dev --data-dir /data --agent-data-dir /agent --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $(ip_of "$1"):7443 --base-domain off $SYSTEM_FLAGS >> /var/log/controller.log 2>&1; sleep 3; done"
}
agent_run() {
  x -d "$E2E-$1" sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on >> /var/log/agent.log 2>&1"
}
# die NODE: the server is gone, all at once.
die() { docker kill "$E2E-$1" >/dev/null; }
# revive NODE [controller]: the server boots again.
revive() {
  docker start "$E2E-$1" >/dev/null
  until_true 90 "x $E2E-$1 docker info" || fail "docker on $1 after its restart"
  agent_run "$1"
  [ -z "${2:-}" ] || ctl_run "$1"
}

# The controller of setup_cluster is replaced by one that restarts itself.
x $E2E-ctl sh -c 'pkill -f "[s]yncloud-controller --dev"'
ctl_run ctl
until_true 60 "x $E2E-ctl curl -fs $P/system/status" || fail "the controller did not come back"
x $E2E-ctl curl -fs -c /tmp/jar -H 'content-type: application/json' $P/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null

key=$(api $P/iam/access-keys -d '{"description":"e2e"}')
KID=$(echo "$key" | json "d['id']"); KSEC=$(echo "$key" | json "d['secretAccessKey']")
# sc NODE ARGS: synctl against the controller on NODE.
sc() {
  local n=$1; shift
  x -e SYNCLOUD_ENDPOINT=http://127.0.0.1:7070 -e SYNCLOUD_ACCESS_KEY_ID="$KID" -e SYNCLOUD_SECRET_ACCESS_KEY="$KSEC" "$E2E-$n" timeout 10 /opt/sc/synctl "$@"
}
leads() { x "$E2E-$1" curl -fs -m 2 $P/system/status >/dev/null 2>&1; }
# leader NODES: the one whose API answers.
leader() {
  local n
  for n in "$@"; do leads "$n" && { echo "$n"; return 0; }; done
  return 1
}
running() { sc "$1" services get web -p shop -o json | json 'd["running"]'; }
# containers: the service's running containers, to see that none was replaced.
containers() { for w in w1 w2; do x $E2E-$w docker ps -q --no-trunc --filter name=shop-production-web- | sort | tr '\n' ' '; done; }

echo "== setup: a service, a standby and a witness"
api $P/projects -d '{"name":"shop"}' >/dev/null
api -X PUT $P/projects/shop/environments/production/services/web -d '{"image":"busybox:1.37","command":["httpd","-f","-p","8080","-h","/etc"],"ports":[{"container":8080}],"resources":{"cpu":0.05,"memory":16},"placement":{"nodes":["w1","w2"]},"desiredCount":2}' >/dev/null
until_true 120 '[ "$(running ctl)" = 2 ]' || fail "the service did not start"

sc ctl controllers add s1 >/dev/null || fail "add the standby"
x $E2E-s1 /opt/sc/syncloud-controller become-standby --data-dir /data --agent-data-dir /agent >/dev/null || fail "become-standby on s1"
ctl_run s1
until_true 180 'sc ctl controllers list | grep "^s1 " | grep -q "up to date"' ||
  fail "s1 has no copy: $(sc ctl controllers list 2>&1); $(x $E2E-s1 tail -n 20 /var/log/controller.log)"
# Adding the standby restarted the controller. The witness's agent waits a few
# seconds before it dials again, and only a connected server can be added.
connected() { sc ctl nodes list -o json | json 'any(n["name"] == "'"$1"'" and n["connected"] for n in d)'; }
until_true 60 '[ "$(connected wt)" = True ]' || fail "wt did not reconnect: $(sc ctl nodes list 2>&1)"
sc ctl controllers add wt --witness >/dev/null || fail "add the witness"
until_true 180 'sc ctl controllers list | grep -q "Automatic failover: on"' ||
  fail "failover is not on: $(sc ctl controllers list 2>&1)"
ok "a standby with a copy and a witness: automatic failover is on"

# What the standby has of its own: platform services, a copy of the metrics
# and logs, and images pushed through the leader.
platform() { x $E2E-s1 docker ps --format '{{.Names}}' | grep -cE 'syncloud-(registry|victoriametrics|victorialogs)'; }
until_true 240 '[ "$(platform)" = 3 ]' || fail "no registry and stores on s1: $(x $E2E-s1 docker ps --format '{{.Names}}')"
ok "s1 runs a registry and stores of its own"

api -X PUT $P/projects/shop/environments/production/services/talker -d '{"image":"busybox:1.37","command":["sh","-c","while true; do echo history-marker; sleep 2; done"],"resources":{"cpu":0.05,"memory":16},"placement":{"nodes":["w1"]},"desiredCount":1}' >/dev/null
s1_logs() { x $E2E-s1 curl -fs -m 5 127.0.0.1:9428/select/logsql/query --data-urlencode 'query="history-marker"' --data-urlencode 'limit=1'; }
s1_metrics() { x $E2E-s1 curl -fsG -m 5 127.0.0.1:8428/api/v1/query --data-urlencode 'query=syncloud_node_load1'; }
until_true 180 's1_logs | grep -q history-marker' || bad "0: no copy of the logs on s1"
until_true 120 's1_metrics | grep -q syncloud_node_load1' || bad "0: no copy of the metrics on s1"
ok "s1 has a copy of the metrics and logs while ctl leads"

login() { x "$E2E-$1" sh -c "echo '$KSEC' | docker login 127.0.0.1:5000 -u '$KID' --password-stdin" >/dev/null 2>&1; }
until_true 120 'login ctl' || fail "docker login at the leader's registry"
x $E2E-ctl sh -c "printf 'FROM busybox:1.37\nRUN echo platform > /marker\n' | docker build -q -t 127.0.0.1:5000/shop/app:v1 - >/dev/null && docker push -q 127.0.0.1:5000/shop/app:v1 >/dev/null && docker rmi 127.0.0.1:5000/shop/app:v1 >/dev/null" || fail "push an image"
ok "an image only the registry has"

# takes_over LIMIT NODES: waits until one of NODES takes a change; sets NEW
# and TOOK (seconds since t0).
takes_over() {
  local limit=$1 n; shift
  while [ $(($(date +%s) - t0)) -lt "$limit" ]; do
    for n in "$@"; do
      if sc "$n" services scale web=2 -p shop >/dev/null 2>&1; then
        NEW=$n TOOK=$(($(date +%s) - t0))
        return 0
      fi
    done
    sleep 1
  done
  return 1
}
settled() { until_true 180 "[ \"\$(running $1)\" = 2 ]"; }
# follows LEADER NODE: the list knows servers by node name, and ctl's is ctl-0.
follows() {
  local name=$2
  [ "$name" != ctl ] || name=ctl-0
  until_true 180 "sc $1 controllers list | grep '^$name ' | grep -q 'up to date'"
}

echo "== 1. the leader's server dies"
BEFORE=$(containers)
sc ctl projects create proof1 >/dev/null || fail "a change before the kill"
t0=$(date +%s)
die ctl
if takes_over 180 s1; then
  [ "$TOOK" -lt 60 ] && ok "s1 takes a change ${TOOK}s after the kill" || bad "1: it took ${TOOK}s (target: under 60)"
  sc s1 projects list | grep -q proof1 && ok "the change confirmed before the kill is there" || bad "1: the confirmed change was lost"
  settled s1 && ok "the service is running" || bad "1: the service is not running: $(running s1 || true)"
  [ "$(containers)" = "$BEFORE" ] && ok "no container was replaced" || bad "1: containers changed: $BEFORE -> $(containers)"
  # History from before the kill, read through the new leader.
  x $E2E-s1 curl -fs -c /tmp/jar -H 'content-type: application/json' $P/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null || bad "1: sign in on s1"
  on_s1() { x $E2E-s1 curl -fsG -m 10 -b /tmp/jar "$@"; }
  old_logs() { on_s1 $P/logs --data-urlencode project=shop --data-urlencode q=history-marker --data-urlencode "before=$(date -u -d @"$t0" +%Y-%m-%dT%H:%M:%SZ)" | json 'len(d["items"])'; }
  old_metrics() { on_s1 $P/metrics/query --data-urlencode query=syncloud_node_load1 --data-urlencode range=1h | json "sum(1 for s in d['series'] for p in s['points'] if p[0] < $t0 * 1000)"; }
  until_true 60 '[ "$(old_logs)" -gt 0 ]' && ok "the logs from before the kill are there" || bad "1: no logs from before the kill"
  until_true 60 '[ "$(old_metrics)" -gt 0 ]' && ok "the metrics from before the kill are there" || bad "1: no metrics from before the kill"
else
  bad "1: nothing took over within 180 s"
fi

echo "== 2. the old leader comes back"
revive ctl controller
if follows s1 ctl; then ok "it follows, with a copy"; else bad "2: ctl does not follow: $(sc s1 controllers list 2>&1)"; fi
if leads ctl; then bad "2: the old leader serves the API again"; else ok "it does not lead"; fi

echo "== 3. the leader is cut off"
sc s1 projects create proof2 >/dev/null || bad "3: a change before the cut"
t0=$(date +%s)
x $E2E-s1 sh -c 'iptables -I INPUT ! -i lo -j DROP && iptables -I OUTPUT ! -o lo -j DROP'
if takes_over 180 ctl; then
  [ "$TOOK" -lt 60 ] && ok "ctl takes a change ${TOOK}s after the cut" || bad "3: it took ${TOOK}s (target: under 60)"
  if leads s1; then bad "3: two controllers serve the API at once"; else ok "the cut-off leader stopped serving"; fi
  sc ctl projects list | grep -q proof2 && ok "the change confirmed before the cut is there" || bad "3: the confirmed change was lost"
  settled ctl || bad "3: the service is not running"
else
  bad "3: nothing took over within 180 s"
fi
x $E2E-s1 sh -c 'iptables -D INPUT ! -i lo -j DROP && iptables -D OUTPUT ! -o lo -j DROP'
if follows ctl s1; then ok "healed: s1 follows"; else bad "3: s1 does not follow after healing: $(sc ctl controllers list 2>&1)"; fi

echo "== 4. two of the three voters die"
LEAD=$(leader ctl s1) || LEAD=ctl
OTHER=s1; [ "$LEAD" = s1 ] && OTHER=ctl
BEFORE=$(containers)
die wt
die "$LEAD"
sleep 60
if leads "$OTHER"; then bad "4: a single voter leads"; else ok "the one voter left does not lead"; fi
[ "$(containers)" = "$BEFORE" ] && ok "the service's containers are untouched" || bad "4: containers changed: $BEFORE -> $(containers)"
# Nothing leads: a server that never had the image still pulls it, and can
# push nothing. Without a domain the registry asks for tokens at
# localhost:8080, where only the leader's load balancer listens. With one, a
# standby's load balancer passes that path to the standby itself: stand in for
# it here.
token_route() { x "$E2E-$OTHER" iptables -t nat "$1" OUTPUT -p tcp -d 127.0.0.1 --dport 8080 -j REDIRECT --to-ports 7070; }
token_route -A || bad "4: no stand-in for the load balancer on $OTHER"
if pulled=$(x "$E2E-$OTHER" sh -c "echo '$KSEC' | docker login 127.0.0.1:5000 -u '$KID' --password-stdin && docker pull -q 127.0.0.1:5000/shop/app:v1" 2>&1); then
  ok "$OTHER pulls an image while nothing leads"
  [ "$(x $E2E-$OTHER docker run --rm 127.0.0.1:5000/shop/app:v1 cat /marker)" = platform ] || bad "4: the pulled image is not the one pushed"
  x $E2E-$OTHER docker tag 127.0.0.1:5000/shop/app:v1 127.0.0.1:5000/shop/app:v2
  if x $E2E-$OTHER docker push -q 127.0.0.1:5000/shop/app:v2 >/dev/null 2>&1; then bad "4: a push went through while nothing leads"; else ok "it can push nothing"; fi
else
  bad "4: $OTHER cannot pull while nothing leads: $(echo "$pulled" | tail -n 3)"
fi
token_route -D || true # $OTHER may lead next, with a load balancer of its own there
t0=$(date +%s)
revive wt
if takes_over 180 "$OTHER"; then
  ok "one voter back: $NEW takes a change after ${TOOK}s"
else
  bad "4: nothing leads with two voters back"
fi
revive "$LEAD" controller
follows "$OTHER" "$LEAD" || bad "4: $LEAD does not follow again"

if [ "${SOAK:-0}" != 0 ]; then
  echo "== soak: ${SOAK} hours, the leader killed every 20 minutes"
  end=$(($(date +%s) + SOAK * 3600)) round=0
  while [ "$(date +%s)" -lt $end ]; do
    round=$((round + 1))
    until=$(($(date +%s) + 1200)) last=""
    while [ "$(date +%s)" -lt $until ]; do
      if L=$(leader ctl s1) && sc "$L" projects create "soak$round-$(date +%s)" >/dev/null 2>&1; then
        last=$(sc "$L" projects list | grep -o "soak$round-[0-9]*" | tail -1)
      fi
      sleep 30
    done
    L=$(leader ctl s1) || { bad "soak $round: nothing leads"; break; }
    N=s1; [ "$L" = s1 ] && N=ctl
    t0=$(date +%s)
    die "$L"
    takes_over 180 "$N" || { bad "soak $round: $N did not take over"; break; }
    [ "$TOOK" -lt 60 ] || bad "soak $round: ${TOOK}s"
    [ -z "$last" ] || sc "$N" projects list | grep -q "$last" || bad "soak $round: $last was lost"
    revive "$L" controller
    follows "$N" "$L" || { bad "soak $round: $L does not follow"; break; }
    echo "  round $round: $N leads after ${TOOK}s"
  done
fi

echo
if [ ${#FAILED[@]} -gt 0 ]; then
  logs
  printf 'FAILED (%d):\n' ${#FAILED[@]}; printf '  - %s\n' "${FAILED[@]}"
  exit 1
fi
echo "PASS"

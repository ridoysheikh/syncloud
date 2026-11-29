#!/usr/bin/env bash
# Planned move to a new server (Phase 29d). A cluster with databases on the
# controller's server (one of them with a replica on a worker), the built-in
# Git server and services, while an application writes all the time.
# A move is cancelled: the old cluster carries on. Then it is moved: every
# write that was acknowledged is on the new server, under the same names and
# passwords, the replica took over, the worker follows, new backups are made
# and the old controller writes nothing. The database that has to move is
# copied while the old cluster still runs, and the copy is what runs after.
#
#   test/e2e/migrate.sh          # run and clean up
#   KEEP=1 test/e2e/migrate.sh   # leave the nodes running for inspection
WITH_POSTGRES=1
WITH_REGISTRY=1
WITH_TRAEFIK=1
WITH_METRICS=1
WORKERS=w1
S3IMG=versity/versitygw:v1.8.0
FORGEJO=codeberg.org/forgejo/forgejo:13.0.5-rootless
VALKEY=valkey/valkey:8.1-alpine
CTL_FLAGS="--system-tasks=true --registry-pull-host 127.0.0.1:5000"
. "$(dirname "$0")/lib.sh"
S3=$E2E-s3
trap 'status=$?; rm -f "$BIN/writing"; [ "${KEEP:-0}" = 1 ] || docker rm -fv $S3 >/dev/null 2>&1 || true; cleanup; exit $status' EXIT
for i in $S3IMG $FORGEJO $VALKEY; do docker image inspect $i >/dev/null 2>&1 || docker pull -q $i >/dev/null; done
docker rm -fv $S3 $E2E-ctl2 $E2E-ctl3 >/dev/null 2>&1 || true
SECRET=minio-secret-123

before_setup() {
  echo "== S3 outside the cluster, given at setup"
  docker run -d --name $S3 --network $NET $S3IMG --access syncloud --secret $SECRET --port :9000 posix /tmp >/dev/null
  S3IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $S3)
  docker exec $S3 mkdir /tmp/recovery
  for _ in $(seq 1 30); do x $E2E-ctl curl -s -o /dev/null "http://$S3IP:9000/" && break; sleep 1; done
  x $E2E-ctl sh -c "mkdir -p /etc/syncloud && printf 'SYNCLOUD_PUBLIC_IP=$CTL_IP\nSYNCLOUD_AGENT_ADVERTISE=$CTL_IP:7443\n' > /etc/syncloud/controller.env"
  SETUP_EXTRA=",\"recovery\":{\"url\":\"http://$S3IP:9000\",\"accessKeyId\":\"syncloud\",\"secretAccessKey\":\"$SECRET\",\"pathStyle\":true,\"bucket\":\"recovery\",\"prefix\":\"prod\"}"
}
setup_cluster
docker save $FORGEJO -o "$BIN/forgejo.tar"
docker save $VALKEY -o "$BIN/valkey.tar"
docker cp $E2E-ctl:/root/recovery-key "$BIN/recovery-key"
chmod 644 "$BIN/recovery-key"
load_images() { # NODE
  for t in registry traefik vlogs vmetrics forgejo valkey; do x "$1" docker load -q -i /opt/sc/$t.tar >/dev/null; done
}
load_images $E2E-ctl
x $E2E-w1 docker load -q -i /opt/sc/valkey.tar >/dev/null
wait_mesh

P=localhost:7070/api/v1
CTL=$E2E-ctl
api() { x $CTL curl -fsS -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' "$@"; }
py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
wait_for() { # description, condition (shell)
  local d=$1; shift
  for _ in $(seq 1 240); do eval "$@" && return 0; sleep 2; done
  echo "--- move:"; api $P/cluster-move 2>/dev/null | head -c 3000; echo
  echo "--- recovery:"; api $P/cluster-restore 2>/dev/null | head -c 4000; echo
  echo "--- databases:"; api $P/databases 2>/dev/null | head -c 2500; echo
  echo "--- controller log:"; x $CTL sh -c 'grep -E "level=(WARN|ERROR)" /var/log/controller.log | tail -25' | cut -c1-300
  echo "--- old controller log:"; x $E2E-ctl sh -c 'grep -E "level=(WARN|ERROR)" /var/log/controller.log | tail -15' | cut -c1-300
  echo "--- worker log:"; x $E2E-w1 sh -c 'tail -8 /var/log/agent.log' | cut -c1-300
  fail "timed out: $d"
}
health() { api "$P/databases/$1" | py 'print(d["health"])'; }
sql() { api "$P/databases/$1/pg/execute" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'assert "error" not in d, d["error"]'; }
count() { api "$P/databases/$1/pg/query" -d "{\"sql\":\"SELECT count(*) FROM $2\"}" | py 'print(d["results"][-1]["rows"][0][0])'; }
creds() { api "$P/databases/$1/credentials" | py 'print(d["host"], d["username"], d["password"])'; }
primary_on() { api "$P/databases/$1" | py 'm = [x for x in d["members"] if x["kind"] == "data" and x.get("role") == "primary"]; print(m[0]["node"] if m else "")'; }
# member NODE DATABASE: the database's data container on a node.
member() { x "$1" docker ps -q --filter label=syncloud.database=$2 --filter label=syncloud.db_member | head -1; }
# app NODE SQL: a statement as the application signs in, on a node's member.
app() { local c; c=$(member $1 orders); [ -n "$c" ] && x $1 docker exec $c psql -h /tmp -U app -d orders -v ON_ERROR_STOP=1 -qAtc "$2"; }
vk() {
  local db=$1 pw n c; shift
  pw=$(api "$P/databases/$db/credentials" | py 'print(d["password"])')
  for n in $CTL $E2E-w1; do
    c=$(x "$n" docker ps -q --filter label=syncloud.database=$db --filter label=syncloud.db_member=m0)
    [ -z "$c" ] || { x "$n" docker exec "$c" valkey-cli -a "$pw" --no-auth-warning "$@"; return; }
  done
  fail "no member of $db"
}
listing() { docker exec $S3 sh -c "cd /tmp/recovery/prod && find $1 -type f -exec md5sum {} + 2>/dev/null | sort -k2"; }
epoch() { docker exec $S3 cat /tmp/recovery/prod/syncloud-cluster/owner.json | py 'print(d["epoch"])'; }
SVC=$P/projects/shop/environments/production/services/web
BLOG=$P/projects/blog/environments/production/services/site
running() { api $1/tasks | grep -o '"desired":"running","state":"running"' | wc -l; }
containers() { x $E2E-w1 docker ps -q --filter name=$1 | sort | tr '\n' ' '; }
service() { # URL COUNT
  api -X PUT $1 -d "{\"image\":\"busybox:1.37\",\"command\":[\"httpd\",\"-f\",\"-p\",\"8080\",\"-h\",\"/etc\"],\"ports\":[{\"container\":8080}],\"resources\":{\"cpu\":0.05,\"memory\":16},\"desiredCount\":$2,\"placement\":{\"nodes\":[\"w1\"]}}" >/dev/null
}

echo "== a cluster with data"
api $P/projects -d '{"name":"shop"}' >/dev/null
api $P/projects -d '{"name":"blog"}' >/dev/null
db() { api $P/databases -d "{\"name\":\"$1\",\"engine\":\"$2\",\"project\":\"shop\",\"environment\":\"production\",\"spec\":$3}" >/dev/null; }
db orders postgres '{"memory":{"min":512},"replicas":{"min":0,"max":0},"nodes":["ctl-0"]}'
db ha postgres '{"memory":{"min":512},"replicas":{"min":1,"max":1},"nodes":["ctl-0","w1"]}'
db kv valkey '{"memory":{"min":128},"replicas":{"min":0,"max":0},"nodes":["ctl-0"]}'
service $SVC 2
service $BLOG 1
for d in orders ha kv; do wait_for "$d healthy" '[ "$(health '$d' 2>/dev/null)" = healthy ]'; done
wait_for "the services" '[ "$(running $SVC)" = 2 ] && [ "$(running $BLOG)" = 1 ]'
for d in orders ha; do
  wait_for "the first base backup of $d" 'api "$P/databases/'$d'/backups" | py "assert any(r[\"state\"] == \"ok\" for r in d[\"runs\"]) and len(d[\"backups\"]) >= 1" 2>/dev/null'
done
sql ha "CREATE TABLE kept (id int PRIMARY KEY)"
sql ha "INSERT INTO kept SELECT g FROM generate_series(1, 50) g"
app $E2E-ctl "CREATE TABLE writes (id serial PRIMARY KEY)" || fail "the application cannot create its table"
vk kv EVAL "for i=1,200 do redis.call('set','k:'..i,'v'..i) end" 0 >/dev/null
api -X PUT $P/gitserver -d '{"enabled":true}' >/dev/null
wait_for "the Git server" 'api $P/gitserver | grep -q "\"state\":\"ready\""'
GITPW=$(api $P/gitserver/credentials | py 'print(d["password"])')
git_api() { x $CTL curl -fsS -u "syncloud:$GITPW" -H 'content-type: application/json' "$@"; }
git_api http://127.0.0.1:3002/api/v1/user/repos -d '{"name":"web","auto_init":true}' >/dev/null
api -X POST $P/databases/kv/snapshots >/dev/null
api -X POST $P/gitserver/dumps >/dev/null
api -X POST $P/backups >/dev/null
wait_for "the worker has the link to the address file" 'x $E2E-w1 grep -q address.json /agent/agent.json'
PGCREDS=$(creds orders) HACREDS=$(creds ha) KVCREDS=$(creds kv)

# The application writes all the time and notes each write that was answered.
: >"$BIN/acked"
touch "$BIN/writing"
(
  while [ -e "$BIN/writing" ]; do
    id=$(app $E2E-ctl "INSERT INTO writes DEFAULT VALUES RETURNING id" 2>/dev/null) && echo "$id" >>"$BIN/acked" && date +%s >"$BIN/last-ack"
    sleep 0.2
  done
) &
acked() { wc -l <"$BIN/acked"; }
wait_for "the application writing" '[ $(acked) -gt 20 ]'

clean() { api $P/cluster-move 2>/dev/null | py 'assert not d["checks"]["problems"], d["checks"]' 2>/dev/null; }
# ha_here: ha's primary on the controller's server, so that a move must switch it.
ha_here() {
  wait_for "ha healthy" '[ "$(health ha 2>/dev/null)" = healthy ]'
  [ "$(primary_on ha)" = ctl-0 ] || wait_for "a failover back to ctl-0" 'api -X POST $P/databases/ha/failover >/dev/null 2>&1'
  wait_for "ha's primary on ctl-0" '[ "$(primary_on ha)" = ctl-0 ] && [ "$(health ha)" = healthy ]'
}
new_server() { # NAME
  docker run -d --privileged --name $1 --hostname "${1#"$E2E"-}" --network "$NET" -v "$BIN:/opt/sc:ro" -v "$CACHE:/opt/cache:ro" syncloud-e2e-node dockerd -H unix:///var/run/docker.sock >/dev/null
  NODES+=($1)
  prepare_node $1
  load_images $1
  NEW_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $1)
}
start_move() { TOKEN=$(api -X POST $P/cluster-move | py 'print(d["token"])'); }
# arrive NODE: what `install.sh --move-from` runs.
arrive() {
  x -e SYNCLOUD_MOVE_TOKEN="$TOKEN" -e SYNCLOUD_RECOVERY_KEY="$(cat "$BIN/recovery-key")" -e SYNCLOUD_MOVE_ALLOW_HTTP=1 $1 \
    /opt/sc/syncloud-controller recover --data-dir /data --env-file /etc/syncloud/controller.env --public-ip $NEW_IP \
    --move-from "http://$CTL_IP:7070" --postgres-image "$PG_FLAG" --yes 2>&1
}
# copied NODE OUTPUT: orders was copied ahead, whole, and nothing else was.
copied() {
  for want in "copying orders ahead" "orders: the copy is up to date" "orders: copied up to the last write"; do
    grep -qF "$want" <<<"$2" || fail "no \"$want\" in: $2"
  done
  ! grep -qE "copying (ha|kv) ahead|restored during the switch" <<<"$2" || fail "unexpected copies: $2"
  [ -z "$(x $1 docker ps -aq --filter label=syncloud.copy)" ] || fail "a copy's container is left"
  [ "$(x $1 docker volume ls -q --filter label=syncloud.copy | wc -l)" = 1 ] || fail "copy volumes: $(x $1 docker volume ls --filter label=syncloud.copy)"
}
start_new() { # NODE
  x -d $1 sh -c "/opt/sc/syncloud-controller --dev --data-dir /data --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $NEW_IP:7443 --public-ip $NEW_IP --base-domain off $CTL_FLAGS > /var/log/controller.log 2>&1"
  for _ in $(seq 1 60); do x $1 curl -fs localhost:7070/api/v1/system/status >/dev/null 2>&1 && break; sleep 1; done
  x $1 /opt/sc/syncloud-agent join --controller http://127.0.0.1:7070 --token-file /data/local-rejoin.token --name ctl-0 --data-dir /agent >/dev/null
  x -d $1 sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on > /var/log/agent.log 2>&1"
  x $1 curl -fs -c /tmp/jar -H 'content-type: application/json' localhost:7070/api/v1/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null || fail "sign in on the new server"
}
move_state() { api $P/cluster-move 2>/dev/null | py 'print(d["move"]["state"] if d["move"] else "")'; }

echo "== a move, cancelled"
ha_here
wait_for "nothing in the way of a move" clean
BLOG_BEFORE=$(containers blog-production-site-)
[ -n "$BLOG_BEFORE" ] || fail "no container of the blog"
new_server $E2E-ctl2
start_move
out=$(arrive $E2E-ctl2) || fail "move: $out"
copied $E2E-ctl2 "$out"
[ "$(move_state)" = ready ] || fail "the old controller is $(move_state)"
[ -z "$(member $E2E-ctl orders)" ] || fail "orders still runs on the old server"
[ "$(running $SVC)" = 0 ] || fail "web still runs: $(api $SVC/tasks)"
[ "$(containers blog-production-site-)" = "$BLOG_BEFORE" ] || fail "a service that uses nothing moved was touched"
[ "$(primary_on ha)" = w1 ] || fail "ha's primary did not move to the worker: $(primary_on ha)"
code=$(x $CTL curl -s -o /dev/null -w '%{http_code}' -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' localhost:7070/api/v1/projects -d '{"name":"late"}')
[ "$code" = 409 ] || fail "a change during the move was answered $code"
AT_FREEZE=$(acked)
sleep 5
[ "$(acked)" = "$AT_FREEZE" ] || fail "a write was answered after the database stopped"
api -X DELETE $P/cluster-move >/dev/null
wait_for "orders back" '[ "$(health orders 2>/dev/null)" = healthy ]'
wait_for "web back" '[ "$(running $SVC)" = 2 ]'
wait_for "the application writing again" '[ $(acked) -gt $((AT_FREEZE + 10)) ]'
wait_for "kv back" '[ "$(health kv 2>/dev/null)" = healthy ]'
[ "$(vk kv SET after-cancel 1)" = OK ] || fail "kv takes no writes after the cancel"
wait_for "the Git server back" 'git_api http://127.0.0.1:3002/api/v1/repos/syncloud/web >/dev/null 2>&1'
echo "  ✓ stopped only what had to stop; after the cancel everything carries on"
start_new $E2E-ctl2
CTL=$E2E-ctl2
wait_for "the new server hears of the cancel" 'api $P/cluster-restore | py "assert d[\"recovery\"][\"move\"][\"cancelled\"]" 2>/dev/null'
CTL=$E2E-ctl
[ "$(epoch)" = 1 ] || fail "a cancelled move took the storage over: epoch $(epoch)"
docker rm -fv $E2E-ctl2 >/dev/null
echo "  ✓ the new server took nothing over"

echo "== the move"
ha_here
wait_for "nothing in the way of a move" clean
BLOG_BEFORE=$(containers blog-production-site-)
new_server $E2E-ctl3
start_move
STARTED=$(date +%s)
out=$(arrive $E2E-ctl3) || fail "move: $out"
copied $E2E-ctl3 "$out"
echo "  ✓ orders was copied while the old cluster ran"
start_new $E2E-ctl3
# When the application can write again, on the new server.
(until app $E2E-ctl3 "INSERT INTO writes DEFAULT VALUES" >/dev/null 2>&1; do sleep 1; done; date +%s >"$BIN/first-new") &
WAITING=$!
wait_for "the old controller handing over" '[ "$(move_state)" = committed ]'
CTL=$E2E-ctl3
finished() { api $P/cluster-restore 2>/dev/null | py 'r = d["recovery"]; assert r and r.get("finishedAt"), r' 2>/dev/null; }
wait_for "the new controller finishing" finished
rm -f "$BIN/writing"
echo "  ✓ moved by itself in $(($(date +%s) - STARTED))s"
wait_for "the application writing on the new server" '[ -s "$BIN/first-new" ]'
kill $WAITING 2>/dev/null || true
echo "  ✓ writes were stopped for $(($(cat "$BIN/first-new") - $(cat "$BIN/last-ack")))s"
api $P/databases/orders/events | grep -qF "took over the copy" || fail "orders did not run on the copy: $(api $P/databases/orders/events | head -c 1500)"
! api $P/databases/orders/events | grep -qF "rebuilding from backup" || fail "orders was restored as well"

c=$(member $E2E-ctl3 orders)
[ -n "$c" ] || fail "orders does not run on the new server"
x $E2E-ctl3 docker exec $c psql -h /tmp -U syncloud_admin -d orders -qAtc 'SELECT id FROM writes' | sort >"$BIN/there"
lost=$(comm -23 <(sort "$BIN/acked") "$BIN/there")
[ -z "$lost" ] || fail "writes that were answered are gone: $(head -5 <<<"$lost") … of $(acked)"
echo "  ✓ all $(acked) answered writes are on the new server"
[ "$(creds orders)" = "$PGCREDS" ] || fail "orders: other host or password"
[ "$(creds ha)" = "$HACREDS" ] || fail "ha: other host or password"
[ "$(creds kv)" = "$KVCREDS" ] || fail "kv: other host or password"
app $E2E-ctl3 "INSERT INTO writes DEFAULT VALUES" || fail "the application cannot write on the new server"
wait_for "ha healthy" '[ "$(health ha 2>/dev/null)" = healthy ]'
[ "$(primary_on ha)" = w1 ] || fail "ha's primary: $(primary_on ha)"
[ "$(count ha kept)" = 50 ] || fail "ha has $(count ha kept) rows"
[ "$(vk kv DBSIZE)" = 201 ] || fail "kv has $(vk kv DBSIZE) keys"
[ "$(vk kv GET k:77)" = v77 ] || fail "kv k:77: $(vk kv GET k:77)"
git_api http://127.0.0.1:3002/api/v1/repos/syncloud/web >/dev/null || fail "the Git repository is gone"
wait_for "web on the new cluster" '[ "$(running $SVC)" = 2 ] && [ "$(running $BLOG)" = 1 ]'
[ "$(containers blog-production-site-)" = "$BLOG_BEFORE" ] || { api $BLOG/tasks | head -c 2000; echo; x $CTL sh -c 'grep -E "node status|replacing|svc_|recovery" /var/log/controller.log | tail -30' | cut -c1-300; fail "the blog's container was replaced: $BLOG_BEFORE -> $(containers blog-production-site-)"; }
api $P/nodes | py 'assert sum(n["connected"] for n in d["items"]) == 2, d' || fail "the worker did not follow"
[ "$(epoch)" = 2 ] || fail "owner epoch $(epoch)"
now=$(listing syncloud-pg)
grep -q "/g2/basebackups_005/" <<<"$now" || fail "no base backup in the new generation"
echo "  ✓ same names and passwords; the replica leads; data, Git, services and the worker are there; new backups made"

out=$(x $E2E-ctl curl -s -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' -X POST localhost:7070/api/v1/backups)
grep -qi "handed the cluster over" <<<"$out" || fail "the old controller accepts changes: $out"
sleep 70 # past its next look at the owner marker
[ "$(epoch)" = 2 ] || fail "the old controller took the storage back"
echo "  ✓ the old controller writes nothing"

echo "PASS"

#!/usr/bin/env bash
# Automatic disaster recovery (Phase 29c). A cluster with a PostgreSQL and a
# Valkey database on the controller's server, the built-in Git server and a
# service on a worker is lost with its controller. On a new server only the
# restore command runs (what `install.sh --restore` runs): the data comes
# back under the same names and passwords, the worker finds the new
# controller by itself, new backups are made and the old archive is untouched.
# The old controller, back again, writes nothing. The cluster is lost and
# recovered a second time. A drill changes nothing in the storage.
#
#   test/e2e/dr.sh          # run and clean up
#   KEEP=1 test/e2e/dr.sh   # leave the nodes running for inspection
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
trap 'status=$?; [ "${KEEP:-0}" = 1 ] || docker rm -fv $S3 >/dev/null 2>&1 || true; cleanup; exit $status' EXIT
for i in $S3IMG $FORGEJO $VALKEY; do docker image inspect $i >/dev/null 2>&1 || docker pull -q $i >/dev/null; done
docker rm -fv $S3 $E2E-ctl2 $E2E-ctl3 $E2E-ctl4 >/dev/null 2>&1 || true
SECRET=minio-secret-123

before_setup() {
  echo "== S3 outside the cluster, given at setup"
  docker run -d --name $S3 --network $NET $S3IMG --access syncloud --secret $SECRET --port :9000 posix /tmp >/dev/null
  S3IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $S3)
  docker exec $S3 mkdir /tmp/recovery
  for _ in $(seq 1 30); do x $E2E-ctl curl -s -o /dev/null "http://$S3IP:9000/" && break; sleep 1; done
  # The controller's settings file travels in its backup.
  x $E2E-ctl sh -c "mkdir -p /etc/syncloud && printf 'SYNCLOUD_PUBLIC_IP=$CTL_IP\nSYNCLOUD_AGENT_ADVERTISE=$CTL_IP:7443\nSYNCLOUD_ACME_EMAIL=dr@example.com\n' > /etc/syncloud/controller.env"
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
  echo "--- recovery:"; api $P/cluster-restore 2>/dev/null | head -c 4000; echo
  echo "--- databases:"; api $P/databases 2>/dev/null | head -c 2000; echo
  echo "--- controller log:"; x $CTL sh -c 'grep -E "level=(WARN|ERROR)" /var/log/controller.log | tail -25' | cut -c1-300
  echo "--- worker log:"; x $E2E-w1 sh -c 'tail -8 /var/log/agent.log' | cut -c1-300
  fail "timed out: $d"
}
health() { api "$P/databases/$1" | py 'print(d["health"])'; }
sql() { api "$P/databases/$1/pg/execute" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'assert "error" not in d, d["error"]'; }
rows() { api "$P/databases/orders/pg/query" -d '{"sql":"SELECT count(*) FROM events"}' | py 'print(d["results"][-1]["rows"][0][0])'; }
creds() { api "$P/databases/$1/credentials" | py 'print(d["host"], d["password"])'; }
vk() {
  local db=$1 pw n c; shift
  pw=$(api "$P/databases/$db/credentials" | py 'print(d["password"])')
  for n in $CTL $E2E-w1; do
    c=$(x "$n" docker ps -q --filter label=syncloud.database=$db --filter label=syncloud.db_member=m0)
    [ -z "$c" ] || { x "$n" docker exec "$c" valkey-cli -a "$pw" --no-auth-warning "$@"; return; }
  done
  fail "no member of $db"
}
# listing FOLDER: every object under it with its checksum.
listing() { docker exec $S3 sh -c "cd /tmp/recovery/prod && find $1 -type f -exec md5sum {} + 2>/dev/null | sort -k2"; }
new_backup() { api -X POST $P/backups >/dev/null; }
# archived: wait until the rows written so far are in the archive.
archived() {
  local after; after=$(date -u +%s)
  switch_wal orders
  wait_for "the rows archived" 'api "$P/databases/orders/backups" | py "
import datetime
to = datetime.datetime.fromisoformat(d[\"window\"][\"to\"].replace(\"Z\", \"+00:00\")).timestamp()
assert to > $after + 1" 2>/dev/null'
}

echo "== a cluster with data"
api $P/projects -d '{"name":"shop"}' >/dev/null
api $P/databases -d '{"name":"orders","engine":"postgres","project":"shop","environment":"production","spec":{"memory":{"min":512},"replicas":{"min":0,"max":0},"nodes":["ctl-0"]}}' >/dev/null
api $P/databases -d '{"name":"kv","engine":"valkey","project":"shop","environment":"production","spec":{"memory":{"min":128},"replicas":{"min":0,"max":0},"nodes":["ctl-0"]}}' >/dev/null
SVC=$P/projects/shop/environments/production/services/web
api -X PUT $SVC -d '{"image":"busybox:1.37","command":["httpd","-f","-p","8080","-h","/etc"],"env":{"GREETING":"hello"},"ports":[{"container":8080}],"resources":{"cpu":0.05,"memory":16},"desiredCount":2,"placement":{"nodes":["w1"]}}' >/dev/null
wait_for "orders healthy" '[ "$(health orders 2>/dev/null)" = healthy ]'
wait_for "kv healthy" '[ "$(health kv 2>/dev/null)" = healthy ]'
wait_for "web on the worker" '[ "$(api $SVC/tasks | grep -o "\"desired\":\"running\",\"state\":\"running\"" | wc -l)" = 2 ]'
wait_for "the first base backup" 'api "$P/databases/orders/backups" | py "assert any(r[\"state\"] == \"ok\" for r in d[\"runs\"]) and len(d[\"backups\"]) >= 1" 2>/dev/null'
sql orders "CREATE TABLE events (id int PRIMARY KEY)"
sql orders "INSERT INTO events SELECT g FROM generate_series(1, 100) g"
vk kv EVAL "for i=1,200 do redis.call('set','k:'..i,'v'..i) end" 0 >/dev/null
api -X PUT $P/gitserver -d '{"enabled":true}' >/dev/null
wait_for "the Git server" 'api $P/gitserver | grep -q "\"state\":\"ready\""'
GITPW=$(api $P/gitserver/credentials | py 'print(d["password"])')
git_api() { x $CTL curl -fsS -u "syncloud:$GITPW" -H 'content-type: application/json' "$@"; }
git_api http://127.0.0.1:3002/api/v1/user/repos -d '{"name":"web","auto_init":true}' >/dev/null
archived
api -X POST $P/databases/kv/snapshots >/dev/null
api -X POST $P/gitserver/dumps >/dev/null
PGCREDS=$(creds orders) KVCREDS=$(creds kv)
workers() { x $E2E-w1 docker ps -q --filter name=shop-production-web- | sort | tr '\n' ' '; }
BEFORE=$(workers)
wait_for "the worker has the link to the address file" 'x $E2E-w1 grep -q address.json /agent/agent.json'
wait_for "the address file" 'listing syncloud-cluster | grep -q address.json'
new_backup
echo "  ✓ orders (100 rows), kv (200 keys), a Git repository and web, all backed up"

# recover NODE EXTRA...: what the installer does on a new server.
recover() {
  local n=$1; shift
  x -e SYNCLOUD_BACKUP_SECRET_ACCESS_KEY=$SECRET -e SYNCLOUD_RECOVERY_KEY="$(cat "$BIN/recovery-key")" $n \
    /opt/sc/syncloud-controller recover --data-dir /data --env-file /etc/syncloud/controller.env --public-ip $NEW_IP \
    --s3-endpoint "http://$S3IP:9000" --s3-bucket recovery --s3-access-key-id syncloud --yes "$@" 2>&1
}
start_recovered() { # NODE
  CTL=$1
  x -d -e SYNCLOUD_RECOVERY_NODE_WAIT=90s $CTL sh -c "/opt/sc/syncloud-controller --dev --data-dir /data --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $NEW_IP:7443 --public-ip $NEW_IP --base-domain off $CTL_FLAGS > /var/log/controller.log 2>&1"
  for _ in $(seq 1 60); do x $CTL curl -fs localhost:7070/api/v1/system/status >/dev/null 2>&1 && break; sleep 1; done
  x $CTL /opt/sc/syncloud-agent join --controller http://127.0.0.1:7070 --token-file /data/local-rejoin.token --name ctl-0 --data-dir /agent >/dev/null
  x -d $CTL sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on > /var/log/agent.log 2>&1"
  x $CTL curl -fs -c /tmp/jar -H 'content-type: application/json' localhost:7070/api/v1/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null || fail "sign in after the recovery"
}
new_server() { # NAME
  docker run -d --privileged --name $1 --hostname "${1#"$E2E"-}" --network "$NET" -v "$BIN:/opt/sc:ro" -v "$CACHE:/opt/cache:ro" syncloud-e2e-node dockerd -H unix:///var/run/docker.sock >/dev/null
  NODES+=($1)
  prepare_node $1
  load_images $1
  # The address of the newest server, for the steps that follow.
  NEW_IP=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $1)
}
finished() { api $P/cluster-restore 2>/dev/null | py 'r = d["recovery"]; assert r and r.get("finishedAt"), r' 2>/dev/null; }
verify() { # ROWS
  finished || true
  [ "$(creds orders)" = "$PGCREDS" ] || fail "orders: other host or password"
  [ "$(creds kv)" = "$KVCREDS" ] || fail "kv: other host or password"
  [ "$(health orders)" = healthy ] || fail "orders is $(health orders)"
  [ "$(rows)" = "$1" ] || fail "orders has $(rows) rows, want $1"
  [ "$(vk kv DBSIZE)" = 200 ] || fail "kv has $(vk kv DBSIZE) keys"
  [ "$(vk kv GET k:77)" = v77 ] || fail "kv k:77: $(vk kv GET k:77)"
  git_api http://127.0.0.1:3002/api/v1/repos/syncloud/web >/dev/null || fail "the Git repository is gone"
  [ "$(api $SVC/tasks | grep -o '"desired":"running","state":"running"' | wc -l)" = 2 ] || fail "web: $(api $SVC/tasks)"
  [ "$(workers)" = "$BEFORE" ] || fail "the worker's containers were replaced: $BEFORE -> $(workers)"
}

echo "== the controller's server is lost"
new_server $E2E-ctl2
docker network disconnect $NET $E2E-ctl
OLD_PG=$(listing syncloud-pg)
[ -n "$OLD_PG" ] || fail "no archive listed"
set +e; out=$(recover $E2E-ctl2); code=$?; set -e
[ $code = 3 ] || fail "recovered over an active controller without --take-over (exit $code): $out"
out=$(recover $E2E-ctl2 --take-over) || fail "recover: $out"
x $E2E-ctl2 grep -q "SYNCLOUD_PUBLIC_IP=$NEW_IP" /etc/syncloud/controller.env || fail "the settings file kept the old address"
x $E2E-ctl2 grep -q "SYNCLOUD_ACME_EMAIL=dr@example.com" /etc/syncloud/controller.env || fail "the settings file lost a setting"
STARTED=$(date +%s)
start_recovered $E2E-ctl2
wait_for "the recovery to finish" finished
echo "  ✓ recovered by itself in $(($(date +%s) - STARTED))s"
api $P/nodes | py 'assert sum(n["connected"] for n in d["items"]) == 2, d' || fail "the worker did not come back"
verify 100
echo "  ✓ same names and passwords; data, Git repository and web are back; the worker found the new controller by itself"
now_pg=$(listing syncloud-pg)
missing=$(comm -23 <(sort <<<"$OLD_PG") <(sort <<<"$now_pg"))
[ -z "$missing" ] || fail "the old archive changed: $missing"
grep -q "/g2/basebackups_005/" <<<"$now_pg" || fail "no base backup in the new generation: $(grep -c . <<<"$now_pg") objects"
echo "  ✓ the old archive is byte for byte as it was; a new base backup is in g2"

echo "== the old controller comes back"
docker network connect $NET $E2E-ctl
wait_for "it notices it was replaced" 'x $E2E-ctl curl -fs -b /tmp/jar localhost:7070/api/v1/cluster-restore | grep -q "took over"'
out=$(x $E2E-ctl curl -s -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' -X POST localhost:7070/api/v1/backups)
grep -qi "standby" <<<"$out" || fail "the replaced controller made a backup: $out"
sleep 70 # past its next look at the owner marker
docker exec $S3 cat /tmp/recovery/prod/syncloud-cluster/owner.json | py 'assert d["epoch"] == 2, d' || fail "the replaced controller took the storage back"
docker rm -fv $E2E-ctl >/dev/null
echo "  ✓ replaced: it refuses to write, and the storage stays with the new controller"

echo "== lost again, recovered again"
sql orders "INSERT INTO events SELECT g FROM generate_series(101, 150) g"
archived
api -X POST $P/databases/kv/snapshots >/dev/null
new_backup
BEFORE=$(workers)
new_server $E2E-ctl3
docker rm -fv $E2E-ctl2 >/dev/null
G2=$(listing syncloud-pg | grep /g2/)
out=$(recover $E2E-ctl3 --take-over) || fail "second recover: $out"
start_recovered $E2E-ctl3
wait_for "the second recovery to finish" finished
verify 150
now_pg=$(listing syncloud-pg)
missing=$(comm -23 <(sort <<<"$G2") <(sort <<<"$now_pg"))
[ -z "$missing" ] || fail "the second archive changed: $missing"
grep -q "/g3/basebackups_005/" <<<"$now_pg" || fail "no base backup in the third generation"
echo "  ✓ recovered a second time from g2 into g3, with the rows written after the first"

echo "== a drill"
archived
new_backup
new_server $E2E-ctl4
docker rm -fv $E2E-ctl3 >/dev/null
sleep 3
ALL=$(listing .)
out=$(recover $E2E-ctl4 --drill) || fail "drill: $out"
start_recovered $E2E-ctl4
wait_for "the drill to finish" finished
api $P/cluster-restore | py '
r = d["recovery"]
assert r["drill"] and r["active"], r
bad = [i for i in r["items"] if i["state"] != "done"]
assert not bad, bad' || fail "drill report"
[ "$(rows)" = 150 ] || fail "drill: orders has $(rows) rows"
sleep 60 # WAL would be archived by now, and a controller backup made
[ "$(listing .)" = "$ALL" ] || fail "a drill changed the storage: $(diff <(echo "$ALL") <(listing .) | head)"
echo "  ✓ the drill restored everything and changed nothing in the storage"

echo "PASS"

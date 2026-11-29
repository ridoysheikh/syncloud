#!/usr/bin/env bash
# One recovery storage, everything backed up by default (Phase 29b): the
# storage is given at setup (S3 outside the cluster) and then, without any
# further settings, the controller, a PostgreSQL database, a Valkey
# database, the built-in Git server and the registry are backed up there; a
# deleted database comes back from its kept backup.
#
#   test/e2e/protect.sh          # run and clean up
#   KEEP=1 test/e2e/protect.sh   # leave the nodes running for inspection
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
docker rm -fv $S3 >/dev/null 2>&1 || true

# S3 on the test network but outside the cluster, given at setup.
before_setup() {
  echo "== S3 outside the cluster, given at setup"
  docker run -d --name $S3 --network $NET $S3IMG --access syncloud --secret minio-secret-123 --port :9000 posix /tmp >/dev/null
  local ip; ip=$(docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $S3)
  docker exec $S3 mkdir /tmp/recovery
  for _ in $(seq 1 30); do x $E2E-ctl curl -s -o /dev/null "http://$ip:9000/" && break; sleep 1; done
  SETUP_EXTRA=",\"recovery\":{\"url\":\"http://$ip:9000\",\"accessKeyId\":\"syncloud\",\"secretAccessKey\":\"minio-secret-123\",\"pathStyle\":true,\"bucket\":\"recovery\",\"prefix\":\"prod\"}"
}
setup_cluster
docker save $FORGEJO -o "$BIN/forgejo.tar"
docker save $VALKEY -o "$BIN/valkey.tar"
for t in registry traefik vlogs vmetrics forgejo; do x $E2E-ctl docker load -q -i /opt/sc/$t.tar >/dev/null; done
for n in "${NODES[@]}"; do x "$n" docker load -q -i /opt/sc/valkey.tar >/dev/null; done
wait_mesh

P=localhost:7070/api/v1
apie() { x $E2E-ctl curl -sS -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' "$@"; }
py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
wait_for() { # description, condition (shell)
  local d=$1; shift
  for _ in $(seq 1 150); do eval "$@" && return 0; sleep 2; done
  echo "--- protection:"; api $P/backups/protection | head -c 3000; echo
  echo "--- controller log:"; x $E2E-ctl sh -c 'grep -E "level=(WARN|ERROR)" /var/log/controller.log | tail -25' | cut -c1-300
  fail "timed out: $d"
}
health() { api "$P/databases/$1" | py 'print(d["health"])'; }
w() { api "$P/databases/$1/pg/execute" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'assert "error" not in d, d["error"]'; }
q() { api "$P/databases/$1/pg/query" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'print(d["results"][-1]["rows"])'; }
# vk DATABASE ARGS...: valkey-cli on its primary, as the app user.
vk() {
  local db=$1 pw n c; shift
  pw=$(api "$P/databases/$db/credentials" | py 'print(d["password"])')
  for n in "${NODES[@]}"; do
    c=$(x "$n" docker ps -q --filter label=syncloud.database=$db --filter label=syncloud.db_member=m0)
    [ -z "$c" ] || { x "$n" docker exec "$c" valkey-cli -a "$pw" --no-auth-warning "$@"; return; }
  done
  fail "no member of $db"
}
objects() { docker exec $S3 sh -c "find /tmp/recovery/prod/$1 -type f 2>/dev/null | wc -l"; }

echo "== the controller backs up to the storage given at setup"
api $P/backups/config | py 'assert d["configured"] and d["config"]["endpointName"] == "recovery" and not d["insideCluster"] and d["carry"]["bucket"] == "recovery", d'
wait_for "a controller backup" '[ "$(api $P/backups | py "print(len(d[\"items\"]))" 2>/dev/null)" -ge 1 ]'
echo "  ✓ configured at setup; a backup is in s3://recovery/prod"

echo "== databases, with no backup settings"
api $P/databases -d '{"name":"orders","engine":"postgres","spec":{"memory":{"min":512},"replicas":{"min":0,"max":0}}}' >/dev/null
api $P/databases -d '{"name":"kv","engine":"valkey","spec":{"memory":{"min":128},"replicas":{"min":0,"max":0}}}' >/dev/null
ID=$(api $P/databases/orders | py 'print(d["id"])')
api $P/databases/orders | ID=$ID py 'import os; b = d["spec"]["postgres"]["backup"]; assert b["bucket"] == "recovery" and b["prefix"] == "prod/syncloud-pg/" + os.environ["ID"], b'
wait_for "orders healthy" '[ "$(health orders)" = healthy ]'
wait_for "kv healthy" '[ "$(health kv)" = healthy ]'
wait_for "the first base backup" 'api "$P/databases/orders/backups" | py "assert any(r[\"state\"] == \"ok\" for r in d[\"runs\"]) and len(d[\"backups\"]) >= 1" 2>/dev/null'
w orders "CREATE TABLE events (id int PRIMARY KEY)"
w orders "INSERT INTO events SELECT g FROM generate_series(1, 100) g"
AFTER=$(date -u +%s)
switch_wal orders
wait_for "the rows archived" 'api "$P/databases/orders/backups" | py "
import datetime
to = datetime.datetime.fromisoformat(d[\"window\"][\"to\"].replace(\"Z\", \"+00:00\")).timestamp()
assert to > $AFTER + 1" 2>/dev/null'
echo "  ✓ orders archives to the recovery storage ($(objects syncloud-pg/$ID) objects)"

echo "== Valkey snapshot and restore"
vk kv EVAL "for i=1,1000 do redis.call('set','k:'..i,'v'..i) end redis.call('expire','k:1',86400)" 0 >/dev/null
vk kv -n 3 SET queue:1 job >/dev/null
api -X POST $P/databases/kv/snapshots | py 'assert d["name"].startswith("snap-") and d["size"] > 0, d'
api $P/databases -d '{"name":"kv2","engine":"valkey","spec":{"memory":{"min":128},"replicas":{"min":0,"max":0}},"snapshot":{"from":"kv"}}' >/dev/null
wait_for "kv2 loaded" 'api "$P/databases/kv2/events" | py "assert any(e[\"kind\"] == \"restore\" and \"1001 keys\" in e[\"reason\"] for e in d[\"items\"])" 2>/dev/null'
[ "$(vk kv2 DBSIZE)" = 1000 ] || fail "kv2 has $(vk kv2 DBSIZE) keys"
[ "$(vk kv2 GET k:77)" = v77 ] || fail "kv2 k:77: $(vk kv2 GET k:77)"
ttl=$(vk kv2 TTL k:1); [ "$ttl" -gt 80000 ] && [ "$ttl" -le 86400 ] || fail "kv2 TTL k:1: $ttl"
[ "$(vk kv2 TTL k:2)" = -1 ] || fail "kv2 k:2 got an expiry"
[ "$(vk kv2 -n 3 GET queue:1)" = job ] || fail "kv2 logical database 3: $(vk kv2 -n 3 GET queue:1)"
echo "  ✓ kv2 has all 1000 keys, with their expiry, and logical database 3"

echo "== Git server dump"
api -X PUT $P/gitserver -d '{"enabled":true}' >/dev/null
wait_for "the Git server" 'api $P/gitserver | grep -q "\"state\":\"ready\""'
wait_for "a dump" '[ "$(api $P/gitserver/dumps | py "print(len(d[\"items\"]))" 2>/dev/null)" -ge 1 ]'
[ "$(objects syncloud-git)" -ge 1 ] || fail "no dump object"
echo "  ✓ dumped by itself to the recovery storage"
# A repository of a few MB: the dump is copied out in many pieces, and is
# accepted only when it matches the file in the server's container.
PW=$(api $P/gitserver/credentials | py 'print(d["password"])')
x $E2E-ctl curl -fsS -u "syncloud:$PW" -H 'content-type: application/json' http://127.0.0.1:3002/api/v1/user/repos -d '{"name":"big"}' >/dev/null
x $E2E-ctl sh -c "
  set -e
  git config --global user.email e2e@example.com && git config --global user.name e2e && git config --global init.defaultBranch main
  mkdir -p /src/big && cd /src/big && git init -q
  head -c 6291456 /dev/urandom > blob && git add -A && git commit -qm blob
  git push -q http://syncloud:$PW@127.0.0.1:3002/syncloud/big.git main"
size=$(api -X POST $P/gitserver/dumps | py 'print(d["size"])') || fail "dump with a repository: $(x $E2E-ctl sh -c 'grep -i dump /var/log/controller.log | tail -5')"
[ "$size" -gt 6291456 ] || fail "the dump is smaller than the repository in it: $size"
echo "  ✓ a dump with a repository ($size bytes) arrives whole"

echo "== nothing at risk"
wait_for "everything protected" 'api $P/backups/protection | py "
bad = [(i[\"kind\"], i[\"name\"], i.get(\"reason\")) for i in d[\"items\"] if i[\"state\"] == \"at-risk\"]
assert not bad and {i[\"kind\"] for i in d[\"items\"]} >= {\"controller\", \"postgres\", \"valkey\", \"gitserver\", \"registry\"}, bad" 2>/dev/null'
api $P/registry/storage | py 'assert d["driver"] == "s3" and d["bucket"] == "recovery" and d["prefix"] == "prod/syncloud-registry", d'
echo "  ✓ controller, PostgreSQL, Valkey, Git server and registry are protected"

echo "== deleted databases come back"
api -X DELETE $P/databases/orders >/dev/null
api -X DELETE $P/databases/kv >/dev/null
wait_for "both gone" '! api $P/databases/orders >/dev/null 2>&1 && ! api $P/databases/kv >/dev/null 2>&1'
KEPT=$(api $P/backups/kept | py 'print(" ".join(k["id"] + "=" + k["name"] for k in d["items"]))')
PGK=$(tr ' ' '\n' <<<"$KEPT" | sed -n 's/=orders$//p'); VKK=$(tr ' ' '\n' <<<"$KEPT" | sed -n 's/=kv$//p')
[ -n "$PGK" ] && [ -n "$VKK" ] || fail "kept: $KEPT"
api $P/databases -d "{\"name\":\"orders-back\",\"engine\":\"postgres\",\"spec\":{\"memory\":{\"min\":512}},\"restore\":{\"kept\":\"$PGK\"}}" >/dev/null
api $P/databases -d "{\"name\":\"kv-back\",\"engine\":\"valkey\",\"spec\":{\"memory\":{\"min\":128},\"replicas\":{\"min\":0,\"max\":0}},\"snapshot\":{\"kept\":\"$VKK\"}}" >/dev/null
wait_for "orders-back healthy" '[ "$(health orders-back)" = healthy ]'
[ "$(q orders-back "SELECT count(*) FROM events")" = "[['100']]" ] || fail "orders-back rows: $(q orders-back "SELECT count(*) FROM events")"
wait_for "kv-back loaded" 'api "$P/databases/kv-back/events" | py "assert any(e[\"kind\"] == \"restore\" and \"1001 keys\" in e[\"reason\"] for e in d[\"items\"])" 2>/dev/null'
[ "$(vk kv-back DBSIZE)" = 1000 ] || fail "kv-back keys"
echo "  ✓ orders-back has the 100 rows and kv-back the 1001 keys, from the kept backups"

echo "PASS"

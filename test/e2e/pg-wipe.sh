#!/usr/bin/env bash
# A PostgreSQL database loses its data and the platform etcd, as on a wiped
# server whose controller was restored (Phase 29a): the database must not
# start again empty, nothing in its backup archive may change, and a restore
# from that archive brings the rows back.
#
#   test/e2e/pg-wipe.sh          # run and clean up
#   KEEP=1 test/e2e/pg-wipe.sh   # leave the nodes running for inspection
#
# The wipe happens inside the test's own Docker-in-Docker nodes only.
WITH_POSTGRES=1
WORKERS=w1
S3IMG=versity/versitygw:v1.8.0
. "$(dirname "$0")/lib.sh"
docker image inspect $S3IMG >/dev/null 2>&1 || docker pull -q $S3IMG >/dev/null
trap cleanup EXIT
setup_cluster
docker save $S3IMG -o "$BIN/s3.tar"
x $E2E-ctl docker load -q -i /opt/sc/s3.tar >/dev/null
wait_mesh

P=localhost:7070/api/v1
ENV=$P/projects/shop/environments/production
DB=$P/databases/orders
apie() { x $E2E-ctl curl -sS -b /tmp/jar -H 'content-type: application/json' -H 'Origin: http://localhost:7070' "$@"; } # body even on errors
py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
wait_for() { # description, condition (shell)
  local d=$1; shift
  for _ in $(seq 1 180); do eval "$@" && return 0; sleep 2; done
  echo "--- database:"; api "$DB" | head -c 3000; echo
  echo "--- backups:"; api "$DB/backups" | head -c 3000; echo
  echo "--- controller log:"; x $E2E-ctl tail -n 30 /var/log/controller.log
  fail "timed out: $d"
}
health() { api "$P/databases/$1" | py 'print(d["health"])'; }
w() { api "$P/databases/$1/pg/execute" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'assert "error" not in d, d["error"]'; }
q() { api "$P/databases/$1/pg/query" -d "$(python3 -c 'import json,sys; print(json.dumps({"sql": sys.argv[1]}))' "$2")" | py 'print(d["results"][-1]["rows"])'; }
# snapshot FILE: a checksum of every object in the S3 server's backup bucket.
snapshot() {
  x $E2E-ctl sh -c 'C=$(docker ps -q --filter name=shop-production-minio- | head -1); rm -rf /tmp/arch && docker cp "$C:/tmp/pg-backups" /tmp/arch && cd /tmp/arch && find . -type f -exec sha256sum {} + | sort -k2' >"$1"
  [ -s "$1" ] || fail "the archive snapshot is empty"
}

api $P/projects -d '{"name":"shop"}' >/dev/null

echo "== S3 server on ctl-0"
api -X PUT $ENV/services/minio -d "{\"image\":\"$S3IMG\",\"command\":[\"--access\",\"syncloud\",\"--secret\",\"minio-secret-123\",\"--port\",\":9000\",\"posix\",\"/tmp\"],\"ports\":[{\"container\":9000}],\"resources\":{\"cpu\":0.2,\"memory\":256},\"placement\":{\"node\":\"ctl-0\"},\"desiredCount\":1}" >/dev/null
for _ in $(seq 1 60); do api $ENV/services/minio/tasks | grep -q '"state":"running","ip":"10\.' && break; sleep 2; done
MIP=$(api $ENV/services/minio/tasks | grep -o '"state":"running","ip":"[0-9.]*"' | head -1 | grep -o '10\.[0-9.]*')
[ -n "$MIP" ] || fail "the S3 server is not running"
for _ in $(seq 1 30); do x $E2E-ctl curl -s -o /dev/null "http://$MIP:9000/" && break; sleep 1; done
api $P/s3/endpoints -d "{\"name\":\"minio\",\"url\":\"http://$MIP:9000\",\"accessKeyId\":\"syncloud\",\"secretAccessKey\":\"minio-secret-123\",\"pathStyle\":true}" >/dev/null
api $P/s3/endpoints/minio/buckets -d '{"name":"pg-backups"}' >/dev/null
echo "  ✓ S3 at $MIP:9000"

echo "== a database with backups on w1"
api $P/databases -d '{"name":"orders","engine":"postgres","project":"shop","environment":"production","spec":{"nodes":["w1"],"memory":{"min":512},"replicas":{"min":0,"max":0},"postgres":{"backup":{"endpoint":"minio","bucket":"pg-backups"}}}}' >/dev/null
wait_for "healthy" '[ "$(health orders)" = healthy ]'
wait_for "the first base backup" 'api "$DB/backups" | py "assert any(r[\"state\"] == \"ok\" for r in d[\"runs\"]) and len(d[\"backups\"]) >= 1" 2>/dev/null'
w orders "CREATE TABLE events (id int PRIMARY KEY)"
w orders "INSERT INTO events SELECT g FROM generate_series(1, 100) g"
AFTER=$(date -u +%s)
switch_wal orders
wait_for "the rows archived" 'api "$DB/backups" | py "
import datetime
to = datetime.datetime.fromisoformat(d[\"window\"][\"to\"].replace(\"Z\", \"+00:00\")).timestamp()
assert to > $AFTER + 1, (to, $AFTER)" 2>/dev/null'
echo "  ✓ 100 rows, a base backup and the WAL are in the archive"

echo "== wipe the database's data and etcd"
for n in $E2E-ctl $E2E-w1; do x $n pkill -f "[s]yncloud-agent run" || true; done
MEMBERS='docker ps -aq --filter label=syncloud.database=orders; docker ps -aq --filter label=syncloud.service=etcd'
for n in $E2E-ctl $E2E-w1; do x $n sh -c "ids=\$($MEMBERS); [ -z \"\$ids\" ] || docker stop -t 10 \$ids >/dev/null"; done
snapshot "$BIN/before"
for n in $E2E-ctl $E2E-w1; do
  x $n sh -c "ids=\$($MEMBERS); [ -z \"\$ids\" ] || docker rm -f \$ids >/dev/null"
  x $n sh -c 'docker volume ls -q | grep -E "^syncloud-(db|etcd)-" | xargs -r docker volume rm >/dev/null'
done
# A restored controller starts fresh, so it creates the etcd users again.
x $E2E-ctl sh -c 'pkill -f "[s]yncloud-controller"; sleep 2'
x -d $E2E-ctl sh -c "/opt/sc/syncloud-controller --dev --data-dir /data --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $CTL_IP:7443 --system-tasks=false --base-domain off ${CTL_FLAGS:-} >> /var/log/controller.log 2>&1"
for _ in $(seq 1 30); do x $E2E-ctl curl -fs localhost:7070/api/v1/system/status >/dev/null 2>&1 && break; sleep 1; done
x -d $E2E-ctl sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on >> /var/log/agent.log 2>&1"
x -d -e SYNCLOUD_WIREGUARD_MODE=kernel $E2E-w1 sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on >> /var/log/agent.log 2>&1"
echo "  ✓ wiped; controller and agents restarted"

echo "== nothing starts empty, the archive stays as it was"
started=""
for _ in $(seq 1 90); do # until it holds as data-missing, 180 s at most
  h=$(health orders 2>/dev/null || true)
  [ "$h" != healthy ] || { started=yes; break; }
  [ "$h" != data-missing ] || break
  sleep 2
done
if [ -n "$started" ]; then
  echo "orders is healthy again; its events table: $(q orders "SELECT to_regclass('events')" || true)"
  switch_wal orders # whatever it would write to the archive, now
  sleep 15
fi
snapshot "$BIN/after"
if ! diff "$BIN/before" "$BIN/after" >"$BIN/archive.diff"; then
  echo "--- archive changes:"; cat "$BIN/archive.diff"
  fail "the archive changed after the wipe${started:+ and orders started again on empty data}"
fi
[ -z "$started" ] || fail "orders started again on empty data"
[ "$(health orders)" = data-missing ] || fail "health is $(health orders), want data-missing"
api "$DB/events" | py 'assert any(e["kind"] == "data-missing" for e in d["items"]), d'
apie -X POST "$DB/backups" | grep -qi 'error' || fail "a backup of a database without data was accepted"
echo "  ✓ orders is data-missing; the archive is byte for byte unchanged; no backup runs"

echo "== restore from the untouched archive"
api $P/databases -d '{"name":"orders-recovered","engine":"postgres","project":"shop","environment":"production","spec":{"memory":{"min":512}},"restore":{"from":"orders"}}' >/dev/null
wait_for "the recovered database" '[ "$(health orders-recovered)" = healthy ]'
[ "$(q orders-recovered "SELECT count(*) FROM events")" = "[['100']]" ] || fail "rows lost: $(q orders-recovered "SELECT count(*) FROM events")"
echo "  ✓ orders-recovered has all 100 rows"

echo "PASS"

#!/usr/bin/env bash
# End-to-end test of data across regions (Phase 30f): two workers in eu, one
# in us and one in ap with the controller, 100 ms between regions.
#
#   1. a PostgreSQL database with its home in eu and a further replica in us:
#      the copies and the platform etcd spread as asked;
#   2. the primary freezes: the replica at home takes over;
#   3. eu drops out: the us replica takes over, url follows, and the writes
#      it never received are counted;
#   4. eu returns: its members are replicas again.
#
#   test/e2e/dataregions.sh          # run and clean up
#   KEEP=1 test/e2e/dataregions.sh   # leave the nodes running for inspection
WORKERS="e1 e2 u1 a1"
. "$(dirname "$0")/lib.sh"
WITH_POSTGRES=1
trap cleanup EXIT
setup_cluster
wait_mesh

P=localhost:7070/api/v1
ENV=$P/projects/shop/environments/production
DB=$P/databases/orders
py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
wait_for() { # description, condition (shell)
  local d=$1; shift
  for _ in $(seq 1 180); do eval "$@" >/dev/null 2>&1 && return 0; sleep 2; done
  echo "--- database:"; api "$DB" | head -c 4000; echo
  fail "timed out: $d"
}
health() { api "$DB" | py 'print(d["health"])'; }
primary() { api "$DB" | py 'print(d["state"]["primary"])'; }
member() { api "$DB" | py "print([m.get('$2','') for m in d['members'] if m['name']=='m$1'][0])"; }
nodec() { [ "$1" = ctl-0 ] && echo $E2E-ctl || echo "$E2E-$1"; }
node_id() { api $P/nodes | grep -o "\"id\":\"node_[a-z0-9]*\",\"name\":\"$1\"" | cut -d'"' -f4; }
ip_of() { docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $E2E-$1; }

echo "== 100 ms between the regions"
# delay NODE TARGET...: NODE's packets to the targets wait 50 ms.
delay() {
  local n=$1 ip; shift
  x $E2E-$n tc qdisc add dev eth0 root handle 1: prio bands 4
  x $E2E-$n tc qdisc add dev eth0 parent 1:4 handle 40: netem delay 50ms
  for ip in "$@"; do x $E2E-$n tc filter add dev eth0 parent 1: protocol ip prio 1 u32 match ip dst "$ip/32" flowid 1:4; done
}
EU="$(ip_of e1) $(ip_of e2)" US="$(ip_of u1)" AP="$(ip_of a1) $CTL_IP"
delay e1 $US $AP; delay e2 $US $AP
delay u1 $EU $AP
delay a1 $EU $US; delay ctl $EU $US

label() { api -X PUT "$P/nodes/$(node_id $1)/labels" -d "{\"region\":\"$2\",\"zone\":\"$3\"}" >/dev/null; }
label ctl-0 ap ap-1
# Members stay on the workers, so losing a region loses no controller.
api -X PUT "$P/nodes/$(node_id ctl-0)/schedulable" -d '{"schedulable":false}' >/dev/null
label e1 eu eu-1
label e2 eu eu-2
label u1 us us-1
label a1 ap ap-1

echo "== 1. create"
api $P/projects -d '{"name":"shop"}' >/dev/null
api "$P/databases" -d '{"name":"orders","engine":"postgres","project":"shop","environment":"production","spec":{"memory":{"min":384},"replicas":{"min":2,"max":2},"homeRegion":"eu","regions":["us"]}}' >/dev/null
wait_for "healthy: a leader and two streaming replicas" '[ "$(health)" = healthy ]'
api "$DB" | py '
data=[m for m in d["members"] if m["kind"]=="data"]
assert sorted(m["region"] for m in data)==["eu","eu","us"], data
assert len({m["node"] for m in data})==3, data
assert [m["region"] for m in data if m["role"]=="primary"]==["eu"], data'
echo "  ✓ primary and a replica in eu on two servers, a replica in us"
etcd_on() { local n=0; for c in "$@"; do n=$((n + $(x $E2E-$c docker ps -q --filter label=syncloud.service_id=etcd | wc -l))); done; echo $n; }
wait_for "one etcd member per region" '[ "$(etcd_on e1 e2)" = 1 ] && [ "$(etcd_on u1)" = 1 ] && [ "$(etcd_on a1)" = 1 ]'
echo "  ✓ the platform etcd has one member in each of the three regions"

eval "$(api "$DB/credentials" | py 'import shlex; print("URL="+shlex.quote(d["url"]))')"
api -X PUT "$ENV/services/client" -d "{\"image\":\"$PG_IMAGE\",\"command\":[\"sleep\",\"3600\"],\"resources\":{\"cpu\":0.05,\"memory\":128},\"placement\":{\"nodes\":[\"a1\"]},\"desiredCount\":1}" >/dev/null
wait_for "client task running" '[ "$(api "$ENV/services/client" | py "print(d[\"running\"])")" = 1 ]'
CTASK=$(api "$ENV/services/client/tasks" | py 'print([t["id"] for t in d["items"] if t["state"]=="running"][0])')
sql() { # statements
  printf '%s\n' "$1" | docker exec -i $E2E-a1 sh -c "docker exec -i -e PGCONNECT_TIMEOUT=5 \$(docker ps -q --filter label=syncloud.task_id=$CTASK) psql '$URL' -v ON_ERROR_STOP=1 -At" 2>&1
}
ins() { sql "INSERT INTO items (name) VALUES ('$1')" >/dev/null; }
count() { sql "SELECT count(*) FROM items"; }
wait_for "a write through url" 'sql "CREATE TABLE IF NOT EXISTS items (id serial PRIMARY KEY, name text)"'
ins first

echo "== 2. the primary freezes"
OLD=$(primary)
OLDNODE=$(member "$OLD" node); OLDTASK=$(member "$OLD" id)
x $(nodec $OLDNODE) sh -c "docker pause \$(docker ps -q --filter label=syncloud.task_id=$OLDTASK)" >/dev/null
t0=$SECONDS
wait_for "a new leader" '[ "$(primary)" != "$OLD" ]'
[ "$(member "$(primary)" region)" = eu ] || fail "the replica in $(member "$(primary)" region) took over, not the one at home"
wait_for "writes work again" 'ins second'
echo "  ✓ the eu replica took over; writes after $((SECONDS - t0))s"
x $(nodec $OLDNODE) sh -c "docker unpause \$(docker ps -aq --filter label=syncloud.task_id=$OLDTASK)" >/dev/null
wait_for "healthy again" '[ "$(health)" = healthy ]'

echo "== 3. eu drops out"
acked=$(count)
for i in $(seq 1 20); do ins "before-cut-$i"; acked=$((acked + 1)); done
cut() { for n in e1 e2; do x $E2E-$n sh -c "iptables $1 INPUT ! -i lo -j DROP && iptables $1 OUTPUT ! -o lo -j DROP"; done; }
cut -I
t0=$SECONDS
wait_for "the us replica leads" '[ "$(member "$(primary)" region)" = us ]'
wait_for "writes through url" 'ins third'
took=$((SECONDS - t0))
kept=$(($(count) - 1))
echo "  ✓ us took over and url follows; writes after ${took}s; lost rows: $((acked - kept)) of $acked acknowledged"

echo "== 4. eu returns"
cut -D
wait_for "healthy: every copy streams again" '[ "$(health)" = healthy ]'
[ "$(member "$(primary)" region)" = us ] || fail "the primary moved back by itself"
ins fourth || fail "no write after eu returned"
api "$DB/events" | py '
for e in d["items"]:
    if e["kind"]=="failover": print("  ·", e["from"], "→", e["to"], e["reason"])'
echo "  ✓ eu is back as replicas of the us primary"
echo "PASS"

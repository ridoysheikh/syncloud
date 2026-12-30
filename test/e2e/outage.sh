#!/usr/bin/env bash
# End-to-end test of a controller outage (Phase 30a). Losing the controller,
# or its network, must harm nothing that was running:
#
#   1. the controller's network is cut: no task is restarted or moved;
#   2. a worker reboots while the controller is down: its tasks and its
#      private network come back;
#   3. an edge's Traefik restarts while the controller is down: it still
#      serves;
#   4. a PostgreSQL primary freezes while the controller is down: the
#      database's url (not haUrl) reaches the new primary.
#
# Every scenario runs even when an earlier one fails.
#
#   test/e2e/outage.sh          # run and clean up
#   KEEP=1 test/e2e/outage.sh   # leave the nodes running for inspection
WORKERS="w1 w2 e1"
. "$(dirname "$0")/lib.sh"
WITH_TRAEFIK=1
WITH_POSTGRES=1
setup_cluster
x $E2E-e1 docker load -q -i /opt/sc/traefik.tar >/dev/null
wait_mesh

FAILED=()
ok() { echo "  ✓ $*"; }
bad() { echo "  ✗ $*"; FAILED+=("$*"); }
py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
# until_true SECONDS CONDITION: polls every 2 s.
until_true() {
  local end=$((SECONDS + $1))
  while ! eval "$2" >/dev/null 2>&1; do
    [ $SECONDS -lt $end ] || return 1
    sleep 2
  done
}

P=localhost:7070/api/v1
ENV=$P/projects/shop/environments/production
SVC=$ENV/services
# nodec NODE: its container (the controller's node is ctl-0 to the platform).
nodec() { [ "$1" = ctl-0 ] && echo $E2E-ctl || echo "$E2E-$1"; }
node_id() { api $P/nodes | grep -o "\"id\":\"node_[a-z0-9]*\",\"name\":\"$1\"" | cut -d'"' -f4; }
running() { api "$SVC/$1" | py 'print(d["running"])'; }
httpd() { # replicas, nodes (JSON array)
  echo "{\"image\":\"busybox:1.37\",\"command\":[\"httpd\",\"-f\",\"-p\",\"8080\",\"-h\",\"/etc\"],\"ports\":[{\"container\":8080}],\"resources\":{\"cpu\":0.05,\"memory\":16},\"placement\":{\"nodes\":$2},\"desiredCount\":$1}"
}

ctl_stop() {
  x $E2E-ctl sh -c 'pkill -9 -f "[s]yncloud-controller --dev"' || true
}
ctl_start() {
  x -d $E2E-ctl sh -c "/opt/sc/syncloud-controller --dev --data-dir /data --listen 0.0.0.0:7070 --agent-listen 0.0.0.0:7443 --agent-advertise $CTL_IP:7443 --system-tasks=false --base-domain off ${CTL_FLAGS:-} >> /var/log/controller.log 2>&1"
  until_true 60 "x $E2E-ctl curl -fs localhost:7070/api/v1/system/status" || fail "the controller did not come back"
  x $E2E-ctl curl -fs -c /tmp/jar -H 'content-type: application/json' localhost:7070/api/v1/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null
}
# task_containers NODE SERVICE: the IDs of the service's running containers.
task_containers() { x $E2E-$1 docker ps -q --no-trunc --filter name=shop-production-$2- | sort | tr '\n' ' '; }

echo "== setup: services, an edge, a database"
api $P/projects -d '{"name":"shop"}' >/dev/null
api $P/node-pools -d '{"name":"edge","role":"edge"}' >/dev/null
api -X PUT "$P/nodes/$(node_id e1)/pool" -d '{"pool":"edge"}' >/dev/null
api -X PUT $SVC/web -d "$(httpd 4 '["w1","w2"]')" >/dev/null
api -X PUT $SVC/one -d "$(httpd 1 '["w1"]')" >/dev/null
api -X PUT $SVC/two -d "$(httpd 1 '["w2"]')" >/dev/null
until_true 120 '[ "$(running web)" = 4 ] && [ "$(running one)" = 1 ] && [ "$(running two)" = 1 ]' || fail "services did not start"
E1=$(x $E2E-e1 hostname -i | awk '{print $1}')
# outside: a request from a machine that is not part of the cluster.
outside() { docker run --rm --network "$NET" --entrypoint curl syncloud-e2e-node -s -m 5 -o /dev/null -w '%{http_code}' -H 'Host: web-production-shop.localhost' "http://$E1/hostname"; }
until_true 120 '[ "$(outside)" = 200 ]' || fail "the edge does not serve web"

DB=$P/databases/orders
api $P/databases -d '{"name":"orders","engine":"postgres","project":"shop","environment":"production","spec":{"memory":{"min":512},"replicas":{"min":1,"max":1}}}' >/dev/null
health() { api "$DB" | py 'print(d["health"])'; }
primary() { api "$DB" | py 'print(d["state"]["primary"])'; }
member() { api "$DB" | py "print([m['$2'] for m in d['members'] if m['name']=='m$1'][0])"; }
until_true 300 '[ "$(health)" = healthy ]' || fail "the database did not start: $(api $DB | head -c 2000)"
api -X PUT "$SVC/client" -d "{\"image\":\"$PG_IMAGE\",\"command\":[\"sleep\",\"3600\"],\"resources\":{\"cpu\":0.05,\"memory\":128}}" >/dev/null
until_true 120 '[ "$(running client)" = 1 ]' || fail "no client task"
CNODE=$(api "$SVC/client/tasks" | py 'print([t["node"] for t in d["items"] if t["state"]=="running"][0])')
CTASK=$(api "$SVC/client/tasks" | py 'print([t["id"] for t in d["items"] if t["state"]=="running"][0])')
URL=$(api "$DB/credentials" | py 'print(d["url"])')
sql() { printf '%s\n' "$1" | docker exec -i $(nodec $CNODE) sh -c "docker exec -i -e PGCONNECT_TIMEOUT=3 \$(docker ps -q --filter label=syncloud.task_id=$CTASK) psql '$URL' -v ON_ERROR_STOP=1 -At" 2>&1; }
# The task's resolver may need a moment for the database's names.
CREATE="CREATE TABLE IF NOT EXISTS items (id serial PRIMARY KEY, name text)"
until_true 300 'sql "$CREATE"' || fail "no write through url from $CNODE: $(sql "$CREATE" || true)"
ok "services, the edge and the database are up"

echo "== 1. the controller's network is cut for 2 minutes"
BEFORE="$(task_containers w1 web)| $(task_containers w2 web)"
x $E2E-ctl sh -c 'iptables -I INPUT ! -i lo -j DROP && iptables -I OUTPUT ! -o lo -j DROP'
sleep 120
x $E2E-ctl sh -c 'iptables -D INPUT ! -i lo -j DROP && iptables -D OUTPUT ! -o lo -j DROP'
until_true 90 '[ "$(api $P/nodes | py "print(sum(1 for n in d[\"items\"] if n[\"status\"]!=\"ready\"))")" = 0 ]' || true
sleep 20
AFTER="$(task_containers w1 web)| $(task_containers w2 web)"
if [ "$AFTER" = "$BEFORE" ]; then ok "the same containers are running"; else bad "1: containers changed: $BEFORE -> $AFTER"; fi
until_true 120 '[ "$(running web)" = 4 ]' || bad "1: web did not return to 4 tasks"

echo "== 2. a worker reboots while the controller is down"
ctl_stop
docker restart -t 5 $E2E-w1 >/dev/null
until_true 90 "x $E2E-w1 docker info" || bad "2: docker on w1 after the reboot"
x -d $E2E-w1 sh -c "/opt/sc/syncloud-agent run --data-dir /agent --network on >> /var/log/agent.log 2>&1"
# reaches NODE SERVICE TARGET: from SERVICE's container on NODE, by name.
reaches() {
  local c
  c=$(x $E2E-$1 docker ps -q --filter name=shop-production-$2- | head -1)
  [ -n "$c" ] && x $E2E-$1 docker exec "$c" wget -q -T 3 -O /dev/null "http://$3:8080/hostname"
}
if until_true 90 'reaches w2 two one && reaches w1 one two'; then
  ok "both directions work by service name"
else
  bad "2: w1 did not come back: $(x $E2E-w1 docker ps -a --format '{{.Names}} {{.Status}}' | tr '\n' ';')"
fi
ctl_start
until_true 180 '[ "$(running web)" = 4 ] && [ "$(running one)" = 1 ] && [ "$(health)" = healthy ]' || bad "2: the cluster did not settle"

echo "== 3. an edge's Traefik restarts while the controller is down"
ctl_stop
x $E2E-e1 docker restart syncloud-edge-traefik >/dev/null
if until_true 30 '[ "$(outside)" = 200 ]'; then ok "the edge still serves"; else bad "3: the edge answers $(outside) without the controller"; fi
ctl_start
until_true 90 '[ "$(outside)" = 200 ]' || bad "3: the edge did not serve again"

echo "== 4. a primary freezes while the controller is down"
until_true 180 '[ "$(health)" = healthy ]' || bad "4: database not healthy before the test"
LEAD=$(primary); LEADNODE=$(member "$LEAD" node); LEADTASK=$(member "$LEAD" id)
ctl_stop
x $(nodec $LEADNODE) sh -c "docker pause \$(docker ps -q --filter label=syncloud.task_id=$LEADTASK)" >/dev/null
t0=$SECONDS
if until_true 60 "sql \"INSERT INTO items (name) VALUES ('no-controller')\""; then
  ok "a write through url after $((SECONDS - t0))s"
else
  bad "4: no write through url within 60 s"
fi
x $(nodec $LEADNODE) sh -c "docker unpause \$(docker ps -aq --filter label=syncloud.task_id=$LEADTASK)" >/dev/null || true
ctl_start
until_true 180 '[ "$(health)" = healthy ]' || bad "4: database not healthy after"

echo
if [ ${#FAILED[@]} -gt 0 ]; then
  printf 'FAILED (%d):\n' ${#FAILED[@]}; printf '  - %s\n' "${FAILED[@]}"
  exit 1
fi
echo "PASS"

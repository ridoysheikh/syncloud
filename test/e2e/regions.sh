#!/usr/bin/env bash
# End-to-end test of regions and zones (Phase 30b): four workers in two
# regions with 80 ms between them.
#
#   1. the suggested labels put the near servers together;
#   2. a project lives in the region with the most servers, and its services
#      spread over that region's zones;
#   3. a service in both regions has a task in each;
#   4. requests stay with the nearest copy;
#   5. a region that drops out has its tasks moved, the service says why, and
#      one comes back when the region does.
#
#   test/e2e/regions.sh          # run and clean up
#   KEEP=1 test/e2e/regions.sh   # leave the nodes running for inspection
WORKERS="e1 e2 u1 u2"
# The rebalancer moves a task only to a server with room: not left to how
# busy this computer is.
FREE_MEMORY_PERCENT=60
. "$(dirname "$0")/lib.sh"
setup_cluster
wait_mesh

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
SVC=$P/projects/shop/environments/production/services
node_id() { api $P/nodes | grep -o "\"id\":\"node_[a-z0-9]*\",\"name\":\"$1\"" | cut -d'"' -f4; }
ip_of() { docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" $E2E-$1; }
running() { api "$SVC/$1" | py 'print(d["running"])'; }
# where SERVICE: the nodes of its running tasks, sorted.
where() { api "$SVC/$1/tasks" | py 'print(" ".join(sorted(t["node"] for t in d["items"] if t["state"]=="running" and t["desired"]=="running")))'; }
httpd() { # replicas, placement (JSON)
  echo "{\"image\":\"busybox:1.37\",\"command\":[\"httpd\",\"-f\",\"-p\",\"8080\",\"-h\",\"/etc\"],\"ports\":[{\"container\":8080}],\"resources\":{\"cpu\":0.05,\"memory\":16},\"placement\":$2,\"desiredCount\":$1}"
}

echo "== 80 ms between the regions"
# delay NODE TARGET...: NODE's packets to the targets wait 40 ms.
delay() {
  local n=$1 ip; shift
  x $E2E-$n tc qdisc add dev eth0 root handle 1: prio bands 4
  x $E2E-$n tc qdisc add dev eth0 parent 1:4 handle 40: netem delay 40ms
  for ip in "$@"; do x $E2E-$n tc filter add dev eth0 parent 1: protocol ip prio 1 u32 match ip dst "$ip/32" flowid 1:4; done
}
EU="$(ip_of e1) $(ip_of e2)" US="$(ip_of u1) $(ip_of u2)"
delay e1 $US; delay e2 $US
delay u1 $EU $CTL_IP; delay u2 $EU $CTL_IP
delay ctl $US

echo "== 1. suggested labels"
suggested() {
  api $P/nodes/place-suggestions | py 'r={i["name"]:i["region"] for i in d["items"]}; assert r["e1"]==r["e2"] and r["u1"]==r["u2"] and r["e1"]!=r["u1"], r'
}
until_true 180 suggested || fail "suggestions: $(api $P/nodes/place-suggestions)"
echo "  ✓ e1 and e2 are suggested in one region, u1 and u2 in another"
label() { api -X PUT "$P/nodes/$(node_id $1)/labels" -d "{\"region\":\"$2\",\"zone\":\"$3\"}" >/dev/null; }
label ctl-0 eu eu-1
# The controller's node takes tasks in this setup: keep them on the workers,
# so the zones below are e1's and e2's.
api -X PUT "$P/nodes/$(node_id ctl-0)/schedulable" -d '{"schedulable":false}' >/dev/null
label e1 eu eu-1
label e2 eu eu-2
label u1 us us-1
label u2 us us-2

echo "== 2. the home region and its zones"
api $P/projects -d '{"name":"shop"}' >/dev/null
home=$(api $P/projects | py 'print([p["homeRegion"] for p in d["items"] if p["name"]=="shop"][0])')
[ "$home" = eu ] || fail "the project's home region is '$home', want eu"
api -X PUT $SVC/web -d "$(httpd 2 '{}')" >/dev/null
until_true 120 '[ "$(running web)" = 2 ]' || fail "web did not start"
[ "$(where web)" = "e1 e2" ] || fail "web runs on $(where web), want e1 e2"
echo "  ✓ a new project is at home in eu, and web runs in both of its zones"

echo "== 3. a service in both regions"
api -X PUT $SVC/both -d "$(httpd 2 '{"regions":["eu","us"]}')" >/dev/null
until_true 120 '[ "$(running both)" = 2 ]' || fail "both did not start"
case "$(where both)" in "e1 u"[12] | "e2 u"[12]) ;; *) fail "both runs on $(where both), want one task in each region" ;; esac
echo "  ✓ one task in each region: $(where both)"

echo "== 4. requests stay with the nearest copy"
for n in e1 e2 u1; do
  api -X PUT $SVC/c-$n -d "{\"image\":\"busybox:1.37\",\"command\":[\"sleep\",\"3600\"],\"resources\":{\"cpu\":0.05,\"memory\":16},\"placement\":{\"nodes\":[\"$n\"]},\"desiredCount\":1}" >/dev/null
  until_true 120 "[ \"\$(running c-$n)\" = 1 ]" || fail "no client on $n"
done
# answers NODE NAME: the tasks that answer 12 requests from the node's client.
answers() {
  local c
  c=$(x $E2E-$1 docker ps -q --filter name=shop-production-c-$1- | head -1)
  x $E2E-$1 docker exec "$c" sh -c "for i in \$(seq 1 12); do wget -q -T 5 -O - http://$2:8080/hostname; done" | sort -u | tr '\n' ' '
}
# task_on NODE SERVICE: the hostname of the service's task on the node.
task_on() { x $E2E-$1 sh -c "docker exec \$(docker ps -q --filter name=shop-production-$2- | head -1) cat /etc/hostname"; }
until_true 90 '[ "$(answers e1 web)" = "$(task_on e1 web) " ]' || fail "from e1, web answered by: $(answers e1 web)"
until_true 90 '[ "$(answers e2 web)" = "$(task_on e2 web) " ]' || fail "from e2, web answered by: $(answers e2 web)"
echo "  ✓ each eu node uses the web task in its own zone"
US_NODE=$(where both | tr ' ' '\n' | grep u)
until_true 90 '[ "$(answers u1 both)" = "$(task_on $US_NODE both) " ]' || fail "from u1, both answered by: $(answers u1 both)"
echo "  ✓ a us node uses the us task"
[ "$(answers u1 web | wc -w)" = 2 ] || fail "from u1 (no copy nearby), web answered by: $(answers u1 web)"
echo "  ✓ with no copy nearby, all of them answer"

echo "== 5. eu drops out"
cut() { for n in e1 e2; do x $E2E-$n sh -c "iptables $1 INPUT ! -i lo -j DROP && iptables $1 OUTPUT ! -o lo -j DROP"; done; }
cut -I
until_true 240 'case "$(where web)" in "u1 u2") ;; *) false ;; esac' || fail "web did not move to us: $(where web)"
status=$(api "$SVC/web" | py 'print(d["status"])')
case "$status" in *"outside region eu"*) ;; *) fail "web's status does not say why: '$status'" ;; esac
echo "  ✓ web moved to u1 and u2; status: $status"
cut -D
# why: what the controller did and what it sees, when nothing moved back.
why() {
  local s
  echo "--- controller"; x $E2E-ctl sh -c 'grep -E "rebalance|level=(WARN|ERROR)" /var/log/controller.log | tail -n 60' || true
  for s in web both; do echo "--- $s"; api $SVC/$s/tasks || true; echo; done
  echo "--- nodes"; api $P/nodes || true; echo
}
until_true 420 'case "$(where web)" in *e[12]*) ;; *) false ;; esac' || { why >&2; fail "no task came back to eu: $(where web) $(api $SVC/web | py 'print(d["status"])')"; }
echo "  ✓ eu is back and a task returned: $(where web)"
echo "PASS"

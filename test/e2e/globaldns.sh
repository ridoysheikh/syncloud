#!/usr/bin/env bash
# End-to-end test of global DNS (Phase 30e): two regions 80 ms apart, a
# subdomain handed to a load balancer in each, a real recursive resolver per
# region and a visitor (test/e2e/lbclient) asking for a page every second.
#
#   1. each region's resolver is sent to its own region;
#   2. the visitor's region and the controller stop together: the page loads
#      again from the other region within 45 seconds, and then keeps loading;
#   3. the region returns to the answers.
#
#   test/e2e/globaldns.sh          # run and clean up
#   KEEP=1 test/e2e/globaldns.sh   # leave the nodes running for inspection
WITH_TRAEFIK=1
WORKERS="e1 u1"
. "$(dirname "$0")/lib.sh"
CTL_FLAGS="--public-ip \$(hostname -i) --public-http :80 --firewall=false"
RESOLVERS=("$E2E-r-eu" "$E2E-r-us")
finish() {
  [ "${KEEP:-0}" = 1 ] || docker rm -fv "${RESOLVERS[@]}" >/dev/null 2>&1 || true
  cleanup
}
trap finish EXIT
docker rm -fv "${RESOLVERS[@]}" >/dev/null 2>&1 || true
setup_cluster
CGO_ENABLED=0 go build -o "$BIN/lbclient" ./test/e2e/lbclient
CGO_ENABLED=0 go build -o "$BIN/geotable" ./test/e2e/geotable
docker build -q -t syncloud-e2e-resolver -f test/e2e/resolver.Dockerfile test/e2e >/dev/null
x $E2E-ctl docker load -q -i /opt/sc/traefik.tar >/dev/null
TRAEFIK_TOKEN=$(x $E2E-ctl cat /data/traefik.token)
x $E2E-ctl docker run -d --name traefik --network host traefik:v3.7.13 \
  --entrypoints.web.address=:80 --entrypoints.websecure.address=:443 --entrypoints.websecure.http.tls=true \
  --providers.http.endpoint=http://127.0.0.1:7070/internal/traefik/config --providers.http.pollInterval=2s \
  "--providers.http.headers.X-Syncloud-Token=$TRAEFIK_TOKEN" >/dev/null
for w in $WORKERS; do x $E2E-$w docker load -q -i /opt/sc/traefik.tar >/dev/null; done
wait_mesh

py() { python3 -c "import json,sys; d=json.load(sys.stdin); $1"; }
until_true() {
  local end=$((SECONDS + $1))
  while ! eval "$2" >/dev/null 2>&1; do
    [ $SECONDS -lt $end ] || return 1
    sleep 2
  done
}
P=localhost:7070/api/v1
SVC=$P/projects/shop/environments/production/services
HOST=web-production-shop.localhost
ZONE=lb.example.test
node_id() { api $P/nodes | grep -o "\"id\":\"node_[a-z0-9]*\",\"name\":\"$1\"" | cut -d'"' -f4; }
ip_of() { docker inspect -f "{{(index .NetworkSettings.Networks \"$NET\").IPAddress}}" "$1"; }
E1=$(ip_of $E2E-e1) U1=$(ip_of $E2E-u1)

echo "== two regions, 80 ms apart"
# delay NODE TARGET...: NODE's packets to the targets wait 40 ms.
delay() {
  local n=$1 ip; shift
  x $E2E-$n tc qdisc add dev eth0 root handle 1: prio bands 4
  x $E2E-$n tc qdisc add dev eth0 parent 1:4 handle 40: netem delay 40ms
  for ip in "$@"; do x $E2E-$n tc filter add dev eth0 parent 1: protocol ip prio 1 u32 match ip dst "$ip/32" flowid 1:4; done
}
delay e1 $U1; delay ctl $U1; delay u1 $E1 $CTL_IP
label() { api -X PUT "$P/nodes/$(node_id $1)/labels" -d "{\"region\":\"$2\",\"zone\":\"$2-1\"}" >/dev/null; }
label ctl-0 eu; label e1 eu; label u1 us
api $P/projects -d '{"name":"shop"}' >/dev/null
api $P/node-pools -d '{"name":"edge","role":"edge"}' >/dev/null
for w in $WORKERS; do api -X PUT "$P/nodes/$(node_id $w)/pool" -d '{"pool":"edge"}' >/dev/null; done
# The controller's node takes no tasks: one copy of web in each region, on the
# load balancers' servers. An edge pool takes only tasks that name it.
api -X PUT "$P/nodes/$(node_id ctl-0)/schedulable" -d '{"schedulable":false}' >/dev/null
api -X PUT $SVC/web -d '{"image":"busybox:1.37","command":["httpd","-f","-p","8080","-h","/etc"],"ports":[{"container":8080}],"resources":{"cpu":0.05,"memory":16},"placement":{"regions":["eu","us"],"pools":["edge"]},"desiredCount":2}' >/dev/null
# why ADDRESS: what the failing load balancer and the services look like.
why() {
  local n
  echo "--- from ctl:"; x $E2E-ctl curl -s -i -m 3 -H "Host: $HOST" "http://$1/hostname" || true
  echo "--- tasks:"; api $SVC/web/tasks || true
  echo; echo "--- web's servers in what the controller gives e1:"
  x $E2E-ctl curl -s -m 3 -H "X-Syncloud-Token: $TRAEFIK_TOKEN" "http://127.0.0.1:7070/internal/traefik/config?edge=e1" |
    py 'print({k: v["loadBalancer"]["servers"] for k, v in d["http"]["services"].items() if k.startswith("svc-")})' || true
  echo "--- controller:"; x $E2E-ctl sh -c 'grep -v "msg=http" /var/log/controller.log | tail -n 60' || true
  for n in $E2E-e1 $E2E-u1; do
    echo "--- $n traefik:"; x $n sh -c 'for c in $(docker ps -aq --filter name=traefik); do docker logs --tail 30 $c 2>&1; done' || true
    echo "--- $n agent:"; x $n tail -n 30 /var/log/agent.log || true
  done
}
# served ADDRESS: web itself answers there, with its container's name. A status
# of 200 is not enough: with no base domain a load balancer gives any name it
# has no route for to the dashboard.
served() { x $E2E-ctl curl -fs -m 3 -H "Host: $HOST" "http://$1/hostname" | grep -qxE '[0-9a-f]{12}'; }
for ip in $CTL_IP $E1 $U1; do
  until_true 180 "served $ip" || { why "$ip"; fail "the load balancer at $ip does not serve web: $(api $P/edges)"; }
done
echo "  ✓ three load balancers serve web"

echo "== resolvers, and where everything is"
for r in "${RESOLVERS[@]}"; do
  docker run -d --name "$r" --network "$NET" syncloud-e2e-resolver sh -c "cat > /etc/unbound/unbound.conf <<CONF
server:
  interface: 0.0.0.0
  access-control: 0.0.0.0/0 allow
  module-config: iterator
  username: \"\"
  chroot: \"\"
  use-syslog: no
  local-zone: \"test.\" nodefault
stub-zone:
  name: $ZONE
  stub-addr: $E1
  stub-addr: $U1
CONF
exec unbound -d" >/dev/null
done
R_EU=$(ip_of "${RESOLVERS[0]}") R_US=$(ip_of "${RESOLVERS[1]}")
"$BIN/geotable" "$CTL_IP=50,8" "$E1=50,8" "$R_EU=50,8" "$U1=40,-74" "$R_US=40,-74" >"$BIN/table.bin"
x $E2E-ctl mkdir -p /data/geodb
docker cp "$BIN/table.bin" $E2E-ctl:/data/geodb/table.bin
# The controller reads the table when it starts.
CTL_CMD=$(x $E2E-ctl sh -c 'tr "\0" " " < /proc/$(pgrep -f "^/opt/sc/syncloud-controller" | head -1)/cmdline')
x $E2E-ctl sh -c 'pkill -f "^/opt/sc/syncloud-controller"; sleep 3'
x -d $E2E-ctl sh -c "$CTL_CMD >> /var/log/controller.log 2>&1"
until_true 60 "x $E2E-ctl curl -fs $P/system/status" || fail "the controller did not come back"
x $E2E-ctl curl -fs -c /tmp/jar -H 'content-type: application/json' $P/auth/login -d '{"email":"e2e@example.com","password":"e2e-password-123"}' >/dev/null
wait_mesh
api -X PUT $P/global-dns -d "{\"zone\":\"$ZONE\",\"nameServers\":[\"e1\",\"u1\"]}" >/dev/null

# asks RESOLVER: the addresses it has for the project's name, sorted.
asks() { x "$1" nslookup -type=a shop.$ZONE 127.0.0.1 2>/dev/null | awk '/^Name:/{n=1} n && /^Address/{print $2}' | sort | tr '\n' ' '; }
sorted() { printf '%s\n' "$@" | sort | tr '\n' ' '; }
EU_WANT=$(sorted $CTL_IP $E1) US_WANT=$(sorted $U1)
until_true 120 '[ "$(asks ${RESOLVERS[0]})" = "$EU_WANT" ]' || fail "from eu: $(asks ${RESOLVERS[0]}), want $EU_WANT; $(api $P/global-dns)"
until_true 90 '[ "$(asks ${RESOLVERS[1]})" = "$US_WANT" ]' || fail "from us: $(asks ${RESOLVERS[1]}), want $US_WANT"
echo "  ✓ each region's resolver is sent to its own region"

echo "== eu and the controller stop"
"$BIN/lbclient" -dns "$R_EU:53" -name shop.$ZONE -prefer "$E1" -host "$HOST" -duration 100s >/tmp/lbclient-$$.log 2>/tmp/lbclient-$$.err &
CLIENT=$!
sleep 10
grep -q "ok $E1" /tmp/lbclient-$$.err || { why "$E1"; fail "the visitor was not using e1: $(tail -3 /tmp/lbclient-$$.err)"; }
# A region that is gone answers nothing. Freezing its containers instead would
# leave their kernels accepting connections, which no dead server does.
isolate() { local n; for n in ctl e1; do x $E2E-$n sh -c "iptables $1 INPUT ! -i lo -j DROP && iptables $1 OUTPUT ! -o lo -j DROP"; done; }
isolate -I
wait $CLIENT
read -r summary </tmp/lbclient-$$.log
echo "  visitor: $summary"
failures=${summary#*failures=} failures=${failures%% *}
longest=${summary##*longest=}
[ "$failures" -gt 0 ] || fail "the visitor never noticed: the test proves nothing"
[ "$longest" -lt 45 ] || fail "the visitor was without the page for $longest s: $(tail -5 /tmp/lbclient-$$.err)"
# us still lists eu's copy of web; it must have stopped using it.
[ "$(tail -20 /tmp/lbclient-$$.err | grep -c " ok $U1$")" = 20 ] || fail "us does not serve every request at the end: $(tail -20 /tmp/lbclient-$$.err)"
echo "  ✓ the page loaded from us again after $longest s, with no controller"

echo "== eu returns"
isolate -D
until_true 180 '[ "$(asks ${RESOLVERS[0]})" = "$EU_WANT" ]' || fail "eu did not return: $(asks ${RESOLVERS[0]})"
echo "  ✓ eu's resolver is sent to eu again"
rm -f /tmp/lbclient-$$.log /tmp/lbclient-$$.err

echo "PASS"

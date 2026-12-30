#!/usr/bin/env bash
# End-to-end test of load balancer failover (Phase 30c): two edge load
# balancers, a name that follows them in a fake DNS provider (test/e2e/
# domainsim), and a visitor outside the cluster (test/e2e/lbclient) asking for
# a page every second. One edge is frozen. The visitor must be served again
# within 90 seconds, and the edge must return to the name once it is back.
#
#   test/e2e/lbfailover.sh          # run and clean up
#   KEEP=1 test/e2e/lbfailover.sh   # leave the nodes running for inspection
WITH_TRAEFIK=1
WITH_DOMAINSIM=1
. "$(dirname "$0")/lib.sh"
# The controller's public address is its own in the test network, and the host
# firewall is off so the visitor can ask the fake DNS server on this node.
CTL_FLAGS="$DOMAINSIM_FLAGS --public-ip \$(hostname -i) --public-http :80 --firewall=false"
setup_cluster
CGO_ENABLED=0 go build -o "$BIN/lbclient" ./test/e2e/lbclient
x -d $E2E-ctl sh -c "/opt/sc/domainsim --dns 0.0.0.0:9153 --control 0.0.0.0:9102 > /var/log/domainsim.log 2>&1"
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
node_id() { api $P/nodes | grep -o "\"id\":\"node_[a-z0-9]*\",\"name\":\"$1\"" | cut -d'"' -f4; }
W1=$(x $E2E-w1 hostname -i | awk '{print $1}')
W2=$(x $E2E-w2 hostname -i | awk '{print $1}')

echo "== two edge load balancers"
api $P/projects -d '{"name":"shop"}' >/dev/null
api $P/node-pools -d '{"name":"edge","role":"edge"}' >/dev/null
for w in w1 w2; do api -X PUT "$P/nodes/$(node_id $w)/pool" -d '{"pool":"edge"}' >/dev/null; done
api -X PUT $SVC/web -d '{"image":"busybox:1.37","command":["httpd","-f","-p","8080","-h","/etc"],"ports":[{"container":8080}],"resources":{"cpu":0.05,"memory":16},"desiredCount":1}' >/dev/null
# served ADDRESS: web itself answers there, with its container's name. A status
# of 200 is not enough: with no base domain the load balancer gives a name it
# has no route for to the dashboard, which answers 200 too.
served() { x $E2E-ctl curl -fs -m 3 -H "Host: $HOST" "http://$1/hostname" | grep -qxE '[0-9a-f]{12}'; }
for ip in $CTL_IP $W1 $W2; do
  until_true 180 "served $ip" || fail "the load balancer at $ip does not serve web: $(api $P/edges)"
done
echo "  ✓ the controller and both edges serve web"

echo "== a name that follows them"
PROVIDER=$(api $P/dns/providers -d '{"name":"cf","type":"cloudflare","token":"cf-test-token"}' | py 'print(d["id"])')
api $P/domains -d "{\"name\":\"example.test\",\"provider\":\"$PROVIDER\"}" >/dev/null
api $P/domains/example.test/records/point -d '{"name":"app","follow":true}' >/dev/null
# holds ADDRESS...: the name holds exactly these.
holds() {
  api $P/domains/example.test/follows | py "w=sorted('$*'.split()); got=sorted(d['items'][0]['addresses']); assert got==w, got"
}
until_true 60 "holds $CTL_IP $W1 $W2" || fail "the name does not hold the three load balancers: $(api $P/domains/example.test/follows)"
sleep 40 # several rounds of tests: all three must pass them
holds $CTL_IP $W1 $W2 || fail "a healthy load balancer was dropped: $(api $P/domains/example.test/follows)"
echo "  ✓ app.example.test holds $CTL_IP, $W1 and $W2"

echo "== one edge freezes"
"$BIN/lbclient" -dns "$CTL_IP:9153" -name app.example.test -prefer "$W2" -host "$HOST" -duration 170s >/tmp/lbclient-$$.log 2>/tmp/lbclient-$$.err &
CLIENT=$!
sleep 15
grep -q "ok $W2" /tmp/lbclient-$$.err || fail "the visitor was not using w2: $(tail -3 /tmp/lbclient-$$.err)"
docker pause $E2E-w2 >/dev/null
FROZE=$SECONDS
until_true 90 "holds $CTL_IP $W1" || fail "w2 still in the name after 90 s: $(api $P/domains/example.test/follows)"
echo "  ✓ w2 left the name after $((SECONDS - FROZE)) s"
wait $CLIENT
read -r summary </tmp/lbclient-$$.log
echo "  visitor: $summary"
failures=${summary#*failures=} failures=${failures%% *}
longest=${summary##*longest=}
[ "$failures" -gt 0 ] || fail "the visitor never noticed: the test proves nothing"
[ "$longest" -lt 90 ] || fail "the visitor was without the page for $longest s"
tail -1 /tmp/lbclient-$$.err | grep -q ' ok ' || fail "the visitor was not served at the end"
echo "  ✓ the unluckiest visitor was without the page for $longest s"

echo "== the edge returns"
docker unpause $E2E-w2 >/dev/null
BACK=$SECONDS
until_true 180 "holds $CTL_IP $W1 $W2" || fail "w2 did not return to the name: $(api $P/domains/example.test/follows)"
echo "  ✓ w2 is back in the name after $((SECONDS - BACK)) s"
rm -f /tmp/lbclient-$$.log /tmp/lbclient-$$.err

echo "PASS"

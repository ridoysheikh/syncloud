#!/usr/bin/env bash
# Runs end-to-end suites side by side, each on a cluster of its own, and
# reports how long each took.
#
#   test/e2e/run.sh                   # the suites for what changed (uncommitted work)
#   test/e2e/run.sh -a v1.0.0         # the suites for what changed since a tag or commit
#   test/e2e/run.sh pg-wipe mesh      # these suites
#   test/e2e/run.sh release           # the release set
#   test/e2e/run.sh all               # every suite but the browser ones
#
#   -j N   suites at once (default 2; each needs 1–2 GB of memory)
#   -l     only list what would run
#
# Logs, with seconds since each suite began on every line, are in
# $E2E_LOGS (default /tmp/syncloud-e2e-logs/<time>).
set -euo pipefail
cd "$(dirname "$0")/../.."
DIR=test/e2e
RELEASE="mesh services deploy registry lifecycle builds metrics traffic autoscale alerts secgroups routing iam pools upgrade storage integrations gitserver restore dr migrate chaos"

JOBS=2 LIST=0 SINCE=HEAD
while getopts 'j:a:lh' o; do
  case $o in
    j) JOBS=$OPTARG ;;
    a) SINCE=$OPTARG ;;
    l) LIST=1 ;;
    *) sed -n '2,18p' "$0"; exit 0 ;;
  esac
done
shift $((OPTIND - 1))

all_suites() {
  for f in $DIR/*.sh; do
    case $(basename "$f" .sh) in lib | run | ui) ;; *) basename "$f" .sh ;; esac
  done
}

# suites_for PATH: the suites that exercise a changed file.
suites_for() {
  case $1 in
    $DIR/lib.sh | $DIR/run.sh | $DIR/node.Dockerfile) echo upgrade ;;
    $DIR/*.sh) basename "$1" .sh ;;
    *_test.go | *.md | web/* | plan/*) ;;
    internal/dbs/place* | internal/dbs/valkey_places*) echo dataregions ;;
    internal/dbs/* | images/postgres/*) echo pg-wipe postgres-single ;;
    internal/lbhealth/* | internal/addresses/* | internal/agent/probe/*) echo lbfailover ;;
    internal/mesh/* | internal/agent/netcfg/* | internal/hostfw/* | internal/firewall/*) echo mesh ;;
    internal/workload/* | internal/health/*) echo services ;;
    internal/jobs/*) echo deploy ;;
    internal/registry/* | internal/regmaint/* | internal/regstorage/*) echo registry ;;
    internal/builds/* | internal/gitremote/*) echo builds ;;
    internal/gitserver/*) echo gitserver ;;
    internal/gitconn/* | internal/gitprovider/*) echo integrations ;;
    internal/move/* | cmd/controller/move* | cmd/controller/recovermove*) echo migrate ;;
    internal/recovery/* | internal/ctladdr/* | cmd/controller/recover*) echo dr migrate ;;
    internal/backup/* | internal/secrets/*) echo restore protect dr ;;
    internal/dr/*) echo protect ;;
    internal/upgrade/* | internal/uninstall/* | scripts/install.sh) echo upgrade ;;
    internal/traefik/* | internal/ingress/* | internal/discovery/*) echo routing ;;
    internal/topology/*) echo regions ;;
    internal/ha/* | internal/replica/* | cmd/controller/standby* | cmd/controller/become* | cmd/controller/control.go | cmd/controller/upgradestandby* | cmd/controller/copy* | internal/fanout/*) echo failover ;;
    internal/geodns/* | internal/globaldns/* | internal/geodb/*) echo globaldns ;;
    internal/ports/*) echo ports ;;
    internal/alerts/* | internal/notify/*) echo alerts ;;
    internal/iam/* | internal/quota/*) echo iam ;;
    internal/secgroup/*) echo secgroups ;;
    internal/autoscale/*) echo autoscale ;;
    internal/metrics/*) echo metrics ;;
    internal/s3/*) echo storage ;;
    internal/dns/* | internal/certs/* | internal/acmedns/*) echo domains ;;
    internal/nodepool/* | internal/cloud/*) echo pools ;;
    internal/agent/* | internal/agentgw/* | internal/nodes/* | internal/store/* | cmd/*) echo services ;;
  esac
}

changed_suites() {
  { git diff --name-only "$SINCE"; git ls-files --others --exclude-standard; } |
    while read -r f; do suites_for "$f"; done | tr ' ' '\n' | sed '/^$/d' | sort -u
}

case ${1:-} in
  "") mapfile -t SUITES < <(changed_suites) ;;
  all) mapfile -t SUITES < <(all_suites) ;;
  release) read -ra SUITES <<<"$RELEASE" ;;
  *) SUITES=("$@") ;;
esac
if [ ${#SUITES[@]} -eq 0 ]; then echo "Nothing changed that a suite covers."; exit 0; fi
for s in "${SUITES[@]}"; do [ -f "$DIR/$s.sh" ] || { echo "no suite $s in $DIR" >&2; exit 2; }; done
echo "${#SUITES[@]} suite(s), $JOBS at once: ${SUITES[*]}"
[ "$LIST" = 0 ] || exit 0

LOGS=${E2E_LOGS:-/tmp/syncloud-e2e-logs/$(date +%Y%m%d-%H%M%S)}
mkdir -p "$LOGS"
declare -A SLOT=() NAME=() BEGAN=()
FAILED=()
START=$SECONDS

# remove_slot N: the nodes and network a stopped suite may have left.
remove_slot() {
  local ids
  ids=$(docker ps -aq --filter "name=^sc-e2e$1-")
  [ -z "$ids" ] || docker rm -fv $ids >/dev/null 2>&1 || true
  docker network rm "sc-e2e$1" >/dev/null 2>&1 || true
}
interrupted() {
  trap - INT TERM
  echo; echo "stopping…"
  for pid in "${!SLOT[@]}"; do kill -TERM -- "-$pid" 2>/dev/null || true; done
  sleep 2
  for pid in "${!SLOT[@]}"; do remove_slot "${SLOT[$pid]}"; done
  exit 130
}
trap interrupted INT TERM

# finish: waits for one suite and reports it.
finish() {
  local pid rc=0 name took
  wait -n -p pid "${!SLOT[@]}" || rc=$?
  name=${NAME[$pid]} took=$((SECONDS - BEGAN[$pid]))
  FREE+=("${SLOT[$pid]}")
  unset "SLOT[$pid]" "NAME[$pid]" "BEGAN[$pid]"
  if [ "$rc" = 0 ]; then
    printf 'PASS  %-20s %2dm%02ds\n' "$name" $((took / 60)) $((took % 60))
  else
    printf 'FAIL  %-20s %2dm%02ds  %s\n' "$name" $((took / 60)) $((took % 60)) "$LOGS/$name.log"
    tail -n 12 "$LOGS/$name.log" | cut -c1-200 | sed 's/^/      /'
    FAILED+=("$name")
  fi
}

mapfile -t FREE < <(seq 1 "$JOBS")
set -m # each suite in a process group of its own, so it can be stopped whole
for s in "${SUITES[@]}"; do
  [ ${#FREE[@]} -gt 0 ] || finish
  slot=${FREE[0]}; FREE=("${FREE[@]:1}")
  (
    SECONDS=0
    E2E_PREFIX="sc-e2e$slot" bash "$DIR/$s.sh" 2>&1 </dev/null |
      while IFS= read -r line; do printf '%4ds %s\n' "$SECONDS" "$line"; done
  ) >"$LOGS/$s.log" 2>&1 &
  SLOT[$!]=$slot NAME[$!]=$s BEGAN[$!]=$SECONDS
done
while [ ${#SLOT[@]} -gt 0 ]; do finish; done

total=$((SECONDS - START))
printf '\n%d of %d passed in %dm%02ds. Logs: %s\n' $((${#SUITES[@]} - ${#FAILED[@]})) ${#SUITES[@]} $((total / 60)) $((total % 60)) "$LOGS"
[ ${#FAILED[@]} -eq 0 ] || { echo "failed: ${FAILED[*]}"; exit 1; }

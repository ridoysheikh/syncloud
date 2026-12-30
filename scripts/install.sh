#!/usr/bin/env bash
# SynCloud controller installer (§5.0).
#
#   curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install.sh | sudo bash
#   sudo ./install.sh --from-dir ./bin            # use locally built binaries
#   sudo ./install.sh --uninstall [--purge]
#   sudo ./install.sh --restore --s3-endpoint URL --s3-bucket NAME --s3-access-key-id ID
#
# Options:
#   --version V         release to install, e.g. 0.1.0 (default: the latest)
#   --from-dir DIR      take syncloud-controller and syncloud-agent from DIR
#   --base-domain D     use your own domain instead of <ip>.sslip.io
#   --public-ip IP      skip public IP detection
#   --acme-email E      contact address for Let's Encrypt
#   --skip-docker       do not install Docker if it is missing
#   --force             continue when preflight checks fail
#
# Make a server that joined as a worker a standby controller. Add it first
# (Settings → Controllers, or synctl controllers add NODE), then run the
# command shown there on that server.
#   --standby
#
# Recover a lost cluster onto this server, from its backups in S3. The S3
# secret and the recovery key are asked for; nothing else is needed.
#   --restore               recover instead of a fresh install
#   --s3-endpoint URL       the recovery storage
#   --s3-bucket NAME
#   --s3-access-key-id ID
#   --s3-prefix FOLDER      only when the installer asks for it
#   --s3-secret-key-file F  for unattended runs (or $SYNCLOUD_BACKUP_SECRET_ACCESS_KEY)
#   --recovery-key-file F   for unattended runs (or $SYNCLOUD_RECOVERY_KEY)
#   --restore-file FILE     start from a downloaded .synbak instead
#   --drill                 rehearse: reads only, changes nothing outside
#   --take-over             take over although the old controller is still active
#   --yes                   don't ask to confirm
#
# Move a running cluster onto this server (start it on the old one first:
# Settings → Move to a new server). The move token and the recovery key are
# asked for.
#   sudo ./install.sh --move-from https://old-dashboard
#   --move-from URL         the old controller's dashboard
#   --move-pin PIN          its certificate's key, while it is self-signed
#   --move-token-file F     for unattended runs (or $SYNCLOUD_MOVE_TOKEN)
set -euo pipefail

# A GitHub repository (releases are its assets) or a mirror with the plain
# layout <url>/<version>/<file> and <url>/channels/stable.
RELEASE_URL="${SYNCLOUD_RELEASE_URL:-https://github.com/ridoysheikh/syncloud}"
# Release signing key (minisign). Empty until release signing is set up; then
# downloads without a valid signature are refused.
MINISIGN_PUBKEY="${SYNCLOUD_MINISIGN_PUBKEY:-}"
BIN_DIR=/usr/local/bin
DATA_DIR=/var/lib/syncloud
DL_DIR=/usr/local/lib/syncloud/downloads   # served to joining workers at /downloads/
AGENT_DIR=/var/lib/syncloud-agent
ENV_FILE=/etc/syncloud/controller.env
API=http://127.0.0.1:7070

VERSION=latest FROM_DIR="" BASE_DOMAIN="" PUBLIC_IP="" ACME_EMAIL="" SKIP_DOCKER=0 FORCE=0 UNINSTALL=0 PURGE=0
RESTORE=0 RECOVER_ARGS=() MOVE_FROM="" MOVE_ARGS=() STANDBY=0
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION="$2"; shift 2 ;;
    --from-dir) FROM_DIR="$2"; shift 2 ;;
    --base-domain) BASE_DOMAIN="$2"; shift 2 ;;
    --public-ip) PUBLIC_IP="$2"; shift 2 ;;
    --acme-email) ACME_EMAIL="$2"; shift 2 ;;
    --skip-docker) SKIP_DOCKER=1; shift ;;
    --force) FORCE=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    --purge) PURGE=1; shift ;;
    --restore) RESTORE=1; shift ;;
    --standby) STANDBY=1; shift ;;
    --s3-endpoint|--s3-bucket|--s3-prefix|--s3-access-key-id|--s3-secret-key-file|--recovery-key-file|--restore-file)
      [ $# -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      RECOVER_ARGS+=("$1" "$2"); shift 2 ;;
    --drill|--take-over|--yes) RECOVER_ARGS+=("$1"); shift ;;
    --move-from|--move-pin|--move-token-file)
      [ $# -ge 2 ] || { echo "$1 needs a value" >&2; exit 2; }
      [ "$1" = --move-from ] && MOVE_FROM="$2"
      MOVE_ARGS+=("$1" "$2"); shift 2 ;;
    -h|--help) sed -n '2,/^set -euo/{/^set -euo/!p}' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done
if [ -n "$MOVE_FROM" ]; then
  # A move takes everything from the old controller.
  [ "$RESTORE" -eq 0 ] || { echo "--move-from and --restore are different things: give one" >&2; exit 2; }
  for a in ${RECOVER_ARGS[@]+"${RECOVER_ARGS[@]}"}; do
    case "$a" in
      --s3-*|--restore-file|--drill|--take-over) echo "$a is not used with --move-from" >&2; exit 2 ;;
    esac
  done
  RESTORE=1
  RECOVER_ARGS+=("${MOVE_ARGS[@]}")
elif [ ${#MOVE_ARGS[@]} -gt 0 ]; then
  echo "${MOVE_ARGS[0]} is only used with --move-from" >&2; exit 2
fi
if [ "$RESTORE" -eq 0 ] && [ ${#RECOVER_ARGS[@]} -gt 0 ]; then
  echo "${RECOVER_ARGS[0]} is only used with --restore" >&2; exit 2
fi

bold() { printf '\033[1m%s\033[0m\n' "$*"; }
ok()   { printf '  \033[32m✓\033[0m %s\n' "$*"; }
bad()  { printf '  \033[31m✗\033[0m %s\n' "$*"; PREFLIGHT_FAILED=1; }
warn() { printf '  \033[33m!\033[0m %s\n' "$*"; }
die()  { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }

[ "$(id -u)" -eq 0 ] || die "run as root (sudo)"
command -v systemctl >/dev/null || die "systemd is required"

uninstall() {
  bold "Uninstalling SynCloud"
  flag=""; [ "$PURGE" -eq 1 ] && flag=--purge
  # The binaries know everything they set up (containers, WireGuard, nftables).
  if [ -x "$BIN_DIR/syncloud-controller" ]; then
    "$BIN_DIR/syncloud-controller" uninstall --data-dir "$DATA_DIR" --agent-data-dir "$AGENT_DIR" $flag || warn "some steps failed (see above)"
  elif [ -x "$BIN_DIR/syncloud-agent" ]; then
    "$BIN_DIR/syncloud-agent" uninstall --data-dir "$AGENT_DIR" $flag || warn "some steps failed (see above)"
  else
    systemctl disable --now syncloud-agent syncloud-controller 2>/dev/null || true
    if command -v docker >/dev/null; then
      ids=$(docker ps -aq --filter label=syncloud.managed=true || true)
      [ -n "$ids" ] && docker rm -f $ids >/dev/null && ok "removed SynCloud containers"
    fi
    rm -f /etc/systemd/system/syncloud-controller.service /etc/systemd/system/syncloud-agent.service
    systemctl daemon-reload
    [ "$PURGE" -eq 1 ] && rm -rf "$DATA_DIR" "$AGENT_DIR" /etc/syncloud
  fi
  rm -f "$BIN_DIR/syncloud-controller" "$BIN_DIR/syncloud-agent"
  rm -rf /usr/local/lib/syncloud
  ok "removed the binaries"
  exit 0
}
[ "$UNINSTALL" -eq 1 ] && uninstall

# ── 0. Preflight ────────────────────────────────────────────────────────────
PREFLIGHT_FAILED=0
bold "Preflight checks"
# Read in a subshell: os-release defines VERSION, which would replace --version.
os_id=$( (. /etc/os-release && echo "$ID:$VERSION_ID") 2>/dev/null || true)
os_name=$( (. /etc/os-release && echo "$PRETTY_NAME") 2>/dev/null || true)
case "$os_id" in
  ubuntu:22.04|ubuntu:24.04|ubuntu:26.04|debian:12|debian:13) ok "OS: $os_name" ;;
  *) warn "OS ${os_name:-unknown} is not tested (Ubuntu 22.04/24.04/26.04, Debian 12/13)" ;;
esac
case "$(uname -m)" in
  x86_64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported CPU architecture $(uname -m)" ;;
esac
ok "architecture: $ARCH"

cpus=$(nproc); mem_mb=$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)
disk_gb=$(df -BG --output=avail /var/lib 2>/dev/null | tail -1 | tr -dc 0-9)
[ "$cpus" -ge 2 ] && ok "CPUs: $cpus" || bad "CPUs: $cpus (minimum 2)"
# The platform itself uses about 650 MB (measured on a 2 GB VM); builds and
# apps need the rest.
if [ "$mem_mb" -ge 3500 ]; then ok "memory: ${mem_mb} MB"
elif [ "$mem_mb" -ge 1800 ]; then warn "memory: ${mem_mb} MB (works for small clusters; 4 GB recommended for builds and apps on this node)"
else bad "memory: ${mem_mb} MB (minimum 2 GB)"; fi
if [ "${disk_gb:-0}" -ge 20 ]; then ok "free disk in /var/lib: ${disk_gb} GB"
elif [ "${disk_gb:-0}" -ge 10 ]; then warn "free disk in /var/lib: ${disk_gb} GB (works; 40 GB recommended for images and builds)"
else bad "free disk in /var/lib: ${disk_gb:-?} GB (minimum 10 GB, 40 GB recommended)"; fi

if [ "$STANDBY" -eq 1 ]; then
  [ -f "$AGENT_DIR/agent.json" ] || die "this server has not joined the cluster: add it under Compute → Nodes first"
  [ -f "$DATA_DIR/syncloud.db" ] && die "$DATA_DIR holds a controller's data: a standby starts empty"
fi
# A standby's ports 80 and 443 are its load balancer's already.
[ "$STANDBY" -eq 1 ] || for port in 80 443; do
  holder=$(ss -Hltnp "sport = :$port" 2>/dev/null | grep -o 'users:(("[^"]*' | cut -d'"' -f2 | head -1 || true)
  if [ -z "$holder" ]; then
    ok "port $port/tcp is free"
  elif [ "$holder" = traefik ] && docker ps --format '{{.Names}}' 2>/dev/null | grep -qx syncloud-traefik; then
    ok "port $port/tcp is used by SynCloud's Traefik (reinstall)"
  else
    bad "port $port/tcp is used by $holder (stop it: Traefik must own 80 and 443)"
  fi
done

# Port 53 (UDP and TCP) is where SynCloud's own ACME challenge DNS server listens
# once you turn it on (Domains → Challenge server). Its firewall rule is open by
# default. A resolver on loopback only (systemd-resolved on 127.0.0.53) is fine:
# the server then listens on each address that is not loopback. This only warns
# when something holds the port where the internet reaches it.
holder53=$(ss -Hlnup "sport = :53" 2>/dev/null; ss -Hltnp "sport = :53" 2>/dev/null) || true
public53=$(printf '%s\n' "$holder53" | awk 'NF && $4 !~ /^(127\.|\[::1\]|::1)/' | grep -o 'users:(("[^"]*' | cut -d'"' -f2 | head -1 || true)
if [ -n "$public53" ]; then
  warn "port 53 is used by $public53 on a public address: SynCloud's own challenge DNS server (optional) cannot listen there; free it, or use --acme-dns-listen, a DNS provider or the 'another domain' way"
elif [ -n "$holder53" ]; then
  ok "port 53 is held on loopback only (systemd-resolved): SynCloud's challenge DNS server listens on the other addresses"
else
  ok "port 53 is free (for SynCloud's challenge DNS server)"
fi

for mod in wireguard ip_vs nf_tables; do
  if modprobe -n "$mod" 2>/dev/null || [ -d "/sys/module/$mod" ]; then ok "kernel module $mod"; else warn "kernel module $mod not found (needed for private networking, Phase 1)"; fi
done
if [ "$(timedatectl show -p NTPSynchronized --value 2>/dev/null || echo no)" = "yes" ]; then ok "clock synchronized"; else warn "clock is not NTP-synchronized (certificates and request signing need correct time)"; fi

if [ "$PREFLIGHT_FAILED" -eq 1 ] && [ "$FORCE" -eq 0 ]; then
  die "preflight checks failed; fix them or re-run with --force"
fi

# ── 1. Dependencies ─────────────────────────────────────────────────────────
bold "Dependencies"
if ! command -v docker >/dev/null; then
  [ "$SKIP_DOCKER" -eq 1 ] && die "Docker is not installed (--skip-docker given)"
  echo "  installing Docker Engine…"
  curl -fsSL https://get.docker.com | sh >/dev/null
fi
systemctl enable --now docker >/dev/null 2>&1 || true
ok "Docker $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo '?')"
command -v curl >/dev/null || die "curl is required"
if ! command -v nft >/dev/null; then
  echo "  installing nftables…"
  (apt-get -qq update && apt-get -qq install -y nftables) >/dev/null 2>&1 || die "install the nftables package"
fi
ok "nftables $(nft --version 2>/dev/null | awk '{print $2}')"

# ── Release location ────────────────────────────────────────────────────────
GITHUB_REPO=$(printf '%s' "$RELEASE_URL" | sed -n 's#^https://github\.com/\([^/]*/[^/]*\)/*$#\1#p')
# resolve_version: "latest" becomes the newest stable release ("v" dropped).
resolve_version() {
  VERSION=${VERSION#v}
  [ "$VERSION" = latest ] || return 0
  if [ -n "$GITHUB_REPO" ]; then
    loc=$(curl -fsSI "https://github.com/$GITHUB_REPO/releases/latest" | tr -d '\r' | sed -n 's#^[Ll]ocation: .*/releases/tag/##p')
    VERSION=${loc#v}
  else
    VERSION=$(curl -fsSL "$RELEASE_URL/channels/stable" | tr -d '[:space:]')
  fi
  [ -n "$VERSION" ] || die "could not find the latest release at $RELEASE_URL"
}
# asset_url FILE: where a file of the release is.
asset_url() {
  if [ -n "$GITHUB_REPO" ]; then echo "https://github.com/$GITHUB_REPO/releases/download/v$VERSION/$1"
  else echo "$RELEASE_URL/$VERSION/$1"; fi
}

# ── 2. Binaries ─────────────────────────────────────────────────────────────
bold "Binaries"
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
if [ -n "$FROM_DIR" ]; then
  for b in syncloud-controller syncloud-agent; do
    [ -x "$FROM_DIR/$b" ] || die "$FROM_DIR/$b not found"
    cp "$FROM_DIR/$b" "$tmp/$b"
  done
  warn "using local binaries from $FROM_DIR (not signature-checked)"
else
  resolve_version
  ok "release $VERSION"
  for f in "syncloud-controller-linux-$ARCH" "syncloud-agent-linux-$ARCH" SHA256SUMS; do
    curl -fsSL -o "$tmp/$f" "$(asset_url "$f")" || die "download $(asset_url "$f") failed"
  done
  if [ -n "$MINISIGN_PUBKEY" ]; then
    command -v minisign >/dev/null || die "minisign is required to verify the release signature"
    curl -fsSL -o "$tmp/SHA256SUMS.minisig" "$(asset_url SHA256SUMS.minisig)" || die "signature download failed"
    minisign -Vm "$tmp/SHA256SUMS" -P "$MINISIGN_PUBKEY" >/dev/null || die "release signature is invalid"
    ok "release signature verified"
  else
    ok "checking SHA-256 checksums"
  fi
  (cd "$tmp" && grep -E " (syncloud-controller|syncloud-agent)-linux-$ARCH\$" SHA256SUMS | sha256sum -c --quiet) || die "checksum mismatch"
  mv "$tmp/syncloud-controller-linux-$ARCH" "$tmp/syncloud-controller"
  mv "$tmp/syncloud-agent-linux-$ARCH" "$tmp/syncloud-agent"
  ok "checksums verified"
fi
install -m 0755 "$tmp/syncloud-controller" "$BIN_DIR/syncloud-controller"
# A standby's agent runs already, and the controller upgrades it.
[ "$STANDBY" -eq 1 ] || install -m 0755 "$tmp/syncloud-agent" "$BIN_DIR/syncloud-agent"
ok "installed $("$BIN_DIR/syncloud-controller" version) to $BIN_DIR"

# Binaries for workers (join.sh) and synctl, served by the controller.
mkdir -p "$DL_DIR"
if [ -n "$FROM_DIR" ]; then
  install -m 0644 "$tmp/syncloud-agent" "$DL_DIR/syncloud-agent-linux-$ARCH"
  [ -x "$FROM_DIR/synctl" ] && install -m 0644 "$FROM_DIR/synctl" "$DL_DIR/synctl-linux-$ARCH"
  for f in "$FROM_DIR"/syncloud-agent-linux-* "$FROM_DIR"/synctl-linux-*; do
    [ -f "$f" ] && install -m 0644 "$f" "$DL_DIR/"
  done
else
  for a in amd64 arm64; do
    for b in syncloud-agent synctl; do
      curl -fsSL -o "$DL_DIR/$b-linux-$a" "$(asset_url "$b-linux-$a")" || warn "could not download $b-linux-$a"
    done
  done
  (cd "$DL_DIR" && grep -E " (syncloud-agent|synctl)-linux-(amd64|arm64)\$" "$tmp/SHA256SUMS" | sha256sum -c --quiet --ignore-missing) || die "checksum mismatch in $DL_DIR"
fi
(cd "$DL_DIR" && sha256sum syncloud-agent-linux-* synctl-linux-* 2>/dev/null > SHA256SUMS)
ok "worker downloads in $DL_DIR"

# ── 3. Configuration and services ───────────────────────────────────────────
bold "Services"
if [ -z "$PUBLIC_IP" ]; then
  PUBLIC_IP=$(curl -fsS --max-time 5 https://api.ipify.org || curl -fsS --max-time 5 https://ipv4.icanhazip.com || true)
  PUBLIC_IP=$(echo "$PUBLIC_IP" | tr -d '[:space:]')
fi
[ -n "$PUBLIC_IP" ] || die "could not detect the public IP; pass --public-ip"
mkdir -p /etc/syncloud "$DATA_DIR" && chmod 700 "$DATA_DIR"
if [ "$RESTORE" -eq 1 ]; then
  # Restores the controller's state and settings; it recovers the rest by
  # itself once started. Questions are asked on the terminal, also when this
  # script is piped in. A failure leaves no controller behind: run it again.
  if [ -n "$MOVE_FROM" ]; then bold "Moving the cluster here"; else bold "Restoring from backup"; fi
  "$BIN_DIR/syncloud-controller" recover --data-dir "$DATA_DIR" --env-file "$ENV_FILE" --agent-data-dir "$AGENT_DIR" --public-ip "$PUBLIC_IP" "${RECOVER_ARGS[@]}"
  bold "Services"
fi
if [ ! -f "$ENV_FILE" ]; then
  cat > "$ENV_FILE" <<CONF
# SynCloud controller settings (flags: syncloud-controller --help)
SYNCLOUD_DATA_DIR=$DATA_DIR
SYNCLOUD_LISTEN=127.0.0.1:7070
SYNCLOUD_AGENT_LISTEN=0.0.0.0:7443
SYNCLOUD_AGENT_ADVERTISE=$PUBLIC_IP:7443
SYNCLOUD_PUBLIC_IP=$PUBLIC_IP
SYNCLOUD_BASE_DOMAIN=$BASE_DOMAIN
SYNCLOUD_ACME_EMAIL=$ACME_EMAIL
# Where upgrades come from (the GitHub releases, or a mirror).
SYNCLOUD_RELEASE_URL=$RELEASE_URL
CONF
  chmod 600 "$ENV_FILE"
  ok "wrote $ENV_FILE"
else
  ok "kept existing $ENV_FILE"
fi

cat > /etc/systemd/system/syncloud-controller.service <<'UNIT'
[Unit]
Description=SynCloud controller
Documentation=https://github.com/ridoysheikh/syncloud/tree/main/docs
After=network-online.target docker.service
Wants=network-online.target

[Service]
EnvironmentFile=/etc/syncloud/controller.env
ExecStart=/usr/local/bin/syncloud-controller serve
Restart=always
RestartSec=3
LimitNOFILE=65536
# Hardening: the controller only needs its data directory.
ProtectSystem=strict
ReadWritePaths=/var/lib/syncloud
ProtectHome=true
PrivateTmp=true
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
UNIT

[ "$STANDBY" -eq 1 ] || cat > /etc/systemd/system/syncloud-agent.service <<'UNIT'
[Unit]
Description=SynCloud agent
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/syncloud-agent run --data-dir /var/lib/syncloud-agent
Restart=always
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
if [ "$STANDBY" -eq 1 ]; then
  "$BIN_DIR/syncloud-controller" become-standby --data-dir "$DATA_DIR" --agent-data-dir "$AGENT_DIR" >/dev/null
  systemctl enable --now syncloud-controller >/dev/null 2>&1
  systemctl restart syncloud-controller
  sleep 5
  systemctl is-active --quiet syncloud-controller || die "the standby did not start: journalctl -u syncloud-controller"
  bold "This server is a standby controller"
  echo "  It copies the leader's data now. Follow it under Settings → Controllers,"
  echo "  or with: synctl controllers list"
  echo "  It holds every secret of the cluster: guard it like the first server."
  exit 0
fi
systemctl enable --now syncloud-controller >/dev/null 2>&1
systemctl restart syncloud-controller

for _ in $(seq 1 30); do curl -fsS "$API/api/v1/system/status" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "$API/api/v1/system/status" >/dev/null || die "controller did not start: journalctl -u syncloud-controller"
ok "controller running"

if [ ! -f "$AGENT_DIR/agent.json" ]; then
  # A restored controller gives its old local node back with its own token.
  token="$DATA_DIR/local-join.token"
  [ "$RESTORE" -eq 1 ] && [ -f "$DATA_DIR/local-rejoin.token" ] && token="$DATA_DIR/local-rejoin.token"
  [ -f "$token" ] || die "missing $token"
  "$BIN_DIR/syncloud-agent" join --controller "$API" --token-file "$token" --name ctl-0 --data-dir "$AGENT_DIR" >/dev/null
  ok "local agent joined as ctl-0"
fi
systemctl enable --now syncloud-agent >/dev/null 2>&1
systemctl restart syncloud-agent
ok "agent running; starting system tasks (Traefik, registry, metrics, logs)…"

for _ in $(seq 1 120); do
  [ "$(docker ps --filter label=syncloud.system=true --filter status=running -q | wc -l)" -ge 4 ] && break; sleep 2
done
running=$(docker ps --filter label=syncloud.system=true --filter status=running -q | wc -l)
[ "$running" -ge 4 ] && ok "system tasks running ($running)" || warn "only $running system tasks running yet; check: syncloud-controller doctor"

# ── 4. Output ───────────────────────────────────────────────────────────────
domain=$(curl -fsS "$API/api/v1/system/status" | sed -n 's/.*"baseDomain":"\([^"]*\)".*/\1/p')
echo
if [ -n "$MOVE_FROM" ]; then
  bold "The move is running"
  echo "  This server copies the data and verifies it, then takes the cluster over."
  echo "  Follow it on the old dashboard ($MOVE_FROM) under"
  echo "  Settings → Move to a new server, where it can be cancelled until then."
  echo "  Once it has switched, sign in as before at https://${domain:-$PUBLIC_IP}"
  exit 0
fi
if [ "$RESTORE" -eq 1 ]; then
  bold "SynCloud is restored; recovery is running"
  echo "  Dashboard:     https://${domain:-$PUBLIC_IP}   (sign in as before)"
  echo "  Progress:      Settings → Disaster recovery, or: synctl recovery"
  echo
  echo "  Databases, services, workers and DNS come back by themselves. The page"
  echo "  lists anything that needs you, such as DNS records at a host SynCloud"
  echo "  does not manage."
  echo "  Certificates are being requested; the first visit may show a"
  echo "  self-signed certificate for a minute. Check: syncloud-controller doctor"
  exit 0
fi
bold "SynCloud is installed"
echo "  Dashboard:     https://${domain:-$PUBLIC_IP}"
if [ -f "$DATA_DIR/setup-token" ]; then
  echo "  Setup token:   $(cat "$DATA_DIR/setup-token")   (valid 1 hour)"
fi
if [ -f "$DATA_DIR/recovery-key" ]; then
  echo "  Recovery key:  $(cat "$DATA_DIR/recovery-key")"
  echo
  echo "  Save the recovery key now. It is shown only once and is needed to"
  echo "  restore backups. Setup asks for its last 6 characters, dashes not"
  echo "  counted: $(tr -d -- '-\n' < "$DATA_DIR/recovery-key" | tail -c 6)"
fi
echo
echo "  Certificates are being requested; the first visit may show a"
echo "  self-signed certificate for a minute. Check: syncloud-controller doctor"
echo
echo "  Add workers from the dashboard (Compute → Nodes → Add node), which"
echo "  prints a one-line command using https://${domain:-$PUBLIC_IP}/join.sh"

#!/usr/bin/env bash
# Install the SynCloud watchdog on a machine OUTSIDE the cluster it watches:
# any other server, a home machine or a Raspberry Pi.
#
#   curl -fsSL https://github.com/ridoysheikh/syncloud/releases/latest/download/install-watchdog.sh |
#     sudo bash -s -- --config BASE64
#
# The dashboard (Settings → Watchdog) writes that command for you.
#
#   --config BASE64       the configuration, base64-encoded JSON
#   --config-file FILE    the configuration, from a file
#   --version X.Y.Z       a release (default: the latest)
#   --from-dir DIR        use the binary in DIR instead of downloading
#   --uninstall           remove the watchdog and its configuration
#
# Without --config an installed configuration is kept, so running it again
# upgrades the program.
set -euo pipefail

RELEASE_URL=${SYNCLOUD_RELEASE_URL:-https://github.com/ridoysheikh/syncloud}
BIN=/usr/local/bin/syncloud-watchdog
CONF=/etc/syncloud-watchdog.json
UNIT=/etc/systemd/system/syncloud-watchdog.service
# The service's own user: it may read the configuration and nothing else.
RUN_AS=syncloud-watchdog

die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }
ok() { printf '  \033[32m✓\033[0m %s\n' "$*"; }

CONFIG="" CONFIG_FILE="" VERSION=latest FROM_DIR="" UNINSTALL=0
while [ $# -gt 0 ]; do
  case "$1" in
    --config) CONFIG=${2:?--config needs a value}; shift ;;
    --config-file) CONFIG_FILE=${2:?--config-file needs a file}; shift ;;
    --version) VERSION=${2:?--version needs a value}; shift ;;
    --from-dir) FROM_DIR=${2:?--from-dir needs a directory}; shift ;;
    --uninstall) UNINSTALL=1 ;;
    *) die "unknown option: $1" ;;
  esac
  shift
done
[ "$(id -u)" = 0 ] || die "run it as root (sudo)"
command -v systemctl >/dev/null || die "systemd is required"

if [ "$UNINSTALL" = 1 ]; then
  systemctl disable --now syncloud-watchdog >/dev/null 2>&1 || true
  rm -f "$BIN" "$CONF" "$UNIT"
  userdel "$RUN_AS" >/dev/null 2>&1 || true
  systemctl daemon-reload
  ok "the watchdog is removed"
  exit 0
fi

case $(uname -m) in
  x86_64 | amd64) ARCH=amd64 ;;
  aarch64 | arm64) ARCH=arm64 ;;
  armv6l | armv7l) ARCH=arm ;;
  *) die "unsupported processor: $(uname -m)" ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
umask 077
if [ -n "$CONFIG" ]; then
  printf '%s' "$CONFIG" | base64 -d >"$tmp/config" || die "--config is not base64"
elif [ -n "$CONFIG_FILE" ]; then
  cp "$CONFIG_FILE" "$tmp/config"
elif [ -f "$CONF" ]; then
  cp "$CONF" "$tmp/config"
else
  die "give --config or --config-file (Settings → Watchdog writes the command)"
fi

asset=syncloud-watchdog-linux-$ARCH
if [ -n "$FROM_DIR" ]; then
  cp "$FROM_DIR/$asset" "$tmp/$asset"
else
  VERSION=${VERSION#v}
  if [ "$VERSION" = latest ]; then base=$RELEASE_URL/releases/latest/download
  else base=$RELEASE_URL/releases/download/v$VERSION; fi
  for f in "$asset" SHA256SUMS; do
    curl -fsSL -o "$tmp/$f" "$base/$f" || die "download $base/$f failed"
  done
  (cd "$tmp" && grep -E " $asset\$" SHA256SUMS | sha256sum -c --quiet) || die "checksum mismatch"
fi
install -m 0755 "$tmp/$asset" "$BIN"
# Not systemd's LoadCredential: it needs systemd 247, and hands over nothing
# inside some containers.
id -u "$RUN_AS" >/dev/null 2>&1 ||
  useradd --system --user-group --no-create-home --shell /usr/sbin/nologin "$RUN_AS"
install -m 0640 -g "$RUN_AS" "$tmp/config" "$CONF"
ok "installed $("$BIN" --version)"

# The test message checks the configuration and the channels at once.
"$BIN" --config "$CONF" --test || die "the test message was not sent: correct $CONF and run this again"
ok "a test message is on its way"

cat >"$UNIT" <<UNITEOF
[Unit]
Description=SynCloud watchdog
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=$BIN --config $CONF
User=$RUN_AS
Restart=always
RestartSec=10
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes

[Install]
WantedBy=multi-user.target
UNITEOF
chmod 644 "$UNIT"
systemctl daemon-reload
systemctl enable syncloud-watchdog >/dev/null 2>&1
systemctl restart syncloud-watchdog
# A service that cannot start exits within moments: do not report it as running.
sleep 3
if ! systemctl is-active --quiet syncloud-watchdog; then
  journalctl -u syncloud-watchdog -n 5 --no-pager >&2 || true
  die "the watchdog did not stay running (journalctl -u syncloud-watchdog)"
fi
ok "the watchdog is running (journalctl -u syncloud-watchdog)"

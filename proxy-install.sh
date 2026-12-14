#!/usr/bin/env bash
# sark exit proxy installer — run it on the OTHER server (the one whose IP
# sark should browse from). It installs only the sark binary as
# /usr/local/bin/sark-proxy and a hardened systemd service `sark-proxy`.
# sark gets no shell, SSH or file access to this server: only an
# authenticated web proxy on one port.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/sahand363/sark/main/proxy-install.sh | sudo bash -s -- \
#     --port 8443 --user sark --pass 'PASSWORD' --allow SARK_SERVER_IP
#   (as root also: bash <(curl -Ls …/proxy-install.sh) --port …)
#   ... --uninstall              remove the service, binary, config and firewall rule
# Options: --port N (8443) --user NAME (sark) --pass PASSWORD (kept from the last run if omitted)
#   --allow IP[,CIDR...] (only these clients may connect; strongly recommended)
#   --version vX.Y.Z (release to install; default latest) --insecure (allow a release without SHA256SUMS)
# The sark panel can also serve a ready-made copy of this script (Settings → Exit proxy),
# which downloads the binary from the panel itself when GitHub is filtered.
set -euo pipefail

APP_NAME="sark"
REPO="sahand363/sark"
SVC="sark-proxy"
BIN="/usr/local/bin/${SVC}"
CONF_DIR="/etc/${SVC}"
ENV_FILE="${CONF_DIR}/env"
UFW_FILE="${CONF_DIR}/ufw-rules"
UNIT="/etc/systemd/system/${SVC}.service"
UNINSTALLER="/usr/local/sbin/${SVC}-uninstall"

# Values a panel-generated copy fills in above this line (empty in the repository copy).
PORT="${PRESET_PORT:-}"
USER_NAME="${PRESET_USER:-}"
PASS="${PRESET_PASS:-}"
ALLOW="${PRESET_ALLOW:-}"
BIN_URL="${PRESET_BIN_URL:-}"
BIN_ARCH="${PRESET_BIN_ARCH:-}"
BIN_SHA256="${PRESET_BIN_SHA256:-}"
VERSION_PIN="${PRESET_VERSION:-${SARK_VERSION:-}}"
INSECURE="${SARK_INSECURE:-0}"
UNINSTALL=0

if [ -t 1 ]; then
  B=$'\033[1m'; R=$'\033[31m'; G=$'\033[32m'; Y=$'\033[33m'; C=$'\033[36m'; N=$'\033[0m'
else
  B=""; R=""; G=""; Y=""; C=""; N=""
fi
step() { printf "\n${C}${B}==>${N} ${B}%s${N}\n" "$*"; }
ok()   { printf "    ${G}✔${N} %s\n" "$*"; }
warn() { printf "    ${Y}!${N} %s\n" "$*"; }
die()  { printf "\n${R}✘ %s${N}\n" "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --port) PORT="${2:-}"; shift 2 ;;
    --port=*) PORT="${1#*=}"; shift ;;
    --user) USER_NAME="${2:-}"; shift 2 ;;
    --user=*) USER_NAME="${1#*=}"; shift ;;
    --pass) PASS="${2:-}"; shift 2 ;;
    --pass=*) PASS="${1#*=}"; shift ;;
    --allow) ALLOW="${2:-}"; shift 2 ;;
    --allow=*) ALLOW="${1#*=}"; shift ;;
    --version) VERSION_PIN="${2:-}"; shift 2 ;;
    --version=*) VERSION_PIN="${1#*=}"; shift ;;
    --insecure) INSECURE=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    -h|--help) sed -n '2,17p' "$0" 2>/dev/null || true; exit 0 ;;
    *) die "Unknown option: $1" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || die "Run as root (sudo)."
command -v systemctl >/dev/null 2>&1 || die "systemd is required."

ufw_active() { command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; }

remove_ufw_rules() {
  [ -f "$UFW_FILE" ] || return 0
  if command -v ufw >/dev/null 2>&1; then
    while IFS= read -r rule; do
      [ -n "$rule" ] || continue
      # shellcheck disable=SC2086
      ufw delete allow $rule >/dev/null 2>&1 || true
    done < "$UFW_FILE"
  fi
  rm -f "$UFW_FILE"
}

# ---------------------------------------------------------------------------
if [ "$UNINSTALL" = "1" ]; then
  step "Removing ${SVC}"
  systemctl disable --now "${SVC}.service" >/dev/null 2>&1 || true
  remove_ufw_rules
  rm -f "$UNIT" "$BIN" "$UNINSTALLER"
  rm -rf "$CONF_DIR"
  systemctl daemon-reload
  ok "Service, binary (${BIN}), config (${CONF_DIR}) and firewall rules removed."
  exit 0
fi

# ---------------------------------------------------------------------------
step "Checking settings"
# keep the previous password/port/user/allow when not given again
if [ -f "$ENV_FILE" ]; then
  prev() { sed -n "s/^$1=\"\(.*\)\"$/\1/p" "$ENV_FILE" | sed 's/\\"/"/g; s/\\\\/\\/g' | head -n1; }
  [ -n "$PASS" ] || PASS="$(prev SARK_PROXY_PASS)"
  [ -n "$PORT" ] || PORT="$(prev SARK_PROXY_PORT)"
  [ -n "$USER_NAME" ] || USER_NAME="$(prev SARK_PROXY_USER)"
  [ -n "$ALLOW" ] || ALLOW="$(prev SARK_PROXY_ALLOW)"
fi
PORT="${PORT:-8443}"
USER_NAME="${USER_NAME:-sark}"
[[ "$PORT" =~ ^[0-9]+$ ]] && [ "$PORT" -ge 1 ] && [ "$PORT" -le 65535 ] || die "Invalid --port: $PORT"
[[ "$USER_NAME" =~ ^[A-Za-z0-9._-]{1,32}$ ]] || die "Invalid --user (letters, digits, . _ - only)"
[ -n "$PASS" ] || die "--pass is required (copy the command from sark: Settings → Exit proxy)"
[ "${#PASS}" -ge 8 ] || die "--pass must be at least 8 characters"
[[ "$PASS" =~ ^[A-Za-z0-9._~@#%^*+=:,-]+$ ]] || die "--pass may only contain letters, digits and . _ ~ @ # % ^ * + = : , -"
if [ -n "$ALLOW" ]; then
  [[ "$ALLOW" =~ ^[0-9A-Fa-f:.,/]+$ ]] || die "Invalid --allow (IPs or CIDRs, comma-separated)"
else
  warn "No --allow given: any client that knows the password can use this proxy."
fi
ok "Port ${PORT}, user ${USER_NAME}${ALLOW:+, clients ${ALLOW}}"

# ---------------------------------------------------------------------------
step "Detecting architecture"
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "Unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
esac
ok "$ARCH"
command -v curl >/dev/null 2>&1 || { command -v apt-get >/dev/null 2>&1 && apt-get install -y -qq curl ca-certificates >/dev/null 2>&1; } || true
command -v curl >/dev/null 2>&1 || die "curl is required"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required (coreutils)"

# ---------------------------------------------------------------------------
step "Downloading ${APP_NAME}"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
ASSET="${APP_NAME}-linux-${ARCH}"
if [ -n "$BIN_URL" ] && [ "$BIN_ARCH" = "$ARCH" ] && [ -n "$BIN_SHA256" ]; then
  echo "    from the sark panel"
  curl -fL --retry 3 --progress-bar -o "${TMP}/${ASSET}" "$BIN_URL" || die "Download from the sark panel failed: ${BIN_URL%/*}/…"
  echo "${BIN_SHA256}  ${TMP}/${ASSET}" | sha256sum -c --quiet - || die "Checksum verification failed"
  ok "Checksum verified (${BIN_SHA256:0:16}…)"
else
  [ -z "$BIN_URL" ] || warn "The panel only serves ${BIN_ARCH} binaries; downloading ${ARCH} from GitHub"
  if [ -n "$VERSION_PIN" ]; then BASE="https://github.com/${REPO}/releases/download/${VERSION_PIN}"
  else BASE="https://github.com/${REPO}/releases/latest/download"; fi
  echo "    from ${BASE}"
  curl -fL --retry 3 --progress-bar -o "${TMP}/${ASSET}" "${BASE}/${ASSET}" \
    || die "Download failed: ${BASE}/${ASSET} (GitHub may be filtered here; use the command served by your sark panel)"
  if curl -fsSL --retry 3 -o "${TMP}/SHA256SUMS" "${BASE}/SHA256SUMS"; then
    grep -q " ${ASSET}\$" "${TMP}/SHA256SUMS" || die "SHA256SUMS has no entry for ${ASSET}"
    (cd "$TMP" && grep " ${ASSET}\$" SHA256SUMS | sha256sum -c --quiet -) || die "Checksum verification failed"
    ok "Checksum verified"
  elif [ "$INSECURE" = "1" ]; then
    warn "No SHA256SUMS found; installing WITHOUT checksum verification (--insecure)"
  else
    die "No SHA256SUMS found for this release, so the download cannot be verified. Re-run with --insecure only if you trust it."
  fi
fi
chmod 0755 "${TMP}/${ASSET}"
"${TMP}/${ASSET}" version >/dev/null 2>&1 || die "The downloaded binary does not run on this server"
systemctl stop "${SVC}.service" >/dev/null 2>&1 || true
install -m 0755 "${TMP}/${ASSET}" "$BIN"
ok "Installed $("$BIN" version) as ${BIN}"

# ---------------------------------------------------------------------------
step "Writing configuration"
install -d -m 0700 -o root -g root "$CONF_DIR"
q() { local s="${1//\\/\\\\}"; s="${s//\"/\\\"}"; printf '"%s"' "$s"; }
# this server's own public IP, refused as a destination (it may sit behind NAT)
SELF_IP="$(curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null || true)"
[[ "$SELF_IP" =~ ^[0-9A-Fa-f:.]+$ ]] || SELF_IP=""
umask 077
{
  echo "# ${SVC} settings (read by systemd as root; the service itself cannot read this file)"
  echo "SARK_PROXY_PASS=$(q "$PASS")"
  echo "SARK_PROXY_PORT=$(q "$PORT")"
  echo "SARK_PROXY_USER=$(q "$USER_NAME")"
  echo "SARK_PROXY_ALLOW=$(q "$ALLOW")"
} > "${ENV_FILE}.tmp"
chmod 0600 "${ENV_FILE}.tmp"
mv -f "${ENV_FILE}.tmp" "$ENV_FILE"
ok "${ENV_FILE} (mode 0600)"

ARGS="proxy --listen :${PORT} --user ${USER_NAME}"
[ -z "$ALLOW" ] || ARGS="${ARGS} --allow ${ALLOW}"
[ -z "$SELF_IP" ] || ARGS="${ARGS} --deny ${SELF_IP}"
CAPS="CapabilityBoundingSet="
AMBIENT=""
if [ "$PORT" -lt 1024 ]; then
  CAPS="CapabilityBoundingSet=CAP_NET_BIND_SERVICE"
  AMBIENT="AmbientCapabilities=CAP_NET_BIND_SERVICE"
fi
cat > "$UNIT" <<EOF
[Unit]
Description=sark exit proxy (authenticated HTTP proxy for a sark panel)
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=${BIN} ${ARGS}
EnvironmentFile=${ENV_FILE}
Restart=on-failure
RestartSec=3
DynamicUser=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
ProtectProc=invisible
ProcSubset=pid
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
${CAPS}
${AMBIENT}
# AF_NETLINK only lets the proxy list this server's own addresses (to refuse them as destinations)
RestrictAddressFamilies=AF_INET AF_INET6 AF_NETLINK
UMask=0077
LimitNOFILE=16384

[Install]
WantedBy=multi-user.target
EOF
chmod 0644 "$UNIT"
ok "$UNIT"

# ---------------------------------------------------------------------------
step "Firewall"
remove_ufw_rules
if ufw_active; then
  : > "$UFW_FILE"
  if [ -n "$ALLOW" ]; then
    IFS=',' read -r -a SRCS <<< "$ALLOW"
    for src in "${SRCS[@]}"; do
      [ -n "$src" ] || continue
      ufw allow from "$src" to any port "$PORT" proto tcp >/dev/null && echo "from $src to any port $PORT proto tcp" >> "$UFW_FILE"
    done
  else
    ufw allow "${PORT}/tcp" >/dev/null && echo "${PORT}/tcp" >> "$UFW_FILE"
  fi
  chmod 0600 "$UFW_FILE"
  ok "ufw: port ${PORT}/tcp opened${ALLOW:+ for ${ALLOW}}"
else
  ok "ufw not active (open TCP port ${PORT} in any other firewall / cloud security group yourself)"
fi

# a small uninstaller, so removing never needs GitHub or the panel again
cat > "$UNINSTALLER" <<UNEOF
#!/usr/bin/env bash
# Removes the sark exit proxy installed by proxy-install.sh.
set -eu
[ "\$(id -u)" -eq 0 ] || { echo "Run as root (sudo)." >&2; exit 1; }
systemctl disable --now ${SVC}.service >/dev/null 2>&1 || true
if [ -f ${UFW_FILE} ] && command -v ufw >/dev/null 2>&1; then
  while IFS= read -r rule; do [ -n "\$rule" ] && ufw delete allow \$rule >/dev/null 2>&1 || true; done < ${UFW_FILE}
fi
rm -f ${UNIT} ${BIN}
rm -rf ${CONF_DIR}
systemctl daemon-reload
rm -f "\$0"
echo "sark exit proxy removed."
UNEOF
chmod 0755 "$UNINSTALLER"

# ---------------------------------------------------------------------------
step "Starting ${SVC}"
systemctl daemon-reload
systemctl enable "${SVC}.service" >/dev/null 2>&1
systemctl restart "${SVC}.service"
for _ in $(seq 1 20); do
  systemctl is-active --quiet "${SVC}.service" && break
  sleep 0.5
done
if systemctl is-active --quiet "${SVC}.service"; then
  ok "Running"
else
  journalctl -u "${SVC}" -n 20 --no-pager 2>/dev/null || true
  die "${SVC} did not start; see: journalctl -u ${SVC} -n 50"
fi

printf "\n${G}${B}Done.${N} In the sark panel (Settings → Exit proxy) use:\n"
printf "    Host:  %s\n" "${SELF_IP:-<IP of this server>}"
printf "    Port:  %s\n    User:  %s\n" "$PORT" "$USER_NAME"
printf "Then press Test. Remove it any time with: ${B}sudo %s${N}\n" "$UNINSTALLER"

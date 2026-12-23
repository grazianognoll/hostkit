#!/usr/bin/env bash
# HostKit one-line installer for fresh Ubuntu/Debian servers (amd64 and arm64).
set -euo pipefail

INSTALL_DIR=${HOSTKIT_INSTALL_DIR:-/opt/hostkit}
REPO_URL=${HOSTKIT_REPO_URL:-https://github.com/grazianognoll/hostkit.git}
REPO_REF=${HOSTKIT_REF:-${HOSTKIT_REPO_REF:-main}}
DOMAIN=${HOSTKIT_DOMAIN:-}
EMAIL=${HOSTKIT_ACME_EMAIL:-${HOSTKIT_EMAIL:-}}
DOCKER_GPG_FINGERPRINT=9DC858229FC7DD38854AE2D88D81803C0EBFCD88
PROFILE=${HOSTKIT_PROFILE:-}
NONINTERACTIVE=${HOSTKIT_NONINTERACTIVE:-0}
DRY_RUN=0
SKIP_DOCKER=0

usage() {
  cat <<'EOF'
Usage: install.sh [--domain NAME] [--email ADDR] [--profile pi|default] [--dir PATH]
                  [--ref REF] [--yes] [--dry-run] [--skip-docker]

Install HostKit on a fresh Ubuntu or Debian server. Re-running is safe: existing
secrets and data are preserved.
EOF
}

log() { printf '==> %s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --domain) DOMAIN=$2; shift 2 ;;
    --email) EMAIL=$2; shift 2 ;;
    --profile) PROFILE=$2; shift 2 ;;
    --dir) INSTALL_DIR=$2; shift 2 ;;
    --ref) REPO_REF=$2; shift 2 ;;
    --yes) NONINTERACTIVE=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --skip-docker) SKIP_DOCKER=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown argument: $1" ;;
  esac
done

need_root() {
  if [ "$(id -u)" -ne 0 ]; then
    die "run as root, for example: curl -fsSL .../install.sh | sudo bash"
  fi
}

detect_os() {
  [ -r /etc/os-release ] || die "unsupported system: missing /etc/os-release"
  # shellcheck disable=SC1091
  . /etc/os-release
  case "${ID:-}" in
    ubuntu|debian|raspbian) ;;
    *) die "HostKit installs on Ubuntu or Debian (found ${ID:-unknown})" ;;
  esac
  OS_ID=$ID
  OS_VERSION=${VERSION_ID:-}
  VERSION_CODENAME=${VERSION_CODENAME:-}
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
}

detect_profile() {
  local mem_kb model
  mem_kb=$(awk '/MemTotal/ {print $2}' /proc/meminfo)
  model=""
  if [ -r /proc/device-tree/model ]; then
    model=$(tr -d '\0' </proc/device-tree/model || true)
  fi
  if [ -z "$PROFILE" ]; then
    if [ "$ARCH" = arm64 ] && { [ "${mem_kb:-0}" -le 9000000 ] || printf '%s' "$model" | grep -qi 'raspberry pi'; }; then
      PROFILE=pi
    else
      PROFILE=default
    fi
  fi
  case "$PROFILE" in
    pi|default) ;;
    *) die "profile must be pi or default" ;;
  esac
}

detect_ip() {
  PUBLIC_IP=""
  if command -v tailscale >/dev/null 2>&1; then
    PUBLIC_IP=$(tailscale ip -4 2>/dev/null | head -n1 || true)
  fi
  if [ -z "$PUBLIC_IP" ]; then
    PUBLIC_IP=$(curl -4 -fsS --max-time 5 https://ifconfig.me 2>/dev/null || true)
  fi
  if [ -z "$PUBLIC_IP" ]; then
    PUBLIC_IP=$(hostname -I 2>/dev/null | awk '{print $1}')
  fi
  [ -n "$PUBLIC_IP" ] || PUBLIC_IP=127.0.0.1
}

rand_hex() { openssl rand -hex 32; }

env_get() {
  local key=$1
  [ -f "$INSTALL_DIR/.env" ] || return 0
  sed -n "s/^${key}=//p" "$INSTALL_DIR/.env" | tail -n 1
}

valid_hostname_or_ip() {
  local value=$1
  [ -n "$value" ] || return 1
  case "$value" in
    *[!A-Za-z0-9.:-]*) return 1 ;;
  esac
  if printf '%s' "$value" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$'; then
    return 0
  fi
  if printf '%s' "$value" | grep -Eq '^[0-9A-Fa-f:]+$' && printf '%s' "$value" | grep -q ':'; then
    return 0
  fi
  printf '%s' "$value" | grep -Eq '^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$'
}

valid_email() {
  local value=$1
  [ -n "$value" ] || return 1
  case "$value" in
    *$'\n'*|*$'\r'*|*'|'*|*'&'*|*'<'*|*'>'*|*' '*|*$'\t'*) return 1 ;;
  esac
  printf '%s' "$value" | grep -Eq '^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$'
}

env_set() {
  local key=$1 value=$2 file="$INSTALL_DIR/.env" tmp found=0
  tmp=$(mktemp "${file}.XXXXXX")
  if [ -f "$file" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      case "$line" in
        "${key}="*)
          if [ "$found" -eq 0 ]; then
            printf '%s=%s\n' "$key" "$value" >>"$tmp"
            found=1
          fi
          ;;
        *)
          printf '%s\n' "$line" >>"$tmp"
          ;;
      esac
    done <"$file"
  fi
  if [ "$found" -eq 0 ]; then
    printf '%s=%s\n' "$key" "$value" >>"$tmp"
  fi
  chmod 0600 "$tmp"
  mv "$tmp" "$file"
}

ensure_packages() {
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -y
  apt-get install -y --no-install-recommends ca-certificates curl gnupg openssl git jq util-linux
}

install_docker() {
  if [ "$SKIP_DOCKER" = 1 ]; then
    return
  fi
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    log "Docker and Compose are already installed"
    return
  fi
  log "Installing Docker Engine and the Compose plugin"
  install -m 0755 -d /etc/apt/keyrings
  local keyfile fingerprint
  keyfile=$(mktemp)
  curl -fsSL "https://download.docker.com/linux/${OS_ID}/gpg" -o "$keyfile"
  fingerprint=$(gpg --show-keys --with-colons "$keyfile" | awk -F: '/^fpr:/ {print $10; exit}')
  if [ "$fingerprint" != "$DOCKER_GPG_FINGERPRINT" ]; then
    rm -f "$keyfile"
    die "Docker apt GPG key fingerprint mismatch"
  fi
  gpg --dearmor -o /etc/apt/keyrings/docker.gpg "$keyfile"
  rm -f "$keyfile"
  chmod a+r /etc/apt/keyrings/docker.gpg
  printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/%s %s stable\n' \
    "$(dpkg --print-architecture)" "$OS_ID" "${VERSION_CODENAME}" >/etc/apt/sources.list.d/docker.list
  apt-get update -y
  apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin
  systemctl enable --now docker
}

enable_pi_cgroups() {
  [ "$PROFILE" = pi ] || return 0
  local cmdline=""
  for candidate in /boot/firmware/cmdline.txt /boot/cmdline.txt; do
    if [ -f "$candidate" ]; then
      cmdline=$candidate
      break
    fi
  done
  [ -n "$cmdline" ] || { warn "could not find Raspberry Pi cmdline.txt to enable memory cgroups"; return 0; }
  if ! grep -q 'cgroup_enable=memory' "$cmdline"; then
    log "Enabling memory cgroups in $cmdline (reboot required for the change to take effect)"
    sed -i 's/$/ cgroup_enable=memory cgroup_memory=1/' "$cmdline"
  fi
}

check_loop() {
  modprobe loop >/dev/null 2>&1 || true
  if [ -c /dev/loop-control ]; then
    log "Loop devices are available for hard tenant quotas"
  else
    warn "loop devices are unavailable; HostKit will start with measured disk limits"
  fi
}

sync_source() {
  if [ -d "$INSTALL_DIR/.git" ]; then
    log "Updating existing checkout in $INSTALL_DIR"
    git -C "$INSTALL_DIR" fetch --depth 1 origin "$REPO_REF"
    git -C "$INSTALL_DIR" checkout -q FETCH_HEAD
    return
  fi
  if [ -f "$INSTALL_DIR/scripts/install.sh" ] && [ -f "$INSTALL_DIR/docker-compose.yml" ]; then
    log "Using existing HostKit files in $INSTALL_DIR"
    return
  fi
  log "Downloading HostKit into $INSTALL_DIR"
  mkdir -p "$INSTALL_DIR"
  if printf '%s' "$REPO_REF" | grep -Eq '^[0-9a-f]{7,40}$'; then
    git clone --depth 1 "$REPO_URL" "$INSTALL_DIR"
    git -C "$INSTALL_DIR" fetch --depth 1 origin "$REPO_REF"
    git -C "$INSTALL_DIR" checkout -q FETCH_HEAD
  else
    git clone --depth 1 --branch "$REPO_REF" "$REPO_URL" "$INSTALL_DIR"
  fi
}

write_env() {
  cd "$INSTALL_DIR"
  if [ ! -f .env ]; then
    log "Generating mode-0600 .env secrets"
    sh scripts/gen-env.sh --standalone
  else
    log "Keeping existing .env secrets"
  fi
  chmod 0600 .env
  local token
  token=$(env_get HOSTKIT_SETUP_TOKEN)
  if [ -z "$token" ]; then
    token=$(openssl rand -hex 24)
    env_set HOSTKIT_SETUP_TOKEN "$token"
  fi
  env_set HOSTKIT_FIRST_RUN 1
  env_set HOSTKIT_HOST_MODE container
  if [ "$PROFILE" = pi ]; then
    env_set HOSTKIT_PROFILE pi
  fi
  if [ -n "$DOMAIN" ]; then
    env_set HOSTKIT_PANEL_HOST "$DOMAIN"
    env_set HOSTKIT_PANEL_ORIGIN "https://$DOMAIN"
    env_set HOSTKIT_STANDALONE_EDGE 1
    env_set HOSTKIT_PUBLIC_URL "https://$DOMAIN"
  else
    env_set HOSTKIT_PANEL_HOST "$PUBLIC_IP"
    env_set HOSTKIT_PANEL_ORIGIN "http://$PUBLIC_IP"
    env_set HOSTKIT_PUBLIC_URL "https://$PUBLIC_IP"
  fi
  if [ -n "$EMAIL" ]; then
    env_set HOSTKIT_ACME_EMAIL "$EMAIL"
  elif [ -z "$(env_get HOSTKIT_ACME_EMAIL)" ]; then
    env_set HOSTKIT_ACME_EMAIL "admin@${DOMAIN:-hostkit.local}"
  fi
}

generate_tls() {
  local tls=/etc/hostkit/tls
  if [ -d "$tls/agent" ] && [ -f "$tls/agent/ca.crt" ]; then
    log "Keeping existing internal TLS certificates"
  else
    log "Generating internal agent and database TLS certificates"
    install -d -m 0700 /etc/hostkit
    sh "$INSTALL_DIR/deploy/agent-tls/gen.sh" "$tls"
    chown 65532:65532 "$tls/agent/client.key" || true
    chown 999:999 "$tls/database/mysql.key" "$tls/database/postgres.key" || true
  fi
  env_set HOSTKIT_TLS_DIR "$tls"
}

start_stack() {
  cd "$INSTALL_DIR"
  docker network inspect hostkit-edge >/dev/null 2>&1 || docker network create hostkit-edge
  mkdir -p /srv/clients
  local files
  files=$(sh scripts/compose-standalone.sh --print-files)
  if [ -n "$DOMAIN" ]; then
    export HOSTKIT_STANDALONE_EDGE=1
    files="$files:deploy/compose.standalone-edge.yml"
  else
    files="$files:deploy/compose.installer-http.yml"
  fi
  export COMPOSE_FILE=$files
  log "Building and starting HostKit"
  docker compose up -d --build --wait --wait-timeout 600
}

run_doctor() {
  cd "$INSTALL_DIR"
  log "Running hostkit-doctor"
  docker compose exec -T backend hostkit-doctor || warn "doctor reported issues; open the setup wizard and review health"
}

print_banner() {
  local origin token
  origin=$(env_get HOSTKIT_PANEL_ORIGIN)
  token=$(env_get HOSTKIT_SETUP_TOKEN)
  cat <<EOF

============================================================
 HostKit is installed.

 Open the first-run setup wizard:
   ${origin}/setup

 One-time setup token:
   $token

 The setup token is one-time. After you finish the wizard it
 cannot be reused. Store this token until the administrator
 account exists.
============================================================

EOF
}

main() {
  detect_os
  detect_arch
  detect_profile
  detect_ip
  if [ -n "$DOMAIN" ] && ! valid_hostname_or_ip "$DOMAIN"; then
    die "domain must be a hostname or IP address"
  fi
  if [ -n "$EMAIL" ] && ! valid_email "$EMAIL"; then
    die "email must be a valid address without shell metacharacters"
  fi
  log "Detected ${OS_ID} ${OS_VERSION} ${ARCH}, profile=${PROFILE}, address=${PUBLIC_IP}"
  if [ "$NONINTERACTIVE" = 1 ]; then
    log "Running non-interactively"
  fi
  if [ "$DRY_RUN" = 1 ]; then
    log "Dry run complete: OS, architecture, profile, and address checks passed"
    printf 'domain=%s email=%s install_dir=%s\n' "${DOMAIN:-}" "${EMAIL:-}" "$INSTALL_DIR"
    exit 0
  fi
  need_root
  ensure_packages
  install_docker
  enable_pi_cgroups
  check_loop
  sync_source
  write_env
  generate_tls
  start_stack
  run_doctor
  print_banner
}

main "$@"

#!/usr/bin/env bash
# Operator-run on a dedicated Mailcow host. Generates configuration only.
set -euo pipefail
umask 077

release=2026-11
hostname=${1:-}
destination=${2:-/opt/mailcow-dockerized}
label='[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?'

if [[ $(uname -s) != Linux || ${#hostname} -gt 253 || ! $hostname =~ ^$label(\.$label){2,}$ ]]; then
  echo "Usage on Linux: $0 mail.example.com [/absolute/install/path]" >&2
  exit 1
fi
if [[ $destination != /* || -e $destination || -L $destination ]]; then
  echo "Choose a new absolute installation directory." >&2
  exit 1
fi
if ! docker compose version >/dev/null; then
  echo "Install Docker Engine and the Compose v2 plugin first." >&2
  exit 1
fi

git -c advice.detachedHead=false clone --depth 1 --branch "$release" -- \
  https://github.com/mailcow/mailcow-dockerized.git "$destination"

cd -- "$destination"
if [[ ! -L .env ]]; then
  ln -s -- mailcow.conf .env
fi

# Upstream may update daemon.json and restart Docker on an IPv6 host.
# Feed a single denial when the operator has not requested that change.
export MAILCOW_HOSTNAME="$hostname" MAILCOW_TZ=Etc/UTC SKIP_CLAMD=n
if [[ ${HOSTKIT_MAILCOW_ALLOW_DOCKER_RECONFIGURE:-0} == 1 ]]; then
  FORCE=1 bash ./generate_config.sh --dev </dev/null
else
  FORCE= bash ./generate_config.sh --dev <<< n
fi
test -s mailcow.conf
test -s data/web/inc/app_info.inc.php
chmod 600 -- mailcow.conf
docker compose config --quiet
printf 'Mailcow %s configured in %s. Review mailcow.conf, then run docker compose pull and docker compose up -d there.\n' "$release" "$destination"

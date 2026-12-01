#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

setting() {
    # Only deployment paths and mode flags are read by this script.
    sed -n "s/^$1=//p" .env 2>/dev/null | tail -n 1
}

if [ "${1:-}" != --print-files ] && [ ! -e .env ]; then
    scripts/gen-env.sh --standalone
fi
configured_quota=${HOSTKIT_QUOTA_BACKEND:-$(setting HOSTKIT_QUOTA_BACKEND)}
configured_clients=${HOSTKIT_CLIENTS_ROOT:-$(setting HOSTKIT_CLIENTS_ROOT)}
export HOSTKIT_CLIENTS_ROOT=${configured_clients:-/srv/clients}

# Print the Compose file list for CI or an operator that needs subsequent commands.
compose_files() {
    files=docker-compose.yml:docker-compose.standalone.yml
    if [ "${HOSTKIT_STANDALONE_LOOP:-auto}" != auto ] || [ "${configured_quota:-loop}" = measure ]; then
        printf '%s\n' "$files"
        return
    fi
    if [ "$(uname -s)" != Linux ] || [ ! -c /dev/loop-control ] ||
        docker info --format '{{json .SecurityOptions}}' | grep -q rootless; then
        echo 'Loop devices are unavailable here. Starting with measured disk limits.' >&2
        printf '%s\n' "$files"
        return
    fi
    clients=$HOSTKIT_CLIENTS_ROOT
    if [ "$(id -u)" -eq 0 ]; then
        CLIENTS_ROOT=$clients scripts/prepare-standalone-mount.sh || return 1
    else
        sudo -n env CLIENTS_ROOT="$clients" scripts/prepare-standalone-mount.sh || return 1
    fi
    nodes=$(mktemp "${TMPDIR:-/tmp}/hostkit-loop-devices.XXXXXX")
    {
        printf '%s\n' 'services:' '  agent:' '    devices:'
        for i in 0 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15; do
            if [ -c "/dev/loop$i" ]; then
                printf '      - /dev/loop%s\n' "$i"
            fi
        done
    } > "$nodes"
    if ! grep -q '/dev/loop' "$nodes"; then
        rm -f -- "$nodes"
        return 1
    fi
    printf '%s\n' "$files:deploy/compose.standalone-loop.yml:$nodes"
}

base=docker-compose.yml:docker-compose.standalone.yml
if ! COMPOSE_FILE=$(compose_files); then
    echo 'Unable to prepare shared mounts or map loop devices. Starting with measured disk limits.' >&2
    COMPOSE_FILE=$base
fi
if [ "${1:-}" = --print-files ]; then
    printf '%s\n' "$COMPOSE_FILE"
    exit
fi
loop_files=$COMPOSE_FILE
if [ "$loop_files" != "$base" ]; then
    device_file=${loop_files##*:}
    trap 'rm -f -- "$device_file"' EXIT
fi
if [ "${HOSTKIT_MAIL_BACKEND:-$(setting HOSTKIT_MAIL_BACKEND)}" = docker-mailserver ]; then
    COMPOSE_FILE=$COMPOSE_FILE:deploy/compose.standalone-mail.yml
fi
if [ "${HOSTKIT_STANDALONE_EDGE:-0}" = 1 ]; then
    COMPOSE_FILE=$COMPOSE_FILE:deploy/compose.standalone-edge.yml
fi
export COMPOSE_FILE HOSTKIT_HOST_MODE=container
docker network inspect hostkit-edge >/dev/null 2>&1 || docker network create hostkit-edge
docker compose up -d --build --wait --wait-timeout "${HOSTKIT_COMPOSE_WAIT:-600}" "$@"

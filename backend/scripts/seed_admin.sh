#!/usr/bin/env sh
set -eu

DB_PATH="${1:-./hostkit.db}"
USERNAME="${2:-admin}"
HOSTKIT_ADMIN_PASSWORD="${3:-${HOSTKIT_ADMIN_PASSWORD:?Set HOSTKIT_ADMIN_PASSWORD}}"
export HOSTKIT_ADMIN_PASSWORD

go run ./cmd/seed --dsn "$DB_PATH" --username "$USERNAME" --password-env HOSTKIT_ADMIN_PASSWORD

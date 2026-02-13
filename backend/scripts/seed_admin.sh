#!/usr/bin/env sh
set -eu

DB_PATH="${1:-./hostkit.db}"
USERNAME="${2:-admin}"
PASSWORD="${3:-admin123}"

# Development-only helper hash to bootstrap local environments.
PASSWORD_HASH="dev-sha256:$(printf '%s' "$PASSWORD" | shasum -a 256 | awk '{print $1}')"

go run ./cmd/seed --dsn "$DB_PATH" --username "$USERNAME" --password-hash "$PASSWORD_HASH"

echo "Seeded admin user '$USERNAME' in $DB_PATH"

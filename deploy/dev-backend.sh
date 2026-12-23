#!/bin/sh
set -eu
cd /workspace/backend
go run ./cmd/migrate --migrations migrations-pg
if [ -n "${HOSTKIT_ADMIN_PASSWORD:-}" ] && [ "${HOSTKIT_FIRST_RUN:-0}" != 1 ]; then
	go run ./cmd/seed --username admin --password-env HOSTKIT_ADMIN_PASSWORD
fi
exec go run ./cmd/api

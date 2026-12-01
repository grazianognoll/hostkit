#!/bin/sh
set -eu
cd /workspace/backend
go run ./cmd/migrate --migrations migrations-pg
go run ./cmd/seed --username admin --password-env HOSTKIT_ADMIN_PASSWORD
exec go run ./cmd/api

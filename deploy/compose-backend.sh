#!/bin/sh
set -eu
hostkit-migrate --migrations migrations-pg
if [ -n "${HOSTKIT_ADMIN_PASSWORD:-}" ] && [ "${HOSTKIT_FIRST_RUN:-0}" != 1 ]; then
	hostkit-seed --if-missing --username admin --password-env HOSTKIT_ADMIN_PASSWORD
fi
unset HOSTKIT_ADMIN_PASSWORD
exec hostkit-api

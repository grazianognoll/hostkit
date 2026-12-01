#!/bin/sh
set -eu
hostkit-migrate --migrations migrations-pg
hostkit-seed --if-missing --username admin --password-env HOSTKIT_ADMIN_PASSWORD
unset HOSTKIT_ADMIN_PASSWORD
exec hostkit-api

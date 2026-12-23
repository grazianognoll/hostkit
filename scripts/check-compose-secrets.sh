#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

# Compose files must require MYSQL_ROOT_PASSWORD from the environment.
# A committed default such as hostkit-mysql-root is treated as a live secret.
if grep -R --include='docker-compose*.yml' --include='compose*.yml' -n 'hostkit-mysql-root' .; then
    echo 'hardcoded MySQL root password found in Compose files' >&2
    exit 1
fi

if grep -R --include='docker-compose*.yml' --include='compose*.yml' -nE 'MYSQL_ROOT_PASSWORD:[[:space:]]*["'\''][^$]' .; then
    echo 'Compose files must not assign a literal MYSQL_ROOT_PASSWORD' >&2
    exit 1
fi

dollar='$'
required_mysql="MYSQL_ROOT_PASSWORD: \"${dollar}{MYSQL_ROOT_PASSWORD:?"
if ! grep -qF "$required_mysql" docker-compose.yml; then
    echo 'docker-compose.yml must require MYSQL_ROOT_PASSWORD from .env' >&2
    exit 1
fi

echo 'Compose MySQL root password is environment-driven'

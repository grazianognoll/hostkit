#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
umask 077
case "${1:-}" in
    ""|--standalone) ;;
    *) echo "Usage: $0 [--standalone]" >&2; exit 2 ;;
esac
if [ -e .env ] || [ -L .env ]; then
    echo '.env already exists' >&2
    exit 1
fi
temp=$(mktemp .env.XXXXXX)
trap 'rm -f -- "$temp"' EXIT
trap 'exit 1' HUP INT TERM
while IFS= read -r line || [ -n "$line" ]; do
    case "${line%%=*}" in
        POSTGRES_PASSWORD|MYSQL_ROOT_PASSWORD|HOSTKIT_MYSQL_ADMIN_PASSWORD|HOSTKIT_CUSTOMER_PG_PASSWORD|AGENT_SHARED_TOKEN|AGENT_SIGNING_KEY|HOSTKIT_ADMIN_PASSWORD|HOSTKIT_SECRET_KEY|METRICS_TOKEN|ALERT_WEBHOOK_SECRET|BILLING_WEBHOOK_SECRET)
            value=$(openssl rand -hex 32)
            printf '%s=%s\n' "${line%%=*}" "$value"
            ;;
        *) printf '%s\n' "$line" ;;
    esac
done < .env.example > "$temp"
if [ "${1:-}" = --standalone ]; then
    printf '\nHOSTKIT_HOST_MODE=container\n' >> "$temp"
fi
# A hard link publishes the completed file atomically and fails if another writer won.
ln -- "$temp" .env
echo 'Created .env with mode 0600. Set the deployment-specific options before starting.'

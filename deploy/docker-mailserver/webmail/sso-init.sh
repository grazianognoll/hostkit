#!/bin/bash
set -euo pipefail

secret="${HOSTKIT_WEBMAIL_SSO_SECRET:-}"
config="${HOSTKIT_DMS_CONFIG:-/dms-config}"
if [[ ${#secret} -lt 32 || "$secret" =~ [[:space:]] ]]; then
  echo "HOSTKIT_WEBMAIL_SSO_SECRET must be at least 32 characters with no whitespace." >&2
  exit 1
fi
if [[ ! -d "$config" ]]; then
  echo "DMS config directory is missing." >&2
  exit 1
fi

master="$(printf 'hostkit-webmail-master-v1' | openssl dgst -sha256 -hmac "$secret" | awk '{print $NF}')"
hash="$(printf '%s' "$master" | doveadm pw -s BLF-CRYPT)"
umask 077
tmp="$(mktemp "$config/dovecot-masters.cf.XXXXXX")"
printf 'hostkit-webmail|%s\n' "$hash" > "$tmp"
chmod 0600 "$tmp"
mv "$tmp" "$config/dovecot-masters.cf"

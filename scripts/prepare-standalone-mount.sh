#!/bin/sh
# Run on the Linux Docker Engine host, in its mount namespace.
set -eu
root=${CLIENTS_ROOT:-/srv/clients}
case "$root" in
    /|*[!a-zA-Z0-9_./-]*|[!/]*) echo "Invalid CLIENTS_ROOT" >&2; exit 1 ;;
esac
test "$(realpath -m -- "$root")" = "$root"
mkdir -p -- "$root"
test "$(stat -c %u -- "$root")" = 0
if ! mountpoint -q -- "$root"; then
    mount --bind -- "$root" "$root"
fi
mount --make-rshared -- "$root"
findmnt -nro PROPAGATION --mountpoint "$root" | grep -qw shared

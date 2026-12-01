#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
repo=$PWD
fixture=$(mktemp -d "${TMPDIR:-/tmp}/hostkit-pi-test.XXXXXX")
trap 'rm -rf -- "$fixture"' EXIT
mkdir "$fixture/scripts" "$fixture/bin"
cp scripts/compose-standalone.sh scripts/gen-env.sh "$fixture/scripts/"
helper=$fixture/scripts/compose-standalone.sh

unset HOSTKIT_PROFILE DOCKER_DEFAULT_PLATFORM
export HOSTKIT_QUOTA_BACKEND=measure
base=docker-compose.yml:docker-compose.standalone.yml
test "$("$helper" --print-files)" = "$base"
printf 'HOSTKIT_PROFILE=pi\n' > "$fixture/.env"
files=$("$helper" --print-files)
test "$files" = "$base:docker-compose.pi.yml"
if HOSTKIT_PROFILE=unknown "$helper" --print-files 2>"$fixture/error"; then
    echo 'Unknown profile was accepted' >&2
    exit 1
fi
grep -q 'must be unset or pi' "$fixture/error"

cat > "$fixture/bin/docker" <<'FAKE'
#!/bin/sh
case "$1" in
    info) printf '%s\n' "$TEST_ENGINE" ;;
    network) test "$2" = inspect ;;
    compose)
        test "$DOCKER_DEFAULT_PLATFORM" = linux/arm64 &&
        test "$COMPOSE_FILE" = docker-compose.yml:docker-compose.standalone.yml:docker-compose.pi.yml
        ;;
    *) exit 1 ;;
esac
FAKE
chmod +x "$fixture/bin/docker"
if PATH="$fixture/bin:$PATH" TEST_ENGINE=linux/x86_64 "$helper" 2>"$fixture/error"; then
    echo 'Pi profile accepted a non-arm64 Docker Engine' >&2
    exit 1
fi
grep -q 'requires a native linux/arm64 Docker Engine' "$fixture/error"
if PATH="$fixture/bin:$PATH" TEST_ENGINE=linux/aarch64 DOCKER_DEFAULT_PLATFORM=linux/amd64 "$helper" 2>"$fixture/error"; then
    echo 'Pi profile accepted an amd64 platform override' >&2
    exit 1
fi
grep -q 'requires DOCKER_DEFAULT_PLATFORM=linux/arm64' "$fixture/error"
PATH="$fixture/bin:$PATH" TEST_ENGINE=linux/aarch64 "$helper"

cd "$repo"
sed 's/^HOSTKIT_ACME_EMAIL=$/HOSTKIT_ACME_EMAIL=ci@example.invalid/' .env.example > "$fixture/.env.example"
mv "$fixture/.env" "$fixture/profile.env"
"$fixture/scripts/gen-env.sh" --standalone
COMPOSE_FILE=$files docker compose --env-file "$fixture/.env" config --format json > "$fixture/config.json"
python3 - "$fixture/config.json" <<'PY'
import json
import sys

with open(sys.argv[1]) as config:
    services = json.load(config)["services"]

for service, buffer, connections, limit in (
    ("postgres", "128MB", 40, 512),
    ("customer-postgres", "256MB", 60, 1024),
):
    entry = services[service]
    assert int(entry["mem_limit"]) == limit * 1024**2
    assert set(entry["command"][2::2]) >= {
        f"shared_buffers={buffer}", "work_mem=2MB", f"max_connections={connections}"
    }

assert set(services["customer-postgres"]["command"]) >= {
    "hba_file=/etc/hostkit/pg_hba.conf", "password_encryption=scram-sha-256"
}
mysql = services["mysql"]
assert int(mysql["mem_limit"]) == 1536 * 1024**2
assert set(mysql["command"]) >= {
    "--skip-name-resolve", "--partial-revokes=OFF", "--innodb-buffer-pool-size=384M"
}
PY

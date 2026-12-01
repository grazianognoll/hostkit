#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
container=$(docker run --detach --privileged docker:dind)
cleanup() {
  docker rm -fv "$container" >/dev/null
}
trap cleanup EXIT

for ((attempt = 0; attempt < 60; attempt++)); do
  if docker exec "$container" docker info >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
docker exec "$container" docker info >/dev/null
docker exec "$container" mkdir -p /worktree
git ls-files --cached --others --exclude-standard --deduplicate -z |
  while IFS= read -r -d '' path; do
    case "$path" in
      .env.example) ;;
      .env|.env.*|*/.env|*/.env.*) continue ;;
    esac
    if [[ -e "$path" || -L "$path" ]]; then
      printf '%s\0' "$path"
    fi
  done |
  COPYFILE_DISABLE=1 tar --null -T - -cf - |
  docker exec -i "$container" tar -xf - -C /worktree

docker exec "$container" apk add --no-cache bash python3 openssl
docker exec -i "$container" tee /tmp/hostkit-smoke.sh >/dev/null <<'INNER'
set -euo pipefail
export COMPOSE_PROJECT_NAME=hostkitsmoke
export COMPOSE_FILE=docker-compose.yml:deploy/compose.smoke.yml
cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    docker compose logs --no-color --tail=100 || true
  fi
  if [ -f .env ]; then
    docker compose down -v || true
  fi
  docker network rm hostkit-edge >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT
scripts/gen-env.sh
echo HOSTKIT_ACME_EMAIL=ci@example.invalid >> .env
docker network create hostkit-edge
docker compose up -d --build --wait --wait-timeout 600 postgres backend frontend mysql customer-postgres agent
docker compose exec -T backend go run ./backend/cmd/doctor
python3 scripts/smoke.py
INNER
docker exec -w /worktree "$container" bash /tmp/hostkit-smoke.sh

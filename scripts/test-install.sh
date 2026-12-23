#!/usr/bin/env bash
set -euo pipefail
root=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd)
shellcheck -x "$root/scripts/install.sh" "$root/scripts/test-install.sh"
"$root/scripts/install.sh" --dry-run --yes --domain panel.example.test --email ops@example.test --profile default --ref main
"$root/scripts/install.sh" --help >/dev/null
# Re-running dry-run must stay non-destructive.
"$root/scripts/install.sh" --dry-run --yes >/dev/null
if "$root/scripts/install.sh" --dry-run --yes --domain 'panel.example.test|id' --email ops@example.test >/dev/null 2>&1; then
  echo "installer accepted an unsafe domain" >&2
  exit 1
fi
if "$root/scripts/install.sh" --dry-run --yes --domain panel.example.test --email $'ops@example.test\nHOSTKIT_SETUP_TOKEN=x' >/dev/null 2>&1; then
  echo "installer accepted an unsafe email" >&2
  exit 1
fi
echo "install.sh dry-run and shellcheck passed"

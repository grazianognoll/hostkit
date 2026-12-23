#!/usr/bin/env bash
set -euo pipefail
root=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd)
shellcheck -x "$root/scripts/install.sh" "$root/scripts/test-install.sh"
"$root/scripts/install.sh" --dry-run --yes --domain panel.example.test --email ops@example.test --profile default
"$root/scripts/install.sh" --help >/dev/null
# Re-running dry-run must stay non-destructive.
"$root/scripts/install.sh" --dry-run --yes >/dev/null
echo "install.sh dry-run and shellcheck passed"

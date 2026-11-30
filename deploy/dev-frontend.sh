#!/bin/sh
set -eu
cd /workspace/frontend
npm ci
exec npm run dev -- --hostname 0.0.0.0 --port 3000

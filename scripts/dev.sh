#!/usr/bin/env bash
# Runs all three services until Ctrl+C, or until one of them exits.
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/env.sh

trap 'trap - EXIT; kill $(jobs -p) 2>/dev/null || true; wait' EXIT
trap 'exit 130' INT TERM

bin/control-plane serve &
bin/gateway &
(cd apps/web && exec node_modules/.bin/next dev --hostname 127.0.0.1 --port "$DBSHIFT_CONSOLE_PORT") &
wait -n

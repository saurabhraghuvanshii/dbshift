#!/usr/bin/env bash
# Needs `make build` first. Uses its own databases, identity provider and ports.
set -euo pipefail
cd "$(dirname "$0")/.."
command -v psql >/dev/null || { echo "The browser tests need psql" >&2; exit 1; }
# shellcheck disable=SC2016 # expanded by the inner shell
exec scripts/with-test-stack.sh bash -euc '
  export DBSHIFT_METADATA_URL="$DBSHIFT_TEST_POSTGRES_URL"
  bin/control-plane migrate
  pnpm --filter @dbshift/e2e test
'

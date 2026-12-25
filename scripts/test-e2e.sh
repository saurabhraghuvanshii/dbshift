#!/usr/bin/env bash
# Needs `make build` first. Uses its own database and ports.
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck disable=SC2016 # expanded by the inner shell
exec scripts/with-test-db.sh bash -euc '
  DBSHIFT_METADATA_URL="$DBSHIFT_TEST_POSTGRES_URL" bin/control-plane migrate
  pnpm --filter @dbshift/e2e test
'

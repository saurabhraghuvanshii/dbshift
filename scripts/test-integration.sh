#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
command -v psql >/dev/null || { echo "The integration tests need psql" >&2; exit 1; }
DBSHIFT_TEST_VERSIONS=1 exec scripts/with-test-stack.sh go test -race -count=1 -tags integration ./tests/integration/...

#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
exec scripts/with-test-stack.sh go test -race -count=1 -tags integration ./tests/integration/...

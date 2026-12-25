#!/usr/bin/env bash
# Every check, in order. Stops at the first failure.
set -euo pipefail
cd "$(dirname "$0")/.."
for target in fmt-check lint typecheck test-unit build test-integration test-e2e audit; do
  printf '\n==> make %s\n' "$target"
  make --no-print-directory "$target"
done
printf '\nAll checks passed\n'

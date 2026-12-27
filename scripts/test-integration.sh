#!/usr/bin/env bash
# Runs the integration tests in several parts at once, each with servers of its
# own. The last part runs whatever the others do not name, so none is left out.
# Usage: test-integration.sh [test name pattern]
set -euo pipefail
cd "$(dirname "$0")/.."
command -v psql >/dev/null || { echo "The integration tests need psql" >&2; exit 1; }
[[ $# -le 1 ]] || { echo "Usage: test-integration.sh [test name pattern]" >&2; exit 1; }
scripts/pgbouncer.sh # once, before the parts start
work=$(mktemp -d)
trap 'rm -r -- "$work"' EXIT
go test -race -c -tags integration -o "$work/tests" ./tests/integration

if [[ $# -eq 1 ]]; then
  DBSHIFT_TEST_VERSIONS=1 scripts/with-test-stack.sh env -C tests/integration "$work/tests" -test.run "$1" -test.v
  exit
fi

# Patterns with a slash choose among a test's cases. Each such test needs
# patterns that cover all of them.
parts=(
  'TestKilledWorkerResumesLogicalRun/^(begun|returned)'
  'TestKilledWorkerResumesLogicalRun/ms_into'
  '^(TestLogicalReplicationLosesNothing|TestLogicalAbort|TestSchemaChangeStopsTheRun|TestLogicalRunLeavesOthersAlone)$'
  '^(TestLogicalReplicationAcrossVersions|TestTargetThatCannotReachTheSource|TestUnsupportedObjectsAreNeverReplicated)$'
  '^(TestLive.*|TestKilledWorkerResumesWithoutASecondCopy|TestTargetCrash.*|TestAbort.*)$'
  '^(TestInactiveSlot.*|TestSlotThatLoses.*|TestLagIsNotRetention|TestArchivingIsMeasured|TestServerAccess)$'
  '^TestGateway.*$'
  '^TestPool.*$'
  '^(TestReader.*|TestDependenc.*|TestDeclared.*|TestTranslated.*|TestTooManyClients.*)$'
)
named='^(TestGateway.*|TestPool.*|TestReader.*|TestDependenc.*|TestDeclared.*|TestTranslated.*|TestTooManyClients.*|TestKilledWorker.*|TestLogical.*|TestSchemaChangeStopsTheRun|TestTargetThatCannotReachTheSource|TestUnsupportedObjectsAreNeverReplicated|TestLive.*|TestTargetCrash.*|TestAbort.*|TestInactiveSlot.*|TestSlotThatLoses.*|TestLagIsNotRetention|TestArchivingIsMeasured|TestServerAccess)$'
older=(3 5 9) # parts that need the other PostgreSQL versions
pids=()
for i in "${!parts[@]}" ${#parts[@]}; do
  choice=(-test.skip "$named")
  [[ $i -ge ${#parts[@]} ]] || choice=(-test.run "${parts[$i]}")
  versions=
  [[ " ${older[*]} " != *" $i "* ]] || versions=1
  DBSHIFT_TEST_VERSIONS=$versions DBSHIFT_TEST_SLOT=$i scripts/with-test-stack.sh \
    env -C tests/integration "$work/tests" -test.timeout 10m -test.v "${choice[@]}" >"$work/$i.log" 2>&1 &
  pids+=($!)
done
failed=0
for i in "${!pids[@]}"; do
  if wait "${pids[$i]}"; then
    grep -E '^(--- |PASS)' "$work/$i.log"
  else
    failed=1
    echo "Part $i failed:"
    cat "$work/$i.log"
  fi
done
exit "$failed"

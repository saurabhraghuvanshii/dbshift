#!/usr/bin/env bash
# Runs the workload generator or the lost-write checker against the lab.
# Usage: lab-workload.sh <run|check> [flags]
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/env.sh
url() { echo "postgres://dbshift:${DBSHIFT_LAB_POSTGRES_PASSWORD}@127.0.0.1:$1/postgres?sslmode=verify-full&sslrootcert=$PWD/.local/lab-tls/ca.crt"; }
DBSHIFT_WORKLOAD_SOURCE_URL=$(url "$DBSHIFT_LAB_SOURCE_PORT")
DBSHIFT_WORKLOAD_TARGET_URL=$(url "$DBSHIFT_LAB_TARGET_PORT")
export DBSHIFT_WORKLOAD_SOURCE_URL DBSHIFT_WORKLOAD_TARGET_URL
command=$1
shift
exec bin/workload "$command" --ledger .local/workload.jsonl "$@"

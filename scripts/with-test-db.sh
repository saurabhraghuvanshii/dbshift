#!/usr/bin/env bash
# Runs a command with DBSHIFT_TEST_POSTGRES_URL pointing at a new PostgreSQL
# server, then removes that server and its volume. Each run has its own Compose
# project, so it cannot touch the development database.
set -euo pipefail
cd "$(dirname "$0")/.."

project="dbshift-test-$$"
DBSHIFT_METADATA_PASSWORD=$(openssl rand -hex 24)
export DBSHIFT_METADATA_PASSWORD
export DBSHIFT_METADATA_PORT=0 # Docker picks a free port
compose() { docker compose --env-file /dev/null -p "$project" -f deploy/compose/compose.yaml "$@"; }

trap 'compose down --volumes --timeout 2 >/dev/null 2>&1' EXIT
compose up --detach --wait --quiet-pull
address=$(compose port metadata 5432)
export DBSHIFT_TEST_POSTGRES_URL="postgres://dbshift:${DBSHIFT_METADATA_PASSWORD}@${address}/dbshift?sslmode=disable"
"$@"

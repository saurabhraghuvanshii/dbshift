#!/usr/bin/env bash
# Runs psql as the superuser of a lab server.
# Usage: lab-psql.sh <lab-source|lab-target> [psql arguments]
set -euo pipefail
cd "$(dirname "$0")/.."
server=$1
shift
[[ "$server" == lab-source || "$server" == lab-target ]] || { echo "Not a lab server: $server" >&2; exit 1; }
# shellcheck disable=SC2016 # expanded inside the container
exec docker compose --env-file .env -f deploy/compose/compose.yaml --profile lab exec -T "$server" \
  sh -c 'PGPASSWORD=$POSTGRES_PASSWORD exec psql --no-psqlrc -v ON_ERROR_STOP=1 -U postgres "$@"' psql "$@"

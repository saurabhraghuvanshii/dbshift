#!/usr/bin/env bash
# Builds the pinned PgBouncer into .local/pgbouncer, unless it is there. It is
# one file without dependencies, so the gateway can run it on this machine.
set -euo pipefail
cd "$(dirname "$0")/.."
version=$(sed -n 's|.*pgbouncer-\([0-9.]*\)\.tar\.gz /src.*|\1|p;s|.*/pgbouncer-\([0-9.]*\)\.tar\.gz.*|\1|p' deploy/pgbouncer/Dockerfile | head -1)
if [[ "$(.local/pgbouncer/pgbouncer -V 2>/dev/null | head -1)" != "PgBouncer $version" ]]; then
  echo "Building PgBouncer $version" >&2
  docker build --quiet --output type=local,dest=.local/pgbouncer deploy/pgbouncer >&2
fi

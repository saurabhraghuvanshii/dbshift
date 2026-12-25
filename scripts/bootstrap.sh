#!/usr/bin/env bash
# Prepares a fresh checkout. Safe to run again: it never replaces .env.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in go node pnpm docker openssl; do
  command -v "$tool" >/dev/null || { echo "Missing required tool: $tool" >&2; exit 1; }
done

if [[ ! -f .env ]]; then
  password=$(openssl rand -hex 24)
  (umask 077 && sed "s/^DBSHIFT_METADATA_PASSWORD=.*/DBSHIFT_METADATA_PASSWORD=${password}/" .env.example >.env)
  echo "Created .env with a generated password"
fi

go mod download
pnpm install --frozen-lockfile
pnpm --filter @dbshift/e2e exec playwright install --only-shell chromium
make --no-print-directory build-go db-up migrate
echo "Ready. Start everything with: make dev"

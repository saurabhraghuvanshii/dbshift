#!/usr/bin/env bash
# Prepares a fresh checkout. Safe to run again: it never replaces .env.
set -euo pipefail
cd "$(dirname "$0")/.."

for tool in go node pnpm docker openssl; do
  command -v "$tool" >/dev/null || { echo "Missing required tool: $tool" >&2; exit 1; }
done

go mod download

generate() {
  case $1 in
    DBSHIFT_SECRET_KEY) openssl rand -base64 32 ;;
    # Quoted, because the hash contains dollar signs.
    DBSHIFT_LAB_USER_PASSWORD_HASH)
      echo "'$(sed -n 's/^DBSHIFT_LAB_USER_PASSWORD=//p' .env | go run ./scripts/bcrypt)'"
      ;;
    *) openssl rand -hex 24 ;;
  esac
}

# Adds settings that .env lacks and never changes the ones it has.
umask_before=$(umask)
umask 077
touch .env
umask "$umask_before"
[[ -z "$(tail -c1 .env)" ]] || echo >>.env
while IFS='=' read -r name value; do
  [[ "$name" == DBSHIFT_* ]] || continue
  if ! grep -q "^${name}=" .env; then
    [[ -n "$value" ]] || value=$(generate "$name")
    echo "${name}=${value}" >>.env
    echo "Added ${name} to .env"
  fi
done <.env.example

pnpm install --frozen-lockfile
pnpm --filter @dbshift/e2e exec playwright install --only-shell chromium
scripts/pgbouncer.sh
make --no-print-directory build-go db-up migrate
echo "Ready. Start everything with: make dev"
echo "Sign in as admin@lab.invalid with DBSHIFT_LAB_USER_PASSWORD from .env"

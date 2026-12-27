#!/usr/bin/env bash
# Runs a command against new PostgreSQL servers and a new identity provider,
# then removes them. Each run has its own Compose project, so it cannot touch
# development data. DBSHIFT_TEST_SLOT (0 to 9) picks its ports, so that several
# can run at the same time.
set -euo pipefail
cd "$(dirname "$0")/.."

project="dbshift-test-$$"
offset=$((${DBSHIFT_TEST_SLOT:-0} * 100))
work=$(mktemp -d)
compose() { docker compose --env-file /dev/null -p "$project" --profile lab ${DBSHIFT_TEST_VERSIONS:+--profile versions} -f deploy/compose/compose.yaml "$@"; }
cleanup() {
  compose down --volumes --timeout 2 >/dev/null 2>&1 || true
  rm -r -- "$work"
}
trap cleanup EXIT

set -a
DBSHIFT_METADATA_PASSWORD=$(openssl rand -hex 24)
DBSHIFT_LAB_POSTGRES_PASSWORD=$(openssl rand -hex 24)
DBSHIFT_OIDC_CLIENT_SECRET=$(openssl rand -hex 24)
DBSHIFT_LAB_USER_PASSWORD=$(openssl rand -hex 24)
DBSHIFT_LAB_USER_PASSWORD_HASH=$(go run ./scripts/bcrypt <<<"$DBSHIFT_LAB_USER_PASSWORD")
DBSHIFT_LAB_TLS_DIR="$work/tls"
DBSHIFT_LAB_AGENT_TLS_DIR="$work/agent-tls"
DBSHIFT_BIN_DIR="$work/bin"
# Docker picks free ports, and new ones after a restart. The lab servers are
# restarted by tests and the identity provider's port is part of its URL, so
# those are fixed, and so is the console's.
DBSHIFT_METADATA_PORT=0
DBSHIFT_LAB_SOURCE_PORT=$((15441 + offset))
DBSHIFT_LAB_TARGET_PORT=$((15442 + offset))
DBSHIFT_LAB_AGENT_PORT=$((15443 + offset))
DBSHIFT_LAB_IDENTITY_PORT=$((15556 + offset))
DBSHIFT_CONSOLE_PORT=$((13000 + offset))
DBSHIFT_GATEWAY_PORTS="$((16432 + offset))-$((16441 + offset))"
DBSHIFT_GATEWAY_HOST=127.0.0.1
DBSHIFT_GATEWAY_TOKEN=$(openssl rand -hex 24)
DBSHIFT_GATEWAY_STATE_DIR="$work/gateway"
DBSHIFT_PGBOUNCER="$PWD/.local/pgbouncer/pgbouncer"
DBSHIFT_POOL_CERT_FILE="$DBSHIFT_LAB_TLS_DIR/pool.crt"
DBSHIFT_POOL_KEY_FILE="$DBSHIFT_LAB_TLS_DIR/pool.key"

[[ -x "$DBSHIFT_PGBOUNCER" ]] || scripts/pgbouncer.sh
scripts/lab-certs.sh "$DBSHIFT_LAB_TLS_DIR" "$DBSHIFT_LAB_AGENT_TLS_DIR"
CGO_ENABLED=0 go build -trimpath -o "$DBSHIFT_BIN_DIR/" ./cmd/dbshift-agent
compose up --detach --wait --quiet-pull

DBSHIFT_TEST_POSTGRES_URL="postgres://dbshift:${DBSHIFT_METADATA_PASSWORD}@$(compose port metadata 5432)/dbshift?sslmode=disable"
DBSHIFT_TEST_SOURCE=$(compose port lab-source 5432)
DBSHIFT_TEST_TARGET=$(compose port lab-target 5432)
DBSHIFT_TEST_AGENT=$(compose port lab-target 7443)
DBSHIFT_TEST_PROJECT=$project
DBSHIFT_AGENT_CA_FILE="$DBSHIFT_LAB_AGENT_TLS_DIR/ca.crt"
DBSHIFT_AGENT_CLIENT_CERT_FILE="$DBSHIFT_LAB_AGENT_TLS_DIR/control-plane/client.crt"
DBSHIFT_AGENT_CLIENT_KEY_FILE="$DBSHIFT_LAB_AGENT_TLS_DIR/control-plane/client.key"
DBSHIFT_SECRET_KEY=$(openssl rand -base64 32)
DBSHIFT_ALLOWED_DESTINATIONS="127.0.0.1/32:${DBSHIFT_TEST_SOURCE##*:},127.0.0.1/32:${DBSHIFT_TEST_TARGET##*:},127.0.0.1/32:${DBSHIFT_TEST_AGENT##*:},127.0.0.1/32:$(compose port metadata 5432 | sed 's/.*://')"
if [[ -n "${DBSHIFT_TEST_VERSIONS:-}" ]]; then
  for version in 15 16 17 19; do
    address=$(compose port "lab-$version" 5432)
    declare "DBSHIFT_TEST_PG${version}=$address"
    DBSHIFT_ALLOWED_DESTINATIONS+=",127.0.0.1/32:${address##*:}"
  done
fi
DBSHIFT_PUBLIC_URL="http://127.0.0.1:${DBSHIFT_CONSOLE_PORT}"
DBSHIFT_OIDC_ISSUER="http://127.0.0.1:${DBSHIFT_LAB_IDENTITY_PORT}/dex"
DBSHIFT_OIDC_CLIENT_ID=dbshift
DBSHIFT_FIRST_ADMIN_SUBJECT=$(sed -n 's/^DBSHIFT_FIRST_ADMIN_SUBJECT=//p' .env.example)
set +a
"$@"

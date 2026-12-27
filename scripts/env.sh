# Source this file: loads .env and derives the settings the services need.
if [[ ! -f .env ]]; then
  echo "No .env file. Run: make bootstrap" >&2
  exit 1
fi
set -a
# shellcheck disable=SC1091
source .env
DBSHIFT_METADATA_URL="postgres://dbshift:${DBSHIFT_METADATA_PASSWORD}@127.0.0.1:${DBSHIFT_METADATA_PORT}/dbshift?sslmode=disable"
DBSHIFT_CONTROL_PLANE_URL="http://${DBSHIFT_CONTROL_PLANE_ADDR}"
DBSHIFT_GATEWAY_ADMIN_URL="http://${DBSHIFT_GATEWAY_ADMIN_ADDR}"
DBSHIFT_GATEWAY_STATE_DIR="${DBSHIFT_GATEWAY_STATE_DIR:-$PWD/.local/gateway}"
DBSHIFT_PUBLIC_URL="http://127.0.0.1:${DBSHIFT_CONSOLE_PORT}"
# The lab identity provider, unless .env names another one.
DBSHIFT_OIDC_ISSUER="${DBSHIFT_OIDC_ISSUER:-http://127.0.0.1:${DBSHIFT_LAB_IDENTITY_PORT}/dex}"
DBSHIFT_OIDC_CLIENT_ID="${DBSHIFT_OIDC_CLIENT_ID:-dbshift}"
# The lab's agent certificates, unless .env names others.
DBSHIFT_AGENT_CA_FILE="${DBSHIFT_AGENT_CA_FILE:-$PWD/.local/lab-agent/ca.crt}"
DBSHIFT_AGENT_CLIENT_CERT_FILE="${DBSHIFT_AGENT_CLIENT_CERT_FILE:-$PWD/.local/lab-agent/control-plane/client.crt}"
DBSHIFT_AGENT_CLIENT_KEY_FILE="${DBSHIFT_AGENT_CLIENT_KEY_FILE:-$PWD/.local/lab-agent/control-plane/client.key}"
# Pools, if there is a PgBouncer. Applications see the lab's certificate.
[[ ! -x .local/pgbouncer/pgbouncer ]] || DBSHIFT_PGBOUNCER="${DBSHIFT_PGBOUNCER:-$PWD/.local/pgbouncer/pgbouncer}"
if [[ -z "${DBSHIFT_POOL_CERT_FILE:-}" && -f .local/lab-tls/pool.crt ]]; then
  DBSHIFT_POOL_CERT_FILE="$PWD/.local/lab-tls/pool.crt"
  DBSHIFT_POOL_KEY_FILE="$PWD/.local/lab-tls/pool.key"
fi
set +a

#!/bin/sh
# Starts a lab PostgreSQL with TLS, directly or through dbshift-agent.
set -eu
# Programs insist on owning their keys, so copy them before starting.
install -d -o postgres -m 700 /tls
install -o postgres -m 600 /lab-tls/server.key /tls/server.key
install -o postgres -m 644 /lab-tls/server.crt /tls/server.crt
# The image allows replication only from inside the container.
cat >/tls/pg_hba.conf <<'HBA'
local   all         all               scram-sha-256
host    all         all      all      scram-sha-256
hostssl replication dbshift  all      scram-sha-256
HBA
chown postgres /tls/pg_hba.conf
# Where PostgreSQL looks for the CA of a source that it subscribes to.
install -d -o postgres -m 700 /var/lib/postgresql/.postgresql
install -o postgres -m 644 /lab-tls/ca.crt /var/lib/postgresql/.postgresql/root.crt
options="-c wal_level=logical -c hba_file=/tls/pg_hba.conf -c ssl=on -c ssl_cert_file=/tls/server.crt -c ssl_key_file=/tls/server.key"

if [ -z "${LAB_AGENT:-}" ]; then
  # shellcheck disable=SC2086 # one word per option
  exec docker-entrypoint.sh postgres $options
fi

docker-ensure-initdb.sh postgres
# The agent swaps the data directory, so it must be able to write beside it.
chown postgres "$(dirname "$PGDATA")"
install -d -o postgres -m 700 /agent-keys /var/lib/postgresql/dbshift-agent
for file in ca.crt agent.crt agent.key; do
  install -o postgres -m 600 "/agent-tls/$file" "/agent-keys/$file"
done
unset POSTGRES_PASSWORD
export DBSHIFT_AGENT_ADDR=0.0.0.0:7443
export DBSHIFT_AGENT_DATA_DIR="$PGDATA"
export DBSHIFT_AGENT_STATE_DIR=/var/lib/postgresql/dbshift-agent
export DBSHIFT_AGENT_CA_FILE=/agent-keys/ca.crt
export DBSHIFT_AGENT_CERT_FILE=/agent-keys/agent.crt
export DBSHIFT_AGENT_KEY_FILE=/agent-keys/agent.key
export DBSHIFT_AGENT_POSTGRES_OPTIONS="$options"
exec gosu postgres /dbshift/dbshift-agent

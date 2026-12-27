# Development guide

## Layout

| Path                                                        | Contents                                                   |
| ----------------------------------------------------------- | ---------------------------------------------------------- |
| `cmd/control-plane`                                         | API process and metadata migrations                        |
| `cmd/gateway`                                               | Data plane process; must not depend on the control plane   |
| `internal/api`, `internal/auth`                             | HTTP API, sign-in, roles and permissions                   |
| `cmd/dbshift-agent`, `internal/agent`                       | Program beside a target that replaces its data             |
| `cmd/workload`, `internal/workload`                         | Lab writes and the lost-write checker                      |
| `internal/metadata`                                         | Metadata database access and SQL migrations                |
| `internal/gateway`                                          | Proxy, its routes and its control API                      |
| `internal/routing`                                          | Makes the gateway follow the metadata database             |
| `internal/postgres`                                         | Reads facts from source and target servers                 |
| `internal/preflight`                                        | Compatibility rules; makes no connections itself           |
| `internal/scan`                                             | Reads both servers of a plan and applies the rules         |
| `internal/workflow`                                         | States of a run and the rules between them; no I/O         |
| `internal/worker`                                           | Carries out runs; recovers interrupted ones                |
| `internal/physical`, `internal/logical`                     | Steps of live runs, and their measurements                 |
| `internal/live`                                             | Lists every kind of run for the worker                     |
| `internal/pgtools`                                          | Runs `pg_dump`, `pg_restore` and `psql`                    |
| `internal/monitor`                                          | Limits how often a run's page measures its servers         |
| `internal/telemetry`                                        | Measures every server, keeps history, raises alerts        |
| `internal/destination`, `internal/secret`                   | Destination allowlist; encryption of stored passwords      |
| `internal/health`, `internal/httpserver`, `internal/config` | Shared service code                                        |
| `apps/web`                                                  | Next.js console                                            |
| `deploy/compose`                                            | Local metadata database, identity provider and lab servers |
| `tests/integration`, `tests/e2e`                            | Tests against real processes and PostgreSQL                |
| `tests/fixtures`                                            | Made-up databases for tests and the lab                    |

## Settings

`make bootstrap` adds missing settings to `.env`, generates random secrets, and never changes a setting that is already there. The scripts load `.env`; the programs read only environment variables.

| Variable                                                                                   | Read by                | Meaning                                                       |
| ------------------------------------------------------------------------------------------ | ---------------------- | ------------------------------------------------------------- |
| `DBSHIFT_METADATA_URL`                                                                     | control plane          | Metadata database. Scripts build it from `.env`               |
| `DBSHIFT_SECRET_KEY`                                                                       | control plane          | 32 random bytes in base64. Encrypts stored database passwords |
| `DBSHIFT_ALLOWED_DESTINATIONS`                                                             | control plane, gateway | Where DBShift may connect. Empty means nowhere                |
| `DBSHIFT_OIDC_ISSUER`, `DBSHIFT_OIDC_CLIENT_ID`, `DBSHIFT_OIDC_CLIENT_SECRET`              | control plane          | Identity provider                                             |
| `DBSHIFT_FIRST_ADMIN_SUBJECT`                                                              | control plane          | Who becomes admin while there is none                         |
| `DBSHIFT_PUBLIC_URL`                                                                       | control plane, console | Address people use for the console                            |
| `DBSHIFT_CONTROL_PLANE_ADDR`                                                               | control plane          | Listen address, default `127.0.0.1:8080`                      |
| `DBSHIFT_GATEWAY_ADMIN_ADDR`                                                               | gateway                | Listen address, default `127.0.0.1:8081`                      |
| `DBSHIFT_AGENT_CA_FILE`, `DBSHIFT_AGENT_CLIENT_CERT_FILE`, `DBSHIFT_AGENT_CLIENT_KEY_FILE` | control plane          | How it proves itself to agents. Defaults to the lab's         |
| `DBSHIFT_PG_BIN_DIRS`                                                                      | control plane          | Where to find `pg_dump`, like `PATH`. Empty means `PATH`      |
| `DBSHIFT_CONTROL_PLANE_URL`                                                                | console server         | Where the control plane is                                    |

Settings that contain `LAB` are used only by the Compose lab. The [agent](agent.md#settings) and the [gateway](gateway.md#settings) have more settings.

## PgBouncer

`scripts/pgbouncer.sh` builds the version pinned in `deploy/pgbouncer/Dockerfile` into `.local/pgbouncer`, as one file that runs on any Linux. `make bootstrap` and the tests call it. To update, change the version and the checksum there, and run it again.

## Lab

The lab identity provider has four made-up people who share `DBSHIFT_LAB_USER_PASSWORD`: `admin@`, `operator@`, `approver@` and `viewer@lab.invalid`. Only the admin starts with access. The names are labels; an admin still has to assign each role.

`make lab-up` starts a source and a target PostgreSQL with TLS, and an agent on the target. When adding them, paste `.local/lab-tls/ca.crt` as the CA certificate. For a live run, also enter the replication address `lab-source:5432` for the source and the agent address `127.0.0.1:55443` for the target.

For a logical run, run `make lab-workload` first and move the database `dbshift_workload`. The target already has the source's CA certificate.

### Look for lost writes

`make lab-workload` writes to a database of its own, `dbshift_workload`, on the lab source for 30 seconds. It records what it attempted and what the server answered in `.local/workload.jsonl`, outside the databases it tests. `make lab-check` waits until the target has everything the source has written, then compares:

- **Lost:** acknowledged, but missing
- **Changed, unexpected, wrong balances:** other damage
- **Unknown:** the connection broke during the commit, so either result is correct

`scripts/lab-workload.sh run --help` lists more options, such as `--seed` and `--duration`. If you recreate the lab source, delete the ledger too. Both commands refuse servers that are not on this machine.

## Health endpoints

Both services answer `GET /healthz` and `GET /readyz`.

- `/healthz` returns 200 while the process is running.
- `/readyz` returns 200 only if every check passes, otherwise 503 with the reason. The control plane checks that its database is reachable and at the right schema version. The gateway checks that every endpoint can listen and that its server answers. Without any endpoint it is not ready.

The control plane starts even if its database is down, and becomes ready once the database recovers.

## Metadata migrations

Add the next `NNNN_name.sql` file in `internal/metadata/migrations`, then run `make build-go migrate` to rebuild and apply it. Each file runs in one transaction. Never edit a file that has been applied: `migrate` compares checksums and refuses to continue.

## Tests

| Command                 | What it does                                                      |
| ----------------------- | ----------------------------------------------------------------- |
| `make test-unit`        | Go tests with the race detector, and console unit tests           |
| `make test-integration` | Programs and API against disposable PostgreSQL servers            |
| `make build test-e2e`   | Browser tests against the production build                        |
| `make ci`               | Everything, plus formatting, lint, types and vulnerability checks |

Integration and browser tests create their own containers and remove them afterwards. They never use development data. They use ports 13000, 13001, 15441 to 15443, 15556, 16432 to 16441, 18080 and 18081. The integration tests run in ten parts at once, each with its own servers and ports 100 apart, so run only one test command at a time. They need about 3 GB of free memory, and `psql`, `pg_dump` and `pg_restore` 18, and also start PostgreSQL 15, 16, 17 and 19. To run some of them, use `scripts/test-integration.sh 'TestLogical'`.

## Troubleshooting

**"DBSHIFT_GATEWAY_TOKEN is not set" after updating:** run `make bootstrap`, which adds the new settings to `.env`.

**"The agent's address is not on the allowlist" after updating:** `.env` keeps its old settings. Set `DBSHIFT_ALLOWED_DESTINATIONS=127.0.0.1/32:55441-55443`, then restart `make dev`.

**"The target cannot connect to the source" in a logical run:** the lab servers were started before they shared a CA certificate, or the source has no replication address. Run `make lab-up` again and set the address to `lab-source:5432`.

**`cannot connect` or `password authentication failed` after recreating `.env`:** the database volume still has the old password. Restore the old `.env`. If you don't need the local data, delete the Compose volume `dbshift_metadata` and run `make bootstrap` again.

**Sign-in ends with "took too long or was already used":** open the console at exactly `DBSHIFT_PUBLIC_URL`. Cookies set on `localhost` are not sent to `127.0.0.1`.

**"secret was sealed with a different DBSHIFT_SECRET_KEY" in the log:** the key changed after connections were saved. Restore the old key, or edit each connection and enter its password again.

**Port already in use:** change the port in `.env`, then run `make db-up` and `make dev` again.

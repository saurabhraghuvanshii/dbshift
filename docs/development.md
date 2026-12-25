# Development guide

## Layout

| Path                                                        | Contents                                                   |
| ----------------------------------------------------------- | ---------------------------------------------------------- |
| `cmd/control-plane`                                         | API process and metadata migrations                        |
| `cmd/gateway`                                               | Data plane process; must not depend on the control plane   |
| `internal/api`, `internal/auth`                             | HTTP API, sign-in, roles and permissions                   |
| `internal/metadata`                                         | Metadata database access and SQL migrations                |
| `internal/postgres`                                         | Reads facts from source and target servers                 |
| `internal/preflight`                                        | Compatibility rules; makes no connections itself           |
| `internal/scan`                                             | Reads both servers of a plan and applies the rules         |
| `internal/workflow`                                         | States of a run and the rules between them; no I/O         |
| `internal/worker`                                           | Carries out runs; recovers interrupted ones                |
| `internal/destination`, `internal/secret`                   | Destination allowlist; encryption of stored passwords      |
| `internal/health`, `internal/httpserver`, `internal/config` | Shared service code                                        |
| `apps/web`                                                  | Next.js console                                            |
| `deploy/compose`                                            | Local metadata database, identity provider and lab servers |
| `tests/integration`, `tests/e2e`                            | Tests against real processes and PostgreSQL                |
| `tests/fixtures`                                            | Made-up databases for tests and the lab                    |

## Settings

`make bootstrap` adds missing settings to `.env`, generates random secrets, and never changes a setting that is already there. The scripts load `.env`; the programs read only environment variables.

| Variable                                                                      | Read by                | Meaning                                                       |
| ----------------------------------------------------------------------------- | ---------------------- | ------------------------------------------------------------- |
| `DBSHIFT_METADATA_URL`                                                        | control plane          | Metadata database. Scripts build it from `.env`               |
| `DBSHIFT_SECRET_KEY`                                                          | control plane          | 32 random bytes in base64. Encrypts stored database passwords |
| `DBSHIFT_ALLOWED_DESTINATIONS`                                                | control plane          | Where DBShift may connect. Empty means nowhere                |
| `DBSHIFT_OIDC_ISSUER`, `DBSHIFT_OIDC_CLIENT_ID`, `DBSHIFT_OIDC_CLIENT_SECRET` | control plane          | Identity provider                                             |
| `DBSHIFT_FIRST_ADMIN_SUBJECT`                                                 | control plane          | Who becomes admin while there is none                         |
| `DBSHIFT_PUBLIC_URL`                                                          | control plane, console | Address people use for the console                            |
| `DBSHIFT_CONTROL_PLANE_ADDR`                                                  | control plane          | Listen address, default `127.0.0.1:8080`                      |
| `DBSHIFT_GATEWAY_ADMIN_ADDR`                                                  | gateway                | Listen address, default `127.0.0.1:8081`                      |
| `DBSHIFT_CONTROL_PLANE_URL`, `DBSHIFT_GATEWAY_ADMIN_URL`                      | console server         | Where the services are                                        |

Settings that contain `LAB` are used only by the Compose lab.

## Lab

The lab identity provider has four made-up people who share `DBSHIFT_LAB_USER_PASSWORD`: `admin@`, `operator@`, `approver@` and `viewer@lab.invalid`. Only the admin starts with access. The names are labels; an admin still has to assign each role.

`make lab-up` starts a source and a target PostgreSQL with TLS. When adding them, paste `.local/lab-tls/ca.crt` as the CA certificate.

## Health endpoints

Both services answer `GET /healthz` and `GET /readyz`.

- `/healthz` returns 200 while the process is running.
- `/readyz` returns 200 only if every check passes, otherwise 503 with the reason. The control plane checks that its database is reachable and at the right schema version. The gateway is never ready until routing exists.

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

Integration and browser tests create their own containers and remove them afterwards. They never use development data. They use ports 13000, 13001, 15556, 18080 and 18081, so run only one at a time. Both need `psql`. The integration tests also start PostgreSQL 15, 16, 17 and 19.

## Troubleshooting

**`cannot connect` or `password authentication failed` after recreating `.env`:** the database volume still has the old password. Restore the old `.env`. If you don't need the local data, delete the Compose volume `dbshift_metadata` and run `make bootstrap` again.

**Sign-in ends with "took too long or was already used":** open the console at exactly `DBSHIFT_PUBLIC_URL`. Cookies set on `localhost` are not sent to `127.0.0.1`.

**"secret was sealed with a different DBSHIFT_SECRET_KEY" in the log:** the key changed after connections were saved. Restore the old key, or edit each connection and enter its password again.

**Port already in use:** change the port in `.env`, then run `make db-up` and `make dev` again.

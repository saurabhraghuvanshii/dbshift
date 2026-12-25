# Development guide

## Layout

| Path                                                        | Contents                                                 |
| ----------------------------------------------------------- | -------------------------------------------------------- |
| `cmd/control-plane`                                         | API process and metadata migrations                      |
| `cmd/gateway`                                               | Data plane process; must not depend on the control plane |
| `internal/metadata`                                         | Metadata database access and SQL migrations              |
| `internal/health`, `internal/httpserver`, `internal/config` | Shared service code                                      |
| `apps/web`                                                  | Next.js console                                          |
| `deploy/compose`                                            | Local metadata database                                  |
| `tests/integration`, `tests/e2e`                            | Tests against real processes and PostgreSQL              |

## Settings

`make bootstrap` writes `.env` with a random database password and never replaces an existing file. The scripts load `.env`; the programs read only environment variables.

| Variable                     | Read by        | Default                            |
| ---------------------------- | -------------- | ---------------------------------- |
| `DBSHIFT_METADATA_URL`       | control plane  | none; scripts build it from `.env` |
| `DBSHIFT_CONTROL_PLANE_ADDR` | control plane  | `127.0.0.1:8080`                   |
| `DBSHIFT_GATEWAY_ADMIN_ADDR` | gateway        | `127.0.0.1:8081`                   |
| `DBSHIFT_CONTROL_PLANE_URL`  | console server | `http://127.0.0.1:8080`            |
| `DBSHIFT_GATEWAY_ADMIN_URL`  | console server | `http://127.0.0.1:8081`            |

`.env` also sets `DBSHIFT_METADATA_PASSWORD`, `DBSHIFT_METADATA_PORT` and `DBSHIFT_CONSOLE_PORT`.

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
| `make test-integration` | Built programs against a disposable PostgreSQL                    |
| `make build test-e2e`   | Browser tests against the production build                        |
| `make ci`               | Everything, plus formatting, lint, types and vulnerability checks |

Integration and browser tests create their own PostgreSQL container and remove it afterwards. They never use the development database. Browser tests use ports 13000, 13001, 18080 and 18081.

## Troubleshooting

**`cannot connect` or `password authentication failed` after recreating `.env`:** the database volume still has the old password. Restore the old `.env`. If you don't need the local data, delete the Compose volume `dbshift_metadata` and run `make bootstrap` again.

**Port already in use:** change the port in `.env`, then run `make db-up` and `make dev` again.

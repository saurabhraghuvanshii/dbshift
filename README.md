# DBShift

Self-hosted database migration, gateway and reliability laboratory.

**Status:** early development. You can sign in, manage who has access, register PostgreSQL servers, plan a migration, check whether it can work, practise it with a dry run, and replicate a whole server or single databases to a new server, also across major versions. It watches WAL, replication slots and lag on every registered server. Its gateway gives each database a stable port, with an optional connection pool. It shows which applications use each server. DBShift cannot cut over yet.

## Run it locally

You need Go 1.26 (it downloads the exact patch release itself), Node.js 24 or newer, pnpm 12, OpenSSL and Docker with Compose. Logical migrations also need `pg_dump`, `pg_restore` and `psql`; for the lab, version 18.

```sh
make bootstrap   # completes .env, installs dependencies, starts and migrates the database
make dev         # runs all three services; Ctrl+C stops them
```

Open <http://127.0.0.1:3000> and sign in as `admin@lab.invalid`. The password is `DBSHIFT_LAB_USER_PASSWORD` in `.env`. The gateway shows **Attention** until you add an endpoint. That is expected.

To have something to connect to, run `make lab-up`. It starts two disposable PostgreSQL servers and prints how to reach them. `make lab-fixtures` adds two example databases to the source: one that can be migrated and one that cannot. `make lab-workload` writes to the source for 30 seconds, and `make lab-check` then looks for lost writes on the target.

`make db-down` stops the containers and keeps their data. Run `make help` to see every command. After pulling changes, run `make bootstrap` again; it keeps your settings.

## Learn more

- [Development guide](docs/development.md): layout, settings, tests and troubleshooting
- [Access and security](docs/security.md): roles, tokens, allowed destinations and the API
- [Compatibility checks](docs/compatibility.md): what is checked, and what is not
- [Migration runs](docs/runs.md): dry runs, physical and logical runs, approvals, interruptions and live events
- [WAL, lag and alerts](docs/monitoring.md): what is measured, what the alerts mean, and forgotten slots
- [Gateway](docs/gateway.md): endpoints, epochs, and what to know before applications use it
- [Connection pools](docs/pooling.md): PgBouncer in front of the gateway, its modes and limits
- [Dependencies](docs/dependencies.md): which applications use a server, and what DBShift cannot see
- [The target agent](docs/agent.md): what replaces the target's data, and how to install it
- [Architecture decisions](docs/adr)

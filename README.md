# DBShift

Self-hosted database migration, gateway and reliability laboratory.

**Status:** early development. You can sign in, manage who has access, register PostgreSQL servers, plan a migration, check whether it can work, and practise it with a dry run. DBShift cannot migrate a database or route traffic yet.

## Run it locally

You need Go 1.26 (it downloads the exact patch release itself), Node.js 24 or newer, pnpm 12, OpenSSL and Docker with Compose.

```sh
make bootstrap   # completes .env, installs dependencies, starts and migrates the database
make dev         # runs all three services; Ctrl+C stops them
```

Open <http://127.0.0.1:3000> and sign in as `admin@lab.invalid`. The password is `DBSHIFT_LAB_USER_PASSWORD` in `.env`. The gateway shows **Attention** because it has no routes yet. That is expected.

To have something to connect to, run `make lab-up`. It starts two disposable PostgreSQL servers and prints how to reach them. `make lab-fixtures` adds two example databases to the source: one that can be migrated and one that cannot.

`make db-down` stops the containers and keeps their data. Run `make help` to see every command. After pulling changes, run `make bootstrap` again; it keeps your settings.

## Learn more

- [Development guide](docs/development.md): layout, settings, tests and troubleshooting
- [Access and security](docs/security.md): roles, tokens, allowed destinations and the API
- [Compatibility checks](docs/compatibility.md): what is checked, and what is not
- [Migration runs](docs/runs.md): dry runs, approvals, interruptions and live events
- [Architecture decisions](docs/adr)

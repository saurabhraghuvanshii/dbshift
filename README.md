# DBShift

Self-hosted database migration, gateway and reliability laboratory.

**Status:** early development. The foundation is in place: a control plane, a gateway process and a console that report their own health. DBShift cannot migrate a database or route traffic yet.

## Run it locally

You need Go 1.26 (it downloads the exact patch release itself), Node.js 24 or newer, pnpm 12, OpenSSL and Docker with Compose.

```sh
make bootstrap   # creates .env, installs dependencies, starts and migrates the database
make dev         # runs all three services; Ctrl+C stops them
```

Then open <http://127.0.0.1:3000>. The gateway shows **Attention** because it has no routes yet. That is expected.

`make db-down` stops the metadata database and keeps its data. Run `make help` to see every command.

There is no sign-in yet, so the services refuse to listen on anything but loopback addresses.

## Learn more

- [Development guide](docs/development.md): layout, settings, tests and troubleshooting
- [ADR 0001](docs/adr/0001-foundation.md): why the foundation is built this way

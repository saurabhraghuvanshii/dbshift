# ADR 0001: Foundation

Status: proposed, awaiting owner review of Phase 01. Date: 2026-12-25.

## Decisions

**Go standard library for HTTP, logging and configuration.** The services have two endpoints and a few settings, so a framework would add nothing yet.

**A small built-in migration runner.** About 150 lines give us a lock against concurrent runs, one transaction per file, checksums, and refusal to run an older binary against a newer schema. It is forward-only: undoing a change means writing a new migration. Statements that cannot run in a transaction, such as `CREATE INDEX CONCURRENTLY`, are not supported. Switch to an established tool if we need them.

**Migrations are a separate command.** `serve` never changes the schema. It reports not ready until `migrate` has run.

**The gateway does not link the metadata package.** A test enforces this, because the gateway must keep working when the control plane is down.

**Loopback only.** There is no authentication until Phase 02, so services refuse any other listen address.

**The console checks health on its server.** Browsers never contact the Go services directly, so those services need no CORS rules.

## Dependencies

| Dependency                                         | Why                                                                |
| -------------------------------------------------- | ------------------------------------------------------------------ |
| pgx 5.14.0                                         | PostgreSQL driver named in the architecture                        |
| Next.js 16.5.3, React 19.3.1                       | Console framework named in the architecture                        |
| Tailwind CSS 4.3.5, Geist 1.10.0                   | Styling and fonts named in the UI specification; fonts are bundled |
| TypeScript 6.0.3                                   | Newest line supported by the Next.js lint rules; 7.x is not        |
| ESLint 10.17.0, Prettier 3.10.3, staticcheck 0.8.2 | Linting and formatting                                             |
| Vitest 5.1.2, Playwright 1.66.1                    | Unit and browser tests                                             |
| govulncheck 1.11.0                                 | Known-vulnerability check                                          |
| PostgreSQL 18.7                                    | Metadata database, pinned by image digest                          |

`go.mod` requires Go 1.26.12 because govulncheck reported 15 standard library vulnerabilities reachable from our code in 1.26.4.

ESLint 9 is deprecated, so we use 10. Two plugins inside `eslint-config-next` do not list 10 as supported yet, and pnpm reports this as unmet peers. The rules run correctly.

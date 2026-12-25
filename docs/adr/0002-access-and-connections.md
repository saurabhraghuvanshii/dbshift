# ADR 0002: Access and connections

Status: proposed, awaiting owner review of Phase 02. Date: 2026-12-25.

## Decisions

**Dex is the lab identity provider.** It is one small container, configured from a file, with fixed test people. Keycloak would add a database and a slow start. DBShift uses only standard OIDC, so real installs can use any provider.

**The control plane owns sign-in and sessions.** The console passes `/v1` and `/auth` through to it and holds no credentials. Every permission check is in one place, and scripts and browsers use the same API.

**Roles are not a ladder.** Approvers cannot change connections and operators cannot approve, so one person rarely controls a migration alone. Admins can do both.

**Tokens can only be viewers or operators.** Decision D1 says tokens cannot approve. An admin token could get around that by making someone an approver.

**Connections are saved only after they work.** This keeps mistyped passwords out of the database and means every connection has discovery results. The cost is that a server must be running when it is registered.

**The destination allowlist is a server setting, not a console setting.** Taking over an admin account does not open up the network.

**Discovery errors are fixed messages.** Text from a database server is untrusted and may repeat sensitive values.

**Passwords are sealed with AES-256-GCM from the Go standard library.** Each is bound to its own record, so copying one to another row does not work.

## Dependencies

| Dependency                      | Why                                                                |
| ------------------------------- | ------------------------------------------------------------------ |
| go-oidc 3.22.0, x/oauth2 0.38.0 | Token verification and the code flow; too risky to write ourselves |
| x/time 0.16.0                   | Rate limiting                                                      |
| x/crypto 0.62.0                 | bcrypt for lab passwords; not in the control plane                 |
| go-jose 4.1.9                   | Signs fake tokens in tests; go-oidc already uses it                |
| Dex 2.46.1                      | Lab identity provider, pinned by image digest                      |

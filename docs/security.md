# Access and security

## Roles

People sign in through your OpenID Connect provider. DBShift decides what they may do. Someone without a role can sign in but sees nothing.

|                                           | Viewer | Operator | Approver | Admin |
| ----------------------------------------- | ------ | -------- | -------- | ----- |
| See connections                           | ✓      | ✓        | ✓        | ✓     |
| See measurements and alerts               | ✓      | ✓        | ✓        | ✓     |
| Add, change, check and delete connections |        | ✓        |          | ✓     |
| See migration plans and reports           | ✓      | ✓        | ✓        | ✓     |
| See gateway endpoints                     | ✓      | ✓        | ✓        | ✓     |
| Add, close, open and remove endpoints     |        | ✓        |          | ✓     |
| Create, check and delete migration plans  |        | ✓        |          | ✓     |
| Start, abort and resume runs              |        | ✓        |          | ✓     |
| Approve runs                              |        |          | ✓        | ✓     |
| Read and export the audit log             |        |          | ✓        | ✓     |
| Manage roles and API tokens               |        |          |          | ✓     |

Role changes apply to the next request. The last admin cannot be removed. Sessions end after 8 hours or at sign-out.

**First admin:** set `DBSHIFT_FIRST_ADMIN_SUBJECT` to that person's OIDC subject. To find it, have them sign in once: the "no access" page shows it. The setting is ignored while any admin exists.

### Use Google

1. In Google Cloud Console, create an OAuth client of type **Web application**. Add the redirect URI `http://127.0.0.1:3000/auth/callback`, or your `DBSHIFT_PUBLIC_URL` followed by `/auth/callback`.
2. Set these in `.env`, then restart `make dev`:

   ```sh
   DBSHIFT_OIDC_ISSUER=https://accounts.google.com
   DBSHIFT_OIDC_CLIENT_ID=<client ID>
   DBSHIFT_OIDC_CLIENT_SECRET=<client secret>
   ```

If the lab admin already exists, sign in as them before restarting and keep that window open. Sign in with Google in a private window, then use the first window to make that person an admin. Afterwards, remove the lab admin's role.

Anyone your Google consent screen allows can sign in, but they see nothing until an admin gives them a role. For a company, set the consent screen to **Internal**.

## API tokens

Admins create tokens in Settings. A token is a viewer or an operator, lasts at most 90 days, and is shown once. Tokens cannot be admins or approvers, so a script can never approve a migration or create someone who can.

```sh
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:3000/v1/connections
```

Commands on runs also need an `Idempotency-Key` header. See [Migration runs](runs.md).

## Where DBShift may connect

`DBSHIFT_ALLOWED_DESTINATIONS` lists networks and ports, such as `10.20.0.0/16:5432,10.30.0.5/32:5432-5440`. Only someone who can change the server's environment can change it; admins in the console cannot.

DBShift checks the address it is about to connect to, after DNS. Link-local addresses, which include cloud metadata services, are always refused. So is the server that holds DBShift's own data.

## Database passwords and TLS

- A connection is saved only after the server accepts it.
- Passwords are encrypted with `DBSHIFT_SECRET_KEY` and never returned by the API. Changing a connection requires the password again, so nobody can redirect a saved password to another server.
- Back up `DBSHIFT_SECRET_KEY` separately from the database. Without it, saved passwords are lost.
- TLS always verifies the certificate and host name. Unencrypted connections are possible only to the machine DBShift runs on.
- Give DBShift a role with `LOGIN` and `REPLICATION`, not a superuser. [Compatibility checks](compatibility.md) lists what else it needs.

## Continuous measurements

DBShift signs in to every registered server about every 15 seconds and reads its WAL state in a read-only transaction. If you change a role's password on the server, also change it in DBShift, or delete the connection: it keeps trying, down to every 2 minutes. To stop the measurements of a server, delete its connection.

## The gateway

- PostgreSQL sees the gateway's address instead of the application's. Review `pg_hba.conf` before you put a server behind it, above all rules that trust local connections. See [Gateway](gateway.md#what-you-must-know-first).
- TLS stays between application and PostgreSQL. Without pools, the gateway holds no certificates or database passwords and cannot read traffic.
- Whoever has `DBSHIFT_GATEWAY_TOKEN` can change routes, but only to addresses on the gateway's own allowlist.
- A [pool](pooling.md) decrypts what goes through it, on the gateway's machine. The gateway's state directory then holds the password of a role that can read the password hashes of ordinary roles. Protect that machine like a database server.
- Superusers and replication roles cannot use a pool.
- DBShift stores addresses, role names and application names of the [clients of each server](dependencies.md) for up to 90 days. Everyone with a role in DBShift can see them.
- The gateway does not limit who may connect. PostgreSQL does. Restrict its ports with a firewall.

## The target agent

The [agent](agent.md) can replace a server's data, so it accepts only clients with a certificate from its own CA. Whoever holds the control plane's client key can command every agent.

A command must name the run, the system identifiers of both servers and the version. Commands from a worker that was replaced are refused.

The source's password reaches the agent over that connection. It is stored in a file only the agent's user can read, because the standby needs it to reconnect, and deleted when the run is aborted.

A physical copy brings the source's roles and passwords with it. While a live run is in place, the target accepts the source's logins, not its own.

## Logical replication

- The target stores the source role's password in its subscription. Only superusers of the target can read it there. An abort removes it.
- If the target logs every statement (`log_statement = all`), its log holds that password. The checks warn about this.
- `pg_dump` and `psql` connect only to addresses on the allowlist. They get the password through their environment, which only the same user and root can read.
- A source could hide `psql` commands in its schema. Fixed releases of `pg_restore` prevent that, so DBShift refuses older ones: it needs at least 15.14, 16.10, 17.6 or 18.0.
- Errors from these programs go to the control plane log. `psql` is told not to quote the statements.

## Audit log

DBShift records sign-ins, changes and refusals. Changes are saved together with their audit record, or not at all. The database rejects edits and deletions, but someone who controls the metadata database can still remove that protection. Export the log regularly if you need stronger evidence.

## Running beyond one machine

The services accept only loopback connections because they speak plain HTTP. Put a TLS proxy on the same machine in front of the console, and set `DBSHIFT_PUBLIC_URL` to its `https` address. This setup has not been tested yet.

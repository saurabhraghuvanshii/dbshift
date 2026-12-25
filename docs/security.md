# Access and security

## Roles

People sign in through your OpenID Connect provider. DBShift decides what they may do. Someone without a role can sign in but sees nothing.

|                                           | Viewer | Operator | Approver | Admin |
| ----------------------------------------- | ------ | -------- | -------- | ----- |
| See connections                           | ✓      | ✓        | ✓        | ✓     |
| Add, change, check and delete connections |        | ✓        |          | ✓     |
| Read and export the audit log             |        |          | ✓        | ✓     |
| Manage roles and API tokens               |        |          |          | ✓     |

Role changes apply to the next request. The last admin cannot be removed. Sessions end after 8 hours or at sign-out.

**First admin:** set `DBSHIFT_FIRST_ADMIN_SUBJECT` to that person's OIDC subject. To find it, have them sign in once: the "no access" page shows it. The setting is ignored while any admin exists.

## API tokens

Admins create tokens in Settings. A token is a viewer or an operator, lasts at most 90 days, and is shown once. Tokens cannot be admins or approvers, so a script can never approve a migration or create someone who can.

```sh
curl -H "Authorization: Bearer $TOKEN" http://127.0.0.1:3000/v1/connections
```

## Where DBShift may connect

`DBSHIFT_ALLOWED_DESTINATIONS` lists networks and ports, such as `10.20.0.0/16:5432,10.30.0.5/32:5432-5440`. Only someone who can change the server's environment can change it; admins in the console cannot.

DBShift checks the address it is about to connect to, after DNS. Link-local addresses, which include cloud metadata services, are always refused. So is the server that holds DBShift's own data.

## Database passwords and TLS

- A connection is saved only after the server accepts it.
- Passwords are encrypted with `DBSHIFT_SECRET_KEY` and never returned by the API. Changing a connection requires the password again, so nobody can redirect a saved password to another server.
- Back up `DBSHIFT_SECRET_KEY` separately from the database. Without it, saved passwords are lost.
- TLS always verifies the certificate and host name. Unencrypted connections are possible only to the machine DBShift runs on.
- Give DBShift a role with `LOGIN` and `REPLICATION`, not a superuser.

## Audit log

DBShift records sign-ins, changes and refusals. Changes are saved together with their audit record, or not at all. The database rejects edits and deletions, but someone who controls the metadata database can still remove that protection. Export the log regularly if you need stronger evidence.

## Running beyond one machine

The services accept only loopback connections because they speak plain HTTP. Put a TLS proxy on the same machine in front of the console, and set `DBSHIFT_PUBLIC_URL` to its `https` address. This setup has not been tested yet.

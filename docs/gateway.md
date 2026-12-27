# Gateway

Applications connect to an **endpoint**, a port of the gateway that stays the same when the server behind it changes. Each database gets its own port.

An endpoint leads to a **source** for now. Leading it to a migration's target is what a cutover will do, after writes to the source are stopped. Until then DBShift offers no way to do that, not even by editing the connection.

## Put an application behind it

1. In **Gateway**, choose **Add endpoint**. Pick the source, its database and a port.
2. Change the application's host and port, and nothing else:

   ```sh
   psql "host=127.0.0.1 port=6432 user=app dbname=shop sslmode=verify-full sslrootcert=ca.crt"
   ```

3. Applications that still connect to the server directly are not under the gateway's control. Find them before you plan a cutover: a cutover cannot move them.

## What you must know first

- **PostgreSQL sees the gateway's address, not the application's.** Rules in `pg_hba.conf` that depend on addresses now apply to the gateway, and so does `client_addr` in logs and `pg_stat_activity`. If the gateway runs on the database machine and `pg_hba.conf` trusts local connections, everyone who reaches the gateway gets in without a password. Remove such rules first.
- **Certificates need the gateway's name.** TLS passes through unopened, so applications see the server's own certificate. With `sslmode=verify-full`, it must include `DBSHIFT_GATEWAY_HOST`. The [compatibility checks](compatibility.md) of a plan look for it on both servers.
- **The gateway does not see database names, users or queries.** The database of an endpoint is a note for people. Someone with a login can open any database on that server through it. PostgreSQL's own permissions still apply.
- **Each application connection is one server connection**, unless the endpoint has a [pool](pooling.md).

## Writers and readers

An endpoint for a primary is a **writer**, and one for a standby is a **reader**. To add a reader, register the standby as a source connection of its own.

**A reader can be behind.** An application may write through the writer and not find it through the reader. DBShift does not send anything to a reader by itself, and does not look at queries to guess. So the application decides for each connection:

- **Must see what was just written:** use the writer.
- **Can live with older data,** such as reports: use the reader.
- **Must see one certain write on the reader:** ask the writer for its position after the commit, then wait until the reader has reached it:

  ```sql
  SELECT pg_current_wal_insert_lsn();                       -- on the writer
  SELECT pg_last_wal_replay_lsn() >= '0/3000148'::pg_lsn;   -- on the reader, until true
  ```

If a standby is promoted, it could accept writes that the writer never sees. DBShift closes its reader as soon as it measures that, usually within 20 seconds, and only while the control plane runs.

## Close, open and remove

|        | New connections | Open connections                 | Port     |
| ------ | --------------- | -------------------------------- | -------- |
| Close  | turned away     | may finish for a time you choose | kept     |
| Open   | accepted        | go on                            | kept     |
| Remove | impossible      | end at once                      | given up |

The gateway cannot see transactions, so with a time to finish it waits until applications **disconnect**. Many keep their connection open and are cut off at the end. A [pool](pooling.md) does better: it lets each transaction finish and makes applications wait for the endpoint to open. To end a drain early, close the endpoint again with less time through the API.

Ending a connection rolls back its open transaction. If it breaks during a commit, the application cannot know whether the commit happened and has to look. DBShift never repeats a query or a transaction.

## Limits and failures

- **Connection limit:** for each endpoint, besides the 5,000 for the whole gateway. A lower limit does not end open connections.
- **A server that does not answer:** after five failures in a row, connections are turned away at once instead of after a timeout. The gateway tries once a second and lets them in when the server answers.

## Epochs

Every change gives the route a higher number, its **epoch**. The gateway refuses a route with a lower one, whoever sends it and however late. A change also names the epoch you saw, so two people cannot overwrite each other.

**Confirmed** means that the gateway has stored the route and that no connection of an earlier one is left on its side. While connections finish, a closed route is not confirmed yet.

## When something is down

| What is down                       | Effect                                                                                                    |
| ---------------------------------- | --------------------------------------------------------------------------------------------------------- |
| Control plane or metadata database | Nothing changes for applications. Routes cannot be changed. The gateway may even restart                  |
| Gateway                            | All its connections break and new ones fail. After a restart it continues with the routes in its own file |
| Server behind an endpoint          | Connections fail. The gateway checks every 10 seconds, and is not ready until the server answers          |

Changes made while the gateway is away are sent once it is back. Run one gateway: a second one would need its own state and is not supported yet.

### "Does not follow its route"

The gateway has a route that the metadata database does not know. This happens after restoring that database from a backup. DBShift changes nothing, because the gateway's route may be the right one. Compare both on the endpoint's page and in `routes.json`. If DBShift's is right, stop the gateway, move `routes.json` away and start the gateway. It gets all its routes again within seconds, and its endpoints are down until then.

### The gateway does not start

If `routes.json` is damaged, the gateway stops with `read routes` in its log instead of guessing. Move the file away, and DBShift sends the routes again.

## Settings

| Variable                       | Read by                | Meaning                                                                                                      |
| ------------------------------ | ---------------------- | ------------------------------------------------------------------------------------------------------------ |
| `DBSHIFT_GATEWAY_TOKEN`        | gateway, control plane | Shared secret of at least 32 characters. Whoever has it can change routes                                    |
| `DBSHIFT_GATEWAY_PORTS`        | gateway, control plane | Ports for endpoints, such as `6432-6441`                                                                     |
| `DBSHIFT_GATEWAY_HOST`         | gateway, control plane | Name applications use. Certificates are checked for it                                                       |
| `DBSHIFT_GATEWAY_STATE_DIR`    | gateway                | Directory for `routes.json` and pools, an absolute path. Must survive restarts. Holds the passwords of pools |
| `DBSHIFT_GATEWAY_LISTEN_HOST`  | gateway                | IP address endpoints listen on, default `127.0.0.1`                                                          |
| `DBSHIFT_ALLOWED_DESTINATIONS` | gateway, control plane | Where routes may lead. The gateway checks this itself                                                        |
| `DBSHIFT_GATEWAY_ADMIN_ADDR`   | gateway                | Address for commands and health, on this machine only                                                        |
| `DBSHIFT_GATEWAY_ADMIN_URL`    | control plane, console | Where that is. If the control plane has none, there are no endpoints                                         |

If applications or the server are on other machines, the gateway turns away connections without TLS. Requests to cancel a query are the exception: older clients cannot encrypt them.

[Pools](pooling.md#settings-of-the-gateway) have more settings.

A gateway carries at most 5,000 connections. It needs two open files for each, so raise its limit (`ulimit -n`) if you expect many.

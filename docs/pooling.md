# Connection pools

A pool lets many application connections share few server connections. DBShift runs [PgBouncer](https://www.pgbouncer.org) for it, in front of the gateway:

```
application → pool port → PgBouncer → endpoint port → gateway → PostgreSQL
```

Pools are off until you turn one on for an endpoint. The endpoint's own port keeps working next to it, so each application chooses by port.

## What changes for an application

|                                                                       | Endpoint port            | Pool, session mode        | Pool, transaction mode            |
| --------------------------------------------------------------------- | ------------------------ | ------------------------- | --------------------------------- |
| Encryption                                                            | up to PostgreSQL         | up to PgBouncer, then new | up to PgBouncer, then new         |
| Server connections                                                    | one for each application | one while it is connected | one while a transaction is open   |
| While the endpoint closes                                             | cut off in the end       | cut off in the end        | waits, once its transaction ended |
| Superusers, replication                                               | ✓                        |                           |                                   |
| Prepared statements                                                   | ✓                        | ✓                         | ✓ from drivers, not SQL `PREPARE` |
| COPY, cancelling a query                                              | ✓                        | ✓                         | ✓                                 |
| `LISTEN`                                                              | ✓                        | ✓                         |                                   |
| `SET`, advisory locks and temporary tables that outlast a transaction | ✓                        | ✓                         |                                   |

**Transaction mode** saves the most and hides maintenance best. Applications that need a feature it lacks do not always get an error: a `SET` can simply reach someone else's session. Check before you switch, and use the endpoint's port or session mode if you are unsure.

**The pool decrypts traffic.** Whoever controls the gateway's machine can read what goes through it. If that is not acceptable, use the pool of your application's driver.

## Turn one on

1. In the endpoint's database, on the source, create the role that looks up passwords. Run as a superuser:

   ```sh
   psql "host=… dbname=shop user=postgres" -f deploy/pgbouncer/setup.sql
   ```

   Then give it a password with `\password dbshift_pool` in `psql`. The role can only call one function, which returns the password hash of one role. It never returns those of superusers. The other roles need SCRAM passwords, not MD5.

2. Open the endpoint, choose **Limits and pool**, tick **Offer a pool** and fill in the form. DBShift signs in as that role first, and saves nothing that cannot work.
3. Change the port of the application to the pool's port. With `sslmode=verify-full`, it now checks the pool's certificate instead of the server's.

New limits and modes apply without cutting anyone off. Turning the pool off, or changing its port, cuts its applications off.

**Migrations:** a physical copy has the role and its function. For a logical one, run the setup on the target too, and make sure that the roles have the same password hashes there.

## Sizes

- **Server connections** count for each database role that uses the pool. All roles together get one more, for looking up passwords, so with several roles they compete for these. Start low: more connections than the server has CPU cores rarely make it faster.
- **Applications** is how many can connect to the pool.
- **Longest wait** is how long an application waits for a server connection, before it gets an error. It also counts while the endpoint is closed, so set it longer than your maintenance takes.

## Settings of the gateway

| Variable                                          | Meaning                                                                                         |
| ------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| `DBSHIFT_PGBOUNCER`                               | Absolute path of PgBouncer. Without it there are no pools                                       |
| `DBSHIFT_POOL_CERT_FILE`, `DBSHIFT_POOL_KEY_FILE` | Certificate that pools show. Needed unless the gateway serves this machine only                 |
| `DBSHIFT_GATEWAY_HOST`                            | The gateway's name. Pools connect to it by this name and verify the server's certificate for it |

PgBouncer must be **1.26.2 or newer**. Older versions have known security problems, and the gateway refuses them. It must not run as root.

`make bootstrap` builds a fixed version into `.local/pgbouncer` for the lab. That file contains OpenSSL, so it does not get your system's security updates. For anything but the lab, install PgBouncer from a source that does.

## When something is wrong

- **"The pool does not work":** the gateway's log has lines with `"msg":"pgbouncer"`. If PgBouncer stops, the gateway starts it again within a second or two. Its applications have to reconnect.
- **Applications get `query_wait_timeout`:** all server connections were busy, or the endpoint was closed, for longer than the longest wait.
- **`no such user`:** the role does not exist, is a superuser or a replication role, or its password has expired.
- **After a schema change, `cached plan must not change result type`:** close and open the endpoint. That gives the pool new server connections.

# Dependencies

Before a server moves, you need to know who uses it. DBShift looks at every registered server about every 15 seconds, adds what the gateway knows, and compares it with what people declared. You find it under **Dependencies**, and in short on each migration plan.

## What it shows

A client is a combination of application name, role, database, address and path. The path matters most, because it decides what happens at a cutover:

| Path               | Meaning                                                                              |
| ------------------ | ------------------------------------------------------------------------------------ |
| An endpoint        | Goes through the gateway, and can follow it to another server                        |
| An endpoint's pool | Goes through the endpoint's [pool](pooling.md), and can follow as well               |
| Direct             | Does not use this gateway. Stays on the old server until someone changes its address |
| Unclear            | DBShift cannot tell, so check it yourself                                            |

- **Connected:** in the latest sample.
- **Seen:** within the last seven days.
- **Stale:** not for seven days. After 90 days without a sign, DBShift forgets it.

For applications behind the gateway, DBShift shows their own address, not the gateway's. If only the gateway saw a connection, the role and database are not visible, because the gateway does not look into connections.

## Declare applications

A yearly job may not run while DBShift is watching. **Declare an application** with its owner, and say how to recognize it: by role, application name, address or network. Everything you fill in has to fit. DBShift then shows when it was last seen. A client that fits nothing is **undeclared**.

Declaring changes nothing on the server and blocks nothing. It needs the operator or admin role, and is audited.

## What it cannot see

The page of each server lists the limits that apply to it. In general:

- **Short sessions.** Those that end before a sample are missed on the server. PostgreSQL counts them, so DBShift can say about how many. The gateway notes every connection, also short ones, but a pool's applications only every 5 seconds.
- **Missing rights.** Without `pg_monitor`, the connection's role cannot see where others come from. All of them are then unclear.
- **Changed addresses.** If something like Docker's published ports or NAT is between the gateway and the server, a session cannot be matched to one of the gateway's. While the gateway is in use, sessions from its address are then unclear. This is the case in the lab.
- **Other proxies.** "Direct" means only that it did not go through this gateway. An address can be another pooler or a load balancer with many applications behind it.
- **Before DBShift began.** Nothing is known from earlier, or from times when DBShift did not run.
- **What the database itself calls,** such as foreign servers. The [compatibility checks](compatibility.md) look at the server's contents.
- **Names prove nothing.** Applications choose their own application name.

DBShift leaves out its own sessions. It recognizes them by their role and an application name of `dbshift`, or one that starts with `dbshift_`.

At most 1,000 kinds of clients are kept for each server. The page says if there were more, which happens when an application puts something like a process ID into its name.

If a connection is edited to lead to another address, its history starts again.

## API

`GET /v1/dependencies`, for one server with `?connection_id=`. `POST /v1/dependencies` declares, and `DELETE /v1/dependencies/{id}` removes. Both need a `reason`.

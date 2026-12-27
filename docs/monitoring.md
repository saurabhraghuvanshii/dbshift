# WAL, lag and alerts

DBShift measures every registered server about every 15 seconds, whether or not a migration uses it. It only reads. **Replication** in the console shows alerts, live migrations and all servers. Open a server for its slots, readers, archiving and history.

## Kept WAL and lag are different

|                   | WAL kept for slots                           | Lag                                                   |
| ----------------- | -------------------------------------------- | ----------------------------------------------------- |
| What it is        | Disk space used on the server                | WAL a standby or subscription has not applied         |
| Grows when        | The reader does not confirm, or is away      | The reader is connected but too slow                  |
| What can go wrong | The disk fills up, or the slot loses its WAL | The target is out of date, and a cutover takes longer |

Either can be large while the other is zero. A slot that nobody reads keeps ever more WAL, but has no lag, because there is no reader. A standby whose replay is paused falls behind, but the source keeps nothing, because the standby has already stored the WAL.

For each reader you see four distances. The first large one tells where WAL waits:

1. **Sent:** on the server, before the network
2. **Written:** on the network, or in the reader's operating system
3. **Flushed:** on the reader's disk
4. **Applied:** in replay. Until then, the change is not visible there

## Alerts

| Alert           | Severity            | When                                                                                |
| --------------- | ------------------- | ----------------------------------------------------------------------------------- |
| `slot_inactive` | warning             | Nobody has read a slot for a minute. Slots synced from a primary do not count       |
| `slot_at_risk`  | warning or critical | Less than a fifth of `max_slot_wal_keep_size` is left, or the limit is passed       |
| `slot_lost`     | critical            | The slot has lost WAL. Its reader has to start again                                |
| `wal_size`      | warning or critical | WAL on disk reaches half of the limit, or the limit                                 |
| `replay_lag`    | warning             | A reader is further behind than the limit                                           |
| `archive`       | warning or critical | 32 files wait; or the latest attempt failed; or nothing is set to archive with      |
| `disk`          | warning or critical | Less than 10% or 5% of the disk is free. Only for targets with an [agent](agent.md) |
| `unreachable`   | critical            | The server could not be measured for a minute. Other alerts then stay as they were  |

An alert resolves by itself once a measurement shows that the problem is over. **DBShift does not send messages yet.** It shows alerts in the console and writes a line to the control plane log whenever one is opened, resolved or changes severity. Look there for `"msg":"alert opened"`.

### Set the limits

PostgreSQL does not say how large its disk is. Open the server, choose **Change limits**, and enter less than the disk can spare. Until then the limit is 10 GiB of WAL and 256 MiB of lag, which may be too much for your disk.

## When a slot is not in use

DBShift never deletes it, because its reader may come back. The page names the migration that made a slot. For any other slot, ask the owner. If nobody needs it:

```sql
SELECT pg_drop_replication_slot('name_of_the_slot');
```

That cannot be undone: a reader that comes back has to start again. For a migration's slot, abort the migration instead.

## What DBShift can see

- **Privileges:** without `pg_monitor`, the positions of readers, the size of the WAL directory and the number of files waiting are shown as not known, and alerts that need them stay silent. Run `GRANT pg_monitor TO <role>`.
- **Free disk space:** known only for targets with an agent.
- **Unused since:** PostgreSQL 17 and newer say so. For older servers, it is when DBShift first saw the slot unused.
- **Speeds** compare two measurements, so they cover about 15 seconds.
- **A server that fails** is tried less often, down to every 2 minutes.

Measurements are kept for 24 hours and resolved alerts for 30 days.

## API

| Request                           | Returns                                                                  |
| --------------------------------- | ------------------------------------------------------------------------ |
| `GET /v1/alerts`                  | Every open alert                                                         |
| `GET /v1/servers`                 | The latest measurement of every server                                   |
| `GET /v1/servers/{id}?hours=1`    | The same for one server, with its history (`1` or `24` hours) and alerts |
| `PUT /v1/connections/{id}/limits` | Changes the limits: `{"wal_bytes": …, "lag_bytes": …, "reason": "…"}`    |

A server has the ID of its connection. Reading needs permission to see connections, and changing limits needs permission to change them.

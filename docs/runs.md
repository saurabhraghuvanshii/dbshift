# Migration runs

A run carries out a plan. There are two kinds:

- A **dry run** really checks both servers, then goes through every other step and approval without touching a database.
- A **live run** copies the data to the target and keeps it up to date. A physical run replaces the whole target server and needs an [agent](agent.md) there. A logical run creates the chosen databases on the target. **Both stop at `READY`, because cutover is not built yet:** the target follows the source until you abort.

## Steps and approvals

| State              | Work                          | Approval before it |
| ------------------ | ----------------------------- | ------------------ |
| `PREFLIGHT`        | Check both servers again      |                    |
| `BOOTSTRAP`        | Copy the data to the target   | `bootstrap`        |
| `SYNCING`          | Catch up with the source      |                    |
| `READY`            | Confirm the target is ready   |                    |
| `FENCING`          | Stop writes on the source     | `cutover`          |
| `FINAL_VALIDATION` | Compare both sides            |                    |
| `PROMOTING`        | Make the target the writer    |                    |
| `ROUTING`          | Send applications to it       |                    |
| `VERIFYING`        | Confirm that everything works |                    |

A run ends as `COMPLETED`, `FAILED` or `ABORTED`. While it is active, its plan cannot be deleted and its connections cannot be changed.

An approver or admin approves the exact plan shown: both servers, their system identifiers and every database. An approval is used once, expires after an hour, and stops counting if its giver loses the role. Admins may approve runs they started. API tokens cannot approve.

Only one live run can use a target at a time. At `READY`, DBShift keeps checking about every 10 seconds. If replication can no longer be relied on, the run becomes `NEEDS_INTERVENTION`.

## Physical runs

After the `bootstrap` approval, DBShift checks both servers again and creates a replication slot named `dbshift_` plus the run's ID on the source. The agent then copies the source and starts the copy as a standby. The target counts as caught up once it has replayed everything the source had written when the step began, and is at most 16 MiB behind.

The **Replication** panel shows two different things:

- **Not yet visible on the target** is how far the target is behind.
- **WAL kept on the source** is disk space the source uses because of the slot. It grows while the target is away. DBShift [raises an alert](monitoring.md) when it gets too much. Set `max_slot_wal_keep_size` on the source to limit it; if the limit is exceeded, the run has to start again.

DBShift stops comparing positions when the servers do not belong together: a different system identifier, another timeline, or a target that accepts writes.

**Aborting** puts the target's original data back and removes the slot. DBShift never deletes a slot in any other situation. If something cannot be cleaned up, the abort keeps trying. **End without cleaning up** then ends the run after one more attempt. Afterwards, check the source for the slot, because a forgotten one eventually fills its disk:

```sql
SELECT slot_name, active FROM pg_replication_slots WHERE slot_name LIKE 'dbshift%';
SELECT pg_drop_replication_slot('dbshift_...');
```

## Logical runs

### Prepare

- DBShift needs `pg_dump`, `pg_restore` and `psql` where the control plane runs, all from one directory. Their major version must not be older than the source or newer than the target. Use current minor releases: 15.14, 16.10, 17.6, 18.0 or newer.
- If the source's certificate comes from a private CA, put that CA's certificate on the **target server** at `~/.postgresql/root.crt`, in the home directory of the user PostgreSQL runs as. Often that is `/var/lib/postgresql/.postgresql/root.crt`. DBShift cannot check this before the run.
- The target must be able to reach the source. If it needs another address than DBShift does, set the source's replication address.
- The databases must not exist on the target. DBShift creates them.

### What happens

After the `bootstrap` approval, DBShift checks both servers again. For each database it makes a publication and a replication slot on the source, creates the database with its schema on the target, and subscribes it. PostgreSQL then copies the rows. All of these are named `dbshift_` plus the run's ID and a number.

The run is `READY` once every table is copied and the target has confirmed everything the source had written by then. Confirmed means committed and flushed to disk.

Rows, updates, deletes and `TRUNCATE` are replicated. Sequence values are not, so DBShift copies them itself, again and again. Until writes on the source stop, they are slightly behind.

### While it runs

- **Do not change the source's schema.** PostgreSQL does not replicate that. If DBShift sees a change, the run becomes `NEEDS_INTERVENTION` and names the objects. Undo the change and **Resume**, or abort and start again. New partitions count as changes, also those a tool such as `pg_partman` creates. `VACUUM` and `REINDEX` do not. Changed owners and privileges are not noticed, and not copied.
- **Do not write to the new databases.** A row that clashes stops replication. The panel then shows that the target is not applying changes, and PostgreSQL's log on the target says why.
- **Refresh materialized views** on the target yourself. They are created empty.

**Aborting** drops the databases that DBShift created, with everything in them, and removes the slots and publications from the source. It waits until nobody is connected to those databases. If you use **End without cleaning up**, look for leftovers:

```sql
-- On the source. An interrupted copy can also leave slots named pg_<number>_sync_...
SELECT slot_name, active FROM pg_replication_slots;
SELECT pubname FROM pg_publication WHERE pubname LIKE 'dbshift%'; -- in each database
-- On the target. The comment names the run that made a database.
SELECT datname, shobj_description(oid, 'pg_database') FROM pg_database;
```

## When something goes wrong

- **Errors that may pass:** DBShift tries a step up to five times, waiting longer each time.
- **DBShift stops or crashes:** another worker continues after at most about 15 seconds. It first finds out what the interrupted step did, and never simply repeats it.
- **It cannot tell, or cannot continue:** the run becomes `NEEDS_INTERVENTION`. Check both servers, then **Resume**, which asks for approval again. A failed preflight ends as `FAILED`, because it changed nothing.
- **A server restarts while replicating:** the target reconnects by itself and continues where it was.
- **Abort** works until `FENCING`. After that, stopping halfway could leave no server accepting writes.

## API

Send commands to `/v1/migrations/{id}/start`, `/approve`, `/abort` and `/resume`. Each needs a reason and an `Idempotency-Key` header of 8 to 200 characters. If you get no answer, send the same request with the same key: it takes effect only once. Keys are kept for seven days.

```sh
curl -X POST http://127.0.0.1:3000/v1/migrations/$ID/start \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"mode": "dry_run", "reason": "Practise the cutover"}'
```

Use `"mode": "live"` for a live run, and `"force": true` with `/abort` to end one that cannot be cleaned up. `GET /v1/migrations/{id}/replication` measures a live run.

`GET /v1/migrations/{id}/events` streams events as server-sent events. After an interruption, send the last ID you received as `Last-Event-ID` (browsers do this themselves) to get everything since. Events of ended runs are deleted after 30 days. If you missed deleted ones you get a `reset` event: load the migration again.

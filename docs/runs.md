# Migration runs

A run carries out a plan. There are two kinds:

- A **dry run** really checks both servers, then goes through every other step and approval without touching a database.
- A **live run** replaces the target with a copy of the source and keeps it up to date. It is possible for physical plans whose target has an [agent](agent.md). **It stops at `READY`, because cutover is not built yet:** the target follows the source until you abort.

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

## Live runs

After the `bootstrap` approval, DBShift checks both servers again and creates a replication slot named `dbshift_` plus the run's ID on the source. The agent then copies the source and starts the copy as a standby. The target counts as caught up once it has replayed everything the source had written when the step began, and is at most 16 MiB behind.

Only one live run can use a target at a time.

The **Replication** panel shows two different things:

- **Not yet visible on the target** is how far the target is behind.
- **WAL kept on the source** is disk space the source uses because of the slot. It grows while the target is away. Set `max_slot_wal_keep_size` on the source to limit it; if the limit is exceeded, the run has to start again.

DBShift stops comparing positions when the servers do not belong together: a different system identifier, another timeline, or a target that accepts writes.

**Aborting** puts the target's original data back and removes the slot. DBShift never deletes a slot in any other situation. If something cannot be cleaned up, the abort keeps trying. **End without cleaning up** then ends the run after one more attempt. Afterwards, check the source for the slot, because a forgotten one eventually fills its disk:

```sql
SELECT slot_name, active FROM pg_replication_slots WHERE slot_name LIKE 'dbshift%';
SELECT pg_drop_replication_slot('dbshift_...');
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

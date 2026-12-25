# Migration runs

A run carries out a plan. **Only dry runs are possible today.** A dry run really checks both servers, then goes through every other step and approval without touching a database. The API refuses live runs.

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

## When something goes wrong

- **Errors that may pass:** DBShift tries a step up to five times, waiting longer each time.
- **DBShift stops or crashes:** another worker continues after at most about 15 seconds. It first finds out what the interrupted step did, and never simply repeats it.
- **It cannot tell, or cannot continue:** the run becomes `NEEDS_INTERVENTION`. Check both servers, then **Resume**, which asks for approval again. A failed preflight ends as `FAILED`, because it changed nothing.
- **Abort** works until `FENCING`. After that, stopping halfway could leave no server accepting writes.

## API

Send commands to `/v1/migrations/{id}/start`, `/approve`, `/abort` and `/resume`. Each needs a reason and an `Idempotency-Key` header of 8 to 200 characters. If you get no answer, send the same request with the same key: it takes effect only once. Keys are kept for seven days.

```sh
curl -X POST http://127.0.0.1:3000/v1/migrations/$ID/start \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -H "Idempotency-Key: $(uuidgen)" \
  -d '{"mode": "dry_run", "reason": "Practise the cutover"}'
```

`GET /v1/migrations/{id}/events` streams events as server-sent events. After an interruption, send the last ID you received as `Last-Event-ID` (browsers do this themselves) to get everything since. Events of ended runs are deleted after 30 days. If you missed deleted ones you get a `reset` event: load the migration again.

# Runbook: change-control audit trail

Scope: catalogue rates, routing dial plan / LCR / trunk configuration, and SBC
barring rules / trunk limits. The event store is the `change_events` table in the
`catalogue`, `routing` and `sbc` Postgres databases.

This runbook is the operational evidence procedure for the change-control
control in `docs/compliance/popia-control-matrix.md`.

## What the trail guarantees

- One event per committed mutation, written in the same transaction.
- No event for a failed mutation and no mutation for a failed event insert.
- Actor attribution: identity user for HTTP admin calls, `system`/`grpc` for
  internal service calls.
- Append-only: no update, delete, or truncate route exists in either service.

## Pre-change expectation

Operators should raise a change record (ticket, CAB or equivalent) before a
production configuration change and include the intended `entity_type` and
`entity_key`. The audit trail records what happened; it does not itself approve
or block a change. Approval workflow is an operational process outside this
repository.

## Reading events

Admin session required:

```sh
TOKEN=$(curl -s -X POST "$IDENTITY/api/identity/sessions" \
  -H 'Content-Type: application/json' \
  -d '{"email":"admin@example.com","password":"…"}' | jq -r .session_token)

curl -s "$CATALOGUE/api/catalogue/changes?entity_type=rate&limit=50" \
  -H "Authorization: Bearer $TOKEN" | jq .

curl -s "$ROUTING/api/routing/changes?actor_id=grpc&limit=50" \
  -H "Authorization: Bearer $TOKEN" | jq .

curl -s "$SBC/api/sbc/changes?entity_type=barring_rule&limit=50" \
  -H "Authorization: Bearer $TOKEN" | jq .
```

Direct database read (break-glass, read-only):

```sh
psql "$CATALOGUE_DSN" -c \
  "SELECT occurred_at, actor_type, actor_id, action, entity_type, entity_key, request_id
     FROM change_events ORDER BY occurred_at DESC LIMIT 50;"

psql "$SBC_DSN" -c \
  "SELECT occurred_at, actor_type, actor_id, action, entity_type, entity_key, request_id
     FROM change_events ORDER BY occurred_at DESC LIMIT 50;"
```

## Investigating a disputed change

1. Identify the entity (`prefix`, `prefix|trunk_id`, `trunk_id`, or
   `<match_type>|<prefix>`) and the approximate time window.
2. Query `GET /changes?entity_type=…` for the service and find the event whose
   `before` / `after` brackets the disputed value.
3. Use `actor_id` and `actor_email` to identify the operator. For
   `actor_type=system` the writer was an internal gRPC caller (`actor_id=grpc`),
   not a human.
4. Use `request_id` to find the matching application logs and traces
   (`request_id` is attached to structured logs; the same value is the gRPC
   request id).
5. Compare with the change record. If the change was unauthorized, follow the
   incident process; the trail itself is not modified.

## Evidence export

For an audit request, export the filtered rows as JSON or CSV and keep the
export with the case file:

```sh
curl -s "$CATALOGUE/api/catalogue/changes?entity_type=rate&limit=1000" \
  -H "Authorization: Bearer $TOKEN" > change-events.json
```

Page with `offset` until `count` rows have been retrieved. Record the export
time, the service, the filters, and the `count` value alongside the file.

## Retention and legal hold

`actor_email` is personal contact data. The current retention target is the
configuration target (`until_deleted`); there is no automated prune job yet.
Do not delete or truncate `change_events` rows manually outside a documented
retention or legal-hold decision. See
`docs/compliance/runbooks/retention-legal-hold.md` and the counsel gate in
`docs/compliance/popia-control-matrix.md`.

## Known limits

- The trail covers configuration objects only. Charging balances, payments, and
  CDRs have their own ledgers and are out of scope.
- Read events are not audited; only mutations are.
- gRPC callers are recorded as `system`; there is no per-service identity.
- The console exposes rates, routes and SBC policy pages; other facades use
  `curl` or `psql`.

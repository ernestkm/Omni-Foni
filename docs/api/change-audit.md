# Change-control audit trail

Status: implemented for catalogue rates and CMDB configuration items /
relationships, routing dial plan / LCR / trunks, and SBC barring rules / trunk
limits.

Catalogue, routing and SBC record every configuration mutation as an append-only
row in their own Postgres database's `change_events` table. The event is written
in the **same transaction** as the mutation:

- if the mutation fails, no event is written;
- if the event insert fails, the mutation is rolled back;
- the audit row and the mutable row can never diverge.

The shared implementation is `services/changeaudit` (`Apply`, `List`). Service
adapters live in `services/catalogue/change_audit.go`,
`services/routing/change_audit.go` and `services/sbc/change_audit.go` and pass a
closure that performs the mutation inside the supplied `pgx.Tx`.

## Event shape

| Field | Meaning |
| --- | --- |
| `change_id` | UUID of the event |
| `occurred_at` | `timestamptz` of the committed mutation |
| `request_id` | Request correlation id from the observability HTTP/gRPC middleware; it echoes or honours an inbound `X-Request-Id` and generates one when absent |
| `actor_type` | `user` or `system` |
| `actor_id` | Identity `user_id` for HTTP, literal `grpc` for internal system writers |
| `actor_email` | Identity email for user actors, empty for system actors |
| `source` | `http` or `grpc` |
| `action` | `create`, `update`, or `delete` |
| `entity_type` | `rate`, `configuration_item`, `ci_relationship` (catalogue); `route`, `lcr_route`, `trunk` (routing); `barring_rule`, `trunk_limit` (SBC) |
| `entity_key` | Primary key; composite LCR key is `prefix|trunk_id`, barring key is `<match_type>:<prefix>` |
| `before` | Stored value before the change, `null` on create |
| `after` | Stored value after the change, `null` on delete |

`create` versus `update` is decided by reading the previous row inside the same
transaction (`SELECT ... FOR UPDATE`), not by trusting the caller. Upserts are
therefore classified honestly.

A delete of a missing target returns `404` and writes **no** event. A create or
update always writes one. Repeated identical upserts write one event each; the
trail is a log of changes, not a diff-compressed history.

## Actor attribution

- HTTP mutations (`POST`/`DELETE` on `/rates`, `/routes`, `/lcr`, `/trunks`)
  forward the caller's bearer token to identity `GET /me`. The recorded actor is
  that identity user; the route itself remains admin-only.
- gRPC mutations (`PutRate`, `PutRule`, `PutLcrRoute`, `PutTrunk`) are internal
  service calls with no end-user identity, so they record `actor_type=system`,
  `actor_id=grpc`, `source=grpc`. This is deliberately explicit: the trail never
  invents a human operator for an automated write.
- SBC policy has no gRPC mutation path, so its events always come from the HTTP
  facade and record the admin identity.
- Catalogue CMDB writes (`configuration-items`, `ci-relationships`) follow the
  same HTTP rule. Incidents and problems are operational records and are *not*
  change-audited; their own `incident_events`/`problem_events` logs carry
  history (`docs/api/itil.md`).

## Reading the trail

All three services expose an admin-only `GET /changes` on their existing HTTP
facade (`:50065` catalogue, `:50066` routing, `:50067` SBC; same
`/api/catalogue`, `/api/routing` and `/api/sbc` edge prefixes as the rest of the
facade).

Query parameters:

| Parameter | Meaning |
| --- | --- |
| `entity_type` | Exact entity type (`rate`, `configuration_item`, `ci_relationship`, `route`, `lcr_route`, `trunk`, `barring_rule`, `trunk_limit`) |
| `action` | `create`, `update`, or `delete` |
| `actor_id` | Exact actor id (`user_id` or `grpc`) |
| `offset` | Zero-based offset, default `0` |
| `limit` | Page size, default `100`, maximum `1000` |

Response:

```json
{
  "changes": [
    {
      "change_id": "…",
      "occurred_at": "2026-12-09T11:51:45.584932Z",
      "request_id": "req-rate-http",
      "actor_type": "user",
      "actor_id": "u-admin",
      "actor_email": "ops@example.com",
      "source": "http",
      "action": "update",
      "entity_type": "rate",
      "entity_key": "2782",
      "before": {"prefix": "2782", "rate_per_sec": "0.010000"},
      "after":  {"prefix": "2782", "rate_per_sec": "0.020000"}
    }
  ],
  "count": 1
}
```

Events are ordered newest first. `count` is the total number of matching events
before `offset`/`limit`, so the console can paginate without a second call.
Resellers and plain users receive `403`; a bad `offset` or non-numeric value
receives `400`.

There is no update or delete route for events. Correcting a mistake means
performing another mutation, which produces another event; the original stays
visible. The tables have no foreign keys to the mutable rows, so deleting a rate,
route, LCR candidate, or trunk never erases its history.

## Storage and retention

Each context owns its table (`services/catalogue/migrations/0008_change_audit.sql`,
`services/routing/migrations/0002_change_audit.sql`,
`services/sbc/migrations/0003_change_audit.sql`) with three indexes:
`occurred_at DESC`, `(entity_type, occurred_at DESC)`, and
`(actor_id, occurred_at DESC)`.

The data classification is
`configuration_catalogue_routing`; the retention target is the configuration
retention target (`until_deleted`), with no runtime prune job in this slice.
CMDB rows themselves are classed `itil_service_operations`, but their
before/after copies live in this event table and are covered by this class.
`actor_email` is personal contact data and is covered by the same class. A
retention/deletion job for the audit trail is a later Phase 4 slice; until then
the runbook `docs/compliance/runbooks/change-control.md` documents the manual
position.

## Operational use

See `docs/compliance/runbooks/change-control.md` for the evidence-export and
investigation procedure.

# SBC policy facade

The SBC service (`services/sbc`) enforces boundary policy on every outbound call
before any money moves: source-IP intrusion blocks, destination and caller-id
barring, fraud checks, then per-trunk concurrency. The call path is gRPC
(`CheckCall` / `EndCall` / `ReportAuthFailure`); this document covers the
HTTP administration facade that mutates the same policy.

Policy is **global**, not tenant scoped. Every route therefore requires an
admin identity and is guarded by a `GET /me` check against the identity service.

## Contract

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/healthz` | Liveness probe, no auth |
| `GET` | `/barring-rules` | List barring rules (`limit`, default 500, max 2000) |
| `POST` | `/barring-rules` | Upsert one rule by `(match_type, prefix)` |
| `DELETE` | `/barring-rules?match_type=&prefix=` | Delete one rule |
| `GET` | `/trunk-limits` | List limits with live occupancy (`limit`, default 500, max 2000) |
| `POST` | `/trunk-limits` | Upsert a trunk's concurrent-call cap |
| `DELETE` | `/trunk-limits/{trunk_id}` | Remove a trunk's cap (uncapped) |
| `GET` | `/changes` | Change-control trail for this facade |

The wire contract is [`api/openapi/sbc.json`](../../api/openapi/sbc.json); the
console reaches it through the `/api/sbc` edge prefix (Vite proxy in
development, Caddy rewrite in production).

## Barring rules

A rule is `match_type` (`destination` | `cli`), `prefix` (an optional leading
`+` followed by 1–20 digits) and `action` (`deny` | `allow`).
`(match_type, prefix)` is unique, so `POST` is an honest upsert: posting the same
key again updates `action` rather than creating a duplicate that would make
longest-prefix matching non-deterministic.

The call path evaluates the **longest matching prefix per match type** and its
action wins, so an `allow` on `2782` overrides a `deny` on `27`. When a call
matches no rule of a match type it is not barred by that type.

Deleting a rule never changes historical calls; it only changes future
decisions.

## Trunk limits

`POST /trunk-limits` sets `max_calls` (positive integer) for a `trunk_id`.
`GET` reports `active_calls` alongside the cap. A trunk with no row is uncapped,
which is the pre-existing behaviour; deleting the row restores that state.

The limit is enforced in the same transaction that reserves a slot in
`active_calls`, so a call past the cap is denied with `trunk_limit_exceeded` and
never reserves. `EndCall` (or a denied downstream step) releases the slot.

## Change-control trail

`barring_rules` and `trunk_limits` mutations are recorded in the `sbc`
database's `change_events` table in the same transaction as the mutation. The
actor is the admin identity from `/me`; entity types are `barring_rule` (key
`<match_type>:<prefix>`) and `trunk_limit` (key `trunk_id`). `GET /changes`
supports `entity_type`, `action`, `actor_id`, `offset`, and `limit` and is
documented with the shared trail in [`change-audit.md`](change-audit.md).

## Failure modes

| Situation | Response |
| --- | --- |
| Missing or invalid bearer | `401` |
| Valid session, not `admin` | `403` |
| Bad match type, action, prefix, or body | `400` |
| Delete of a missing rule/limit | `404`, no event |
| Identity unreachable | `502` |
| Database error | `500` |

`SBC_HTTP_ADDR` enables the facade (empty disables it); `SBC_IDENTITY_ADDR`
defaults to `http://identity:50056`.

## Deliberate limits

- No tenant scoping: SBC policy is platform-wide.
- No gRPC mutation RPCs; the call path stays read-only against policy.
- No fraud controls here: fraud has its own service and facade-less seed path.
- Policy changes are not approved by the service; approval is the external
  change-record process described in
  [`../compliance/runbooks/change-control.md`](../compliance/runbooks/change-control.md).

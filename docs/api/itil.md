# ITIL operations: CMDB, incidents, problems

Status: implemented as ITIL-aligned HTTP resources on the catalogue facade
(`:50065`, console prefix `/api/catalogue`). This is an ITIL-shaped model, not a
conformance claim: there is no service asset and configuration management
federation, no incident-to-problem automation, and no SLA clock in this slice.

The OpenAPI contract is `api/openapi/catalogue.json` (paths `/configuration-items`,
`/ci-relationships`, `/incidents`, `/problems`). All routes are admin-only: the
facade validates the bearer against identity `GET /me` and requires role
`admin`. Errors are plain `{"error": "..."}` like the rest of the catalogue
facade, not the TMF envelope.

## Two different kinds of record

| Kind | Tables | Audited by |
| --- | --- | --- |
| Configuration (what exists) | `configuration_items`, `ci_relationships` | the append-only `change_events` trail, in the same transaction |
| Operations (what happened) | `incidents`, `incident_events`, `incident_cis`, `problems`, `problem_events`, `problem_incidents` | the record's own append-only event log |

The split is deliberate. A CI or a relationship is a **configuration mutation**,
so it goes through `services/changeaudit` exactly like rates and trunks:
`entity_type` is `configuration_item` or `ci_relationship`, the actor is the
identity user from `GET /me`, and a failed audit insert rolls the mutation back.
`docs/api/change-audit.md` lists the event shape.

An incident or a problem is an **operational record**, not configuration. Its
state changes are already their own append-only log
(`incident_events`/`problem_events`, one row per transition plus owner changes),
so it is deliberately *not* duplicated into `change_events`. Operators read
history at `GET /incidents/{id}/events` and `GET /problems/{id}/events`.

## CMDB

### Configuration items

`POST /configuration-items` requires `tenant_id`, `name`, and a `ci_type` of
`service|resource|network|application|hardware|other`. `description` defaults to
empty; `attributes` must be a JSON object and defaults to `{}`. A CI may link to
one inventory object, not both: `service_id` must be an existing service of the
same tenant, `resource_id` must be an existing resource. A CI created without
either is a plain model entry (a carrier, a rack, a DNS resolver).

Creating is **not** idempotent on a caller key; `(tenant_id, name)` is unique
instead (`409` on reuse). This keeps the CMDB readable: two CIs with the same
name in one tenant would be indistinguishable to operators.

Lifecycle is `active ↔ maintenance → retired`. `retired` is terminal and
immutable. `PATCH /configuration-items/{id}` accepts only `name`, `description`,
`status`, and `attributes`; any other key is `400`, and an empty body is `400`
(no no-op writes).

`GET /configuration-items` filters on `tenant_id` (UUID), `status`, `ci_type`,
`service_id`, `resource_id`, and pages with `limit` (default 200, maximum 1000).
List order is `name, ci_id`.

### Relationships and impact

`POST /ci-relationships` links two CIs of the same tenant with a
`relationship_type`:

| Type | Meaning | Cycle rule |
| --- | --- | --- |
| `depends_on` | `from` needs `to` to work | must stay acyclic |
| `part_of` | `from` is a component of `to` | must stay acyclic |
| `connected_to` | loose association | symmetric, may loop |

Self-links are `400`. A duplicate edge is `409`. A `depends_on`/`part_of` edge
that would close a directed cycle is `409`; the check runs under a transaction
advisory lock so two opposing edges cannot both pass concurrently.

`GET /configuration-items/{id}/impact` walks **incoming** `depends_on` and
`part_of` edges up to 20 hops: if `to` fails, everything pointing at it is
impacted. The response is the CI plus `depth` (nearest hop) for each impacted
item, ordered by `depth, name, ci_id`, with `count`:

```json
{
  "ci_id": "…",
  "impacted": [
    {"ci_id": "…", "name": "SIP edge", "depth": 1, "…": "full CI fields"},
    {"ci_id": "…", "name": "Voice platform", "depth": 2, "…": "full CI fields"}
  ],
  "count": 2
}
```

The source CI itself is never in `impacted`. `connected_to` edges do not
propagate impact.

`GET /ci-relationships` lists edges (optional `tenant_id`, `limit` default 200);
`DELETE /ci-relationships/{id}` is `204`, and a missing id is `404` with no audit
event.

## Incidents

`POST /incidents` requires `tenant_id`, `title`, `idempotency_key`, and a valid
`severity` (`info|minor|major|critical`, required — there is no default).
Optional: `description`, `owner`, and `cis`.

`cis` is a list of `{ci_id, impact}` where `impact` is `primary` or `affected`
(default `affected`). Every CI must exist and belong to the same tenant;
duplicates are rejected after normalisation. CIs are linked transactionally with
the incident.

Create is idempotent on `(tenant_id, idempotency_key)`:

- identical canonical payload replay → `200` with the stored incident, no new row;
- same key, different payload → `409`;
- concurrent races settle on the unique index, and the loser re-reads and replays.

The incident starts in `new` with `origin = manual` (the column also allows
`alarm`/`monitoring` for future collectors; this facade always writes `manual`).

### Lifecycle

```
new → acknowledged → in_progress → resolved → closed
new → in_progress
resolved → in_progress   (reopen)
```

`closed` is terminal (`409`). Any other transition is `409` with
`invalid incident lifecycle transition`.

Timestamps are set once: `acknowledged_at` on the first move to
`acknowledged`/`in_progress`, `resolved_at` on `resolved` (cleared on reopen),
`closed_at` on `closed`.

`PATCH /incidents/{id}` accepts only `state`, `owner`, `title`, `description`,
`severity`, `cis`; an empty body is `400`. Supplying `cis` replaces the whole
link set. Every state change and every owner-only change appends exactly one
`incident_events` row (`from_state`, `to_state`, `reason` = `owner updated` for an
owner-only edit). A patch that changes nothing writes no event.

`GET /incidents` filters on `tenant_id`, `state`, `severity`, `owner`, `ci_id`
(incidents linked to that CI), and `limit` (default 200, maximum 1000); list
order is newest first (`created_at DESC, incident_id`). The response embeds the
linked CIs as `cis: [{ci_id, name, ci_type, impact}]`.

`GET /incidents/{id}/events` returns transitions in ascending id order; a missing
incident is `404`, an unknown id shape is `400`.

## Problems

`POST /problems` requires the same `tenant_id`, `title`, `severity`,
`idempotency_key`; optional `description`, `owner`, `root_cause`, `workaround`
and `incident_ids`. Each incident must exist and belong to the tenant;
duplicates are rejected.

Problem lifecycle:

```
new → investigating → known_error → resolved → closed
known_error → investigating
resolved → investigating   (reopen)
```

`closed` is terminal. `resolved_at`/`closed_at` follow the same set-once rules as
incidents.

`PATCH /problems/{id}` accepts only `state`, `owner`, `root_cause`,
`workaround`. `incident_ids` is create-only in this slice: the incident links are
immutable after creation, so a problem's evidence base cannot be silently
rewritten. Every state change and owner-only change appends one
`problem_events` row.

`GET /problems` filters on `tenant_id`, `state`, `severity`, `owner`, `incident_id`
(problems linked to that incident), and `limit`; newest first. The response embeds `incidents: [{incident_id, title, state,
severity}]`.

`GET /problems/{id}/events` behaves like the incident event list.

## Scoping and errors

The facade is admin-only, so scoping is by explicit `tenant_id` filters rather
than by role: a reseller or plain user gets `403` on every route. There is no
cross-tenant read path; CI links, incident CI links, and problem incident links
all validate tenant ownership before writing.

Status codes used: `400` invalid shape/values, `401` missing or bad bearer,
`403` not admin, `404` missing row, `409` duplicate / lifecycle conflict /
idempotency conflict, `500` storage failure, `502` identity unreachable.

## Storage and compliance

Migration: `services/catalogue/migrations/0009_incident_cmdb.sql`. Eight tables:
`configuration_items`, `ci_relationships`, `incidents`, `incident_events`,
`incident_cis`, `problems`, `problem_events`, `problem_incidents`. All are
declared in `docs/compliance/data-classification.json` under the
`itil_service_operations` class, with `owner` treated as an identifier and free
text (`title`, `description`, `root_cause`, `workaround`) as content.

Configuration writes also land in `catalogue.change_events` (class
`configuration_catalogue_routing`). There is no runtime prune job for either log;
the documented retention target is `until_deleted`, and deletion is the Phase 4
POPIA pruning slice.

## Not in this slice

No TMF621/TMF688 mapping for these records, no alarm-to-incident automation, no
problem-to-incident promotion, no SLA timers or escalation, no CMDB federation
or discovery collectors, no bulk import, and no completed-record deletion.

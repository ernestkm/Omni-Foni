# TMF-aligned party and customer API

`services/identity` exposes TMF-aligned **TMF632 Party** (Individual and
Organization) and **TMF629 Customer** resources alongside the legacy SID and
admin routes. The contract is `api/openapi/identity.json` (tag `tmf`).

This is an alignment slice, not a conformance claim. It covers the resource
shapes and lifecycle the console needs, not the complete TM Forum schema,
events, or certification suite.

## Resources and routes

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/tmf-api/party/v5/individual` | Create an Individual |
| `GET` | `/tmf-api/party/v5/individual` | List Individuals |
| `GET` | `/tmf-api/party/v5/individual/{id}` | Read an Individual |
| `PATCH` | `/tmf-api/party/v5/individual/{id}` | Rename or re-date an Individual |
| `POST` | `/tmf-api/party/v5/organization` | Create an Organization |
| `GET` | `/tmf-api/party/v5/organization` | List Organizations |
| `GET` | `/tmf-api/party/v5/organization/{id}` | Read an Organization |
| `PATCH` | `/tmf-api/party/v5/organization/{id}` | Rename or re-date an Organization |
| `POST` | `/tmf-api/customer/v5/customer` | Create a Customer and its engaged party |
| `GET` | `/tmf-api/customer/v5/customer` | List Customers |
| `GET` | `/tmf-api/customer/v5/customer/{id}` | Read a Customer |
| `PATCH` | `/tmf-api/customer/v5/customer/{id}` | Rename or re-date a Customer role |

Responses carry a relative `href` (for example
`/tmf-api/party/v5/individual/<uuid>`) and a `@type` marker. They are not
absolute URLs: the facade has no configured public base URL.

### Storage mapping

| TMF resource | SID storage |
| --- | --- |
| Individual | `parties` row with `party_type = 'individual'` |
| Organization | `parties` row with `party_type = 'organisation'` |
| Customer | `party_roles` row with `role_type = 'customer'`; its `id` is `party_role_id` |

A Customer embeds `engagedParty` (the underlying party) and `accounts` (the
billing accounts owned by that party in the same tenant). The TMF wire type
`Organization` maps to the British SID storage value `organisation`.

Creating a Customer creates the party and the customer role in one
transaction. `engagedParty.@type` selects `Individual` (the default) or
`Organization`; linking to an existing party is out of scope for this slice.
On create the role window matches the party window.

## Validity and status

`validFor` is the resource window. `startDateTime` defaults to now on create;
`endDateTime` is exclusive. `status` is derived on every response:

- `initialized` — the start is still in the future,
- `terminated` — the end is set and has passed,
- `active` — otherwise.

`PATCH` accepts only `name` and `validFor`. A `validFor` object replaces the
whole window: an omitted `startDateTime` keeps the stored start, an omitted
`endDateTime` clears the end, and an end at or before the start is a `400`.
For Customers, `validFor` moves the customer role only; the engaged party's own
window is untouched, while `name` renames the party.

Billing-account lifecycle stays on the existing SID endpoints
(`POST/PATCH /billing-accounts`); this slice only reads accounts into Customer
responses.

## Pagination and filtering

Lists accept `offset` (default 0) and `limit` (default 100, maximum 1000) and
return the total row count in `X-Total-Count`. `name` filters on an exact
display-name match. Results are ordered by creation time.

## Tenant scoping

The rules match the SID management surface:

- A reseller is always scoped to its own tenant; a `tenant_id` query parameter
  cannot widen or redirect that scope.
- An admin may pass `tenant_id` to read or write one tenant, and may omit it on
  a list to read across tenants. Admin writes require a valid `tenant_id`.
- Role `user` is rejected with `403`.
- A resource in another tenant, or of the wrong party kind, is a `404` rather
  than a `403`, so IDs do not leak existence.

## Idempotency

Every `POST` requires an `Idempotency-Key` header (maximum 200 characters).
Keys are scoped to `(tenant_id, key)` across all TMF party and customer
creates:

- an identical replay returns `200` with the existing resource,
- the same key with a different payload returns `409`,
- concurrent identical requests are arbitrated by the database partial unique
  index on `parties(tenant_id, idempotency_key)`; the loser replays.

The fingerprint hashes the request semantics (operation, name, party kind,
requested window), not the resolved row, so a replay that omits `validFor`
stays identical.

## Errors

TMF routes return a TMF-shaped JSON error (`code`, `message`, `reason`,
`@type: "Error"`) for `400`, `401`, `403`, `404`, `409`, and `500`. Legacy
identity routes keep their pre-existing plain-text errors.

## Migration

`services/identity/migrations/0004_tmf_party_api.sql` adds
`parties.idempotency_key`, `parties.request_hash`, and the
`effective_from`/`effective_to` window used by the TMF resources. Legacy rows
keep null idempotency columns and are unaffected.

## Out of scope

TMF events, product, service and resource APIs, order APIs, attachment or
consent management, and any conformance certification claim. Those are later
Phase 3 slices.

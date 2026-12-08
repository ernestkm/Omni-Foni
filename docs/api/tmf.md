# TMF-aligned APIs

`services/identity` exposes TMF-aligned **TMF632 Party** (Individual and
Organization) and **TMF629 Customer** resources alongside the legacy SID and
admin routes (`api/openapi/identity.json`, tag `tmf`).
`services/catalogue` exposes TMF-aligned **TMF620 Product Catalog**
specifications and offerings (`api/openapi/catalogue.json`, tag `tmf`).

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

## TMF-aligned product catalog (TMF620)

`services/catalogue` exposes ProductSpecification and ProductOffering on the
existing admin-only HTTP facade (`:50065`). Base path:
`/tmf-api/productCatalogManagement/v4`.

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/productSpecification` | Create a specification (starts `In design`) |
| `GET` | `/productSpecification` | List specifications |
| `GET` | `/productSpecification/{id}` | Read a specification |
| `PATCH` | `/productSpecification/{id}` | Rename, re-describe, move lifecycle, or re-date |
| `POST` | `/productOffering` | Create an offering against a specification |
| `GET` | `/productOffering` | List offerings |
| `GET` | `/productOffering/{id}` | Read an offering |
| `PATCH` | `/productOffering/{id}` | Update an offering |

These paths are relative to the base above; responses carry a relative `href`
and a `@type` marker, like the party routes.

### Storage mapping and lifecycle

| TMF resource | SID storage |
| --- | --- |
| ProductSpecification | `catalogue.product_specifications` |
| ProductOffering | `catalogue.product_offerings` (FK to the specification) |

Lifecycle values are TMF620 names over the existing SID state machine:

| TMF620 | SID state |
| --- | --- |
| `In design` | `draft` |
| `Active` | `active` |
| `Retired` | `retired` |

Creation always starts `In design`, so `lifecycleStatus` other than `In design`
is rejected. Allowed moves are `In design → Active`, `In design → Retired`, and
`Active → Retired`; `Retired` is terminal and immutable at this slice. TMF620
states the model does not carry (`In study`, `In test`, `Approved`, `Rejected`,
`Obsolete`) are rejected rather than guessed.

An offering is created only against an existing, non-retired specification.
Moving an offering to `Active` additionally requires its specification to be
`Active`. `isSellable` is true only while the offering is `Active`.

`validFor` maps to `effective_from`/`effective_to` with the same replacement
rules as the party resources. Retiring a resource without an explicit window
closes it at the transition time.

### Pagination, filtering and idempotency

Lists accept `offset` (default 0) and `limit` (default 100, maximum 1000),
return `X-Total-Count`, and are ordered by creation time. Filters:
`lifecycleStatus` and exact `name` on both resources, plus
`productSpecificationId` on offerings.

Every `POST` requires `Idempotency-Key` (maximum 200 characters). The catalogue
is global, so keys are unique per table rather than per tenant: an identical
replay returns `200` with the existing resource, a changed payload `409`, and
concurrent identical requests are arbitrated by the partial unique index
(`product_specifications(idempotency_key)`, same for offerings). The
fingerprint covers operation, name, description, requested window, and (for
offerings) the specification id.

### Scoping, errors and migration

All TMF620 routes are admin-only; resellers and role `user` get `403`. Errors
use the TMF-shaped JSON envelope (`code`, `message`, `reason`, `@type:
"Error"`). Legacy catalogue routes keep their original snake_case payloads and
plain `{"error": ...}` envelope.

`services/catalogue/migrations/0005_tmf_catalog_api.sql` adds the nullable
`idempotency_key` and `request_hash` columns plus partial unique indexes to
`product_specifications` and `product_offerings`. Legacy SID writes leave them
null and are unaffected.

Catalog containers, pricing (`productOfferingPrice`), product-level pricing
relationships, and TMF620 events remain out of scope. `rates` is a dial-prefix
call-tariff table, not product pricing.

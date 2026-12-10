# TMF-aligned APIs

`services/identity` exposes TMF-aligned **TMF632 Party** (Individual and
Organization) and **TMF629 Customer** resources alongside the legacy SID and
admin routes (`api/openapi/identity.json`, tag `tmf`).
`services/catalogue` exposes TMF-aligned **TMF620 Product Catalog**
specifications and offerings, **TMF638 Service Inventory** and **TMF639 Resource
Inventory**, **TMF622 Product Ordering** and **TMF641 Service Ordering**,
**TMF621 Trouble Ticket** and **TMF688 Event** resources
(`api/openapi/catalogue.json`, tag `tmf`), and `services/reports` exposes
TMF-aligned **TMF654 Balance** and **TMF678 Customer Bill** read views
(`api/openapi/reports.json`, tag `tmf`).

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

Party-related TMF events, attachment or consent management, and any conformance
certification claim. Catalogue, inventory, and ordering coverage is documented
in the following sections.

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

## TMF-aligned service and resource inventory (TMF638/TMF639)

`services/catalogue` exposes Service and Resource inventory on the same
admin-only HTTP facade (`:50065`). Base paths:
`/tmf-api/serviceInventoryManagement/v4` and
`/tmf-api/resourceInventoryManagement/v4`.

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/service` | Create a service (starts `designed`) |
| `GET` | `/service` | List services |
| `GET` | `/service/{id}` | Read a service and its supporting resources |
| `PATCH` | `/service/{id}` | Rename, re-describe, move state, or re-date |
| `POST` | `/resource` | Create a resource (starts `available`) |
| `GET` | `/resource` | List resources |
| `GET` | `/resource/{id}` | Read a resource |
| `PATCH` | `/resource/{id}` | Rename, re-describe, move status, or re-date |

`/service` and `/resource` are relative to their base path above.

### Storage mapping and lifecycle

| TMF resource | SID storage |
| --- | --- |
| Service | `catalogue.services` (FK to the service specification; optional product offering) |
| Resource | `catalogue.resources` (FK to the resource specification) |
| `supportingResource` | `catalogue.service_resources` rows linked through the existing SID route |

A service carries `relatedParty` entries: exactly one `tenant` role (the
`services.tenant_id` owner) and an optional `customer` role that becomes
`account_id`. Resources have no tenant column, so TMF639 responses carry no
tenant.

TMF638 `state` values are mapped onto the existing SID service machine:

| TMF638 | SID state |
| --- | --- |
| `designed` | `pending` |
| `active` | `active` |
| `inactive` | `suspended` |
| `terminated` | `terminated` |

Creation always starts `designed`. Allowed moves are `designed → active`,
`designed → terminated`, `active ↔ inactive`, and any non-`terminated` state →
`terminated`; `terminated` is terminal and immutable. TMF638 states the model
does not carry (`feasibilityChecked`, `reserved`, `rejected`) are rejected
rather than guessed.

TMF639 `resourceStatus` values map directly except `terminated`:

| TMF639 | SID state |
| --- | --- |
| `available` | `available` |
| `reserved` | `reserved` |
| `active` | `active` |
| `terminated` | `retired` |

Creation always starts `available`. Allowed moves are `available → reserved`,
`available → terminated`, `reserved ↔ available`, `reserved → active`, and any
non-`terminated` state → `terminated`; `terminated` is terminal and immutable.
TMF639 statuses the model does not carry (`standby`, `suspended`, `alarmed`,
`unknown`) are rejected.

The TMF639 `Resource` type in this slice is the SID resource row; there is no
separate `PhysicalResource`/`LogicalResource` split yet.

### Windows, references and idempotency

`startDate`/`endDate` map to `effective_from`/`effective_to` with the same
whole-window replacement rules as `validFor` in TMF620: an omitted `startDate`
keeps the stored start, an omitted `endDate` clears the end, and an end at or
before the start is a `400`. Terminal transitions without an explicit window
close the record at the transition time.

A service is created only against an existing, non-retired service
specification; an optional product offering reference is resolved and echoed.
A resource is created only against an existing, non-retired resource
specification. A terminal reference is a `409`; a missing one is a `400`.

Every `POST` requires `Idempotency-Key` (maximum 200 characters). Service keys
are unique per `(tenant_id, idempotency_key)`; resource keys are unique per
table because resources carry no tenant. An identical replay returns `200`
with the existing resource, a changed payload `409`, and concurrent identical
requests are arbitrated by the partial unique indexes
(`services(tenant_id, idempotency_key)` and `resources(idempotency_key)`). The
fingerprint covers operation, name, description, the requested window, the
specification id, and for services the offering id, tenant id and account id.

Lists accept `offset` (default 0) and `limit` (default 100, maximum 1000),
return `X-Total-Count`, and are ordered by creation time. Filters: `state`,
exact `name`, `serviceSpecificationId`, `productOfferingId`, `tenantId` and
`accountId` on services; `resourceStatus`, exact `name` and
`resourceSpecificationId` on resources.

All TMF638/TMF639 routes are admin-only; resellers and role `user` get `403`.
Errors use the TMF-shaped JSON envelope. Legacy `/services` and `/resources`
routes keep their snake_case payloads, do not require `Idempotency-Key`, and
never expose the internal `idempotency_key`/`request_hash` columns.

`services/catalogue/migrations/0006_tmf_inventory_api.sql` adds those nullable
columns and partial unique indexes to `services` and `resources`. Legacy SID
writes leave them null and are unaffected.

Service/resource topology beyond `service_resources` links, TMF638/639 events,
and CTK conformance remain out of scope.

## TMF-aligned product inventory (TMF637)

`services/catalogue` exposes Product inventory on the same admin-only HTTP
facade (`:50065`). Base path:
`/tmf-api/productInventoryManagement/v4/product`.

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/tmf-api/productInventoryManagement/v4/product` | Create a Product |
| `GET` | `/tmf-api/productInventoryManagement/v4/product` | List Products |
| `GET` | `/tmf-api/productInventoryManagement/v4/product/{id}` | Read a Product |
| `PATCH` | `/tmf-api/productInventoryManagement/v4/product/{id}` | Update name, description, status or endDate |

### Storage mapping and lifecycle

| TMF resource | SID storage |
| --- | --- |
| Product | `product_inventory` row |

Provisioning a product order creates one active Product per activated service;
`service_id` is unique, so a retried provisioning is a no-op. Manual creation
starts `created`. The lifecycle is `created → active|terminated`,
`active ↔ suspended` and any non-terminal → `terminated`; `terminated` is
terminal and immutable, and terminating without `endDate` closes the product at
the transition time. `realizingService` references the SID service,
`productSpecification`/`productOffering` the catalog entries, and
`relatedParty` the owning tenant plus an optional customer account.

Creates require `Idempotency-Key`, scoped per tenant: an identical replay
returns 200 and a changed payload 409. Lists page with `offset`/`limit`, return
`X-Total-Count`, and filter on `status`, exact `name`, `tenantId` and
`productSpecificationId`.

## TMF-aligned product and service ordering (TMF622/TMF641)

`services/catalogue` exposes ProductOrder and ServiceOrder on the same
admin-only HTTP facade (`:50065`). Base paths:
`/tmf-api/productOrderingManagement/v4` and
`/tmf-api/serviceOrderingManagement/v4`.

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/productOrder` | Create a product order and its service orders |
| `GET` | `/productOrder` | List product orders |
| `GET` | `/productOrder/{id}` | Read a product order and its items |
| `PATCH` | `/productOrder/{id}` | Cancel from `acknowledged` or `failed` |
| `POST` | `/productOrder/{id}/provision` | Run the synchronous provisioning task |
| `GET` | `/serviceOrder` | List service orders |
| `GET` | `/serviceOrder/{id}` | Read one service order |

`/productOrder` is relative to the product-ordering base and `/serviceOrder` to
the service-ordering base. The provision task is a TMF-aligned custom route,
not a claim that it is part of the standard TMF622 resource model.

### Storage mapping and resource shapes

| TMF resource | SID storage |
| --- | --- |
| ProductOrder | `catalogue.customer_orders` |
| ProductOrderItem | One `catalogue.service_orders` row and its `service_order_resources` requests |
| ServiceOrder | The same `catalogue.service_orders` row, with a `productOrder` reference |
| `service` | `catalogue.services`, exposed as a TMF638 `ServiceRef` |
| `supportingResource` | Requested `service_order_resources`, exposed as TMF639 `ResourceRef` values |

No tables were added. Product orders embed `productOrderItem[]`; each item id is
its service-order UUID and links to the inventory service, service
specification, optional product offering, and requested supporting resources.
Service orders expose the same item as a one-element `serviceOrderItem[]` and a
`productOrder` reference. Both surfaces inherit the customer order's `tenant`
and optional `customer` `relatedParty` entries. `orderDate` and `lastUpdate` map
to the row timestamps; `completionDate` is present only after completion.

A create requires at least one item. Each item requires `name` and an active
`serviceSpecification.id`; `productOffering.id` is optional and must also be
active. `action` may be omitted or `add`. Supporting resource UUIDs must be
unique across the order and are validated at provisioning, not creation.
`relatedParty` requires exactly one tenant UUID and permits one customer account
identifier. If present, the customer is validated against identity for that
tenant. The customer is optional; without it, only the tenant is returned.

### States and tasks

| TMF622 ProductOrder | SID customer order |
| --- | --- |
| `acknowledged` | `acknowledged` |
| `inProgress` | `in_progress` |
| `completed` | `completed` |
| `failed` | `failed` |
| `cancelled` | `cancelled` |

| TMF641 ServiceOrder | SID service order |
| --- | --- |
| `acknowledged` | `pending` |
| `inProgress` | `provisioning` |
| `completed` | `completed` |
| `failed` | `failed` |
| `cancelled` | `cancelled` |

Creation always starts `acknowledged`. `PATCH` accepts only
`{"state":"cancelled"}` and only from `acknowledged` or `failed`; it cancels the
service orders and terminates their pending services. Other fields or target
states are `400`, and invalid lifecycle transitions are `409`.

The provision task reuses the existing atomic order orchestration. From
`acknowledged` or `failed` it links and activates requested resources, activates
services, and completes both order levels. Any failure rolls back all inventory
changes, records `failed` with the existing attempt counts and error details,
and permits retry. Completed replays return the completed order without doing
more work. Cancelled orders cannot be provisioned.

### Lists, idempotency and compatibility

Product-order lists filter on `state`, `tenantId`, and `accountId`. Service-order
lists filter on `productOrderId`, `state`, and `serviceId`. Both accept `offset`
(default 0) and `limit` (default 100, maximum 1000), return `X-Total-Count`, and
order by creation time.

Product-order creation requires `Idempotency-Key` (maximum 200 characters). It
uses the existing `(tenant_id, idempotency_key)` unique constraint and the same
canonical request hash as legacy customer-order creation. An identical replay
returns `200`, a changed payload `409`, and concurrent identical requests are
settled by that unique constraint. The same rows remain readable through the
legacy `/customer-orders` and `/service-orders/{id}` routes, whose snake_case
payloads and plain `{"error": ...}` envelope are unchanged.

All TMF622/TMF641 routes are admin-only and return the TMF JSON error envelope.
TMF order events, asynchronous workers, product inventory, order editing beyond
cancellation, compensation for completed orders, and CTK conformance remain out
of scope.

## TMF-aligned trouble tickets and events (TMF621/TMF688)

`services/catalogue` exposes TroubleTicket and a read-only Event view on the
same admin-only HTTP facade (`:50065`). Base paths:
`/tmf-api/troubleTicket/v5/troubleTicket` and `/tmf-api/event/v4/event`.

| Method | Path | Purpose |
| --- | --- | --- |
| `POST` | `/troubleTicket` | Create a ticket for an alarm group and SLA policy |
| `GET` | `/troubleTicket` | List tickets |
| `GET` | `/troubleTicket/{id}` | Read a ticket with its current SLA evaluation |
| `PATCH` | `/troubleTicket/{id}` | Change status or owner |
| `GET` | `/event` | List stored trouble-ticket events |
| `GET` | `/event/{id}` | Read one stored event |

The ticket paths are relative to the TMF621 base and event paths to the TMF688
base. The event API exposes the existing append-only ledger; it has no listener,
subscription, hub, or outbound notification surface.

### Ticket mapping and lifecycle

| TMF621 field | SID storage |
| --- | --- |
| `id`, `name`, `description`, `severity` | `trouble_ticket_id`, `title`, `description`, `severity` |
| `status` | `state`, with `in_progress` exposed as `inProgress` |
| `relatedEntity` | `alarm_group_id` and `sla_policy_id`, with roles `alarmGroup` and `slaPolicy` |
| `relatedParty` | Tenant derived from the alarm group, plus optional `owner` |
| `responseDueDate`, `expectedResolutionDate` | `response_due_at`, `resolution_due_at` |
| `responseDate`, `resolutionDate`, `closeDate` | `response_at`, `resolved_at`, `closed_at` |
| `creationDate`, `lastUpdate` | `created_at`, `updated_at` |
| `slaStatus`, breach booleans | Existing read-time SLA evaluation |

Creation requires `name` and exactly one alarm-group and SLA-policy reference.
`description` and one owner `relatedParty` are optional. A tenant supplied by the
caller is rejected because it is derived from the alarm group. `status` may be
omitted or `new`; other initial states are rejected.

`PATCH` accepts only `status` and `relatedParty`. Status transitions reuse the
existing state machine: `new → acknowledged|inProgress`, `acknowledged →
inProgress`, `inProgress → resolved`, and `resolved → inProgress|closed`.
`closed` is terminal. Owner input replaces the owner; an empty `relatedParty`
array clears it. Response, resolution, close timestamps, and event records are
written by the same transactional core as the legacy route.

Ticket lists filter on `status`, `severity`, `ownerId`, `tenantId`,
`alarmGroupId`, and `slaPolicyId`. They accept `offset` (default 0) and `limit`
(default 100, maximum 1000), return `X-Total-Count`, and order by creation time.

### Creation idempotency

Every TMF621 `POST` requires `Idempotency-Key` (maximum 200 characters), scoped
by alarm group. `migrations/0007_tmf_assurance_api.sql` adds nullable
`trouble_tickets.idempotency_key`; legacy rows keep null. The existing unique
`alarm_group_id` constraint remains the concurrency arbiter. An identical replay
returns `200`; a changed payload or a different key for the same group returns
`409`; the same key may be used for a different group. A legacy-created ticket
with the same canonical payload can be replayed through TMF621.

### Event mapping

`trouble_ticket_events` rows become `TroubleTicketEvent` resources with string
IDs and relative hrefs. `eventType` is:

- `TroubleTicketCreated` for the initial row with no previous state,
- `TroubleTicketOwnerUpdated` for the owner-update marker,
- `TroubleTicketStateChanged` for other transitions.

The embedded `event` carries a `troubleTicket` reference, optional `fromStatus`,
`toStatus`, and optional `reason`. `eventTime` is the ledger timestamp. Lists
filter on `eventType` and `troubleTicketId`, support the same pagination, and
return `X-Total-Count`.

All TMF621/TMF688 routes are admin-only and return the TMF JSON error envelope.
Legacy assurance routes and their snake_case payloads are unchanged. Alarm or
SLA-policy TMF resources, event subscriptions, outbound notifications, and CTK
conformance remain out of scope.

## TMF-aligned balances and customer bills (TMF654/TMF678)

`services/reports` exposes read-only Balance and CustomerBill views on its HTTP
facade (`:50062`). Base paths:
`/tmf-api/balanceManagement/v4/balance` and
`/tmf-api/customerBillManagement/v5/customerBill`.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/balance` | List account balances |
| `GET` | `/balance/{id}` | Read one account balance |
| `GET` | `/customerBill` | List per-account invoice totals for one period |
| `GET` | `/customerBill/{id}` | Read one bill and its call-level items |

No mutation, adjustment, top-up, bill generation, payment posting, notification,
listener, or bill-document storage is exposed. No migration or proto change was
made; the views mirror the existing Charging and Billing owners.

### Balance mapping

| TMF654 field | Source |
| --- | --- |
| `id`, `account.id`, `account.@type` | Charging `account_id` |
| `balanceType` | Charging account `kind` (`prepaid` or `postpaid`) |
| `amountMinor` | Charging account `balance` in integer minor units (1/10000 currency) |
| `creditLimitMinor` | Charging account `credit_limit` |
| `currency` | Charging account `currency` |

The list accepts `thresholdMinor` (returns balances at or below the threshold),
repeated `account_id`, `limit`, and `cursor`. Omitting `thresholdMinor` uses the
maximum integer threshold, so the existing low-balance read returns every
in-scope account without a charging contract change. The read is ordered by
`balance ASC, account_id ASC` and returns `nextCursor` when more rows exist.
Direct reads use the path account ID and return `404` outside the caller's
scope or when Charging has no row.

### Customer-bill mapping

| TMF678 field | Source |
| --- | --- |
| `id`, `href` | Opaque base64url of `account_id|period`; no invoice ID is invented |
| `billDate` | First instant of the UTC period |
| `billingPeriod` | `startDateTime` at the period start and `endDateTime` at the next month start |
| `totalMinor`, `lineCount` | Billing invoice totals |
| `billItem` | Billing invoice lines on detail reads |
| `account.id`, `account.@type` | Billing `account_id` |

List requires `period=YYYY-MM` in UTC, accepts repeated `account_id`, `offset`
(default 0), and `limit` (default 100, maximum 1000), returns `X-Total-Count`,
and is ordered by account ID. Accounts with no invoice lines are omitted. A
detail read decodes its opaque bill ID, validates the period, and maps Billing's
lines to `callId`, `chargedSeconds`, `amountMinor`, and `ratePerSec` in
`billItem[]`. Billing does not store currency, so bills deliberately expose
integer minor units without inventing a currency value.

Scoping matches the existing reports facades: `tenant_id` is required for
admins, resellers are forced to their own tenant, role `user` receives `403`,
and requested `account_id` values are intersected with the caller's accounts.
Charging or Billing invalid-argument failures map to `400`; all other source
failures map to `503`. Every TMF response uses the TMF JSON error envelope while
existing `/reports/*` routes keep their current payloads. Balance adjustments,
transfers, reservations, bill documents, payments, and CTK conformance remain
out of scope.

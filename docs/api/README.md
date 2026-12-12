# HTTP API contracts

The console talks to ten HTTP facades. Each one has an OpenAPI 3.1 document in
`api/openapi/` that is the single source of truth for its wire shapes:

| Spec | Service | Facade |
| --- | --- | --- |
| `api/openapi/identity.json` | `services/identity` | `:50056` |
| `api/openapi/reports.json` | `services/reports` | `:50062` |
| `api/openapi/catalogue.json` | `services/catalogue` | `:50065` |
| `api/openapi/routing.json` | `services/routing` | `:50066` |
| `api/openapi/sbc.json` | `services/sbc` | `:50067` |
| `api/openapi/compliance.json` | `services/compliance` | `:50068` |
| `api/openapi/charging.json` | `services/charging` | `:50073` |
| `api/openapi/mnogateway.json` | `services/mnogateway` | `:50074` |
| `api/openapi/billing.json` | `services/billing` | `:50075` |
| `api/openapi/payments.json` | `services/payments` | `:50055` webhook, `:50069` admin |

The specs are JSON, not YAML, so `tools/apicheck` stays stdlib-only (no YAML
parser dependency). Each document declares `x-omnifoni-service` naming the
`services/<service>` directory whose registered routes it describes.

`api/openapi/identity.json` also carries the TMF-aligned party and customer
routes (tag `tmf`), `api/openapi/catalogue.json` carries the TMF-aligned
product catalog, service/resource inventory, product/service ordering, and
trouble-ticket/event routes (tag `tmf`), and `api/openapi/reports.json` carries
TMF-aligned balance and customer-bill reads (tag `tmf`). Their
semantics, storage mapping, and scoping are described in [`tmf.md`](tmf.md).
Those slices are TMF-aligned, not certified-conformant.

Catalogue also carries the ITIL-aligned CMDB, incident and problem resources;
their storage mapping, lifecycles and idempotency are described in
[`itil.md`](itil.md).

The identity RICA verification surface and catalogue's mobile SIM/eSIM/MSISDN
inventory (with the fail-closed activation gate) are described in
[`rica.md`](rica.md).

Catalogue, routing and SBC also expose an admin-only `GET /changes`
change-control trail. Its transaction boundary, actor attribution, filters,
and retention semantics are documented in [`change-audit.md`](change-audit.md).

Identity also exposes the admin-only `POST /retention/run` account-closure
pruner (optional body `{"dry_run":true}`). The deletion order, the `identity`
legal-hold interlock, the grace window and the `retention_runs` ledger are
documented in
[`../compliance/runbooks/retention-legal-hold.md`](../compliance/runbooks/retention-legal-hold.md).

Reports also exposes the call-quality (QoS) report `GET /reports/qos` with
optional SLO evaluation. Its exact ASR/ACD/PDD formulas, unknown-outcome
behaviour, SLO states, and JSON/CSV null semantics are documented in
[`call-quality.md`](call-quality.md).

## What is frozen by the contract

- Path templates and their `in: path` parameters.
- Operations: method plus path. `tools/apicheck` matches each documented
  operation against the `HandleFunc`/`Handle` literals in the service source
  and fails in both directions — a documented-but-unregistered route or a
  registered-but-undocumented route is an error.
- Unique `operationId`s.
- Local `$ref` resolution (including `components/parameters`).

Behaviour (status codes, money rules, scoping) is enforced by the service
tests, not the spec. The spec documents it so the console does not have to
guess.

## Console types

`apps/console/src/generated/{identity,reports,catalogue,routing,sbc,compliance,charging,billing,mnogateway,payments}.ts` are
generated from the specs with
[`openapi-typescript`](https://github.com/openapi-ts/openapi-typescript) and
are committed. Never hand-edit them.

```sh
npm --prefix apps/console run api-types        # regenerate
npm --prefix apps/console run api-types:check  # fail if committed types are stale
```

Generation uses `--default-non-nullable false` so request fields that have a
server-side default stay optional in the generated `*Input` types.

One file per spec (rather than one merged file) avoids collisions between
component names such as `Error` and `bearerAuth` that appear in every facade.

`apps/console/src/api.ts` aliases its exported types to the generated
`components["schemas"]` entries and keeps only client behaviour and the
ergonomic query objects. If a wire shape changes, change the spec, regenerate,
and the console compiler points at every consumer.

## Account scoping

Report endpoints scope by account with a **repeated** query parameter:
`?account_id=a&account_id=b`. They do not accept a comma-joined list. The
console's `qs()` helper appends arrays as repeated parameters, which is why
`accountIds: string[]` maps directly onto `account_id`.

## CI gate

`make apicheck` runs `tools/apicheck` (spec vs registered routes).
`make api-check` runs `apicheck` and then regenerates the console types into a
temporary directory and diffs them against the committed files. `make test`
depends on `apicheck`; the GitHub Actions `contracts` job runs both gates
without booting the data layer.

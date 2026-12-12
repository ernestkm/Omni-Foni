# Omni-Foní admin guide

A functional inventory of the platform as implemented, for operators and
administrators. The authoritative architecture and roadmap remain in
[`master-plan.md`](master-plan.md); implementation status and conventions are in
[`../AGENTS.md`](../AGENTS.md).

Omni-Foní is a clean-room BSS/OSS for VoIP operators: call control, charging,
rating, mediation, billing, payments, reconciliation, identity and tenancy,
routing/LCR, session-border and fraud controls, reporting with QoS/SLO,
scheduled reports and notifications, ITIL assurance, change audit,
TMF-aligned APIs and POPIA retention, on a Docker Compose stack.

## 1. Runtime topology

| Service | Dev port | Role | Storage |
|---|---|---|---|
| `sipedge` | `:50071` (internal) | SIP admission shim in front of Kamailio | none (calls switching) |
| `mnogateway` | `:50072` gRPC, `:50074` HTTP | Host-MNO adapter gateway: durable carrier operations, callbacks, usage | Postgres `mnogateway` |
| `switching` | `:50052` gRPC, `:50070` HTTP (internal) | Call lifecycle, OCS orchestration, live-call registry | Postgres `switching` |
| `charging` | `:50051` gRPC, `:50073` HTTP | Online charging (OCS): authorize, charge, release, balances, ledger | Postgres `charging` |
| `catalogue` | `:50053` gRPC, `:50065` HTTP | Rates, SID inventory, orders, assurance, ITIL, CMDB | Postgres `catalogue` |
| `billing` | `:50054` gRPC, `:50075` HTTP | CDR rating into invoices and the period ledger | Postgres `billing` |
| `payments` | `:50055` webhook, `:50069` HTTP admin, `:50060` gRPC | Payment webhook ingestion, gateway admin/self-test and totals | Postgres `payments` |
| `identity` | `:50056` | Users, tenancy, parties, billing accounts, commissions, TMF party APIs, closure | Postgres `identity` |
| `routing` | `:50057` gRPC, `:50066` HTTP | Dial plan, LCR candidates, trunks | Postgres `routing` |
| `sbc` | `:50058` gRPC, `:50067` HTTP | Session-border policy: IP/barring, fraud hook, trunk limits | Postgres `sbc` |
| `reconciliation` | `:50059` | Read-only money-triangle reconciliation and drift sweep | none |
| `reports` | `:50061` gRPC, `:50062` HTTP | CDR search, summaries, QoS, money mirrors, live calls, schedules | ClickHouse `reports` + Postgres `reports_sched` |
| `fraud` | `:50063` | Deterministic blocks, velocity caps, advisory score, alerts | Postgres `fraud` |
| `notifications` | `:50064` | `report.ready` → email outbox over SMTP | Postgres `notifications` |
| `mediation` | none | Raw CDR validation, dedup, normalisation | Postgres `mediation`, Kafka |
| `dbmigrate` | none | Forward-only SQL migrations with a SHA-256 ledger | every Postgres context |
| `retention` | none | Shared legal-hold-aware retention pruner | every Postgres context |
| `changeaudit` | none | Transactional configuration change trail | catalogue/routing/sbc |
| `observability` | none | OTLP tracing, JSON logs, redaction | Jaeger |
| Kamailio | `:5060` UDP/TCP | SIP proxy | none |
| rtpengine ×2 | `:22222/udp` internal, media `30000-30201/udp` | SDP media relay pair (NAT, topology hiding, HA for new calls) beside Kamailio | none |
| FreeSWITCH | `:5080` internal, RTP `16384-16484/udp` | Media/B2BUA behind Kamailio | none |
| Console | `:5173` dev / `:8888` prod loopback | React/Vite operator console | static files |

Infrastructure: PostgreSQL 17, Valkey 8, Kafka 3.9.1 (KRaft), ClickHouse
24.10, Jaeger (UI `:16686`, OTLP `:4317`), Mailpit (`:1025`/`:8025`).

## 2. Identity, tenancy and access

- **Tenants** (`tenants`) form a hierarchy through `parent_tenant_id`; the
  reseller model is a parent tenant with child tenants. Depth is capped by
  `IDENTITY_MAX_TENANT_DEPTH` (default 3, inclusive).
- **Users** have role `admin`, `reseller` or `user`, scoped to one tenant.
  `POST /bootstrap` creates the first tenant+admin only while no user exists
  (409 afterwards); `POST /users` is admin-only.
- **Sessions** are opaque 32-byte bearer tokens stored in Postgres with a 24h
  expiry. `POST /sessions` signs in; `GET /me` returns email, role, tenant and
  user id. Unknown email and wrong password return the same 401.
- **Passwords** can be changed with `POST /me/password` (current password
  required; every other session of the user is revoked) or reset by an admin
  with `POST /users/{user_id}/password` (all target sessions revoked). The
  console's Directory page hosts both forms.
- **Self-service reset by email (optional)**: with `IDENTITY_SMTP_ADDR` set,
  `POST /password-reset` mails a single-use link and always answers 202, so
  the response never reveals whether an address exists. The link points at
  `IDENTITY_CONSOLE_URL/#reset=<token>` and `POST /password-reset/confirm`
  spends it once, replaces the password and revokes every session of the user.
  Links live `IDENTITY_RESET_TTL` (default 30m); a newer request invalidates
  the previous unused link. Unset `IDENTITY_SMTP_ADDR` disables both routes
  (404). SMTP AUTH is PLAIN after STARTTLS when the relay advertises it and
  `IDENTITY_SMTP_USERNAME` is set. There is no per-address rate limit on
  reset requests yet; the relay or edge should throttle them.
- **MFA**: users can enroll a TOTP authenticator (`POST /me/mfa`, confirm with
  one code, disable with the account password). Once confirmed, `POST
  /sessions` also requires `totp_code`; the 401 carries `X-MFA-Required: 1` so
  the console reveals the code field.
- **SSO (optional)**: with `IDENTITY_OIDC_ISSUER` set, `GET /oidc/login` starts
  an authorization-code flow (PKCE, nonce) and `GET /oidc/callback` verifies the
  RS256 `id_token` (issuer, audience, expiry, nonce, verified email) and signs
  in the existing user with that email; it never creates users. Configure
  `IDENTITY_OIDC_{CLIENT_ID,CLIENT_SECRET,REDIRECT_URL,CONSOLE_URL}` and the
  console shows a *Sign in with SSO* button.
- **Parties** (`individual`/`organisation`) with effective-dated **party roles**
  (`customer`/`reseller`/`supplier`).
- **Billing accounts** are lifecycle-managed (`active` ↔ `suspended` → terminal
  `closed`) with an effective window, linked from charging **accounts**.
- **Account access grants** (`owner`/`viewer`) control which users see which
  accounts; `GET /me/accounts` lists them and `GET /accounts` is scoped by them.
- **Commission rules** are versioned (`rate_bps` 0–10000, effective window);
  `GET /commission?tenant_id=&period=` joins tenant → accounts → billing and
  returns billed totals, the applied rate and commission per account and per
  tenant, including descendant tenants.
- **Commission payouts** freeze one period's commission per tenant
  (`POST /commission/payouts`, admin-only, unique per tenant+period until
  voided), list scoped by tenant, and settle or void an accrued payout
  (`PATCH /commission/payouts/{id}` with a payment reference). Paid and void
  are terminal; a voided period can be accrued again.
- Every Postgres context declares its tables in
  [`compliance/data-classification.json`](compliance/data-classification.json).

## 3. The operator console

`apps/console` talks only to the HTTP facades through `/api/identity`,
`/api/reports`, `/api/catalogue`, `/api/routing`, `/api/sbc`,
`/api/compliance`, `/api/charging`, `/api/mnogateway` and `/api/billing`.
Nineteen pages:

| Page | Group | What it does |
|---|---|---|
| Overview | main | Tenant/account snapshot and shortcuts |
| Observability | Telemetry | Service health, adapter circuits, gateway outboxes, alarms, wholesale drift, change trail and gateway readiness as pop-out sections |
| Live calls | Reports | In-flight calls from the switching registry |
| CDRs | Reports | Call detail search (date window, destination, account) |
| Rating summary | Reports | Aggregated calls, seconds and amount by day/account/trunk/destination/prefix |
| Call quality | Reports | ASR, ACD, PDD average/p95 grouped five ways, with optional SLO status; admins also edit per-tenant SLO overrides |
| Payments | Reports | Recorded gateway payments |
| Payment gateways | Money (admin) | Adapter on/off switches, credential readiness and signed self-tests |
| OCS charges | Reports | Per-session charge aggregates and balances |
| Low balance | Reports | Accounts at or below a threshold |
| Scheduled reports | Reports | Create/edit/delete schedules, run now, list/download artifacts |
| Rates | Network (admin) | Catalogue rate card |
| Routes | Network (admin) | Dial plan, LCR candidates, trunks |
| SBC policy | Network (admin) | Barring rules and trunk call limits |
| Inventory | Network (admin) | Product specifications/offerings, service specifications/services, resource specifications/resources, with create forms and lifecycle changes |
| Mobile (MVNE) | Network (admin) | SIM/eSIM/MSISDN inventory, RICA state, wholesale pools, MNO adapter health, carrier operations, bundle/OOB caps, billing ledger and wholesale settlements |
| FTTx | Network (admin) | FTTH/FTTP/FTTB/FTTC/FTTN/FTTA access lines, FNO operations and adapter health, tariff cards, assurance, FNO invoices and settlement reconciliation |
| Operations | Assurance (admin) | Incidents, problems and CMDB |
| Legal holds | Assurance (admin) | Active/released POPIA holds across every retention context, with apply and release |
| Directory | main | Tenants, users and accounts, plus password change/reset (billing accounts, parties and access grants are API-only) |

Money is shown in integer minor units (1/10000), rates with six decimals, all
timestamps UTC. Admins see every tenant; resellers are pinned to their own;
plain users see only the accounts they hold explicit access grants on.

## 4. Call path

1. **Kamailio** receives SIP. REGISTER is digest-authenticated against
   identity's `sip_subscribers` and saved to usrloc; INVITEs claiming a local
   subscriber domain must authenticate and hold an active registration. On
   INVITE it asks `sipedge` `POST /invite`; the shim uses the registered
   subscriber's account when present, otherwise maps the source IP to an
   account (`SIPEDGE_TRUNK_ACCOUNTS`; unknown IP → `ip_blocked`), resolves the
   LCR target and returns it for relay.
2. **switching** `StartCall` runs, in order: **routing** `ResolveLcr`
   (`no_route`, `routing_unavailable`) → **SBC** `CheckCall`
   (`barring_destination`, `barring_cli`, `ip_blocked`, `trunk_limit_exceeded`,
   `sbc_unavailable`) → **fraud** `CheckCall` (`fraud_destination`,
   `fraud_cli`, `fraud_velocity_account`, `fraud_velocity_prefix`,
   `fraud_unavailable`) → **charging** `Authorize` (`no_rate`,
   `insufficient_funds`, `ocs_unavailable`). Every dependency fails closed.
3. During the call switching charges every whole second, and stops within one
   tick of exhaustion.
4. On BYE/CANCEL Kamailio calls `POST /bye`; `POST /answer`/`POST /failure`
   record the outcome (`answered`, `unanswered`, `busy`, `no_answer`,
   `cancelled`, `failed`, `unknown`). A 1-second reaper ends orphaned dialogs.
5. On call end switching publishes a `CallCdr` to `cdrs.raw`.

Once the policy chain allows an INVITE, Kamailio hands the SDP to **rtpengine**
(`ops/rtpengine`), which rewrites the media address and port on every offer,
answer and in-dialog update so RTP/RTCP terminates on the relay. That is what
makes media NAT traversal and SDP topology hiding work: endpoints never see each
other's media address. The relay's advertised address is
`RTPENGINE_EXTERNAL_IP` (production defaults it to `FREESWITCH_EXTERNAL_IP`) and
its media range must be reachable from outside.

FreeSWITCH is the media/B2BUA hop: a trunk with `target_uri =
sip:freeswitch:5080` gets bridged to the carrier gateway
(`FREESWITCH_CARRIER_*`); without a carrier it answers `404 No Route`.
Codec preference is policy: `FREESWITCH_CODECS` (default `PCMU,PCMA,G722,OPUS`)
sets both directions and is validated at boot, and `FREESWITCH_CARRIER_CODECS`
optionally forces a list on the carrier bridge via `absolute_codec_string`.
FreeSWITCH transcodes when the two legs negotiate different codecs; the RTP
range (101 ports) bounds concurrent media sessions.

**Mobile (MVNE).** SIM cards, eSIM profiles and MSISDNs are inventoried in
catalogue as SID resources with a mobile extension (`POST /mobile-resources`,
`PATCH /mobile-resources/{id}` for the lifecycle and MNP port-in state), and
every transition is logged. RICA verifications live in identity
(`/rica-verifications`): the ID/passport number is masked and hashed, never
stored. A customer order that activates a mobile resource must name
`customer_party_id` and hold an unexpired verified RICA record; provisioning
re-checks it and fails closed with `rica_unverified` otherwise. Details:
[`api/rica.md`](api/rica.md).

**MNO gateway.** Carrier commands (activate, suspend, bar, MNP) are submitted to
`mnogateway` with an idempotency key and executed asynchronously from a durable
Postgres outbox: retries use exponential backoff under a per-adapter circuit
breaker, exhausted requests dead-letter, and carrier callbacks are deduplicated.
Adapters are keyed by `mno_code` (`mno_adapters`), the reference one being
`mock_sa_mno`. A mobile order only completes after its activation command is
accepted by the gateway; a gateway outage fails the order and it can be retried
safely because the key is stable.

**Bundles, OOB protection and mobile rating.** Prepaid allowance buckets
(voice seconds, SMS units, data bytes) are granted per account or MSISDN and
consumed before the wallet, in priority order; out-of-bundle wallet spend is
bounded by an optional per-subscriber cap. Unused units roll into a new bucket
on expiry according to the bucket's rollover policy (ICASA-style carry-over,
optionally capped). Voice keeps the legacy per-second rate table, while SMS,
data and VAS resolve through catalogue's `service_rates`, which separate
retail from wholesale prices and add network-zone and peak/off-peak dimensions.
Mobile xDRs (voice, SMS, data with MSISDN/IMSI/ICCID, byte counts, APN, cell
id) are validated and deduplicated in mediation on the carrier event id.

**Wholesale (MVNA/MVNE/MVNO).** Tenants are classified `mvna`, `mvne` or
`mvno`. An MVNA records per-MNO, per-period *commitments* (the pooled capacity it
buys) and *allocations* of that pool to MVNO tenants with a tier and wholesale
rate; allocations can never exceed the pool. Billing turns an MVNO's retail
usage into a wholesale settlement statement at that rate, and records the host
MNO's own invoice summary. The reconciliation sweep compares the two per MNO and
publishes a drift event on any difference, so an MNO bill that disagrees with
our rated usage is visible rather than silently absorbed. `POST
/mvnx/tenants/onboard` (admin, `Idempotency-Key`) is the turnkey entry point: it
creates the MVNO tenant, its first admin, an optional commission rule, an
optional wholesale allocation and a notification sender profile in one
transaction, and replays safely.

SIP endpoint credentials are managed by identity: `POST /sip-subscribers`
(admin) takes `account_id`, `username`, `domain`, `password` and optional
`enabled`; `GET /sip-subscribers` lists them, `PATCH /sip-subscribers/{id}`
rotates the password or toggles the endpoint, and `DELETE` removes it. Only
HA1/HA1B digests are stored, never the password. Kamailio renders its config
at start from `KAMAILIO_DB_URL` (the identity database) and `SIP_DOMAIN` (the
registration realm, default `ofcf.hostedservices.cloud`).

## 5. Charging and money

- Money is integer minor units (1/10000 of a currency unit); rate per second is
  `numeric(14,6)`; per-event cost is `ROUND(delta*rate)`, half away from zero.
- Prepaid balances cannot go below zero; postpaid balances can go negative down
  to `-credit_limit`.
- `Authorize` reserves, `Charge` settles per second, `Release` returns the
  remainder. Every session has a ledger of deltas and a balance.
- `ListCharges` (per-session aggregate, cursor paginated) and `ListLowBalance`
  (all accounts at/below a threshold) feed the money reports.

## 6. Catalogue and rating

- **Rates**: `PutRate`/`GetRate` with longest-prefix match; the console rate card
  is `GET/POST /rates`, `DELETE /rates/{prefix}`.
- **SID inventory**: product specifications/offerings, service
  specifications/services, resource specifications/resources and
  service-resource links; effective-dated, lifecycle-managed, no hard deletes.
- **Orders**: customer orders and service orders with idempotency keys,
  synchronous provisioning (`POST /customer-orders/{id}/provision`), atomic
  rollback on failure, retry, cancel from acknowledged/failed. A completed
  provisioning creates one active product inventory record per service. An
  opt-in worker (`CATALOGUE_ORDER_WORKER_INTERVAL`, default off) provisions
  acknowledged orders oldest-first in the background and retries failed orders
  up to `CATALOGUE_ORDER_WORKER_MAX_ATTEMPTS` (default 3) attempts, waiting
  `CATALOGUE_ORDER_WORKER_RETRY_AFTER` (default 5m) between attempts. The
  attempt counter is on the customer order and is returned as
  `attempt_count`.
- **Product inventory**: `product_inventory` records with the TMF637 API
  (`/tmf-api/productInventoryManagement/v4/product`): created at provisioning,
  manually creatable, with a `created → active ↔ suspended → terminated`
  lifecycle and links to the service, offering and specification.
- **Assurance**: idempotent alarms, alarm groups, SLA policies, trouble
  tickets with response/resolution breaches computed on read. An opt-in
  scheduler (`CATALOGUE_SLA_INTERVAL`, default off) appends one breach event
  per ticket and kind so a miss is recorded even when nobody reads the ticket.
- **ITIL**: configuration items with dependency impact analysis, incidents and
  problems with their own append-only event logs.

## 7. Mediation and billing

- **mediation** consumes `cdrs.raw`, validates, dedups by `call_id` in its
  ledger, publishes `cdrs.normalized`, sends rejects with a reason to
  `cdrs.rejected`, and commits Kafka offsets only after the work.
- **billing** consumes `cdrs.normalized` (manual commit per batch), rates each
  CDR via catalogue, writes one `invoice_lines` row per call (`call_id` is the
  dedup and the insert carries final values, so crash replays are idempotent),
  maintains `cdr_period_totals` transactionally, dead-letters missing rates to
  `cdrs.billing.rejected`, and serves `GetInvoice`,
  `GetInvoicesByAccounts`, `GetPeriodLedger`, `ListAccountsForPeriod`.

## 8. Payments and reconciliation

- **payments** ingests gateway callbacks on `POST /webhook/{gateway}/payment`
  with a per-gateway verifier, records each gateway event once (`event_id`
  unique; replays 200 without a second row), and serves totals, account lists
  and a keyset-paginated payment list:
  - `stripe` (default gateway): HMAC-SHA256 over `t.<payload>` in
    `Stripe-Signature`, ±5 min window, normalized JSON body.
  - `payfast`: ITN form posts; MD5 signature over the fields in posted order
    plus the passphrase, optional merchant-id check, optional source-IP check,
    then a server confirmation post-back to PayFast that must answer `VALID`.
  - `paystack`: hex HMAC-SHA512 of the raw body in `x-paystack-signature`.
  - `paypal`: RSA-SHA256 over
    `transmissionId|timeStamp|webhookId|crc32(body)`, verified with the
    certificate named by `paypal-cert-url` (only `paypal.com` HTTPS hosts are
    fetched, and certificates are cached).
  Amounts normalize to integer 1/10000 minor units. An adapter whose secret is
  unset refuses events (503) instead of accepting unverified money. Account
  attribution: PayFast `custom_str1`, Paystack `metadata.account_id`, PayPal
  `custom_id` (fallback `invoice_id`). Only completed payments are recorded
  (`payment_status=COMPLETE`, `charge.success`, `PAYMENT.CAPTURE.COMPLETED`).
  Env: `PAYMENTS_WEBHOOK_SECRET` (Stripe), `PAYMENTS_PAYFAST_PASSPHRASE`,
  `PAYMENTS_PAYFAST_MERCHANT_ID`, `PAYMENTS_PAYFAST_SANDBOX`,
  `PAYMENTS_PAYFAST_VALIDATE_IP`, `PAYMENTS_PAYSTACK_SECRET`,
  `PAYMENTS_PAYPAL_WEBHOOK_ID`.
- **reconciliation** privately reads billing and payments over gRPC and
  reconciles per account or per period. The 15-minute sweep (current and
  previous month) warns and publishes `DriftEvent`s to
  `reconciliation.drift` on ledger-vs-invoice drift; payment deltas are
  informational AR states, not drift.

## 9. Session border and fraud

- **SBC** playbook, in order: source-IP block (5 auth failures within a minute),
  destination barring, caller-id barring, fraud check, then one trunk slot
  reserved under an advisory lock (`max_calls`). A denied call never reserves a
  slot; `EndCall` releases it on every path.
- **fraud** combines deterministic prefix/CLI blocks and per-account/per-prefix
  velocity caps with a versioned advisory score (`v1`) that never blocks.
  Alerts at or above `FRAUD_ALERT_THRESHOLD` (default 60) are stored and
  published on `fraud.alerts`; the fraud consumer completes usage from
  `cdrs.normalized`. `cmd/fraudreplay` scores the bundled case set and writes
  `docs/fraud-baseline.md` (CI gate: precision ≥ 0.80, recall ≥ 0.70).

## 10. Reporting, QoS and notifications

- **reports** ingests `cdrs.normalized` into ClickHouse (`ReplacingMergeTree`,
  read with `FINAL`, at-least-once with engine dedup), rating each CDR through
  catalogue (`rate_missing` when absent).
- gRPC `ListCdrs`, `Summarize`, `ListPayments`, `ListCharges`,
  `ListLowBalance`, `ListLiveCalls`, `GetCallQuality`; HTTP mirrors with
  optional `format=csv` (10,000-row cap; QoS is the exception).
- **QoS**: ASR = answered/known attempts, ACD and average PDD over answered
  calls, exact p95 PDD; grouped by `day|account|trunk|destination|prefix`.
  Process SLO defaults (`REPORTS_QOS_ASR_TARGET`,
  `REPORTS_QOS_ACD_MIN_SECONDS`, `REPORTS_QOS_PDD_P95_MAX_MS`) can be
  replaced per tenant through `GET/PUT/DELETE /qos-slo-targets` (stored in
  `reports_sched.qos_slo_targets`, any subset, admin-write and scoped-read);
  both layers produce `met|breached|insufficient_data|not_configured`. The
  routes need `REPORTS_SCHED_DSN` and answer `503 slo_unavailable` without it,
  while a target-store failure during a report falls back to the defaults.
- **Scheduled reports**: daily/weekly/monthly at `at_hour:at_minute` UTC with a
  `last_day|last_week|last_month|previous_month` window; each due slot renders
  a CSV artifact (unique per schedule+slot), publishes
  `scheduling.v1.ReportReadyEvent` to `report.ready`, prunes past
  `REPORTS_SCHED_RETENTION_DAYS` (90), and serves HMAC-signed download links.
  `POST /scheduled-reports/{id}/run` backfills one slot manually.
- **notifications** consumes `report.ready`, dedups per artifact+recipient in
  an outbox, sends plain-text SMTP with bounded retries and exponential
  backoff, and marks terminal validation failures `failed`. SMTP optionally
  authenticates (`NOTIFICATIONS_SMTP_USERNAME`/`_PASSWORD`, PLAIN) and always
  upgrades with STARTTLS when the relay offers it.
- **Backfill**: setting `REPORTS_BACKFILL_FROM` (with optional `_TO` and
  `_LIMIT`) runs the reports process once, re-ingesting `cdrs.normalized`
  records from Kafka into ClickHouse and exiting. The window is by Kafka
  publish time and the write is idempotent, so a rerun is safe; it only
  reaches data still inside Kafka retention.

## 11. Change control

Catalogue, routing and SBC route every configuration mutation through
`services/changeaudit`: the audit row is written in the same transaction as the
change, append-only, with actor attribution (identity user for HTTP, `system`
for internal gRPC), before/after JSON and a request id. Upserts read the prior
row `FOR UPDATE` so create-vs-update is derived, not trusted. Admin-only
`GET /changes` filters by entity, action and actor with offset/limit.

## 12. TMF-aligned APIs

All admin-only, under `/tmf-api/...`, with the TMF JSON error envelope and
required `Idempotency-Key` on creates:

- TMF632 Individual/Organization and TMF629 Customer (identity)
- TMF620 ProductSpecification/ProductOffering, TMF637 Product inventory,
  TMF638 Service inventory, TMF639 Resource inventory, TMF622 ProductOrder,
  TMF641 ServiceOrder, TMF621 TroubleTicket, TMF688 Event (catalogue)
- TMF654 Balance and TMF678 CustomerBill read views (reports)
- TMF642 Alarm Management read view
  (`/tmf-api/alarmManagement/v4/alarm`): alarms with perceived severity,
  alarmed object, raise/clear times and tenant, filterable by severity, state,
  group, service and resource.
- TMF688 event hub: `POST/GET /tmf-api/event/v4/hub` and
  `GET/DELETE /tmf-api/event/v4/hub/{id}` register callbacks for
  trouble-ticket create, state-change and attribute-change events; an
  outbox delivers them with retries. The `GET /tmf-api/event/v4/event`
  ledger view stays read-only.

Lifecycle names map onto the SID state machines; no TMF conformance claim is
made. Semantics: [`api/tmf.md`](api/tmf.md).

## 13. Observability

Every service emits OTLP/gRPC traces (Jaeger by default, `off` disables,
`OBS_SAMPLE_RATIO` default 1.0), JSON structured logs with service, trace/span
and request ids, and key-based redaction of phone/email/token/password/secret
values. Telemetry is fail-open: an exporter outage never fails a call.

## 14. Data protection and retention

- Data classes are declared in `docs/compliance/data-classification.json` and
  validated by `make compliance`; each has an owner, retention, evidence paths
  and counsel flags.
- Runtime pruning per class honours class-scoped **legal holds**
  (`legal_holds`): CDRs 90 days, charging sessions 90 days, financial records
  2555 days, security records (fraud) 365 days, SBC security 30 days,
  notification outbox 90 days, expired sessions 1 day, report artifacts 90
  days.
- Native retention: Kafka `cdrs.raw`/`cdrs.normalized` at 90 days and the
  ClickHouse reports TTL at 90 days.
- **Legal-hold administration**: `services/compliance` (`:50068`, console
  `/api/compliance`) lists holds grouped by reference, applies a hold to every
  hold-owning database and releases one by reference. It is admin-only; a
  class only pauses the pruner that owns it, and an inert row elsewhere is
  harmless. A per-database error is reported without hiding the others.
- **Account closure** (`until_account_closure`): closed billing accounts past
  `IDENTITY_CLOSURE_GRACE_DAYS` (default 30) are deleted with the rows they
  orphan, in one transaction that also writes a `retention_runs` row; dry run
  `{"dry_run":true}`; `POST /retention/run` admin-only. Runbook:
  [`compliance/runbooks/retention-legal-hold.md`](compliance/runbooks/retention-legal-hold.md).
- Clean-room policy is audited by `make cleanroom`.

## 15. Deployment

- **Development**: `make up` (Docker Compose with dev credentials), `make smoke`,
  `make test`.
- **Production**: single host, `deploy/.env.production`, either Caddy owning
  80/443 (`make prod-up`) or a shared host nginx (`make prod-edge-up` plus the
  vhost in `deploy/nginx/`). Only the edge, Kamailio SIP, the two rtpengine
  media ranges and FreeSWITCH RTP are published; everything else stays on an
  internal network. Backups:
  `make prod-backup` (Postgres dump + ClickHouse backup). Runbook:
  [`production-runbook.md`](production-runbook.md).

## 16. Not yet implemented (outstanding)

Product and platform gaps, tracked in `AGENTS.md` and the plan:

1. **SIP registrar**: endpoints can register (digest auth, one contact per AoR)
   and local-domain INVITEs require a live registration, but there is no
   inbound routing to registered contacts (calls still leave through the LCR
   trunk), no SUBSCRIBE/NOTIFY presence, and no SBC media relay. usrloc is
   in-memory, so a restart clears registrations until endpoints re-register.
   Identity headers are normalized at the edge: inbound P-Asserted-Identity,
   Remote-Party-ID and P-Preferred-Identity are stripped, an authenticated
   subscriber gets a PAI rebuilt from its digest identity, and any Privacy
   request is collapsed to `id` (which withholds that PAI). Signaling NAT is
   handled at the edge (rport, REGISTER Contact rewriting, Contact aliases for
   in-dialog routing), and SDP/media NAT and topology hiding are anchored by
   the two-node rtpengine relay pair (new calls fail over; in-progress media
   does not migrate). What is still missing is inbound routing to registered
   contacts.
2. **Authentication**: MFA is TOTP only (no WebAuthn); SSO signs in existing
   users only (no just-in-time provisioning); email reset is single-use links
   (no one-time codes), depends on an operator-supplied SMTP relay, and is not
   rate limited per address.
3. **Media plane**: codec preference is configurable (`FREESWITCH_CODECS`,
   optional carrier-only `FREESWITCH_CARRIER_CODECS`), but there is no capacity
   or transcoding policy beyond that. Media HA covers the rtpengine relay pair
   for new calls only; FreeSWITCH is still a single instance.
4. **Notifications** support PLAIN SMTP AUTH and opportunistic STARTTLS only
   (no OAuth2); Mailpit is the dev sink.
5. Native stores (Kafka, ClickHouse) are paused by the operator, not by code;
   `until_deleted` classes (configuration change events, report schedules,
   ITIL records, released hold records) still have no prune job.
6. **TMF**: no conformance claim; the event hub covers trouble-ticket
   events only, alarms are read-only through TMF642, and there are no TMF SLA
   resources or persisted customer bills (bills are derived).
7. **Assurance**: the SLA breach scheduler is opt-in and tickets send no
   notifications; runtime alarm collectors are unwired.
8. **Orders**: the background worker is opt-in and retries failed orders only
   up to the attempt cap, after which the order stays failed until an operator
   fixes the cause and retries by hand; there is no order editing or
   completed-order compensation.
9. **Reports**: the 10M-row p95 is measured by `ops/bench-reports.sh` but
   not gated; QoS SLO targets default from the process environment and can be
   overridden per tenant (any subset; admin writes, scoped reads) through
   `/qos-slo-targets`; the per-tenant rows have no admin history beyond
   `updated_by`/`updated_at`. Every CSV endpoint, including QoS, is capped at
   10,000 data rows.
10. **Identity**: payouts are recorded but no payment gateway transfer is
    automated.
11. **Payments**: all four gateways (Stripe, PayFast, Paystack, PayPal) verify
    their own callback scheme, but refunds, reconciliation of gateway
    settlements and outbound transfers are still manual, and the non-Stripe
    adapters need live merchant credentials before they can be activated.
12. **Reconciliation** treats payment deltas as information, not drift.
13. **gVisor** sandbox is opt-in with a manual positive-path gate; the install
    timing gate is manual.
14. **Compliance**: legal sign-off cells in the POPIA matrix are blank.

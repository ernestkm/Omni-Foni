# Omni-Foní

Omni-Foní is a clean-room BSS/OSS platform for VoIP operators. It provides call control, prepaid/postpaid charging, rating, mediation, billing, payments, reconciliation, identity and tenancy with a reseller hierarchy, mobile enablement (MVNE/MVNA/MVNX) with RICA checks, allowance bundles and host-MNO adapter operations, wholesale pooling and MNO settlement, routing and LCR, session-border and fraud controls, reporting with call-quality (QoS) and SLO evaluation, scheduled reports and notifications, ITIL assurance (alarms, SLA tickets, incidents, problems, CMDB), transactional change audit, TMF-aligned product/party/order/assurance APIs, POPIA data-classification and retention controls, a Kamailio SIP edge with a two-node rtpengine media relay and a FreeSWITCH media/B2BUA hop, plus a browser operator console for the identity, CDR, money, rate, route, SBC policy, call-quality, mobile and operations surfaces. The authoritative feature analysis, architecture, stack and roadmap are in [`docs/master-plan.md`](docs/master-plan.md).

Developed by Ernest Manamela. The project belongs to Hosted Cloud Services (Pty) Ltd.

## Prerequisites

- Linux, macOS or Windows with Docker Engine and the Docker Compose plugin
- GNU Make
- Go 1.27.4 or newer, `curl` and `bash` for the smoke test and host-side Go tests
- Node 22 and npm only for the operator console (`apps/console`)
- `protoc`, `protoc-gen-go` and `protoc-gen-go-grpc` only if you need to regenerate gRPC stubs

The install path below is a local Docker Compose stack for development and evaluation. It uses development credentials (`dev-only`) and publishes infrastructure ports on localhost; it is not a production deployment. For a single-host production deployment with TLS, see [Production deployment](#production-deployment).

## Install

1. Get the source:

   ```sh
   git clone git@github.com:ernestkm/Omni-Foni.git
   cd Omni-Foni
   ```

2. Set the Compose project name. The smoke test expects containers named `omni-fon-<service>-1`, so set this before starting the stack:

   ```sh
   export COMPOSE_PROJECT_NAME=omni-fon
   ```

3. Build the service images and start the stack:

   ```sh
   make up
   ```

   This is `docker compose up -d --wait`: images are built on first use and startup waits for configured health checks. On a host without systemd where Docker is not running, start the daemon first:

   ```sh
   nohup dockerd >/var/log/dockerd.log 2>&1 &
   ```

4. Confirm the services are up:

   ```sh
   make ps
   ```

5. Verify the installation end to end:

   ```sh
   make smoke
   ```

   The smoke test checks infrastructure health, creates smoke tenant/account/rate/route data, places SIP calls, checks denial and balance-exhaustion paths, exercises reports, scheduled reports, notifications, fraud and the identity retention closure, and prints `ok:` lines as each check passes.

If you change service code after the first install, `make up` will reuse the existing images. Rebuild the affected images with `docker compose build <service>` or restart with `docker compose up -d --build`.

## Access points

| Service | Local address |
|---|---|
| Charging (gRPC) | `localhost:50051` |
| Charging (HTTP, console) | `localhost:50073` |
| Switching (gRPC) | `localhost:50052` (HTTP facade `:50070` inside the network) |
| Catalogue (gRPC) | `localhost:50053` |
| Billing (gRPC) | `localhost:50054` |
| Billing (HTTP, console) | `localhost:50075` |
| Payments (webhook HTTP / admin HTTP / gRPC) | `localhost:50055` / `localhost:50069` / `localhost:50060` |
| Identity (HTTP) | `localhost:50056` |
| Routing (gRPC) | `localhost:50057` |
| SBC (gRPC / HTTP) | `localhost:50058` / `localhost:50067` |
| Compliance (HTTP, console) | `localhost:50068` |
| Reconciliation (gRPC) | `localhost:50059` |
| Reports (gRPC / HTTP) | `localhost:50061` / `localhost:50062` |
| Fraud (gRPC) | `localhost:50063` |
| Notifications (gRPC) | `localhost:50064` |
| Catalogue (HTTP, console) | `localhost:50065` |
| Routing (HTTP, console) | `localhost:50066` |
| MNO gateway (gRPC / HTTP) | `localhost:50072` / `localhost:50074` |
| SIP edge (Kamailio UDP/TCP) | `localhost:5060` |
| rtpengine / rtpengine-2 (media relay, private `sip` network) | RTP `30000-30100/udp` / `30101-30201/udp` |
| FreeSWITCH (media/B2BUA, private `sip` network) | `freeswitch:5080`, RTP `16384-16484/udp` |
| Operator console (dev, `make console-dev`) | `http://localhost:5173` |
| Jaeger UI / OTLP | `localhost:16686` / `localhost:4317` |
| Mailpit SMTP / UI | `localhost:1025` / `localhost:8025` |
| PostgreSQL / Valkey / Kafka | `localhost:5432` / `localhost:6379` / `localhost:9092` |
| ClickHouse HTTP / native | `localhost:8123` / `localhost:9000` |

Do not bind another service to host port 9000; it is ClickHouse's native protocol port.

## Operator console

`apps/console` is a React/Vite single-page console served as static files. It talks only to the HTTP facades — identity (`:50056`), reports (`:50062`), catalogue (`:50065`), routing (`:50066`), SBC (`:50067`), compliance (`:50068`), charging (`:50073`), MNO gateway (`:50074`) and billing (`:50075`) — through the same-origin prefixes `/api/identity/*`, `/api/reports/*`, `/api/catalogue/*`, `/api/routing/*`, `/api/sbc/*`, `/api/compliance/*`, `/api/charging/*`, `/api/mnogateway/*`, `/api/billing/*` and `/api/payments-admin/*`; it has no CORS configuration and no direct gRPC access.

```sh
make console-dev     # http://localhost:5173, proxies /api/* to the local facades
make console-build   # typecheck + production bundle in apps/console/dist
```

Sign in with an identity user. Admins pick a tenant in the top bar and can see every tenant's reports; resellers are pinned to their own tenant; role `user` sees only the accounts they hold access grants on. The **Directory** page manages tenants, users and accounts, hosts the password change and admin reset forms, and exposes the tenant IDs that report calls need (billing accounts, parties and access grants are API-only). **Reports** covers CDRs, summaries, payments, charges, low-balance, live calls and call quality (QoS with optional SLO targets); **Scheduled reports** lists the recurring report schedules and their downloadable artifacts. Admins also get the **Network** group: **Rates** (catalogue rate card), **Routes** (dial plan, LCR candidates and trunks), **SBC policy** (barring rules and trunk limits), **Inventory** (product, service and resource specifications and instances with their lifecycles), **Mobile** (SIM/eSIM/MSISDN inventory, RICA state, wholesale pools, MNO adapter health, carrier operations, bundle/OOB caps and wholesale settlements) and **FTTx** (FTTH/FTTP/FTTB/FTTC/FTTN/FTTA access lines, FNO operations, tariff cards, assurance and wholesale reconciliation), the **Telemetry** group with **Call quality**, and the **Assurance** group with **Operations** (incidents, problems and the CMDB) and **Legal holds** (POPIA holds across every retention context). Every page is backed by an admin-only HTTP facade; the gRPC APIs (`PutRate`, `PutRule`/`PutLcrRoute`/`PutTrunk`, SBC policy calls) remain available for automation.

The console reads money in integer minor units (1/10000 of a currency unit), shows rates with six decimals, and renders all timestamps in UTC.

## Mobile and wholesale (MVNE/MVNA/MVNX)

Tenants are classified `mvna`, `mvne` or `mvno`. The mobile stack spans four services:

- **Catalogue** owns SIM card, eSIM profile and MSISDN inventory (with MNP port-in state), mobile orders gated on a verified unexpired RICA record, and per-service mobile rates (voice, SMS, data, VAS with zone and time-of-day dimensions).
- **Identity** owns RICA verifications (document numbers are masked and hashed, never stored), MVNA wholesale commitments and MVNO allocations, and turnkey MVNX tenant onboarding.
- **Charging** meters voice, SMS and data against prepaid allowance buckets (priority order, rollover with optional cap) before the wallet, and enforces per-subscriber out-of-bundle spend caps.
- **MNO gateway** (`:50072` gRPC, `:50074` console HTTP) runs durable carrier operations through per-`mno_code` adapters with idempotency keys, retries, circuit breakers, dead-lettering, carrier callbacks and usage feeds.
- **Billing** turns retail usage into wholesale settlement statements at the MVNO's wholesale rate, records host-MNO invoice summaries, and exposes both through the console facade (`:50075`).

The **Network → Mobile** console page surfaces inventory, RICA state, wholesale pools, adapter health, the carrier-operation inbox, bundle and OOB controls, the billing period ledger and invoice detail, and wholesale settlement totals, host-MNO invoices and settlement rebuild/detail. **Network → FTTx** covers fixed-access lines (ONT/CPE, OLT/splitter, cabinet/node/antenna, VLANs, premises), the FNO operation inbox and adapter health, FTTx tariff cards with recurring rentals, per-access assurance, and FNO invoice/settlement reconciliation; rental billing runs from the console or the optional `BILLING_FTTX_RENTAL_INTERVAL` ticker. Administration details are in [`docs/admin-guide.md`](docs/admin-guide.md).

## Production deployment

The production shape is a single host running Docker Compose. Two edge modes are supported; pick the one that matches the host.

**Mode 1 — Caddy owns 80/443 (default).** Caddy terminates TLS, serves the console and proxies the `/api/*` prefixes:

```sh
cp deploy/.env.production.example deploy/.env.production
chmod 600 deploy/.env.production   # fill in every value
make prod-config                   # validate the merged compose file
make prod-up                       # build, start, wait for health
```

**Mode 2 — shared nginx owns 80/443.** Use this when the host already terminates TLS for other sites. Caddy is disabled and the console plus the six API facades publish on loopback for the host nginx to proxy:

```sh
make prod-edge-config              # validate docker-compose.ofcf-edge.yml
make prod-edge-up                  # build, start, wait for health
```

Install [`deploy/nginx/ofcf.hostedservices.cloud.conf`](deploy/nginx/ofcf.hostedservices.cloud.conf) into `/etc/nginx/sites-enabled` and issue its origin certificate first. When Cloudflare proxies the name, issue with DNS-01 (`--dns dns_cf`) because HTTP-01 is answered by Cloudflare, not the origin.

Only the edge (Caddy 80/443, or the host nginx), Kamailio SIP signalling, the two rtpengine media ranges (`UDP 30000-30100` and `30101-30201`) and the FreeSWITCH RTP range (`UDP 16384-16484`) are published. Databases, brokers and gRPC APIs stay on an internal `data` network, containers get `no-new-privileges`, and secrets come from the env file.

rtpengine anchors the SDP of every authorised call (media NAT and SDP topology hiding). Two relays run: Kamailio balances new calls across them and fails over when one dies, though in-progress call media does not migrate. FreeSWITCH is the media/B2BUA behind them. Point a trunk's `target_uri` at `sip:freeswitch:5080`; set `FREESWITCH_CARRIER_*` to bridge calls to a carrier, and leave it unset to fail closed with `404 No Route`. Rates live in `catalogue`, while dial plan, LCR candidates and trunks live in `routing`; both are managed from the console's admin-only **Network** pages or their HTTP facades.

The full procedure — first-run bootstrap, both edge modes, the media plane, backups and restores, secret rotation, upgrades, security posture and known gaps (no transcoding policy, relay HA covers new calls only, plain SMTP, single host) — is in [`docs/production-runbook.md`](docs/production-runbook.md).

## Configuration

Service configuration is environment-driven; see [`docker-compose.yml`](docker-compose.yml) for every service's variables and default addresses. No `.env` file is required for the development stack. Replace the `dev-only` secrets, webhook secret, DSNs and signing keys before using any of it outside local development.

PostgreSQL databases are created by [`ops/postgres-init.sql`](ops/postgres-init.sql) on the first initialization of the `pgdata` volume only. If an existing volume predates a database, either create it explicitly, for example:

```sh
docker exec omni-fon-postgres-1 createdb -U postgres reports_sched
docker exec omni-fon-postgres-1 createdb -U postgres notifications
```

or remove the old volume with `docker volume rm omni-fon_pgdata` and start again (this deletes all local data).

Host-side Go tests connect to the broker at `kafka:9092`, as advertised by the container. Add this entry to `/etc/hosts` so those tests can resolve the broker:

```text
127.0.0.1 kafka
```

## Compliance and retention

Data classes are declared in [`docs/compliance/data-classification.json`](docs/compliance/data-classification.json) and validated by `make compliance`; the clean-room policy is audited by `make cleanroom`. Runtime pruning deletes each class at its documented period, including Kafka topic retention and the ClickHouse reports TTL, and honours class-scoped legal holds. Identity account-closure runs are recorded in `retention_runs`, and `RETENTION_INTERVAL=0` disables the Postgres pruners (and the report-artifact prune). The operator procedure is in [`docs/compliance/runbooks/retention-legal-hold.md`](docs/compliance/runbooks/retention-legal-hold.md).

## Tests and checks

Run these with the stack up and `COMPOSE_PROJECT_NAME=omni-fon` set:

```sh
make compliance    # data-classification validator
make cleanroom     # blocking clean-room audit, writes artifacts/cleanroom/
make apicheck      # OpenAPI contracts vs registered routes
make api-check     # apicheck, then generated console types vs the specs
make test          # compliance + cleanroom + apicheck, then every service's go vet and go test
make smoke         # end-to-end smoke test
make console-build # typecheck and production bundle of the operator console
```

`make test` requires the running stack because service tests use real PostgreSQL and Kafka. `make cleanroom` exits `1` on findings and `2` on policy or I/O errors; reports are written under `artifacts/cleanroom/` and are not committed.

To regenerate all gRPC stubs after changing a `.proto` file:

```sh
make protoc
```

The Makefile expects `protoc`, `protoc-gen-go` and `protoc-gen-go-grpc` in `/root/go/bin`.

## Optional gVisor sandbox

An opt-in runtime override sandboxes the payments webhook processor with gVisor on a host where `runsc` is installed:

```sh
make up-gvisor
make check-gvisor
make smoke-gvisor
make down-gvisor
```

The default stack and CI use runc; the positive-path gVisor check is a manual gate. See [`docs/security/gvisor-runtime-hardening.md`](docs/security/gvisor-runtime-hardening.md).

## Day-to-day operations

```sh
make logs    # follow all container logs
make down    # stop and remove containers (named volumes are kept)
```

Health status must be read with `docker inspect --format '{{.State.Health.Status}}' <container>`; `docker compose ps --status healthy` reports no rows on some Compose versions.

## Documentation

- [`docs/master-plan.md`](docs/master-plan.md) — feature inventory, architecture, technology choices and roadmap
- [`docs/production-runbook.md`](docs/production-runbook.md) — single-host production deploy, both edge modes, backups, rotation and known gaps
- [`api/openapi/`](api/openapi/) and [`docs/api/`](docs/api/) — the console-facing HTTP contracts and their semantics (change audit, call quality, ITIL, TMF mappings, SBC policy)
- [`ops/rtpengine/README.md`](ops/rtpengine/README.md) — media relay design, Kamailio integration, HA scope and ports
- [`ops/freeswitch/README.md`](ops/freeswitch/README.md) — media/B2BUA config tree, carrier gateway and env rendering
- [`docs/compliance/`](docs/compliance/) — data classification, POPIA control pack, retention and clean-room policy/audit guide
- [`docs/governance/`](docs/governance/) — contribution, release, onboarding and RFC material
- [`AGENTS.md`](AGENTS.md) — implementation status and repository conventions

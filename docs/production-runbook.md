# Production runbook

Single-host Docker Compose deployment with TLS at the edge. This is the
supported production shape for Omni-Foní today; it is not an HA topology.

## What runs where

```
internet
   │  80/443                    ┌──────────────┐
   ├───────────────────────────▶│ caddy (edge) │──▶ console:8080 (static React)
   │                            │  TLS + proxy │──▶ identity:50056  (/api/identity)
   │  5060/udp,tcp              │              │──▶ reports:50062   (/api/reports)
   └───────────────────────────▶│  kamailio    │
                                └──────────────┘
        data network (internal, no published ports)
        postgres · clickhouse · kafka · valkey · jaeger · mailpit(dev profile)
        catalogue · charging · switching · mediation · billing · payments
        routing · sbc · fraud · reconciliation · notifications · reports · identity
```

- Only Caddy (80/443), Kamailio SIP signalling (5060) and the FreeSWITCH RTP
  range (UDP 16384-16484) are published.
- Every API, database, broker and collector is on the `data` network with
  `internal: true`, so containers cannot reach the internet from there and the
  host cannot reach their ports.
- The console is a static bundle. It calls same-origin `/api/identity/*`,
  `/api/reports/*`, `/api/catalogue/*`, `/api/routing/*`, `/api/sbc/*`,
  `/api/compliance/*`, `/api/charging/*`, `/api/mnogateway/*`,
  `/api/billing/*` and `/api/payments-admin/*`; the edge strips the prefix. Keep `deploy/Caddyfile`,
  `apps/console/vite.config.ts` and `apps/console/src/api.ts` in sync.

## Prerequisites

- Linux host with Docker Engine 24+ and Compose v2.24+ (`!override`/`!reset`
  merge tags are used by the prod overlay).
- A DNS name with A/AAAA records pointing at the host.
- Inbound TCP 80 and 443 (ACME + console), UDP/TCP 5060 (SIP) and UDP
  16384-16484 (FreeSWITCH RTP).
- 4 vCPU / 8 GB RAM / 50 GB SSD minimum for a small operator; ClickHouse and
  Kafka grow with CDR volume.
- NTP. All timestamps, periods and schedules are UTC.

## First deploy

The repo ships two edge modes. Pick one.

### Mode 1 — Caddy owns the edge (default, `make prod-up`)

Caddy binds 80/443 and obtains its own Let's Encrypt certificate. Use this on a
dedicated host where nothing else listens on 80/443.

```bash
git clone https://github.com/ernestkm/Omni-Foni.git && cd Omni-Foni
cp deploy/.env.production.example deploy/.env.production
chmod 600 deploy/.env.production
# fill every blank; generate secrets with: openssl rand -base64 32
$EDITOR deploy/.env.production

make prod-config     # render + validate the merged compose file
make prod-up         # build images, start, wait for health
```

### Mode 2 — shared nginx owns 80/443 (`docker-compose.ofcf-edge.yml`)

Use this when the host already runs nginx on 80/443 for other vhosts (the
`*.hostedservices.cloud` box does). Caddy is disabled; the console and the four
API facades publish on loopback and nginx terminates TLS.

```bash
cp deploy/.env.production.example deploy/.env.production
chmod 600 deploy/.env.production
$EDITOR deploy/.env.production      # fill every blank as above

# 1. Issue the origin certificate (Cloudflare is proxying, so use DNS-01).
~/.acme.sh/acme.sh --issue --dns dns_cf \
  -d ofcf.hostedservices.cloud --keylength ec-256

# 2. Install the nginx vhost and reload.
ln -s "$PWD/deploy/nginx/ofcf.hostedservices.cloud.conf" \
      /etc/nginx/sites-enabled/ofcf.hostedservices.cloud
nginx -t && nginx -s reload

# 3. Start the stack without Caddy.
docker compose --env-file deploy/.env.production \
  -f docker-compose.yml -f docker-compose.prod.yml \
  -f docker-compose.ofcf-edge.yml up -d --build
```

The vhost proxies `/api/identity`, `/api/reports`, `/api/catalogue`,
`/api/routing`, `/api/sbc`, `/api/compliance`, `/api/charging`,
`/api/mnogateway`, `/api/billing` and `/api/payments-admin` to
`127.0.0.1:5005x`/`5006x`/`5007x` and
everything else to the console on `127.0.0.1:8080`. Keep
`deploy/nginx/ofcf.hostedservices.cloud.conf`, `docker-compose.ofcf-edge.yml`,
`apps/console/vite.config.ts` and `apps/console/src/api.ts` in sync.

### DNS / Cloudflare

The template ships with the production name `ofcf.hostedservices.cloud`:
`CONSOLE_HOST=ofcf.hostedservices.cloud`,
`CONSOLE_PUBLIC_URL=https://ofcf.hostedservices.cloud` and
`ACME_EMAIL=admin@hostedservices.cloud`. Point an `A` (and `AAAA` if you have
one) record for that name at the host's public IP. With the Cloudflare proxy
(orange cloud) on, set SSL/TLS to **Full (strict)** once the origin certificate
is installed; while testing the first ACME issuance, **Full (non-strict)** avoids
handshake errors, and a temporary grey-cloud (DNS-only) record lets Caddy/HTTP-01
reach the origin directly. For a throwaway local trial use
`CONSOLE_HOST=localhost`; Caddy then issues a self-signed internal certificate
and the browser will warn.

Create the first operator (only works while the users table is empty; later
calls return 409):

```bash
curl -fsS https://$CONSOLE_HOST/api/identity/bootstrap \
  -H 'content-type: application/json' \
  -d '{"tenant_name":"Acme Telecom","email":"ops@example.com","password":"<strong-password>"}'
```

Then open `https://$CONSOLE_HOST/`, sign in, and use **Directory** to add
tenants, accounts and users. Admins manage **Rates** (Catalogue) and
**Routes** (dial plan + LCR + trunks) directly in the console; both pages are
backed by admin-only HTTP facades on the catalogue and routing services. The
gRPC APIs (`PutRate`, `PutRule`/`PutLcrRoute`/`PutTrunk`) remain available for
automation.

### Media plane (FreeSWITCH)

`freeswitch` is a media/B2BUA hop behind Kamailio, not a rate or route engine.
To send calls to it, create a trunk and an LCR candidate in **Routes**:

- trunk `target_uri = sip:freeswitch:5080`, enabled
- an LCR route whose `prefix` matches the dialled number and points at that trunk

Kamailio then relays the INVITE to FreeSWITCH on the private `sip` network and
FreeSWITCH bridges it to the carrier gateway. Fill the carrier variables in
`deploy/.env.production` (`FREESWITCH_CARRIER_HOST` plus credentials); without
them the dialplan answers `404 No Route`, so a misconfigured trunk fails closed.

Required production values (the overlay refuses to render without them):

```bash
FREESWITCH_EXTERNAL_IP=<host public IP>       # advertised in SDP
FREESWITCH_DEFAULT_PASSWORD=<random>          # directory password
FREESWITCH_ESL_PASSWORD=<random>              # event socket, loopback only
```

RTP is published on UDP 16384-16484 (101 ports, about 25 bridged calls at four
ports each). Open that range in the host firewall and in any cloud security
group. The session guardrail is `FREESWITCH_MAX_SESSIONS` (default 100 sessions
= two per call) with `FREESWITCH_SESSIONS_PER_SECOND` (default 30); widen the
RTP range before raising the cap, and keep the carrier codec list a subset of
the negotiated codecs to avoid per-packet transcoding. See
`ops/freeswitch/README.md` for the capacity and transcoding policy and the full
variable list. The media relays reclaim silent streams after
`RTPENGINE_TIMEOUT` (default 60 s); `ops/rtpengine/README.md` documents the
failover boundaries.

### Reusing a development volume

`ops/postgres-init.sql` only runs on an empty data directory, and the Postgres
role password is set at init time. If the volumes predate this deployment:

```bash
# either start clean
docker compose -f docker-compose.yml -f docker-compose.prod.yml down -v
# or rotate the role password to match the env file
docker exec -it omni-fon-postgres-1 psql -U postgres \
  -c "ALTER ROLE postgres PASSWORD '<POSTGRES_PASSWORD>';"
```

Creating a missing database on an existing volume:

```bash
docker exec omni-fon-postgres-1 createdb -U postgres reports_sched
```

## Day-2 operations

```bash
make prod-ps                 # container state
make prod-logs               # tail all logs (nginx-style JSON from services)
docker inspect --format '{{.State.Health.Status}}' omni-fon-postgres-1
```

`docker compose ps --status healthy` returns nothing on some Compose builds;
use `docker inspect` as above.

Health endpoints: the console answers `GET /` on its private port; identity and
reports are only reachable through the edge. Use
`https://$CONSOLE_HOST/api/identity/me` (requires a bearer token) as a
synthetic check.

Restart policies are `unless-stopped`; log rotation is 10 MB × 5 per container.
Jaeger is internal only (`docker compose exec` or an SSH tunnel to 16686).

## Backups

```bash
make prod-backup             # ./backups/postgres-<ts>.sql.gz + ClickHouse BACKUP
BACKUP_DIR=/srv/backups bash ops/backup.sh
```

- Postgres is the money source of truth (billing, payments, charging ledger,
  identity, schedules, notification outbox). `ops/backup.sh` runs `pg_dumpall`,
  which includes roles and every database.
- ClickHouse `reports` is derived analytics; the script uses
  `BACKUP DATABASE reports TO Disk('backups', ...)`, which writes into the
  `./backups` bind mount declared by `docker-compose.prod.yml`.
- Local dumps older than 14 days are pruned. Copy dumps off-host (object
  storage, another machine) — a backup on the same disk is not a backup.
- ClickHouse ingestion is forward-only, so restoring `reports` to an older
  point loses the CDRs produced after that point. Re-ingestion from Kafka is
  only possible while the topics still retain the records.

### Restore Postgres

```bash
make prod-down
docker compose --env-file deploy/.env.production \
  -f docker-compose.yml -f docker-compose.prod.yml up -d postgres
gunzip -c backups/postgres-<ts>.sql.gz | \
  docker exec -i omni-fon-postgres-1 psql -U postgres
make prod-up
```

`pg_dumpall` includes `CREATE ROLE`/`CREATE DATABASE`; restoring into a
non-empty cluster emits "already exists" notices. For a clean restore start
from a fresh `pgdata` volume.

### Restore ClickHouse

```bash
docker exec -it omni-fon-clickhouse-1 clickhouse-client \
  --user omnifoni --password "$CLICKHOUSE_PASSWORD" \
  --query "RESTORE DATABASE reports FROM Disk('backups', 'reports-<ts>')"
```

## Secret rotation

| Secret | Where | Rotation |
| --- | --- | --- |
| `PAYMENTS_WEBHOOK_SECRET` | gateway + `deploy/.env.production` | rotate in the gateway first, update env, `make prod-up`; webhook events signed with the old key are rejected during the overlap |
| `REPORTS_ARTIFACT_SIGNING_SECRET` | env only | replace, `make prod-up`; previously emailed links stop working |
| `POSTGRES_PASSWORD` | env + role | `ALTER ROLE postgres PASSWORD ...`, update env, `make prod-up` |
| `CLICKHOUSE_PASSWORD` | env + ClickHouse user | `ALTER USER omnifoni IDENTIFIED BY ...`, update env, `make prod-up` |
| TLS certificate | Caddy | automatic; certificates live in the `caddy_data` volume |

Keep `deploy/.env.production` at mode 600 and out of version control
(`.gitignore` covers it).

## Upgrades and rollback

```bash
git fetch && git checkout <tag>
make prod-config
make prod-up                 # rebuild changed images, rolling restart
```

Rollback is the previous tag plus `make prod-up`. Database schema changes in
this repo are still `CREATE TABLE IF NOT EXISTS`; there are no down migrations,
so take a backup before an upgrade that touches schema. Image tags are not
pinned per release yet — record `git rev-parse HEAD` with each deployment.

## Security posture

- TLS 1.2/1.3 with HSTS, CSP, `X-Frame-Options: DENY`, `nosniff`,
  `Referrer-Policy: no-referrer`, no `Server` header.
- No database or gRPC port is published; backends sit on an internal network.
  FreeSWITCH publishes only RTP; its SIP port (5080) and ESL (8021) stay
  private.
- Containers run with `no-new-privileges`; images are the upstream official
  ones plus locally built Go services.
- Console session tokens live in `sessionStorage` (cleared when the tab
  closes); the selected tenant is in `localStorage`.
- Identity supports email password reset (set `IDENTITY_SMTP_ADDR`), TOTP MFA and optional OIDC SSO; there is no account lockout or just-in-time SSO provisioning.
  Put SSO/MFA in front of it before exposing it to many operators.
- Reports/identity rate limiting is not implemented; Caddy does not ship a
  rate-limit directive. Add a WAF/reverse proxy in front for untrusted exposure.

## Known gaps (be honest with the operator)

- **Single FreeSWITCH.** It anchors media and bridges to one carrier gateway
  with no HA and no registrations; calls fail closed when the carrier gateway
  is unset. Codec choice and session capacity are now bounded by policy
  (`FREESWITCH_MAX_SESSIONS`, RTP range), but there is no automatic transcoding
  offload. See `ops/freeswitch/README.md`.
- **SIP transport only.** Kamailio terminates 5060; TLS/SIPS and registrations
  are not configured.
- **Notifications SMTP.** `net/smtp` upgrades opportunistically with STARTTLS
  and authenticates with PLAIN when credentials are set; a relay that offers
  neither works only on a trusted internal network.
- **Single host.** No HA, no broker replication, no cross-host DR. Kafka,
  ClickHouse and Postgres run with single-node settings.
- **gVisor hardening is opt-in** (`make up-gvisor`) and must be validated on a
  runsc-enabled host; the prod overlay does not enable it.
- **Report ingestion is forward-only** and there is no CDR backfill tool.

## Troubleshooting

| Symptom | Check |
| --- | --- |
| Caddy serves a certificate error | DNS for `CONSOLE_HOST`, ports 80/443, `docker compose logs caddy` |
| Console loads, login 401 | identity healthy, `POSTGRES_PASSWORD` matches the volume, `docker compose logs identity` |
| Console loads, reports 403 | your role is `user` or the admin request is missing `tenant_id` |
| Reports 503 | upstream reports/charging/payments/clickhouse down; check `reports` logs |
| Money totals drift | reconciliation logs and `reconciliation.drift` topic; the period ledger is maintained transactionally with invoice lines |
| Emails never arrive | `NOTIFICATIONS_SMTP_ADDR`, relay ACLs; the outbox retries with backoff and marks terminal failures `failed` |
| Calls reach FreeSWITCH but no audio | `FREESWITCH_EXTERNAL_IP` must be the host public IP; UDP 16384-16484 open end to end |
| FreeSWITCH answers `404 No Route` | `FREESWITCH_CARRIER_HOST` unset or the carrier gateway failed to load; check `docker compose logs freeswitch` |
| FreeSWITCH never receives the INVITE | the LCR trunk's `target_uri` must be `sip:freeswitch:5080` and enabled |
| `no_route` denials on calls | Routing has no enabled LCR candidate for the destination |

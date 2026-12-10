# Runtime POPIA Retention Pruning and Account-Closure Deletion

Status: proposed for implementation after approval (2026-12-10)

Phase 4 slice five. Enforces the retention periods already declared in
`docs/compliance/data-classification.json` at runtime, with a DB-backed legal
hold interlock, and adds the identity account-closure deletion workflow.
This is engineering design, not legal advice.

## Decisions taken

- Scope: every `fixed_days` class plus the `until_account_closure` identity
  workflow (`until_deleted` classes are untouched).
- Legal hold: a DB-backed `legal_holds` table in each owning Postgres database,
  checked by every Go pruner before each class run.
- Broker/ClickHouse stores: native retention (Kafka `retention.ms`, ClickHouse
  TTL) instead of application deletes.

## Global constraints

- Only terminal or expired rows are deleted, and only when older than the
  class period: never an in-flight call, an active session, an unreleased
  reservation, or a row an open record still references.
- An active hold for a class pauses that class entirely (conservative
  over-preservation, never under-preservation). Holds are never bypassed by a
  dry run or an interval.
- Native retention cannot consult the Postgres hold table. The hold procedure
  therefore also pauses the affected native targets (`ALTER TABLE ... REMOVE
  TTL` / restore after release; Kafka topic `retention.ms` override) and the
  runbook states this explicitly.
- Logs carry counts, class ids, table names and durations only: no personal
  data, no row contents.
- Deletes are batched (`LIMIT`), oldest first, repeated until fewer than one
  batch remains, so a large backlog never holds one long lock.
- Every pruner is idempotent and safe to rerun; a dry run performs only
  `SELECT count(*)`-style planning and never mutates.
- Financial records keep the manifest period (2555 days = 7 years); nothing
  else may delete them earlier, and the pruner may only touch rows past it.
- No personal data leaves its store: deletion is in place, with no export.
- Existing behavior is preserved when retention is disabled
  (`RETENTION_INTERVAL=0`): the deployment behaves exactly as today.

## Shared pruner module: `services/retention`

A new sibling Go module `omnifoni/retention` (like `dbmigrate`), imported with
a `replace` and a Dockerfile `COPY retention/` by every service that prunes.

- `type Class struct { ID string; Days int; Steps []Step }` where
  `Step{Name string; SQL string; Args func(now, before) []any}` describes one
  ordered delete (children before parents).
- `Run(ctx, db, holds, class, opts) (Counts, error)`:
  1. reads active holds: `SELECT 1 FROM legal_holds WHERE class_id=$1 AND
     released_at IS NULL AND (storage_target IS NULL OR storage_target=$2)`;
  2. if held: returns `Skipped: held` without deleting;
  3. if dry run: counts candidate rows per step and returns them;
  4. otherwise loops batches per step, deleting `LIMIT $batch` oldest-first,
     logging each batch count.
- `Options{Interval, BatchSize, DryRun}` parsed from
  `RETENTION_INTERVAL` (default `1h`, `0` disables), `RETENTION_BATCH_SIZE`
  (default 1000), `RETENTION_DRY_RUN` (default false).
- A hold-aware ClickHouse/Kafka target is documented as an operator pause, not
  a Go step.

## Legal holds

Forward-only migration per owning Postgres context (mediation, charging,
billing, payments, fraud, sbc, notifications, reports_sched, identity):

```sql
CREATE TABLE legal_holds (
  hold_id        bigserial PRIMARY KEY,
  class_id       text NOT NULL,
  storage_target text,
  reference      text NOT NULL,
  reason         text NOT NULL,
  started_at     timestamptz NOT NULL DEFAULT now(),
  released_at    timestamptz,
  created_by     text NOT NULL
);
CREATE INDEX legal_holds_active ON legal_holds (class_id, storage_target)
  WHERE released_at IS NULL;
```

Holds are managed by SQL per the runbook (`docs/compliance/runbooks/
retention-legal-hold.md`); no HTTP surface is added in this slice. Data class
`legal_hold_record` is added to the manifest as configuration-like metadata
(until_deleted, no personal fields beyond `created_by`).

## Postgres pruning by service

Periods are code constants matching the manifest; existing
`REPORTS_SCHED_RETENTION_DAYS` remains the artifact override.

- **mediation** (`cdr`, 90d): `cdrs` by `created_at` (or the CDR start
  timestamp if present). Downstream dedup stays safe: billing dedups by
  `call_id`, reports by `ReplacingMergeTree`.
- **charging** (`charging_session` 90d, `charging_financial` 2555d):
  `sessions` by `started_at` when older than 90d; `ledger` by its charge
  timestamp after 2555d; `accounts` only when `balance_minor=0`,
  `credit_limit_minor=0` and no ledger/session activity within 2555d. Current
  balances live in `accounts`, so past-window ledger deletion never changes a
  live balance.
- **billing** (`billing_financial`, 2555d): `invoice_lines` by period
  (first day of `period` older than 2555d), then `cdr_period_totals`.
- **payments** (`payment`, 2555d): `payments` by `created_at`.
- **identity** (`identity_session`, 1d): `sessions` by `expires_at`.
- **fraud** (`fraud_security`, 365d): `alerts`, `processed_cdrs`,
  `reservations`, `daily_usage` (children first, by their timestamps).
- **sbc** (`sbc_security`, 30d): `auth_failures` by `occurred_at`;
  `active_calls` only rows older than 30d (stale leftovers).
- **notifications** (`notification_outbox`, 90d): `outbox` rows in terminal
  state (`sent|failed`) by `created_at`.
- **reports_sched** (`report_artifact`, 90d): existing `PruneArtifacts`, now
  routed through the hold-aware module.

Each service runs the pruner from its own ticker (the reconciliation `Sweep`
pattern) alongside its existing boot wiring.

## Native retention

- **Kafka** (`cdr`): switching and mediation ensure `cdrs.raw` and
  `cdrs.normalized` at boot with `retention.ms=7776000000` (90 days),
  idempotently (ignore `TopicAlreadyExists`). Broker defaults are untouched.
- **ClickHouse** (`cdr`): reports applies idempotently
  `ALTER TABLE reports.cdrs MODIFY TTL started_at + INTERVAL 90 DAY DELETE`.
  A hold on `cdr` requires the operator to remove the TTL (and the Kafka
  override) for the hold period; the runbook documents both commands and the
  restoration.

## Account-closure deletion (identity)

A hold-aware job in identity (`POST /retention/run` admin-only for an on-demand
run, plus the periodic ticker) processes billing accounts in the terminal
`closed` state whose `effective_to` is older than
`IDENTITY_CLOSURE_GRACE_DAYS` (default 30):

1. delete `account_access` rows for the account;
2. delete the `accounts` row (cross-context customers keep their own copies);
3. delete the `billing_accounts` row;
4. delete `parties` with no remaining party roles, accounts or billing links
   (and their `party_roles`);
5. delete `commission_rules` whose `effective_to` is before the closure;
6. a tenant is deleted only when it has no remaining users, accounts,
   parties or child tenants; a user only when it is the last member of such a
   tenant (otherwise the user keeps login access).

Each run writes one `retention_runs` row (class, counts, started/finished,
dry-run flag, error) and never logs deleted values. A hold on `identity`
pauses the whole job.

## Observability and operations

- Per run: one structured log line per class with counts, skipped/held, and
  duration; identity adds `retention_runs`.
- Runbook updates: hold insert/release SQL, native-target pause/restore,
  closure grace and manual run, dry-run rollout, and rollback
  (`RETENTION_INTERVAL=0`).

## Tests

- Shared module: hold pause, dry-run counts, batch loop, stop on short batch,
  error propagation, oldest-first ordering, disabled interval.
- Each service: seeded old/new/active rows prove exactly the eligible rows are
  deleted, an active hold deletes nothing, a released hold resumes, reruns are
  no-ops, and no active row is touched.
- Kafka: topic created with the retention config; second ensure is a no-op.
- ClickHouse: TTL applied idempotently and visible in `system.tables`.
- Identity: closed account past grace is removed with its grants and orphan
  party, an open account or a grace-period account is untouched, a held run
  deletes nothing, a user shared with another tenant survives, and a dry run
  deletes nothing.
- Compliance: manifest `enforcement_status` moves to enforced only for classes
  with a runtime job, `make compliance` passes, and the runbook matches.

## Delivery

Two gated commits, each green on its own:

1. `feat(retention): prune data classes at their declared retention`:
   shared module, hold migrations, Postgres pruners, Kafka/ClickHouse native
   retention, manifest/runbook updates.
2. `feat(identity): delete closed accounts after the grace period`:
   closure job, `retention_runs`, admin run route and its tests.

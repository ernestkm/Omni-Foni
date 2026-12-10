# Retention and legal-hold runbook

Status: engineering-ready draft. This runbook is not legal advice.

## Retention kinds

- `fixed_days`: retain for the declared number of days. Every `fixed_days`
  class now has a runtime pruner or native store retention (see below).
- `until_deleted`: retain until an operator or customer deletes the record.
  There is no prune job for these classes.
- `until_account_closure`: retain until the account-closure process completes.
  Identity enforces it through the closure job described in
  [Account-closure deletion](#account-closure-deletion-identity).

## Runtime pruners

Every pruner uses the shared `services/retention` module: it checks the active
holds for its class, deletes only rows older than the class period, oldest
first, in bounded batches, and is idempotent. It never prunes a live identity
session, an unreleased charging session, a fresh active call, or a row an open
record still references. Fraud `reservations` have no released flag, so they
are pruned purely by age (365 days); by then an unreleased row is an orphan.
SBC `active_calls` rows are pruned only once older than 30 days, which assumes
no call lives that long. Logs carry counts, class ids, table names, and
durations only.

| Class | Service / database | Rows pruned | Period |
| --- | --- | --- | --- |
| `cdr` | mediation / mediation | `cdrs` by arrival time | 90 days |
| `charging_session` | charging / charging | `sessions` by start time | 90 days |
| `charging_financial` | charging / charging | `ledger`; zero-balance/zero-credit `accounts` with no activity in the window | 2555 days |
| `billing_financial` | billing / billing | `invoice_lines`, then `cdr_period_totals` | 2555 days |
| `payment` | payments / payments | `payments` | 2555 days |
| `fraud_security` | fraud / fraud | `alerts`, `processed_cdrs`, `reservations`, `daily_usage` | 365 days |
| `sbc_security` | sbc / sbc | `auth_failures`; stale `active_calls` | 30 days |
| `notification_outbox` | notifications / notifications | terminal (`sent`/`failed`) `outbox` rows | 90 days |
| `identity_session` | identity / identity | expired `sessions` | 1 day |
| `report_artifact` | reports / reports_sched | `report_artifacts` | 90 days (`REPORTS_SCHED_RETENTION_DAYS`) |

The `identity` class is not a fixed-days pruner: it is enforced by the
account-closure job in its own section below.

Native retention for `cdr` (the stores cannot read the hold table):

- Kafka `cdrs.raw` and `cdrs.normalized` carry `retention.ms=7776000000`
  (90 days), ensured and reconciled at boot by switching and mediation.
- ClickHouse `reports.cdrs` carries
  `TTL toDateTime(started_at, 'UTC') + INTERVAL 90 DAY DELETE`, applied
  idempotently by reports.

## Configuration

Retention-related environment variables (the same names on every service that
prunes; `RETENTION_KAFKA_HOLD` is read by switching and mediation at boot):

| Variable | Default | Meaning |
| --- | --- | --- |
| `RETENTION_INTERVAL` | `1h` | Ticker period. `0` disables all Go pruning in that process, including report-artifact pruning. |
| `RETENTION_BATCH_SIZE` | `1000` | Rows per delete statement. Must be positive. |
| `RETENTION_DRY_RUN` | `false` | Count candidates without deleting. Holds are still honoured. |
| `RETENTION_KAFKA_HOLD` | `false` | `1`/`true`/`yes` makes switching and mediation skip Kafka retention reconciliation at boot. |
| `IDENTITY_CLOSURE_GRACE_DAYS` | `30` | Identity only. A closed billing account is deleted once its `effective_to` is older than this many days. Non-negative integer; invalid values fail boot. |

`REPORTS_SCHED_RETENTION_DAYS` (reports, default `90`) overrides the
`report_artifact` period. Invalid values fail boot rather than deleting with
the wrong bounds. Each service reads its own environment, so set the variables
on every pruning process (compose service environment or deployment env).

`RETENTION_INTERVAL=0` also disables report-artifact pruning: before this
slice the artifact prune ran hourly regardless. With `0`, artifacts accumulate
until the interval is restored.

## Legal holds

An active row pauses the whole class in that database. The pruner checks
`class_id` and `released_at IS NULL`; `storage_target` is operator metadata
and does not narrow the check (hold rows are class-scoped).

Place a hold in every Postgres database that runs a pruner for the class. The
manifest's `legal_hold_record` class lists all nine: mediation, charging,
billing, payments, fraud, sbc, notifications, reports_sched, and identity. For
example, a `cdr` hold goes into the mediation database (and the operator also
pauses the native Kafka/ClickHouse targets below).

Use a non-personal reference (a matter, case, or ticket id), not a subject's
name, number, or email.

```sql
-- place a class-wide hold
INSERT INTO legal_holds (class_id, storage_target, reference, reason, created_by)
VALUES ('cdr', NULL, 'LH-2026-001', 'Litigation hold: matter 2026-001', 'counsel')
RETURNING hold_id;

-- list active holds
SELECT hold_id, class_id, storage_target, reference, started_at
FROM legal_holds
WHERE released_at IS NULL
ORDER BY hold_id;

-- release a hold (keep the row for the record; never delete it)
UPDATE legal_holds
SET released_at = now()
WHERE hold_id = 42 AND released_at IS NULL;
```

`storage_target` may name the affected store (for example
`clickhouse/reports/cdrs`) for the operator's records, but it does not filter
the Go hold check. A hold is never bypassed by a dry run or by the interval.
Place the hold before the retention period elapses: a hold cannot restore rows
already pruned.

## Native targets: pause and restore

ClickHouse and Kafka delete on their own and cannot consult `legal_holds`.
Pause them for the hold period.

ClickHouse:

```sql
-- pause
ALTER TABLE reports.cdrs REMOVE TTL;

-- restore (the exact TTL the service applies)
ALTER TABLE reports.cdrs MODIFY TTL toDateTime(started_at, 'UTC') + INTERVAL 90 DAY DELETE;

-- verify
SELECT name, create_table_query FROM system.tables
WHERE database = 'reports' AND name = 'cdrs';
```

Kafka:

1. Set `RETENTION_KAFKA_HOLD=true` on switching and mediation and restart them
   so boot reconciliation leaves the topic override alone.
2. Override both topics (infinite retention):

```sh
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-configs.sh \
  --bootstrap-server localhost:9092 --alter --entity-type topics \
  --entity-name cdrs.raw --add-config retention.ms=-1
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-configs.sh \
  --bootstrap-server localhost:9092 --alter --entity-type topics \
  --entity-name cdrs.normalized --add-config retention.ms=-1
```

3. On release, unset `RETENTION_KAFKA_HOLD` and restore the 90-day override
   (or restart switching/mediation and let boot reconciliation do it):

```sh
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-configs.sh \
  --bootstrap-server localhost:9092 --alter --entity-type topics \
  --entity-name cdrs.raw --add-config retention.ms=7776000000
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-configs.sh \
  --bootstrap-server localhost:9092 --alter --entity-type topics \
  --entity-name cdrs.normalized --add-config retention.ms=7776000000
```

`--delete-config retention.ms` would fall back to the broker default, not to
the 90-day class period. Native deletion runs in the background (Kafka log
segments, ClickHouse merges) and is irreversible: pausing stops future
deletion but restores nothing.

## Account-closure deletion (identity)

`until_account_closure` is enforced by the identity closure job
(`services/identity/closure.go`, ledger migration
`services/identity/migrations/0007_retention_runs.sql`). It runs from the
identity retention ticker (`RETENTION_INTERVAL`) and on demand through
`POST /retention/run`, and it deletes every billing account whose state is
`closed` and whose `effective_to` is older than
`IDENTITY_CLOSURE_GRACE_DAYS`, together with the identity rows that closure
orphans.

The endpoint is admin-only against the identity facade (`:50056`); the optional
body is `{"dry_run": true}`:

```sh
curl -fsS -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{}' \
  http://identity:50056/retention/run
```

The response carries `class` (`identity`), `dry_run`, `held`, `deleted` (counts
per step) and `run_id`. Counts are the only run detail ever stored or logged;
row values are never recorded.

One run is a single transaction, in dependency order:

1. `account_access` grants of the accounts on a closure-target billing account,
   then those `accounts`, then the `billing_accounts` themselves.
2. `customer` party roles belonging to a target party that has no billing
   account left.
3. The target parties that now have no role and no billing account.
4. `commission_rules` whose window ended before the cutoff, only for a tenant
   the earlier steps emptied (a live tenant keeps its commission history).
5. The last user's `sessions`, then that user — only when the user is the
   tenant's only member and created no account, granted no access and created no
   commission rule.
6. The tenant itself, only when no user, account, billing account, party,
   commission rule or child tenant remains. The root tenant is never deleted.

Any error rolls the whole transaction back. Closing a billing account is the
only entry point: an `active` or `suspended` billing account is never a target,
and the grace window is measured from its `effective_to`.

The `identity` legal-hold class interlocks the job like every other pruner: an
active row in `identity.legal_holds` makes the run report `held` and delete
nothing, and a dry run is also blocked by it. See [Legal holds](#legal-holds).

Every run — real, dry or held — appends one `retention_runs` row, so the ledger
is the audit trail of what happened and when:

```sql
SELECT run_id, actor, dry_run, held, deleted, started_at, finished_at, error
FROM retention_runs
ORDER BY run_id DESC
LIMIT 5;
```

Rollback:

- `RETENTION_INTERVAL=0` stops the ticker but **not** `POST /retention/run`; an
  operator can still trigger a run.
- Raise `IDENTITY_CLOSURE_GRACE_DAYS` and restart identity to delay deletion for
  accounts that are already closed. Accounts closed in the meantime are covered
  by the new window too.
- Deleted rows are only recoverable from backups. There is no undelete.
- Place an `identity` hold before the grace window elapses; a hold cannot
  restore rows already deleted.

## Dry-run rollout

1. Deploy with `RETENTION_DRY_RUN=true` (normal interval) and inspect the
   `retention run` log lines: class, held, dry-run flag, per-step counts,
   duration.
2. Compare the counts with the expected backlog and confirm no active or
   in-window rows are counted.
3. Flip `RETENTION_DRY_RUN=false` and restart. The first real run repeats the
   same bounded, oldest-first deletes.

A dry run performs counts only and never mutates; it still reports `held` for
a held class.

## Rollback

- Stop Go pruning: set `RETENTION_INTERVAL=0` and restart the service. This
  also stops report-artifact pruning. Already-pruned rows are not restored;
  backups are the recovery path.
- Restore native retention with the ClickHouse `MODIFY TTL` and Kafka
  `retention.ms=7776000000` commands above. Deleted native data is gone.
- Do not drop `legal_holds` rows to "unhold": set `released_at`, or the record
  of the hold is lost.

## Follow-up work

- `until_deleted` classes (configuration, report schedules, ITIL records,
  released hold records) still have no prune job.

# POPIA Retention and Account-Closure Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Enforce the declared POPIA retention periods at runtime with a DB-backed legal-hold interlock, native Kafka/ClickHouse retention, and a hold-aware identity account-closure deletion workflow.

**Architecture:** A shared `omnifoni/retention` module runs class-scoped, hold-aware, batched deletes from each owning service's ticker. Per-database `legal_holds` tables gate every Go pruner; native broker/ClickHouse retention is paused by the documented hold procedure. Identity gains a closure job that deletes only closed, past-grace billing accounts and their safely orphaned records.

**Tech Stack:** Go, PostgreSQL migrations via `services/dbmigrate`, franz-go (kadm), ClickHouse, existing ticker/Sweep patterns.

**Spec:** `docs/superpowers/specs/2026-12-10-popia-retention-design.md`

## Global Constraints

- Delete only terminal/expired rows past the class period; never in-flight calls, live sessions, unreleased reservations or referenced rows.
- An active hold pauses its whole class; holds are never bypassed.
- Logs carry counts, class ids, tables, durations only; never personal values.
- Batched `LIMIT` deletes, oldest first, repeat until a short batch.
- Idempotent and rerunnable; dry run mutates nothing.
- `RETENTION_INTERVAL=0` disables pruning and preserves today's behavior exactly.
- Financial rows keep 2555 days; live balances and invoices must never change.
- `until_deleted` classes are untouched.
- New Postgres tables are declared in `docs/compliance/data-classification.json` and the storage allowlist in `tools/compliancecheck/main.go`.
- Migration files are forward-only; never edit an applied file.

## Review Focus

- A held class deletes nothing, a released hold resumes, and no active row is ever touched.
- Financial safety: a charging account with balance/activity inside the window survives.
- Closure: a shared user or tenant with other dependents survives; an open account is untouched.
- Native retention is applied idempotently and its hold pause is documented.

---

### Task 1: Shared `services/retention` module

**Files:**
- Create: `services/retention/go.mod`, `retention.go`, `options.go`, `retention_test.go`, `options_test.go`

**Interfaces:**
- `type Step struct { Name, SQL string; Args func(now time.Time) []any }`
- `type Class struct { ID string; Steps []Step }`
- `type Holds interface { Active(ctx context.Context, classID string) (bool, error) }` with a Postgres implementation `SELECT EXISTS(SELECT 1 FROM legal_holds WHERE class_id=$1 AND released_at IS NULL)`.
- `type Options struct { Interval time.Duration; BatchSize int; DryRun bool }`, `ParseOptions(getenv func(string) string) (Options, error)` reading `RETENTION_INTERVAL` (default `1h`, `0` disables), `RETENTION_BATCH_SIZE` (1000), `RETENTION_DRY_RUN` (false).
- `type Result struct { Counts map[string]int64; Held bool; DryRun bool }`
- `Run(ctx context.Context, db DB, holds Holds, class Class, opts Options, log *slog.Logger) (Result, error)` where `DB` is the minimal `Exec`/`QueryRow` interface.

- [ ] **Step 1: Write failing tests** for: hold returns no deletes; dry run counts without mutating; batches repeat until a short batch; oldest-first ordering via SQL args; error propagation; disabled interval is a no-op; env parse defaults and invalid values.
- [ ] **Step 2: Run RED** `cd services/retention && go test ./...`.
- [ ] **Step 3: Implement** the module with a fake DB in tests.
- [ ] **Step 4: Run GREEN** `go test ./... && go vet ./...`.

### Task 2: Legal-hold migrations for every pruning context

**Files:**
- Create: `services/{mediation,charging,billing,payments,fraud,sbc,notifications,reports,identity}/migrations/NNNN_legal_holds.sql` (`0002` except sbc `0004`, reports `0003`, identity `0005`)
- Modify: `docs/compliance/data-classification.json`, `tools/compliancecheck/main.go` allowlist

- [ ] **Step 1:** Add the `legal_holds` table (spec SQL) in each context, plus a manifest class `legal_hold_record` (until_deleted) and allowlist entries.
- [ ] **Step 2:** Run the migrations against a throwaway schema per context (dbmigrate tests) and `make compliance`; expect PASS.

### Task 3: Mediation CDR pruner

**Files:** Modify `services/mediation/{main.go,go.mod,Dockerfile}`; create `services/mediation/retention.go`, `retention_test.go`
- [ ] Add the `retention` replace + Dockerfile `COPY retention/`.
- [ ] Test-first: seed one 91-day-old and one 89-day-old CDR; only the old one is deleted; a hold deletes nothing; rerun is a no-op.
- [ ] Wire `retention.Run` on a ticker; commit only after the suite passes.

### Task 4: Charging session and financial pruner

**Files:** Modify `services/charging/{main.go,go.mod,Dockerfile}`; create `services/charging/retention.go`, `retention_test.go`
- [ ] Tests: 91-day session pruned, 89-day kept; a 6-year ledger row kept, an 8-year row pruned; an account with a nonzero balance or recent activity survives even past the window; hold pauses.
- [ ] Implement ordered steps (`ledger`, `sessions`, `accounts`) and wire the ticker.

### Task 5: Billing and Payments financial pruners

**Files:** Modify `services/{billing,payments}/{main.go,go.mod,Dockerfile}`; create `retention.go`, `retention_test.go` in each
- [ ] Billing: `invoice_lines` then `cdr_period_totals` for periods older than 2555 days; a recent period is untouched; invoice totals for retained periods do not change.
- [ ] Payments: `payments` older than 2555 days; a recent payment is untouched.
- [ ] Hold pauses both; run tickers.

### Task 6: Fraud and SBC security pruners

**Files:** Modify `services/{fraud,sbc}/{main.go,go.mod,Dockerfile}`; create `retention.go`, `retention_test.go` in each
- [ ] Fraud: children-first (`alerts`, `processed_cdrs`, `reservations`, `daily_usage`) older than 365 days; recent rows untouched; hold pauses.
- [ ] SBC: `auth_failures` older than 30 days; `active_calls` only stale rows older than 30 days; a fresh active call survives; hold pauses.

### Task 7: Identity sessions, notifications outbox and reports artifacts

**Files:** Modify `services/{identity,notifications,reports}/{main.go,go.mod,Dockerfile}`; create or modify `retention.go`/`retention_test.go`
- [ ] Identity: expired `sessions` older than 1 day pruned; a live session survives.
- [ ] Notifications: terminal (`sent|failed`) outbox rows older than 90 days pruned; pending rows survive.
- [ ] Reports: route the existing artifact prune through the hold-aware module, keeping `REPORTS_SCHED_RETENTION_DAYS`.
- [ ] Hold pauses each; tickers wired.

### Task 8: Kafka topic retention and ClickHouse TTL

**Files:** Modify `services/switching/{main.go,cdrs.go}`, `services/mediation/{main.go,pipeline.go}`, `services/reports/store.go`; tests `services/switching/cdr_kafka_test.go`, `services/mediation/pipeline_test.go`, `services/reports/store_test.go`
- [ ] Ensure `cdrs.raw`/`cdrs.normalized` with `retention.ms=7776000000` idempotently (ignore TopicAlreadyExists); a second call is a no-op; broker defaults untouched.
- [ ] Apply `ALTER TABLE reports.cdrs MODIFY TTL started_at + INTERVAL 90 DAY DELETE` idempotently; assert it in `system.tables`.
- [ ] Run the three suites.

### Task 9: Compliance manifest, runbook and commit-1 gates

**Files:** Modify `docs/compliance/data-classification.json`, `docs/compliance/runbooks/retention-legal-hold.md`, `AGENTS.md`, design doc checkboxes
- [ ] Mark only runtime-enforced classes as enforced with new evidence paths; document hold SQL, native-target pause/restore, dry-run rollout, rollback.
- [ ] Run `make compliance cleanroom apicheck api-check test smoke console-build`; squash Tasks 1-9 into delivery commit 1.

### Task 10: Identity account-closure deletion

**Files:** Create `services/identity/migrations/0006_retention_runs.sql`, `services/identity/closure.go`, `closure_test.go`; modify `services/identity/{main.go,http.go,http_test.go,go.mod,Dockerfile}`, `api/openapi/identity.json`, `apps/console/src/generated/identity.ts`
- [ ] Tests: a closed billing account past grace loses `account_access`, `accounts` and `billing_accounts`; its orphan party and roles are deleted; an open account or one inside grace is untouched; a shared user/tenant survives; a held run deletes nothing; a dry run deletes nothing; `retention_runs` records counts; a second run is a no-op.
- [ ] Implement the ordered transaction and `POST /retention/run` (admin-only, method-qualified literal), plus the ticker.
- [ ] Run the identity suite, `make apicheck api-check`.

### Task 11: Documentation, live proof and commit-2 gates

**Files:** Modify `docs/compliance/runbooks/retention-legal-hold.md`, `AGENTS.md`, `ops/smoke.sql`/`ops/smoke.sh` (closure + held prune cases), `docs/api/README.md`
- [ ] Live smoke: a held class deletes nothing; a released class prunes an old seeded row; a closed account past grace is deleted while a shared user survives.
- [ ] Run `make compliance cleanroom apicheck api-check test smoke console-build`; whole-branch review; squash Tasks 10-11 into delivery commit 2.

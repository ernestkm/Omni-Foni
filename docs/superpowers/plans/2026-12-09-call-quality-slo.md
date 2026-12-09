# Call-Quality and SLO Monitoring Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Record real answered/unanswered/unknown call outcomes and expose truthful ASR, ACD, PDD and configured SLO evaluations through reports, scheduled CSV and the operator console.

**Architecture:** Kamailio reports final INVITE outcomes through idempotent sipedge callbacks. Switching owns an atomic answer/terminal state machine and publishes additive CDR fields through mediation to ClickHouse. Reports derives per-CDR timings and grouped QoS metrics, evaluates process-configured SLOs, and reuses existing auth, CSV, scheduler and console patterns.

**Tech Stack:** Go, protobuf/gRPC, Kamailio TM/http_async_client, Kafka, PostgreSQL, ClickHouse, React 19, TypeScript, Vite, OpenAPI 3.1.

**Spec:** `docs/superpowers/specs/2026-12-09-call-quality-slo-design.md`

## Global Constraints

- Preserve clean-room and FOSS-only rules; add no dependency unless already present.
- Protobuf changes are additive; `ANSWER_UNKNOWN=0`, `ANSWERED=1`, `UNANSWERED=2`; mediation fields 10/11 are not reused.
- Existing charging, rating, invoice amounts, authorization and policy behavior do not change. Billing only accepts the new reasons.
- First terminal transition wins under the call lock; answer-after-stop cannot change events or CDRs.
- Historical CDRs and unprovable outcomes remain `unknown`; never infer answer from charged seconds.
- JSON null and empty CSV fields represent unavailable metrics; never emit NaN or misleading zero.
- New HTTP routes use method-qualified literals. OpenAPI and generated console types stay synchronized.
- Migration `0001_init.sql` is immutable; scheduler changes go in `0002_call_quality.sql`.
- Commit 1 contains no unfinished QoS route and must pass the full existing suite and smoke independently.

## Review Focus

- Answer versus balance-exhaustion/OCS/external-stop races: exactly one terminal snapshot and CDR; covered by Task 1 concurrent tests.
- A 200 OK whose callback fails: later BYE/reaper produces `unknown`, not false unanswered; covered by Task 3 outage tests.
- A failed `486 + unanswered` stop retried by the reaper: retry preserves reason/state; covered by Task 3 metadata tests.
- Mixed historical and new CDRs: unknown counts stay visible but leave ASR/ACD/PDD denominators; covered by Tasks 6 and 8 store tests.
- Empty tenant account scope and empty metric sets: header-only CSV and JSON null rather than global reads/NaN; covered by Tasks 9 and 10.

---

### Task 1: Switching answer and terminal state machine

**Files:**
- Modify: `proto/switching/v1/switching.proto`, `proto/mediation/v1/mediation.proto`
- Modify: `services/switching/calls.go`, `services/switching/cdrs.go`
- Test: `services/switching/cdrs_test.go`, `services/switching/main_test.go`
- Generated: `services/switching/gen/switchingpb/*`, `services/mediation/gen/mediationpb/*`

**Interfaces:**
- Produces switching `AnswerCall(AnswerCallRequest{call_id,answered_at_ms}) -> AnswerCallResponse{answered,already_answered}` and additive `StopCallRequest{reason,answer_state}`.
- Produces mediation `CallCdr{answer_state=10,answered_at_ms=11}` and end reasons `cancelled|no_answer|busy|failed`.
- Produces `func (r *Registry) AnswerCall(id string, at time.Time) (answered, already bool, err error)`.
- Preserves `StopCall(id string) bool`; adds `StopCallWithOutcome(id, reason string, state pb.AnswerState) bool` for new callers.

- [ ] **Step 1: Write failing state-machine tests** covering first answer, replay timestamp preservation, zero timestamp receive-time substitution, pre-start timestamp error, unknown/post-stop answer, all new stop reasons, empty-stop compatibility, unknown not downgrading answered, and exactly one CDR under concurrent answer/stop, balance exhaustion and OCS failure.
- [ ] **Step 2: Run the focused tests and confirm missing API/behavior failures.** Run `cd services/switching && go test -count=1 -run 'TestAnswer|TestTerminal|TestBuildCDR' ./...`.
- [ ] **Step 3: Add the additive protobuf contracts and regenerate with `make protoc`.** Keep existing RPC/event/field numbers unchanged and add `CallEvent_ANSWERED` after existing values.
- [ ] **Step 4: Implement the locked call state.** Store answer state/timestamp and terminal reason/state on `call`; one locked first-wins terminal method serves external stop and both OCS terminal paths. Answer is accepted only while active. `buildCDR` reads one consistent snapshot.
- [ ] **Step 5: Run switching tests and race-focused tests.** Run `go test -count=1 ./...` and `go test -race -count=1 -run 'TestAnswer|TestTerminal' .`; expect PASS.

### Task 2: Switching gRPC/HTTP outcome APIs and Kafka CDR proof

**Files:**
- Modify: `services/switching/grpc.go`, `services/switching/http.go`
- Test: `services/switching/http_test.go`, `services/switching/cdr_kafka_test.go`, `services/switching/span_test.go`

**Interfaces:**
- Consumes Task 1 registry methods.
- Produces HTTP `POST /answer {call_id,answered_at_ms}` and additive `/stop {call_id,reason,answer_state}`.
- Produces real Kafka CDRs containing the terminal outcome fields.

- [ ] **Step 1: Write failing gRPC/HTTP tests** for the response truth table, HTTP 400 on invalid timestamps/reasons/states, empty `/stop` compatibility, and terminal metadata preservation. Extend the Kafka test to decode the published CDR and assert answer state/timestamp and reason.
- [ ] **Step 2: Run tests to verify failure.** Run `cd services/switching && go test -count=1 -run 'Test.*Answer|Test.*Stop|Test.*CDR' ./...`.
- [ ] **Step 3: Implement adapters without moving policy logic into HTTP.** gRPC validates/maps enum values and calls Task 1; HTTP maps invalid input to 400 and uses the same registry methods. Add the ANSWERED event without changing existing event ordering guarantees.
- [ ] **Step 4: Run all switching tests and vet.** Run `go test -count=1 ./... && go vet ./...`; expect PASS.

### Task 3: Sipedge callbacks and durable stop metadata

**Files:**
- Modify: `services/sipedge/server.go`, `services/sipedge/client.go`, `services/sipedge/reap.go`
- Test: `services/sipedge/server_test.go`, `services/sipedge/client_test.go`, `services/sipedge/reap_test.go`, `services/sipedge/main_test.go`

**Interfaces:**
- Consumes switching HTTP `/answer` and additive `/stop` fields.
- Produces sipedge `POST /answer` and `POST /failure`; `/bye` accepts `BYE <id>` and `CANCEL <id>`.
- Produces `stopOutcome{Reason,AnswerState string}` stored on the tracked dialog for first-wins stop/reaper retries.

- [ ] **Step 1: Write failing callback tests** for 200 answer, answer replay, bounded retry with original receive timestamp, callback outage -> `answer_unknown`, CANCEL -> `cancelled/unanswered`, 486 -> `busy/unanswered`, 408/480 -> `no_answer/unanswered`, other final -> `failed/unanswered`, BYE without confirmed answer -> `normal/unknown`, and duplicate answer/failure/stop callbacks.
- [ ] **Step 2: Write the failing reaper test** proving a failed `busy/unanswered` stop is retried with identical metadata, never `normal/unknown`.
- [ ] **Step 3: Run focused tests to verify failure.** Run `cd services/sipedge && go test -count=1 -run 'Test.*Answer|Test.*Failure|Test.*Cancel|Test.*Reap' ./...`.
- [ ] **Step 4: Implement facade methods, bounded answer retry and first-stop metadata.** Keep all callbacks under the existing per-Call-ID lock; telemetry failures never change SIP decisions. Preserve first requested stop outcome for reaper use.
- [ ] **Step 5: Run sipedge tests and vet.** Run `go test -count=1 ./... && go vet ./...`; expect PASS.

### Task 4: Kamailio reply/failure signalling

**Files:**
- Modify: `ops/kamailio/kamailio.cfg`
- Modify as needed: `services/sipedge/cmd/sipuas/main.go`, `services/sipedge/cmd/sipsmoke/main.go`
- Test: `services/sipedge/server_test.go` for callback body/status mapping; live verification in Task 7

**Interfaces:**
- Consumes Task 3 `/answer` and `/failure` routes.

- [ ] **Step 1: Arm TM reply/failure handlers immediately before the allowed INVITE `t_relay`.** Use non-suspending `/answer` and `/failure` HTTP telemetry; only `/invite` suspends. Ignore provisional replies and tolerate duplicate onreply/failure callbacks.
- [ ] **Step 2: Send CANCEL as CANCEL rather than BYE.** Preserve existing BYE handling and do not relay a telemetry failure as a SIP failure.
- [ ] **Step 3: Add a controllable smoke UAS outcome.** Keep default 200 behavior and add an explicit unanswered/busy mode for the later live probe; do not weaken the existing smoke assertions.
- [ ] **Step 4: Validate Kamailio startup and existing SIP smoke before continuing.** Rebuild/recreate edge containers and run `make smoke`; expect `smoke: PASS` before QoS exists.

### Task 5: Mediation and Billing terminal-reason compatibility

**Files:**
- Modify: `services/mediation/mediation.go`, `services/billing/biller.go`
- Test: `services/mediation/validate_test.go`, `services/mediation/pipeline_test.go`, `services/billing/biller_test.go`

**Interfaces:**
- Consumes Task 1 CDR contract.
- Produces validation for answer state/timestamp and acceptance of all terminal reasons without changing money behavior.

- [ ] **Step 1: Write failing old/new CDR tests** for every end reason, answered timestamp required, zero timestamp for other states, invalid enum, answer before start/after end, and old protobuf zero-value CDR decoding as unknown. Billing tests assert identical rating/invoice results for old and new reasons.
- [ ] **Step 2: Run mediation and Billing tests to verify failure.** Run `(cd services/mediation && go test -count=1 ./...) && (cd services/billing && go test -count=1 ./...)`.
- [ ] **Step 3: Implement shared-invariant validation and Billing reason acceptance.** Do not transform normalized CDR bytes or alter amount/ledger logic.
- [ ] **Step 4: Rerun both suites and vet.** Expect PASS.

### Task 6: Additive CDR storage and reports list fields

**Files:**
- Modify: `proto/reports/v1/reports.proto`, `services/reports/store.go`, `services/reports/ingest.go`, `services/reports/grpc.go`, `services/reports/http.go`, `services/reports/report_rows.go`
- Test: `services/reports/store_test.go`, `services/reports/ingest_test.go`, `services/reports/grpc_test.go`, `services/reports/http_test.go`
- Modify: `api/openapi/reports.json`, `apps/console/src/generated/reports.ts`, `ops/smoke.sh`
- Generated: `services/reports/gen/reportspb/*`

**Interfaces:**
- Produces stored `answer_state` and `answered_at`, plus additive CDR `answer_state`, `answered_at_ms`, `optional pdd_ms`, `optional acd_seconds`.
- JSON null/empty CSV fields apply to unavailable per-CDR timings; existing fields/columns retain order.

- [ ] **Step 1: Write failing compatibility tests** for idempotent column migration, historical rows -> unknown, ingest validation/copy, answered timing derivation, unknown/unanswered nulls, replay dedup, and appended JSON/CSV fields. Update the three exact smoke header assertions and HTTP header/row assertions to the new expected suffixes.
- [ ] **Step 2: Run reports tests to verify failure.** Run `cd services/reports && go test -count=1 -run 'Test.*Cdr|Test.*Ingest|Test.*Store|Test.*CSV' ./...`.
- [ ] **Step 3: Implement additive proto, idempotent `ALTER TABLE ADD COLUMN IF NOT EXISTS`, ingestion and list mapping.** Use `toDateTime64(0, 3, 'UTC')` default; guard timing derivation by answered state.
- [ ] **Step 4: Regenerate OpenAPI console types and run contract checks.** Run `make apicheck api-types`; expect PASS and no QoS path yet.
- [ ] **Step 5: Run reports tests and full CDR smoke.** Expect PASS.

### Task 7: Gate and commit outcome instrumentation

**Files:**
- Include: Tasks 1–6 files plus `docs/superpowers/specs/2026-12-09-call-quality-slo-design.md` and this plan.

- [ ] **Step 1: Run targeted race and service suites, then full gates.** Run `make compliance cleanroom apicheck api-check test smoke console-build`; expect PASS.
- [ ] **Step 2: Inspect the diff for accidental QoS surface, secrets or generated drift.** Run `git diff --check && git status --short`; commit 1 must contain no `/reports/qos` route.
- [ ] **Step 3: Commit and push only after green.** Suggested message: `feat(switching): record call answer outcomes`.

### Task 8: QoS protobuf and ClickHouse aggregation

**Files:**
- Modify: `proto/reports/v1/reports.proto`, `services/reports/store.go`, `services/reports/grpc.go`
- Create: `services/reports/quality.go`, `services/reports/quality_test.go`
- Test: `services/reports/store_test.go`, `services/reports/grpc_test.go`

**Interfaces:**
- Produces `GetCallQuality(GetCallQualityRequest) -> GetCallQualityResponse` with rows and independently computed totals.
- Produces `func (s *Store) CallQuality(ctx context.Context, f Filter, g GroupBy, prefixLen int) (rows []QualityRow, totals QualityRow, err error)`.
- `QualityRow` contains counts and pointer metrics; `CallQualityRow` wire metrics are proto3 optional scalars.

- [ ] **Step 1: Write failing mixed-outcome aggregation tests** with answered/unanswered/unknown rows, every group, prefix length validation, attempts vs known_attempts, floating ACD/mean PDD, exact p95, sub-second ACD, empty sets -> nil, and totals not derived from rounded groups.
- [ ] **Step 2: Run focused tests to verify failure.** Run `cd services/reports && go test -count=1 -run 'Test.*Quality' ./...`.
- [ ] **Step 3: Add the QoS protobuf and implement guarded ClickHouse queries.** Use answered-count guards around avg/quantile; return exact p95 rounded to integer milliseconds. Rows sort attempts DESC/key ASC.
- [ ] **Step 4: Implement gRPC filter/group parsing and mapping.** Reuse `parseFilter`/`parseGroup`; return InvalidArgument for bad filters and Unavailable for store failures.
- [ ] **Step 5: Run all reports tests and race-safe quality tests.** Expect PASS.

### Task 9: SLO configuration and authenticated QoS HTTP/CSV

**Files:**
- Create: `services/reports/slo.go`, `services/reports/slo_test.go`, `services/reports/quality_http.go`, `services/reports/quality_http_test.go`
- Modify: `services/reports/main.go`, `services/reports/http.go`, `services/reports/report_rows.go`
- Modify: `docker-compose.yml`, `docker-compose.prod.yml`, `deploy/.env.production.example`
- Modify: `api/openapi/reports.json`

**Interfaces:**
- Produces `GET /reports/qos` with the same auth/filter/CSV behavior as summary.
- Produces `SLOConfig{ASRTarget *float64, ACDMinSeconds *int64, PDDP95MaxMS *int64}` parsed from the three specified env keys.
- Produces per-row/totals `SloEvaluation` with targets, status, breaches and insufficient tokens.

- [ ] **Step 1: Write failing SLO truth-table and env tests** for unset/partial/invalid config, exact boundaries, met/breached/insufficient/not_configured, and stable tokens.
- [ ] **Step 2: Write failing HTTP tests** for admin tenant requirement, reseller pinning, role-user 403, account intersection, required dates/groups, source 503, JSON nulls, empty CSV fields, TOTAL row and empty-scope header-only response.
- [ ] **Step 3: Implement strict env parsing, pure evaluation and the HTTP adapter.** Production explicitly passes empty unconfigured targets; dev values are labelled illustrative.
- [ ] **Step 4: Register `GET /reports/qos`, update OpenAPI, regenerate types and run checks.** Run `make apicheck api-types`; expect PASS.
- [ ] **Step 5: Run reports and console type checks.** Run `(cd services/reports && go test -count=1 ./...) && (cd apps/console && npx tsc --noEmit)`; expect PASS.

### Task 10: Scheduled QoS migration and rendering

**Files:**
- Create: `services/reports/migrations/0002_call_quality.sql`, `services/reports/quality_render_test.go`
- Modify: `services/reports/render.go`, `services/reports/sched_http.go`, `services/reports/report_rows.go`
- Test: `services/reports/migrations_test.go`, `services/reports/render_test.go`, `services/reports/sched_http_test.go`, `services/reports/scheduler_test.go`

**Interfaces:**
- Consumes Task 8 `API.GetCallQuality` and Task 9 evaluation.
- Produces schedule `report_kind=qos` and the five QoS group values.

- [ ] **Step 1: Write failing migration/validation/render tests** for two ledger rows, an existing `0001` schedule surviving, qos group rules, summary compatibility, CSV columns/nulls/TOTAL, empty account scope, and 10,000-row behavior.
- [ ] **Step 2: Implement the forward-only constraint migration and render branch.** Drop/recreate only the named generated report-kind/group checks; never edit `0001_init.sql`.
- [ ] **Step 3: Run reports scheduler and migration suites.** Expect PASS.

### Task 11: Console call-quality page and schedules

**Files:**
- Create: `apps/console/src/pages/CallQuality.tsx`
- Modify: `apps/console/src/App.tsx`, `apps/console/src/api.ts`, `apps/console/src/pages/Schedules.tsx`, formatting/UI helpers only if required
- Generated: `apps/console/src/generated/reports.ts`

**Interfaces:**
- Consumes generated QoS schemas and `GET /reports/qos`.
- Produces **Telemetry → Call quality** and `qos` schedule creation.

- [ ] **Step 1: Add typed API aliases/client and the route.** Match existing report page session/tenant/filter behavior; no role-user route and no cross-tenant selection.
- [ ] **Step 2: Implement filters, totals cards, grouped table, SLO details and CSV download.** Render ratios as percentages and null metrics as `—`; expose configured targets and insufficient data separately from breaches.
- [ ] **Step 3: Extend scheduled report controls for qos groups.** Preserve existing summary prefix behavior and current schedule bodies.
- [ ] **Step 4: Run `make api-check console-build`.** Expect generated-type parity, TypeScript and Vite PASS.

### Task 12: Documentation, live proof, final gates and commit

**Files:**
- Create: `docs/api/call-quality.md`, `docs/compliance/runbooks/call-quality-slo.md`
- Modify: `docs/api/README.md`, `AGENTS.md`, `ops/smoke.sh`, design/plan status checkboxes as appropriate
- Modify smoke helpers only as needed.

- [ ] **Step 1: Document exact formulas, unknown behavior, optional targets, CSV nulls, config and rollback.** Do not claim alerting, media quality, exact production SLOs or unrun benchmarks.
- [ ] **Step 2: Add live smoke for answered, cancelled and historical unknown CDRs.** Verify mediated/stored states, gRPC vs HTTP vs CSV values, and one scheduled QoS artifact/notification.
- [ ] **Step 3: Rebuild changed images and run all final gates.** Run `make compliance cleanroom apicheck api-check test smoke console-build`; expect PASS. If aggregation performance changed materially, run `ops/bench-reports.sh` and record measured output without extrapolating.
- [ ] **Step 4: Perform the whole-diff review and `git diff --check`.** Confirm no unfinished endpoints, stale generated files, accidental contract changes or unclassified new tables.
- [ ] **Step 5: Commit and push.** Suggested message: `feat(reports): add call-quality and SLO monitoring`.

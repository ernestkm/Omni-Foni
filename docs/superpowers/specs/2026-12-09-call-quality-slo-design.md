# Phase 4 slice 4: call-quality and SLO monitoring

Date: 2026-12-09
Status: proposed for implementation after approval

## Intent

Give operators truthful ASR, ACD and PDD measurements per tenant, account,
trunk, destination, destination prefix and day, plus an explicit evaluation
against operator-configured SLO targets. The measurements must survive Kafka
replay and must not reinterpret historical CDRs as answered or unanswered.

The work is one slice delivered as two gated commits:

1. call-outcome instrumentation through Kamailio, sipedge, switching,
   mediation and the reports CDR store;
2. QoS/SLO gRPC and HTTP APIs, scheduled CSV reports, console page, docs and
   end-to-end smoke coverage.

## Current constraint

`mediation.v1.CallCdr` currently has start/end timestamps, charged seconds and
an end reason, but no answer state or answer timestamp. Kamailio asks sipedge
before relaying INVITE and reports BYE/CANCEL, but never reports a 200 OK or a
final SIP failure. Therefore the current data cannot distinguish answered from
unanswered calls. `charged_seconds > 0` is not an answer signal: charging starts
when switching accepts the call attempt.

## Approaches considered

### Infer outcomes from existing CDRs

Rejected. It would fabricate ASR/ACD/PDD and would make historical and new rows
silently disagree with the signalling plane.

### Add a separate SIP statistics pipeline

Rejected for this slice. It would duplicate the existing switching/CDR identity
and tenant scope, create a second source of truth, and still need answer/failure
hooks in Kamailio.

### Extend the existing call lifecycle and CDR (selected)

Add idempotent answer/failure callbacks to the existing edge and carry their
result through the existing CDR. This preserves one call identity, one tenant
scope and one reporting store. The only new reporting data are an explicit
three-way answer state and an optional answer timestamp.

## Goals

- Record answered, unanswered and unknown outcomes without changing charging.
- Make answer and stop callbacks idempotent and safe under retransmission,
  duplicate callbacks and stop/answer races.
- Preserve existing StartCall/StopCall callers and old protobuf CDRs.
- Expose additive CDR fields and a new QoS report with JSON and CSV.
- Evaluate ASR/ACD/PDD SLOs with visible targets and no hidden defaults.
- Keep scheduled reports and the console within the existing tenant scoping.
- Prove the path with unit, integration and live SIP smoke tests.

## Non-goals

- No ASR denominator for calls denied before switching creates a call
  (routing/SBC/OCS denials are policy outcomes, not completed call attempts).
- No retrospective classification of historical CDRs.
- No per-tenant SLO configuration UI or database in this slice; targets are
  process configuration shared by the reports instance.
- No automatic incident creation, alarm publication or paging on a breach.
  Scheduled QoS reports are the delivery mechanism in this slice.
- No RTP/media-quality metrics, MOS, jitter, packet loss or transcript data.
- No change to rating, invoice amounts, fraud, OCS authorization or trunk
  limits; Billing only learns to accept the new terminal reasons.
- No conformance claim to an external carrier metric standard.

## Call outcome contract

### Switching

Add `AnswerCall` to `switching.v1.Switching`:

- request: `call_id`, `answered_at_ms`;
- response: `answered` (the call exists, is still active, and has a confirmed
  answer) and `already_answered` (an answer had previously been accepted);
- the response truth table is: first accepted answer `true,false`; active replay
  `true,true`; unknown/post-stop `answered=false`, with `already_answered=true`
  only if an answer had previously been accepted;
- unknown calls and calls already stopping/finished never resurrect the call or
  emit another CDR;
- a valid first answer is recorded once. Replays return the original state and
  never move the timestamp;
- an answer timestamp before the call start maps to gRPC `InvalidArgument` and
  HTTP 400. A zero timestamp is replaced by the switching receive time for
  trusted legacy/internal callers, although sipedge always supplies its callback
  receive time.

Extend `StopCallRequest` additively with `reason` and `answer_state`:

- empty `reason` remains `normal`, preserving existing callers;
- new final reasons are `cancelled`, `no_answer`, `busy` and `failed`; existing
  `normal`, `balance_exhausted` and `ocs_unavailable` remain;
- empty `answer_state` preserves the registry's current state;
- `unanswered` explicitly marks a pre-answer CANCEL/final failure;
- `unknown` is used when the edge cannot prove whether the far end answered,
  notably a BYE/reaper stop after an answer-callback outage;
Under the call lock, every terminal path—external stop, balance exhaustion and
OCS failure—marks the call stopping and snapshots its terminal reason/state
before emitting the terminal event or publishing the CDR. The first terminal
transition wins; later stops cannot alter it. `AnswerCall` takes the same lock
and is accepted only for an active, non-stopping call. Answer-after-stop never
emits an event or changes the published record. `unknown` never downgrades
`answered`; `unanswered` is permitted only while the state is still `unknown`.
Only one terminal CDR is published.

A live call begins with answer state `unknown`. A confirmed answer changes it
to `answered`. Only an explicit pre-answer CANCEL/failure changes it to
`unanswered`. This deliberately avoids turning monitoring outages into false
unanswered calls.

Add a new `CallEvent_ANSWERED` event additively. Existing STARTED/TERMINATED/
RELEASED values do not change. `buildCDR` snapshots answer state and timestamp
under the call lock before publishing.

### SIP edge and Kamailio

Add sipedge `POST /answer` and `POST /failure`; retain `/invite` and `/bye`.
The callbacks use bounded plain-text bodies, the existing per-Call-ID lock and
safe reason tokens:

- `/answer`: Call-ID; sipedge records its receive time and calls switching
  `/answer` with the switching call ID;
- `/failure`: Call-ID and numeric SIP status; 486 maps to `busy`, 408/480 to
  `no_answer`, other final statuses to `failed`;
- CANCEL is sent as `CANCEL <Call-ID>` rather than being rewritten to BYE and
  maps to `cancelled` + `unanswered`;
- BYE retains `normal`; if no answer was confirmed it stops with `unknown`.

Kamailio arms both TM routes immediately before `t_relay`, after the policy
adapter allows the INVITE:

- final 200 OK to INVITE calls `/answer`; provisional 100/180/183 is ignored;
- final 300–699 responses call `/failure`;
- local transmission failures/timeouts use the same failure callback;
- retransmissions and duplicate onreply/failure callbacks are harmless;
- `/answer` and `/failure` use non-suspending HTTP telemetry, so HTTP completion
  cannot delay or alter SIP reply handling; only `/invite` suspends;
- signalling is never failed because telemetry delivery failed.

The sipedge facade client records the answer receive timestamp before retrying
with short exponential backoff and a strict total bound, so PDD excludes retry
delay. If all attempts fail, it marks the tracked dialog `answer_unknown` so its
eventual stop remains `unknown`. Failure callbacks stop the call with the mapped
reason and explicit `unanswered`; callback failure is logged and left to the
existing reaper rather than changing the SIP result.

The tracked entry stores the first requested stop reason and answer state.
Reaper retries reuse that metadata; later callbacks cannot replace it. A failed
failure callback is never retried as a plain `normal` stop.

### CDR and mediation

Add to `mediation.v1.CallCdr` without reusing field numbers:

- `AnswerState answer_state = 10`: `ANSWER_UNKNOWN=0`, `ANSWERED=1`,
  `UNANSWERED=2`;
- `int64 answered_at_ms = 11`: non-zero only for `ANSWERED`.

Protobuf zero therefore decodes old records as `unknown`. Mediation accepts the
new end reasons, validates the answer-state enum, requires a positive answer
timestamp for answered records, requires zero for other states, and rejects an
answer timestamp outside `[started_at_ms, ended_at_ms]`. Reports ingestion uses
the same invariants and copies both fields. Mediation continues to republish
raw bytes and deduplicate by `call_id`.

Billing accepts the new end reasons without changing its rating, invoice or
answer-field behavior; this compatibility change is required to preserve the
existing billing pipeline rather than dead-letter every newly terminated call.

## Reports CDR compatibility

`reports.cdrs` gains:

- `answer_state LowCardinality(String) DEFAULT 'unknown'`;
- `answered_at DateTime64(3, 'UTC') DEFAULT toDateTime64(0, 3, 'UTC')`.

`Store.Migrate` uses idempotent `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` after
the existing create. Existing rows therefore read as `unknown` with timestamp
zero. ReplacingMergeTree deduplication and the table order remain unchanged.

`ListCdrs` adds `answer_state`, `answered_at_ms`, and proto3 `optional` scalar
`pdd_ms` and `acd_seconds` to the protobuf and JSON/CSV views. PDD/ACD are
derived only for answered rows:

- `pdd_ms = answered_at_ms - started_at_ms`;
- per-CDR `acd_seconds = floor((ended_at_ms - answered_at_ms) / 1000)`;
- unknown/unanswered rows return JSON null and an empty CSV field, not zero.

Nullable QoS metrics and configured targets also use proto3 `optional` scalars,
JSON null and empty CSV fields. Existing CDR JSON fields and CSV columns retain
their order; new columns append.

## QoS API

Add `GetCallQuality` to `reports.v1.Reports` and `GET /reports/qos` to the HTTP
facade. It reuses `CdrFilter`, date parsing, account intersection, admin tenant
selection, reseller tenant pinning, role-user 403, CSV handling and source-error
mapping. `from` and `to` are required.

`group_by` is required and supports `day`, `account`, `trunk`, `destination`
and `prefix`; `prefix_len` follows the existing 1–15 rule and default 3. Rows
sort by attempts descending then key ascending. A separately computed totals
row uses the whole filtered dataset, not sums of rounded row values.

Each row and the totals contain:

| Field | Meaning |
| --- | --- |
| `key` | group key; `TOTAL` only in the CSV totals row |
| `attempts` | all filtered CDRs, including unknown historical rows |
| `answered_calls` | rows with `answer_state=answered` |
| `unanswered_calls` | rows with `answer_state=unanswered` |
| `unknown_calls` | rows with `answer_state=unknown` |
| `known_attempts` | answered + unanswered; the ASR denominator |
| `asr` | answered / known_attempts; null when known_attempts is zero |
| `acd_seconds` | nullable floating-point mean of `(ended_at_ms-answered_at_ms)/1000.0` across answered calls |
| `pdd_avg_ms` | nullable floating-point mean of `answered_at_ms-started_at_ms` across answered calls |
| `pdd_p95_ms` | exact p95 post-dial delay, nullable integer milliseconds rounded to the nearest millisecond |

ASR is a ratio in `[0,1]` on the wire; the console renders a percentage.
ACD/PDD include answered calls regardless of their final end reason. Unknown
rows are visible in counts but excluded from every ASR/ACD/PDD denominator.
Aggregate queries guard every average/quantile with the answered count: empty
sets return null, never ClickHouse `NaN` or a misleading zero. The
implementation may replace exact p95 with a documented approximate ClickHouse
quantile only if the 10M-row benchmark shows exact aggregation is not viable;
the API and docs must state which is used.

## SLO evaluation

Read optional process configuration at reports boot:

- `REPORTS_QOS_ASR_TARGET`: ratio greater than 0 and at most 1;
- `REPORTS_QOS_ACD_MIN_SECONDS`: positive integer;
- `REPORTS_QOS_PDD_P95_MAX_MS`: positive integer.

Unset means that target is not configured. Malformed/out-of-range values fail
boot. Compose development values are explicitly illustrative and are not vendor
or production claims.

The response includes the configured targets, `status` and `breaches` for each
row and totals:

- `not_configured`: no targets are set;
- `breached`: at least one configured target fails;
- `insufficient_data`: no configured target fails, but at least one cannot be
  evaluated because its metric is null;
- `met`: every configured target has data and passes.

`breaches` contains stable tokens such as `asr`, `acd` and `pdd_p95`; a metric
with insufficient data is listed separately as `insufficient`, never as a
breach. Targets and evaluations are computed at read/render time. Scheduled
artifacts therefore capture the targets in force when rendered.

## Scheduled QoS reports

Add `qos` to schedule report kinds. A forward-only reports scheduler migration
expands the `report_kind` and `group_by` checks without editing `0001_init.sql`.
For QoS schedules, `group_by` is required and accepts the five QoS groups;
`prefix_len` applies only to `prefix`. Existing schedules and summary prefix
validation remain valid.

The QoS CSV appends a `TOTAL` row for non-empty results and contains metrics,
configured targets, status, breach and insufficient-data tokens; nulls are empty
fields. Empty tenant account scope remains header-only and never queries an
unscoped internal API. Existing 10,000-row artifact cap, slot uniqueness,
retention and notification behavior are reused.

## Console

Add **Telemetry → Call quality**, visible to the same admin/reseller roles as
other reports:

- from/to and group/prefix controls using UTC;
- totals cards for ASR, ACD and p95 PDD, with `—` for null;
- grouped table with attempt/outcome counts and SLO badges;
- configured-target text and breach/insufficient-data details;
- JSON-backed CSV download through the existing endpoint;
- `qos` in scheduled report creation, with the appropriate group controls.

No role `user` access and no cross-tenant account selection are introduced.

## Files by commit

### Commit 1: outcome instrumentation

- `proto/switching/v1/switching.proto`, `proto/mediation/v1/mediation.proto`,
  additive CDR changes to `proto/reports/v1/reports.proto`, and regenerated
  stubs under `services/{switching,mediation,reports}/gen/`;
- `services/switching/{calls.go,grpc.go,http.go,cdrs.go,live.go}` as needed,
  with `cdrs_test.go`, `cdr_kafka_test.go`, `main_test.go`, `http_test.go` and
  `live_test.go` updates;
- `services/sipedge/{server.go,client.go,reap.go}` and tests;
- `ops/kamailio/kamailio.cfg`, `services/sipedge/cmd/{sipuas,sipsmoke}` only as
  needed for answered/unanswered smoke scenarios;
- `services/mediation/{mediation.go,pipeline_test.go,validate_test.go}`;
- `services/billing/{biller.go,biller_test.go}` accepting every new reason and
  old/new protobuf CDRs without changing rating or invoices;
- `services/reports/{store.go,ingest.go,grpc.go,http.go,report_rows.go}` limited
  to additive CDR storage/fields, with store/ingest/CDR contract tests and the
  exact CSV-header assertions in `http_test.go`;
- `ops/smoke.sh`, including its exact old CSV-header assertions;
- `api/openapi/reports.json` additive CDR schema changes and regenerated console
  types;
- commit-specific documentation and `AGENTS.md` only if the first commit is
  independently useful without exposing an unfinished QoS endpoint.

Commit 1 must compile, pass all existing tests and smoke, and never advertise
QoS/SLO routes yet.

### Commit 2: QoS/SLO reporting and console

- `proto/reports/v1/reports.proto` and regenerated reports stubs;
- new `services/reports/{quality.go,quality_http.go,slo.go}` and focused tests;
- `services/reports/{main.go,grpc.go,http.go,store.go,render.go,sched_http.go}`
  and scheduler/render/HTTP tests;
- `services/reports/migrations/0002_call_quality.sql` and migration tests;
- `api/openapi/reports.json`, `apps/console/src/generated/reports.ts`;
- new `apps/console/src/pages/CallQuality.tsx`, plus `App.tsx`, `api.ts`,
  `Schedules.tsx`, formatting/UI helpers as needed;
- `docker-compose.yml`, `docker-compose.prod.yml` and
  `deploy/.env.production.example`: development targets are explicitly
  illustrative, while production explicitly overrides/passes through all three
  optional targets with empty meaning unconfigured;
- `ops/smoke.sh` and focused smoke command(s) for answered, cancelled and
  legacy-unknown outcomes;
- `docs/api/call-quality.md`, `docs/api/README.md`, an SLO operations runbook,
  this design status and `AGENTS.md`.

## Test requirements

### Unit and integration

- first answer, duplicate answer with a different timestamp, answer-after-stop,
  unknown call, concurrent answer/stop and exactly one CDR;
- each final reason, empty StopCall compatibility and answer-state invariants;
- sipedge 200, 486, 408/480, generic failure, CANCEL, BYE, retransmission,
  callback outage and reaper behavior;
- mediation old/new CDR acceptance and malformed answer-state/timestamp rejection;
- ClickHouse legacy rows remain unknown; duplicate ingestion keeps one final row;
- ASR mixed answered/unanswered/unknown denominators; zero known attempts;
  ACD/PDD answered-only calculations; sub-second ACD; totals independent of
  grouping/rounding;
- every SLO state, partial configuration, invalid environment and exact target
  boundary;
- admin/reseller/user and account-intersection tests for QoS and CSV;
- QoS schedule validation, migration, render, empty scope, totals and cap;
  migration tests expect two ledger rows and prove an existing `0001` schedule
  survives the expanded checks;
- generated OpenAPI types compile the console and apicheck matches routes both
  ways.

### Live verification

Run the normal dev stack, rebuild changed images, and probe at least one
answered call, one cancelled/unanswered call and one pre-slice unknown CDR.
Verify Kafka mediation and ClickHouse values, then compare gRPC, HTTP JSON and
CSV results. Run a manual QoS schedule and verify its artifact and notification.

## Delivery gates

Before each commit: targeted `go test -count=1`, `go vet`, `make compliance`,
`make cleanroom`, `make apicheck`, and a clean working diff review.

Before the final push: `make test`, `make smoke`, `make api-check`,
`make console-build`, live QoS/SLO probes and `git diff --check`. If CDR list or
summary performance changes materially, run `ops/bench-reports.sh` and record
the result rather than claiming an unmeasured p95.

## Rollback and compatibility

The changes are additive at protobuf and HTTP/JSON/CSV levels. Rolling back the
reports reader leaves the extra ClickHouse columns harmless. Rolling back
switching after new CDRs have been produced does not remove those columns or
rewrite history. Do not downgrade mediation or billing alone to a build that
rejects the new end reasons. No existing migration file is edited, and the new
scheduler migration is forward-only.

# Call quality and SLO reports

The call-quality (QoS) report measures signalling outcomes from stored CDRs:
answer-seizure ratio (ASR), average call duration (ACD) and post-dial delay
(PDD), grouped per day, account, trunk, destination or destination prefix. It
also evaluates the numbers against optional operator-configured SLO targets.

This slice reports signalling outcomes only. It says nothing about media
quality: there is no MOS, jitter, packet-loss or RTP measurement, and no
transcript data. It also does not create incidents, publish alarms or page
anyone on a breach; a scheduled QoS report is the delivery mechanism.

## Answer outcomes

Every CDR carries `answer_state` and `answered_at_ms`:

| State | Meaning | `answered_at_ms` |
| --- | --- | --- |
| `unknown` | The signalling plane cannot prove whether the call was answered. | `0` |
| `answered` | A final SIP 200 OK to the INVITE was confirmed. | Non-zero, within the call |
| `unanswered` | An explicit pre-answer CANCEL or final SIP failure. | `0` |

`unknown` is the default and the decode value for older protobuf records and
pre-slice ClickHouse rows. Historical CDRs are never reclassified: they stay
`unknown` with a zero answer timestamp. `charged_seconds > 0` is not an answer
signal, because charging starts when switching accepts the call attempt.

`unknown` is excluded from every ASR/ACD/PDD denominator but remains visible in
`attempts` and `unknown_calls`. A monitoring outage therefore never turns into a
false answered or unanswered call.

## Exact formulas

For one group (or the totals), over the filtered CDRs:

- `attempts` = all filtered CDRs, including unknown historical rows.
- `answered_calls` = rows with `answer_state = answered`.
- `unanswered_calls` = rows with `answer_state = unanswered`.
- `unknown_calls` = rows with `answer_state = unknown`.
- `known_attempts` = `answered_calls + unanswered_calls` (the ASR denominator).
- `asr` = `answered_calls / known_attempts`, or null when `known_attempts = 0`.
  It is a ratio in `[0,1]` on the wire; the console renders a percentage. An
  unanswered-only group has ASR `0`, not null.
- `acd_seconds` = mean over answered calls of
  `(ended_at_ms - answered_at_ms) / 1000.0`, or null when no call was answered.
- `pdd_avg_ms` = mean over answered calls of
  `answered_at_ms - started_at_ms`, or null when no call was answered.
- `pdd_p95_ms` = exact 95th percentile of
  `answered_at_ms - started_at_ms` over answered calls
  (`quantileExactIf(0.95)`), rounded to the nearest millisecond, or null when no
  call was answered.

Per answered CDR, the CDR views derive:

- `pdd_ms = answered_at_ms - started_at_ms`;
- `acd_seconds = floor((ended_at_ms - answered_at_ms) / 1000)` (whole seconds).

Every average and quantile is guarded by the answered count, so an empty set
returns null, never ClickHouse `NaN` and never a misleading zero.

The totals row is computed with a separate query over the whole filtered data
set, not by summing rounded group values. Group rows sort by `attempts`
descending, then group key ascending.

## Null and CSV semantics

Nullable QoS metrics (`asr`, `acd_seconds`, `pdd_avg_ms`, `pdd_p95_ms`) are
proto3 `optional` scalars on the gRPC messages. SLO targets are not part of the
gRPC contract: they exist only in the HTTP JSON and CSV views. In JSON a null
metric or target is `null`; in CSV it is an **empty field**, never `0`.

The QoS CSV has this fixed column order (also the artifact header):

```
key,attempts,answered_calls,unanswered_calls,unknown_calls,known_attempts,
asr,acd_seconds,pdd_avg_ms,pdd_p95_ms,
status,breaches,insufficient,
target_asr,target_acd_min_seconds,target_pdd_p95_max_ms
```

- The SLO verdict is flattened into six plain columns: `status`, `breaches`,
  `insufficient`, `target_asr`, `target_acd_min_seconds`,
  `target_pdd_p95_max_ms`.
- `breaches` and `insufficient` are token lists joined by a literal `|`
  (for example `asr|pdd_p95`), in the fixed `asr`, `acd`, `pdd_p95` order. An
  empty list is an empty field.
- A `TOTAL` row is appended for non-empty results. `key` is `TOTAL` there; the
  JSON totals row has an empty `key`. CSV writes at most 10,000 data rows
  (the totals row still reflects the whole filtered set).
- An empty tenant account scope returns the header only and never queries an
  unscoped internal API.
- Scheduled artifacts reuse the same header, rows, `TOTAL` row and 10,000 data
  row cap.

## SLO targets and states

Targets resolve in two layers. The reports process sets instance defaults from
the environment:

| Variable | Meaning | Valid range |
| --- | --- | --- |
| `REPORTS_QOS_ASR_TARGET` | Minimum ASR | ratio `> 0` and `<= 1` |
| `REPORTS_QOS_ACD_MIN_SECONDS` | Minimum mean answered duration | positive integer |
| `REPORTS_QOS_PDD_P95_MAX_MS` | Maximum exact p95 PDD | positive integer |

Unset (or empty) means that target is not configured in the default layer;
there are no hidden defaults. A malformed or out-of-range value fails reports
boot. The development compose values (`0.8`, `30`, `2000`) are illustrative,
not vendor or production claims. The production overlay passes all three
through and treats empty as unconfigured.

A tenant may override any subset of those defaults through the scheduler
database (`reports_sched.qos_slo_targets`, one row per tenant, nullable
fields). Overrides are read on every render, so a write applies immediately;
a nil field inherits the process default. The merged result is what the report
evaluates:

- `GET /qos-slo-targets` returns `{tenant_id, defaults, overrides, effective,
  updated_by, updated_at}` for the caller's tenant. Admins pass `tenant_id`;
  resellers and plain users are pinned to their own tenant.
- `PUT /qos-slo-targets` (admin only) is a full replacement of the override row:
  omitted or null fields inherit, and an all-null body removes the row.
- `DELETE /qos-slo-targets` (admin only) removes the row and is idempotent.

The routes require `REPORTS_SCHED_DSN`; with the scheduler database disabled
they answer `503 slo_unavailable` and the QoS report keeps using the process
defaults. A target read failure during a report is logged and falls back to the
defaults, so a scheduler-database hiccup never takes the report down.

The HTTP JSON row (and totals) carries a `slo` object; the CSV flattens the
same evaluation into its trailing columns, and the gRPC row has no SLO fields:

```json
{
  "targets": {"asr": 0.8, "acd_min_seconds": 30, "pdd_p95_max_ms": 2000},
  "status": "insufficient_data",
  "breaches": [],
  "insufficient": ["acd"]
}
```

`status` precedence:

1. `not_configured` — no target is set.
2. `breached` — at least one configured target fails.
3. `insufficient_data` — no configured target fails, but at least one cannot be
   evaluated because its metric is null.
4. `met` — every configured target has data and passes.

ASR and ACD are minimums and p95 PDD is a maximum; an exact boundary passes
(`asr >= target`, `acd_seconds >= min`, `pdd_p95_ms <= max`). A null metric is
listed under `insufficient`, never under `breaches`. Targets and evaluations are
computed at read/render time, so a scheduled artifact captures the targets in
force when it was rendered.

## API

### gRPC

`reports.v1.Reports/GetCallQuality` is the internal, trusted interface:
`GetCallQualityRequest{filter, group_by, prefix_len}` returns
`rows[]` plus `totals`, each a `CallQualityRow`. The gRPC rows carry counts and
nullable QoS metrics only, with no SLO targets or evaluation; SLO data is
returned by the HTTP JSON and CSV views. `CdrFilter` supports
`account_ids`, `from`, `to`, `destination_prefix`, `trunk_id` and `end_reason`.
`group_by` is required. `prefix_len` applies only to `group_by=prefix`, defaults
to 3 and must be 1–15. Invalid input is `InvalidArgument`; a store failure is
`Unavailable` with the detail hidden.

### HTTP

`GET /reports/qos` on the reports facade (`:50062`) reuses the same auth,
tenant scoping, account intersection, date parsing and source-error mapping as
the other report endpoints.

Query parameters:

- `from`, `to` (required) — `YYYY-MM-DD` or RFC3339. A date `from` is the start
  of that day; a date `to` is the whole day (exclusive end). `to` must be after
  `from`.
- `tenant_id` — required for admins; resellers are pinned to their own tenant.
- `account_id` (repeated) — intersected with the caller's allowed accounts.
  Never a comma-joined list.
- `destination_prefix`, `trunk_id`, `end_reason` — optional CDR filters.
- `group_by` (required) — `day`, `account`, `trunk`, `destination` or `prefix`.
- `prefix_len` — 1–15, default 3, only for `prefix`.
- `format=csv` — CSV export instead of JSON.

Role `user` is scoped to the accounts they hold explicit access grants on. A
missing or invalid bearer is `401`; an out-of-scope tenant is `403`; invalid
parameters are `400`; an unreachable identity facade is `502`; a source failure
is `503`. An empty account scope returns an empty JSON result (`rows: []`) or a
CSV header, with `200` - that check runs before `group_by` is validated.

JSON shape:

```json
{
  "rows": [
    {
      "key": "acc-1", "attempts": 4, "answered_calls": 2,
      "unanswered_calls": 1, "unknown_calls": 1, "known_attempts": 3,
      "asr": 0.6666666666666666, "acd_seconds": 41.5,
      "pdd_avg_ms": 220.5, "pdd_p95_ms": 320,
      "slo": {"targets": {"asr": null, "acd_min_seconds": null,
                          "pdd_p95_max_ms": null},
              "status": "not_configured",
              "breaches": [], "insufficient": []}
    }
  ],
  "totals": {"key": "", "attempts": 4, "answered_calls": 2,
             "unanswered_calls": 1, "unknown_calls": 1, "known_attempts": 3,
             "asr": 0.6666666666666666, "acd_seconds": 41.5,
             "pdd_avg_ms": 220.5, "pdd_p95_ms": 320,
             "slo": {"targets": {"asr": null, "acd_min_seconds": null,
                                 "pdd_p95_max_ms": null},
                     "status": "not_configured",
                     "breaches": [], "insufficient": []}}
}
```

## Per-tenant SLO targets

`GET /qos-slo-targets` returns the process defaults, the tenant's stored
overrides (null when it has none) and the merged `effective` targets, plus the
last write's `updated_by`/`updated_at`. `PUT /qos-slo-targets` (admin only) is
a full replacement of the override row and answers with the same view; an
all-null body removes the row. `DELETE /qos-slo-targets` (admin only) removes
the row and answers `204`, idempotently. Scoping follows the report:
`tenant_id` is required for admins, resellers and plain users are pinned to
their own tenant; writes are `403` for any non-admin.

```json
{
  "tenant_id": "t1",
  "defaults": {"asr": 0.8, "acd_min_seconds": 30, "pdd_p95_max_ms": 2000},
  "overrides": {"asr": 0.6, "acd_min_seconds": null, "pdd_p95_max_ms": null},
  "effective": {"asr": 0.6, "acd_min_seconds": 30, "pdd_p95_max_ms": 2000},
  "updated_by": "user-1", "updated_at": "2026-11-12T09:15:00Z"
}
```

These routes need `REPORTS_SCHED_DSN`; without it they return
`503 slo_unavailable`, while the QoS report itself keeps evaluating the
process defaults.

## Scheduled QoS reports

`qos` is a supported schedule `report_kind`. A QoS schedule **requires**
`group_by` and accepts the five QoS groups; `prefix_len` applies only to
`prefix`. Existing schedules remain valid. The scheduler reuses slot
uniqueness, the 10,000-row artifact cap, retention and notification delivery:
the artifact is a CSV file using the header above, and the creator's identity
email receives the signed download link when the report is ready.

## Configuration

- `REPORTS_QOS_ASR_TARGET`, `REPORTS_QOS_ACD_MIN_SECONDS`,
  `REPORTS_QOS_PDD_P95_MAX_MS` — optional SLO defaults as described above;
  per-tenant overrides are stored through `/qos-slo-targets` and need
  `REPORTS_SCHED_DSN`.
- Existing reports settings apply unchanged: `REPORTS_CLICKHOUSE`,
  `REPORTS_KAFKA`, `REPORTS_CATALOGUE_ADDR`, `REPORTS_IDENTITY_ADDR`,
  `REPORTS_ADDR`, `REPORTS_HTTP_ADDR`, `REPORTS_SCHED_DSN`,
  `REPORTS_SCHED_RETENTION_DAYS`, `REPORTS_ARTIFACT_SIGNING_SECRET`,
  `REPORTS_SIGNED_URL_TTL`, `REPORTS_PUBLIC_BASE_URL`.

## Rollback and compatibility

The feature is additive at the protobuf, HTTP/JSON and CSV levels.

- Rolling back the reports reader leaves the extra ClickHouse columns
  (`answer_state`, `answered_at`) harmless; they keep their defaults.
- Rolling back switching after new CDRs were produced does not remove those
  fields or rewrite history. Older mediation decodes the new enum fields as
  `unknown`.
- Do not downgrade mediation or billing alone to a build that rejects the new
  end reasons (`cancelled`, `no_answer`, `busy`, `failed`); those calls would be
  dead-lettered or dropped. Roll the producers and consumers together.
- The scheduler migration is forward-only; no existing migration file is
  edited. Reverting the migration requires a deliberate database restore, not
  an in-place downgrade.
- If a target configuration is rolled back, restart reports so the process
  picks up the changed defaults; per-tenant overrides take effect immediately
  and rolling back the binary leaves the `qos_slo_targets` rows harmless to an
  older reader.

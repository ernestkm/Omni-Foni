# Runbook: call quality and SLO monitoring

Scope: the QoS report (`GET /reports/qos`, `reports.v1.Reports/GetCallQuality`),
its optional SLO targets, and scheduled QoS report artifacts. API and formula
details are in [`docs/api/call-quality.md`](../../api/call-quality.md).

This runbook covers signalling outcomes only. It does not diagnose media
quality (MOS, jitter, packet loss) and does not page anyone: a breach is a
report finding, not an incident.

## Reading a report

1. Confirm the window, `group_by` and any account/trunk/destination filters.
   Dates are UTC.
2. Read `attempts`, `answered_calls`, `unanswered_calls` and `unknown_calls`
   first. `known_attempts` is the ASR denominator: answered plus unanswered.
3. Read `asr`, `acd_seconds`, `pdd_avg_ms` and `pdd_p95_ms`. An empty field or
   JSON `null` means "no answered (or known) call in this group", not zero.
4. Read the `slo` block: `status`, then `breaches`, then `insufficient`.

Rows with a large `unknown_calls` share are a data-provenance problem, not a
quality result: those calls are excluded from ASR/ACD/PDD. Investigate the
signalling path before drawing conclusions.

## SLO states

| Status | Meaning | First response |
| --- | --- | --- |
| `not_configured` | No target is set for this instance. | Nothing to evaluate; configure targets if the operator wants evaluation. |
| `met` | Every configured target has data and passes. | None. |
| `breached` | At least one configured target fails. | Triage the listed `breaches` tokens (`asr`, `acd`, `pdd_p95`) against the window and group. |
| `insufficient_data` | No configured target fails, but at least one has a null metric. | Check `insufficient`; usually no answered calls in the group or an empty window. |

Exact boundaries pass: ASR and ACD are minimums, p95 PDD is a maximum.

## Investigating a breach

1. Reproduce with the same `from`/`to` and group; compare the group row with
   the totals row (totals are computed over the whole set, not summed rows).
2. Split by `day` or `destination` to find when and where the metric moved.
3. Cross-check the CDR list (`GET /reports/cdrs`) for the affected window.
   `answer_state=unknown` rows must not be counted as answered or unanswered.
4. For ASR, check `unanswered_calls` and `end_reason` (for example `cancelled`,
   `no_answer`, `busy`, `failed`) and the trunk/SBC path.
5. For PDD, remember it is measured from the SIP answer callback receive time
   minus the CDR start time; retry delay inside sipedge is excluded.
6. For ACD, remember it is the mean over answered calls and includes calls that
   ended for any reason after answer.

Do not "fix" a report by reclassifying unknown historical CDRs. They are
intentionally unknown.

## Changing targets

Targets resolve in two layers. The reports process sets the instance defaults:

```sh
REPORTS_QOS_ASR_TARGET=0.8 \
REPORTS_QOS_ACD_MIN_SECONDS=30 \
REPORTS_QOS_PDD_P95_MAX_MS=2000
```

- Unset or empty disables that target for tenants without an override.
- ASR must be `> 0` and `<= 1`; ACD and p95 PDD must be positive integers.
- An invalid value fails reports boot; fix the environment before starting.
- There is no hot reload: restart reports to apply a changed default.
- The development compose values are illustrative, not production SLOs.
  Production should set its own values in `deploy/.env.production`.

A tenant may override any subset of those defaults through the admin API.
Overrides live in the scheduler database (`reports_sched.qos_slo_targets`, one
row per tenant) and are read on every QoS render, so a write applies
immediately with no restart:

```sh
# Read the defaults, stored overrides and merged effective targets.
curl -s "$REPORTS/http/qos-slo-targets?tenant_id=TENANT" -H "Authorization: Bearer $ADMIN"

# Replace the tenant's overrides (omitted/null fields inherit the default).
curl -s -X PUT "$REPORTS/http/qos-slo-targets?tenant_id=TENANT" \
  -H "Authorization: Bearer $ADMIN" -H 'Content-Type: application/json' \
  -d '{"asr":0.6,"acd_min_seconds":20}'

# Drop the overrides entirely; the tenant falls back to the process defaults.
curl -s -X DELETE "$REPORTS/http/qos-slo-targets?tenant_id=TENANT" -H "Authorization: Bearer $ADMIN"
```

- Reads are scoped like the reports: admins pass `tenant_id`, resellers and
  plain users are pinned to their own tenant.
- Writes are admin-only. An all-null body is equivalent to `DELETE`.
- Resellers and users evaluating a report see their tenant's overrides; a
  tenant without a row uses the process defaults for every field.
- The target routes need `REPORTS_SCHED_DSN`; with the scheduler database
  disabled they answer `503 slo_unavailable` and the QoS report keeps using
  the process defaults.
- A stored-target read failure during a report render is logged and falls back
  to the process defaults, so a scheduler-database hiccup never takes the
  call-quality report down.

## Scheduled QoS artifacts

A `qos` schedule requires `group_by`. It renders the CSV described in the API
doc (flattened `status`, `breaches`, `insufficient` and target columns, with `|`
as the token separator and a `TOTAL` row for non-empty results), stores it with
the usual slot uniqueness and retention, and notifies the creator's identity
email with a signed download link.

If the artifact is header-only, the tenant account scope or the window was
empty. If the artifact is missing, check the reports scheduler logs and
`REPORTS_SCHED_DSN`; a missed slot is skipped, not backfilled. Use the manual
run endpoint to render one on demand.

## Rollback

- Extra ClickHouse columns are harmless to an older reader; rolling back
  reports does not rewrite stored CDRs.
- Roll producers and consumers together when reverting the answer-state
  instrumentation. An older mediation or billing build may reject the new end
  reasons.
- The scheduler migration is forward-only. Reverting it needs a deliberate
  database restore.

## Evidence and retention

Keep the rendered CSV artifact, its `slot_key` and the target values in force
with any operational review. CDR retention follows the reports data policy
(`docs/compliance/data-classification.json`); the artifact retention is
`REPORTS_SCHED_RETENTION_DAYS` (default 90).

## Known limits

- No media-quality metrics, alerting, paging or automatic incident creation.
- Per-tenant SLO overrides have no hot-reload concern (they are read per
  render), but the reports process still has no UI-driven default editor: the
  process defaults come from the environment.
- No retrospective classification of historical CDRs.
- No conformance claim to an external carrier metric standard.

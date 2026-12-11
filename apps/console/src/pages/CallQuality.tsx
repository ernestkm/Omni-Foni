import { useEffect, useState, type FormEvent } from "react";
import {
  download,
  reports,
  reportsUrl,
  type QoSSLOTargetBody,
  type QualityGroup,
  type QualityRow,
  type SloEvaluation,
} from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { int, isoDay } from "../format";
import { AccountFilter, DateRange } from "../components/filters";
import {
  Banner,
  Button,
  Empty,
  Field,
  Panel,
  Segmented,
  Spinner,
  Stat,
  Tag,
} from "../components/ui";

const GROUPS: Array<{ value: QualityGroup; label: string }> = [
  { value: "day", label: "Day" },
  { value: "destination", label: "Destination" },
  { value: "account", label: "Account" },
  { value: "trunk", label: "Trunk" },
  { value: "prefix", label: "Prefix" },
];

const KEY_HEAD: Record<QualityGroup, string> = {
  day: "UTC day",
  destination: "Destination",
  account: "Account",
  trunk: "Trunk",
  prefix: "Dial prefix",
};

const SLO_LABEL: Record<SloEvaluation["status"], string> = {
  met: "met",
  breached: "breached",
  insufficient_data: "insufficient data",
  not_configured: "no targets",
};

const SLO_TONE: Record<
  SloEvaluation["status"],
  "neutral" | "signal" | "warn" | "alarm"
> = {
  met: "signal",
  breached: "alarm",
  insufficient_data: "warn",
  not_configured: "neutral",
};

const TOKEN_LABEL: Record<string, string> = {
  asr: "ASR",
  acd: "ACD",
  pdd_p95: "p95 PDD",
};

// Null metrics mean there was no answered (or known) call to average over; they
// are shown as an em dash, never as a misleading zero.
function pct(value: number | null | undefined): string {
  return value === null || value === undefined ? "—" : `${(value * 100).toFixed(1)}%`;
}

function seconds(value: number | null | undefined): string {
  return value === null || value === undefined ? "—" : `${value.toFixed(1)} s`;
}

function millis(value: number | null | undefined): string {
  return value === null || value === undefined ? "—" : `${int(value)} ms`;
}

function tokens(list: string[]): string {
  return list.map((token) => TOKEN_LABEL[token] ?? token).join(", ");
}

function targetLine(slo: SloEvaluation): string {
  const parts: string[] = [];
  if (slo.targets.asr !== null) parts.push(`ASR ≥ ${pct(slo.targets.asr)}`);
  if (slo.targets.acd_min_seconds !== null) {
    parts.push(`ACD ≥ ${int(slo.targets.acd_min_seconds)} s`);
  }
  if (slo.targets.pdd_p95_max_ms !== null) {
    parts.push(`p95 PDD ≤ ${int(slo.targets.pdd_p95_max_ms)} ms`);
  }
  return parts.length > 0 ? parts.join(" · ") : "No SLO targets configured";
}

function SloBadge({ slo }: { slo: SloEvaluation }) {
  return (
    <div className="slo-cell">
      <Tag tone={SLO_TONE[slo.status]}>{SLO_LABEL[slo.status]}</Tag>
      {slo.breaches.length > 0 ? (
        <span className="slo-detail is-breach">Breach: {tokens(slo.breaches)}</span>
      ) : null}
      {slo.insufficient.length > 0 ? (
        <span className="slo-detail is-insufficient">
          No data: {tokens(slo.insufficient)}
        </span>
      ) : null}
    </div>
  );
}

function QualityLine({ row }: { row: QualityRow }) {
  return (
    <>
      <td className="num">{int(row.attempts)}</td>
      <td className="num">{int(row.answered_calls)}</td>
      <td className="num muted">{int(row.unanswered_calls)}</td>
      <td className="num muted">{int(row.unknown_calls)}</td>
      <td className="num">{pct(row.asr)}</td>
      <td className="num muted">{seconds(row.acd_seconds)}</td>
      <td className="num muted">{millis(row.pdd_avg_ms)}</td>
      <td className="num">{millis(row.pdd_p95_ms)}</td>
    </>
  );
}

export function CallQuality() {
  const { tenantId, tenantName, isAdmin } = useSession();
  const [from, setFrom] = useState(isoDay(-6));
  const [to, setTo] = useState(isoDay(0));
  const [account, setAccount] = useState("");
  const [destination, setDestination] = useState("");
  const [group, setGroup] = useState<QualityGroup>("day");
  const [prefixLen, setPrefixLen] = useState(3);
  const [exportError, setExportError] = useState("");

  const quality = useAsync(
    () =>
      reports.qos({
        tenantId,
        from,
        to,
        groupBy: group,
        prefixLen,
        accountIds: account ? [account] : undefined,
        destinationPrefix: destination || undefined,
      }),
    [tenantId, from, to, group, prefixLen, account, destination],
  );

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/qos", {
          tenant_id: tenantId,
          from,
          to,
          group_by: group,
          prefix_len: group === "prefix" ? prefixLen : undefined,
          account_id: account || undefined,
          destination_prefix: destination || undefined,
          format: "csv",
        }),
        `qos-${group}-${from}-${to}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  const rows = quality.data?.rows ?? [];
  const totals = quality.data?.totals;

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Call quality</h1>
          <p className="page-sub">
            {tenantName} · ASR, ACD and post-dial delay with SLO evaluation
          </p>
        </div>
        <Button onClick={exportCsv}>
          Export CSV
        </Button>
      </header>

      <Panel title="Filters" className="filters-panel">
        <div className="filter-grid">
          <DateRange from={from} to={to} onFrom={setFrom} onTo={setTo} />
          <AccountFilter tenantId={tenantId} value={account} onChange={setAccount} />
          <Field label="Destination prefix" htmlFor="qos-prefix">
            <input
              id="qos-prefix"
              className="input"
              value={destination}
              onChange={(e) => setDestination(e.target.value.replace(/[^\d+]/g, ""))}
              placeholder="e.g. 2782"
              inputMode="numeric"
            />
          </Field>
          {group === "prefix" ? (
            <Field label="Prefix length" htmlFor="qos-prefix-len" hint="1–15 digits">
              <input
                id="qos-prefix-len"
                className="input input-narrow"
                type="number"
                min={1}
                max={15}
                value={prefixLen}
                onChange={(e) =>
                  setPrefixLen(Math.min(15, Math.max(1, Number(e.target.value) || 1)))
                }
              />
            </Field>
          ) : null}
        </div>
      </Panel>

      <div className="group-bar">
        <span className="group-label">Group by</span>
        <Segmented value={group} options={GROUPS} onChange={setGroup} label="Group by" />
      </div>

      {exportError ? <Banner tone="error">{exportError}</Banner> : null}
      {quality.error ? <Banner tone="error">{quality.error}</Banner> : null}

      <div className="stat-row">
        <Stat label="ASR" value={pct(totals?.asr)} {...metricView(totals?.slo, "asr")} />
        <Stat
          label="ACD"
          value={seconds(totals?.acd_seconds)}
          {...metricView(totals?.slo, "acd")}
        />
        <Stat
          label="p95 PDD"
          value={millis(totals?.pdd_p95_ms)}
          {...metricView(totals?.slo, "pdd_p95")}
        />
      </div>

      <Panel
        title="Groups"
        meta={`${int(rows.length)} groups`}
        actions={
          <Button variant="quiet" onClick={quality.reload}>
            Reload
          </Button>
        }
      >
        {quality.loading && !quality.data ? (
          <Spinner label="Aggregating call quality" />
        ) : totals ? (
          <>
            <p className="slo-targets">
              <span className="muted">Targets</span> · {targetLine(totals.slo)}
              {totals.slo.status !== "not_configured" ? (
                <>
                  {" "}
                  · overall{" "}
                  <Tag tone={SLO_TONE[totals.slo.status]}>
                    {SLO_LABEL[totals.slo.status]}
                  </Tag>
                </>
              ) : null}
            </p>
            {rows.length > 0 ? (
              <div className="table-wrap">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>{KEY_HEAD[group]}</th>
                      <th className="num">Attempts</th>
                      <th className="num">Answered</th>
                      <th className="num">Unanswered</th>
                      <th className="num">Unknown</th>
                      <th className="num">ASR</th>
                      <th className="num">ACD</th>
                      <th className="num">PDD avg</th>
                      <th className="num">p95 PDD</th>
                      <th>SLO</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((row) => (
                      <tr key={row.key || "(empty)"}>
                        <td className={group === "day" ? "mono" : ""}>{row.key || "—"}</td>
                        <QualityLine row={row} />
                        <td>
                          <SloBadge slo={row.slo} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                  <tfoot>
                    <tr>
                      <td>Total</td>
                      <QualityLine row={totals} />
                      <td>
                        <SloBadge slo={totals.slo} />
                      </td>
                    </tr>
                  </tfoot>
                </table>
              </div>
            ) : (
              <Empty
                title="No calls in this window"
                hint="Widen the date range or clear the account and prefix filters."
              />
            )}
          </>
        ) : null}
      </Panel>

      <p className="page-foot">
        ASR is answered over known attempts (answered + unanswered); unknown
        historical rows count as attempts but not in the ratio. ACD and PDD use
        answered calls only. A dash means there was no call to average over.
        Targets and SLO verdicts are evaluated at render time.
      </p>

      {isAdmin && tenantId ? <SloTargetEditor tenantId={tenantId} /> : null}
    </div>
  );
}

// Admin-only editor for a tenant's QoS SLO overrides. Each blank field inherits
// the process default; saving an all-blank form removes the tenant's row.
function SloTargetEditor({ tenantId }: { tenantId: string }) {
  const view = useAsync(() => reports.qosSlo({ tenantId }), [tenantId]);
  const [asr, setAsr] = useState("");
  const [acd, setAcd] = useState("");
  const [pdd, setPdd] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  // Re-seed the form whenever the stored view reloads (tenant switch or save).
  useEffect(() => {
    const ov = view.data?.overrides;
    setAsr(ov?.asr != null ? String(ov.asr) : "");
    setAcd(ov?.acd_min_seconds != null ? String(ov.acd_min_seconds) : "");
    setPdd(ov?.pdd_p95_max_ms != null ? String(ov.pdd_p95_max_ms) : "");
  }, [view.data]);

  const defaults = view.data?.defaults;

  function report(err: unknown) {
    setNotice("");
    setError(err instanceof Error ? err.message : String(err));
  }

  function numberOrNull(raw: string): number | null {
    const trimmed = raw.trim();
    return trimmed === "" ? null : Number(trimmed);
  }

  async function save(event: FormEvent) {
    event.preventDefault();
    setBusy("save");
    setError("");
    setNotice("");
    const body: QoSSLOTargetBody = {
      asr: numberOrNull(asr),
      acd_min_seconds: numberOrNull(acd),
      pdd_p95_max_ms: numberOrNull(pdd),
    };
    if (
      [body.asr, body.acd_min_seconds, body.pdd_p95_max_ms].some(
        (v) => v !== null && !Number.isFinite(v),
      )
    ) {
      setBusy("");
      setError("Targets must be numbers, or blank to inherit the default.");
      return;
    }
    try {
      await reports.putQosSlo(tenantId, body);
      setNotice("Overrides saved. The QoS report and schedules use them right away.");
      view.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function inherit() {
    if (!window.confirm("Remove this tenant's SLO overrides and use the process defaults?")) {
      return;
    }
    setBusy("reset");
    setError("");
    setNotice("");
    try {
      await reports.deleteQosSlo(tenantId);
      setNotice("Overrides removed; the tenant now uses the process defaults.");
      view.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  return (
    <Panel
      title="SLO targets"
      meta={view.data?.updated_at ? `updated ${view.data.updated_at}` : "process defaults"}
    >
      <p className="slo-targets">
        <span className="muted">Defaults</span> ·{" "}
        {defaults ? targetLine({ ...emptySlo(), targets: defaults }) : "—"}
      </p>
      {view.loading && !view.data ? (
        <Spinner label="Loading SLO targets" />
      ) : view.error ? (
        <Banner tone="error">{view.error}</Banner>
      ) : (
        <form className="inline-form" onSubmit={save}>
          <Field label="Min ASR" htmlFor="slo-asr" hint="0–1, blank inherits">
            <input
              id="slo-asr"
              className="input"
              type="number"
              step="0.01"
              min="0"
              max="1"
              value={asr}
              onChange={(e) => setAsr(e.target.value)}
              placeholder={defaults?.asr != null ? String(defaults.asr) : "none"}
            />
          </Field>
          <Field label="Min ACD (s)" htmlFor="slo-acd" hint="Positive seconds, blank inherits">
            <input
              id="slo-acd"
              className="input"
              type="number"
              min="1"
              value={acd}
              onChange={(e) => setAcd(e.target.value)}
              placeholder={
                defaults?.acd_min_seconds != null ? String(defaults.acd_min_seconds) : "none"
              }
            />
          </Field>
          <Field label="Max p95 PDD (ms)" htmlFor="slo-pdd" hint="Positive ms, blank inherits">
            <input
              id="slo-pdd"
              className="input"
              type="number"
              min="1"
              value={pdd}
              onChange={(e) => setPdd(e.target.value)}
              placeholder={
                defaults?.pdd_p95_max_ms != null ? String(defaults.pdd_p95_max_ms) : "none"
              }
            />
          </Field>
          <Button type="submit" disabled={busy !== ""}>
            Save
          </Button>
          <Button type="button" variant="quiet" onClick={inherit} disabled={busy !== ""}>
            Inherit defaults
          </Button>
        </form>
      )}
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner tone="error">{error}</Banner> : null}
    </Panel>
  );
}

function emptySlo(): SloEvaluation {
  return {
    targets: { asr: null, acd_min_seconds: null, pdd_p95_max_ms: null },
    status: "not_configured",
    breaches: [],
    insufficient: [],
  };
}

type SloToken = SloEvaluation["breaches"][number];

function targetOf(slo: SloEvaluation, token: SloToken): string {
  if (token === "asr") {
    return slo.targets.asr !== null ? `target ≥ ${pct(slo.targets.asr)}` : "";
  }
  if (token === "acd") {
    return slo.targets.acd_min_seconds !== null
      ? `target ≥ ${int(slo.targets.acd_min_seconds)} s`
      : "";
  }
  return slo.targets.pdd_p95_max_ms !== null
    ? `target ≤ ${int(slo.targets.pdd_p95_max_ms)} ms`
    : "";
}

// Each card reports its own metric: a breach on one metric must not paint the
// other two as failing, and insufficient data is never shown as a breach.
function metricView(
  slo: SloEvaluation | undefined,
  token: SloToken,
): { hint: string; tone: "default" | "signal" | "warn" | "alarm" } {
  if (!slo) return { hint: "awaiting data", tone: "default" };
  if (slo.breaches.includes(token)) {
    // ASR/ACD are minimums; p95 PDD is a maximum, so its breach is above target.
    return {
      hint: token === "pdd_p95" ? "above target" : "below target",
      tone: "alarm",
    };
  }
  if (slo.insufficient.includes(token)) {
    return { hint: "target set · no data", tone: "warn" };
  }
  const target = targetOf(slo, token);
  if (!target) return { hint: "no target configured", tone: "default" };
  return { hint: `${target} · met`, tone: "signal" };
}

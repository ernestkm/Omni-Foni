import { useState } from "react";
import { download, reports, reportsUrl, type SummaryGroup } from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { duration, int, isoDay, money } from "../format";
import { AccountFilter, DateRange } from "../components/filters";
import {
  Banner,
  Button,
  Empty,
  Field,
  Panel,
  Segmented,
  Spinner,
} from "../components/ui";

const GROUPS: Array<{ value: SummaryGroup; label: string }> = [
  { value: "day", label: "Day" },
  { value: "destination", label: "Destination" },
  { value: "account", label: "Account" },
  { value: "trunk", label: "Trunk" },
  { value: "prefix", label: "Prefix" },
];

const KEY_HEAD: Record<SummaryGroup, string> = {
  day: "UTC day",
  destination: "Destination",
  account: "Account",
  trunk: "Trunk",
  prefix: "Dial prefix",
};

export function Summary() {
  const { tenantId, tenantName } = useSession();
  const [from, setFrom] = useState(isoDay(-29));
  const [to, setTo] = useState(isoDay(0));
  const [account, setAccount] = useState("");
  const [group, setGroup] = useState<SummaryGroup>("day");
  const [prefixLen, setPrefixLen] = useState(3);
  const [exportError, setExportError] = useState("");

  const summary = useAsync(
    () =>
      reports.summary({
        tenantId,
        from,
        to,
        groupBy: group,
        prefixLen: group === "prefix" ? prefixLen : undefined,
        accountIds: account ? [account] : undefined,
      }),
    [tenantId, from, to, group, prefixLen, account],
  );

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/summary", {
          tenant_id: tenantId,
          from,
          to,
          group_by: group,
          prefix_len: group === "prefix" ? prefixLen : undefined,
          account_ids: account || undefined,
          format: "csv",
        }),
        `summary-${group}-${from}-${to}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  const rows = summary.data?.rows ?? [];
  const max = rows.reduce((peak, row) => Math.max(peak, row.amount_minor), 0);

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Rating summary</h1>
          <p className="page-sub">{tenantName} · aggregated from rated CDRs</p>
        </div>
        <Button onClick={exportCsv}>Export CSV</Button>
      </header>

      <Panel title="Filters" className="filters-panel">
        <div className="filter-grid">
          <DateRange from={from} to={to} onFrom={setFrom} onTo={setTo} />
          <AccountFilter tenantId={tenantId} value={account} onChange={setAccount} />
          {group === "prefix" ? (
            <Field label="Prefix length" htmlFor="prefix-len" hint="1–15 digits">
              <input
                id="prefix-len"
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
      {summary.error ? <Banner tone="error">{summary.error}</Banner> : null}

      <Panel
        title="Totals"
        meta={`${int(rows.length)} groups`}
        actions={
          <Button variant="quiet" onClick={summary.reload}>
            Reload
          </Button>
        }
      >
        {summary.loading && !summary.data ? (
          <Spinner label="Aggregating" />
        ) : rows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>{KEY_HEAD[group]}</th>
                  <th className="num">Calls</th>
                  <th className="num">Seconds</th>
                  <th className="num">Amount</th>
                  <th className="share-head">Share</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.key || "(empty)"}>
                    <td className={group === "day" ? "mono" : ""}>{row.key || "—"}</td>
                    <td className="num">{int(row.calls)}</td>
                    <td className="num muted">{int(row.seconds)}</td>
                    <td className="num">{money(row.amount_minor)}</td>
                    <td className="share-cell">
                      <span className="share-track">
                        <span
                          className="share-fill"
                          style={{
                            width: max > 0 ? `${Math.max(2, (row.amount_minor / max) * 100)}%` : "0%",
                          }}
                        />
                      </span>
                    </td>
                  </tr>
                ))}
              </tbody>
              <tfoot>
                <tr>
                  <td>Total</td>
                  <td className="num">{int(summary.data?.totals.calls ?? 0)}</td>
                  <td className="num">{int(summary.data?.totals.seconds ?? 0)}</td>
                  <td className="num strong">{money(summary.data?.totals.amount_minor ?? 0)}</td>
                  <td className="share-cell muted">{duration(summary.data?.totals.seconds ?? 0)}</td>
                </tr>
              </tfoot>
            </table>
          </div>
        ) : (
          <Empty title="Nothing rated in this window" hint="Try a wider range or another grouping." />
        )}
      </Panel>

      <p className="page-foot">
        Aggregates come from the reports ClickHouse projection, which is
        forward-only and rated at ingestion. Unrated CDRs carry no amount and do
        not appear in money totals.
      </p>
    </div>
  );
}

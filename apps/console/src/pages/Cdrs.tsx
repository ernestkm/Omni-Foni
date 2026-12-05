import { useState } from "react";
import { download, reports, reportsUrl } from "../api";
import { useSession } from "../session";
import { usePaged } from "../usePaged";
import { duration, int, isoDay, money, rate, stamp } from "../format";
import { AccountFilter, DateRange } from "../components/filters";
import {
  Banner,
  Button,
  Empty,
  Field,
  Pager,
  Panel,
  Spinner,
  Tag,
} from "../components/ui";

export function Cdrs() {
  const { tenantId, tenantName, canReport } = useSession();
  const [from, setFrom] = useState(isoDay(-6));
  const [to, setTo] = useState(isoDay(0));
  const [account, setAccount] = useState("");
  const [prefix, setPrefix] = useState("");
  const [endReason, setEndReason] = useState("");
  const [exportError, setExportError] = useState("");

  const page = usePaged(
    (cursor) =>
      reports
        .cdrs({
          tenantId,
          from,
          to,
          accountIds: account ? [account] : undefined,
          destinationPrefix: prefix || undefined,
          endReason: endReason || undefined,
          limit: 50,
          cursor: cursor || undefined,
        })
        .then((res) => ({ items: res.cdrs, next: res.next_cursor })),
    [tenantId, from, to, account, prefix, endReason],
  );

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/cdrs", {
          tenant_id: tenantId,
          from,
          to,
          account_ids: account || undefined,
          destination_prefix: prefix || undefined,
          end_reason: endReason || undefined,
          format: "csv",
        }),
        `cdrs-${from}-${to}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">CDR search</h1>
          <p className="page-sub">{tenantName} · rated call detail records</p>
        </div>
        <Button onClick={exportCsv} disabled={!canReport}>
          Export CSV
        </Button>
      </header>

      <Panel title="Filters" className="filters-panel">
        <div className="filter-grid">
          <DateRange from={from} to={to} onFrom={setFrom} onTo={setTo} />
          <AccountFilter tenantId={tenantId} value={account} onChange={setAccount} />
          <Field label="Destination prefix" htmlFor="prefix">
            <input
              id="prefix"
              className="input"
              value={prefix}
              onChange={(e) => setPrefix(e.target.value.replace(/[^\d+]/g, ""))}
              placeholder="e.g. 2782"
              inputMode="numeric"
            />
          </Field>
          <Field label="End reason" htmlFor="end-reason">
            <input
              id="end-reason"
              className="input"
              value={endReason}
              onChange={(e) => setEndReason(e.target.value)}
              placeholder="normal, exhausted…"
            />
          </Field>
        </div>
      </Panel>

      {exportError ? <Banner tone="error">{exportError}</Banner> : null}
      {page.error ? <Banner tone="error">{page.error}</Banner> : null}

      <Panel
        title="Records"
        meta={`${int(page.rows.length)} loaded`}
        actions={
          <Button variant="quiet" onClick={page.reload}>
            Reload
          </Button>
        }
      >
        {page.loading && page.rows.length === 0 ? (
          <Spinner label="Querying ClickHouse" />
        ) : page.rows.length > 0 ? (
          <>
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Started</th>
                    <th>Call</th>
                    <th>Account</th>
                    <th>Destination</th>
                    <th>CLI</th>
                    <th>Trunk</th>
                    <th className="num">Secs</th>
                    <th className="num">Rate/s</th>
                    <th className="num">Amount</th>
                    <th>End</th>
                  </tr>
                </thead>
                <tbody>
                  {page.rows.map((cdr) => (
                    <tr key={cdr.call_id}>
                      <td className="mono muted">{stamp(cdr.started_at_ms)}</td>
                      <td className="mono muted" title={cdr.call_id}>
                        {cdr.call_id.slice(0, 10)}
                      </td>
                      <td>{cdr.account_id}</td>
                      <td className="mono">{cdr.destination}</td>
                      <td className="mono muted">{cdr.cli || "—"}</td>
                      <td className="mono muted">{cdr.trunk_id || "—"}</td>
                      <td className="num">{int(cdr.charged_seconds)}</td>
                      <td className="num muted">{rate(cdr.rate_per_sec)}</td>
                      <td className="num">
                        {cdr.rate_missing ? <Tag tone="warn">no rate</Tag> : money(cdr.amount_minor)}
                      </td>
                      <td>
                        <Tag tone={cdr.end_reason === "normal" ? "neutral" : "warn"}>
                          {cdr.end_reason || "—"}
                        </Tag>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Pager cursor={page.next} loading={page.loading} onMore={page.more} />
          </>
        ) : (
          <Empty
            title="No records match"
            hint="Widen the date range or clear the prefix and end-reason filters."
          />
        )}
      </Panel>

      <p className="page-foot">
        Charged seconds include the one-second OCS tick granularity. Rate is
        minor units per second; amount is ROUND(seconds × rate).
        {page.rows.length > 0
          ? ` Loaded page spans ${duration(page.rows.reduce((sum, row) => sum + row.charged_seconds, 0))}.`
          : ""}
      </p>
    </div>
  );
}

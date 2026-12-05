import { useState } from "react";
import { download, reports, reportsUrl } from "../api";
import { useSession } from "../session";
import { usePaged } from "../usePaged";
import { duration, int, isoDay, money, stamp } from "../format";
import { AccountFilter, DateRange } from "../components/filters";
import { Banner, Button, Empty, Pager, Panel, Spinner } from "../components/ui";

export function Charges() {
  const { tenantId, tenantName } = useSession();
  const [from, setFrom] = useState(isoDay(-29));
  const [to, setTo] = useState(isoDay(0));
  const [account, setAccount] = useState("");
  const [exportError, setExportError] = useState("");

  const page = usePaged(
    (cursor) =>
      reports
        .charges({
          tenantId,
          from,
          to,
          accountIds: account ? [account] : undefined,
          limit: 50,
          cursor: cursor || undefined,
        })
        .then((res) => ({ items: res.charges, next: res.next_cursor })),
    [tenantId, from, to, account],
  );

  const charged = page.rows.reduce((sum, row) => sum + row.amount_minor, 0);
  const seconds = page.rows.reduce((sum, row) => sum + row.charged_seconds, 0);

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/charges", {
          tenant_id: tenantId,
          from,
          to,
          account_ids: account || undefined,
          format: "csv",
        }),
        `charges-${from}-${to}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">OCS charges</h1>
          <p className="page-sub">{tenantName} · per-session ledger aggregates</p>
        </div>
        <Button onClick={exportCsv}>Export CSV</Button>
      </header>

      <Panel title="Filters" className="filters-panel">
        <div className="filter-grid">
          <DateRange from={from} to={to} onFrom={setFrom} onTo={setTo} />
          <AccountFilter tenantId={tenantId} value={account} onChange={setAccount} />
        </div>
      </Panel>

      {exportError ? <Banner tone="error">{exportError}</Banner> : null}
      {page.error ? <Banner tone="error">{page.error}</Banner> : null}

      <Panel
        title="Sessions"
        meta={`${int(page.rows.length)} loaded · ${duration(seconds)} · ${money(charged)}`}
        actions={
          <Button variant="quiet" onClick={page.reload}>
            Reload
          </Button>
        }
      >
        {page.loading && page.rows.length === 0 ? (
          <Spinner label="Reading the charging ledger" />
        ) : page.rows.length > 0 ? (
          <>
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Last charge</th>
                    <th>Session</th>
                    <th>Account</th>
                    <th className="num">Seconds</th>
                    <th className="num">Charged</th>
                    <th className="num">Balance after</th>
                  </tr>
                </thead>
                <tbody>
                  {page.rows.map((charge) => (
                    <tr key={charge.session_id}>
                      <td className="mono muted">{stamp(charge.last_charged_at_ms)}</td>
                      <td className="mono muted" title={charge.session_id}>
                        {charge.session_id.slice(0, 10)}
                      </td>
                      <td>{charge.account_id}</td>
                      <td className="num">{int(charge.charged_seconds)}</td>
                      <td className="num val-alarm">{money(charge.amount_minor)}</td>
                      <td className="num">{money(charge.balance_after)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Pager cursor={page.next} loading={page.loading} onMore={page.more} />
          </>
        ) : (
          <Empty
            title="No charges in this window"
            hint="Only sessions with committed ledger deltas are aggregated."
          />
        )}
      </Panel>

      <p className="page-foot">
        Charged amounts are the negative sum of ledger deltas, so they display as
        a deduction. Balance after is the newest ledger row for the session.
      </p>
    </div>
  );
}

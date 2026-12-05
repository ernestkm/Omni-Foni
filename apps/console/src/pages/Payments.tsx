import { useState } from "react";
import { download, reports, reportsUrl } from "../api";
import { useSession } from "../session";
import { usePaged } from "../usePaged";
import { int, isoDay, money, stamp } from "../format";
import { AccountFilter, DateRange } from "../components/filters";
import { Banner, Button, Empty, Pager, Panel, Spinner, Tag } from "../components/ui";

export function Payments() {
  const { tenantId, tenantName } = useSession();
  const [from, setFrom] = useState(isoDay(-29));
  const [to, setTo] = useState(isoDay(0));
  const [account, setAccount] = useState("");
  const [exportError, setExportError] = useState("");

  const page = usePaged(
    (cursor) =>
      reports
        .payments({
          tenantId,
          from,
          to,
          accountIds: account ? [account] : undefined,
          limit: 50,
          cursor: cursor || undefined,
        })
        .then((res) => ({ items: res.payments, next: res.next_cursor })),
    [tenantId, from, to, account],
  );

  const loadedTotal = page.rows.reduce((sum, row) => sum + row.amount_minor, 0);

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/payments", {
          tenant_id: tenantId,
          from,
          to,
          account_ids: account || undefined,
          format: "csv",
        }),
        `payments-${from}-${to}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Payments</h1>
          <p className="page-sub">{tenantName} · gateway-settled receipts</p>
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
        title="Recorded payments"
        meta={`${int(page.rows.length)} loaded · ${money(loadedTotal)}`}
        actions={
          <Button variant="quiet" onClick={page.reload}>
            Reload
          </Button>
        }
      >
        {page.loading && page.rows.length === 0 ? (
          <Spinner label="Reading the payments ledger" />
        ) : page.rows.length > 0 ? (
          <>
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Recorded</th>
                    <th className="num">ID</th>
                    <th>Gateway</th>
                    <th>Account</th>
                    <th className="num">Amount</th>
                    <th>Status</th>
                    <th>Event</th>
                  </tr>
                </thead>
                <tbody>
                  {page.rows.map((payment) => (
                    <tr key={payment.payment_id}>
                      <td className="mono muted">{stamp(payment.created_at_ms)}</td>
                      <td className="num muted">{payment.payment_id}</td>
                      <td className="mono">{payment.gateway || "—"}</td>
                      <td>{payment.account_id}</td>
                      <td className="num val-signal">{money(payment.amount_minor)}</td>
                      <td>
                        <Tag tone={payment.status === "succeeded" ? "signal" : "neutral"}>
                          {payment.status || "recorded"}
                        </Tag>
                      </td>
                      <td className="mono muted" title={payment.event_id}>
                        {payment.event_id.slice(0, 16) || "—"}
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
            title="No payments in this window"
            hint="Webhook receipts are recorded once per gateway event id."
          />
        )}
      </Panel>

      <p className="page-foot">
        The loaded total covers only the rows fetched so far; the CSV export caps
        at 10,000 rows and is the authoritative extract. Event ids are the
        webhook idempotency key.
      </p>
    </div>
  );
}

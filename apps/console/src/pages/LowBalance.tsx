import { useState } from "react";
import { download, reports, reportsUrl } from "../api";
import { useSession } from "../session";
import { usePaged } from "../usePaged";
import { int, money } from "../format";
import { Banner, Button, Empty, Field, Pager, Panel, Spinner, Tag } from "../components/ui";

const PRESETS = [
  { label: "≤ 0", value: 0 },
  { label: "≤ 1.00", value: 10_000 },
  { label: "≤ 10.00", value: 100_000 },
];

export function LowBalance() {
  const { tenantId, tenantName } = useSession();
  const [threshold, setThreshold] = useState(0);
  const [exportError, setExportError] = useState("");

  const page = usePaged(
    (cursor) =>
      reports
        .lowBalance({
          tenantId,
          threshold,
          limit: 50,
          cursor: cursor || undefined,
        })
        .then((res) => ({ items: res.accounts, next: res.next_cursor })),
    [tenantId, threshold],
  );

  async function exportCsv() {
    setExportError("");
    try {
      await download(
        reportsUrl("/reports/low-balance", {
          tenant_id: tenantId,
          threshold,
          format: "csv",
        }),
        `low-balance-${threshold}.csv`,
      );
    } catch (err) {
      setExportError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Low balance</h1>
          <p className="page-sub">{tenantName} · prepaid and postpaid accounts at risk</p>
        </div>
        <Button onClick={exportCsv}>Export CSV</Button>
      </header>

      <Panel title="Threshold" className="filters-panel">
        <div className="filter-grid">
          <Field
            label="Balance at or below"
            htmlFor="threshold"
            hint="Minor units (1/10000). 10000 = 1.00."
          >
            <input
              id="threshold"
              className="input input-narrow"
              type="number"
              value={threshold}
              onChange={(e) => setThreshold(Number(e.target.value) || 0)}
            />
          </Field>
          <div className="range-presets threshold-presets">
            {PRESETS.map((preset) => (
              <button
                key={preset.value}
                type="button"
                className={`chip ${threshold === preset.value ? "is-on" : ""}`}
                onClick={() => setThreshold(preset.value)}
              >
                {preset.label}
              </button>
            ))}
          </div>
          <div className="threshold-readout">
            <span className="stat-label">Showing</span>
            <span className="mono">{money(threshold)} or less</span>
          </div>
        </div>
      </Panel>

      {exportError ? <Banner tone="error">{exportError}</Banner> : null}
      {page.error ? <Banner tone="error">{page.error}</Banner> : null}

      <Panel
        title="Accounts"
        meta={`${int(page.rows.length)} loaded`}
        actions={
          <Button variant="quiet" onClick={page.reload}>
            Reload
          </Button>
        }
      >
        {page.loading && page.rows.length === 0 ? (
          <Spinner label="Reading balances" />
        ) : page.rows.length > 0 ? (
          <>
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Account</th>
                    <th>Kind</th>
                    <th className="num">Balance</th>
                    <th className="num">Credit limit</th>
                    <th>Currency</th>
                  </tr>
                </thead>
                <tbody>
                  {page.rows.map((account) => (
                    <tr key={account.account_id}>
                      <td>{account.account_id}</td>
                      <td>
                        <Tag tone={account.kind === "postpaid" ? "warn" : "neutral"}>
                          {account.kind || "prepaid"}
                        </Tag>
                      </td>
                      <td className="num val-alarm">{money(account.balance, account.currency)}</td>
                      <td className="num muted">
                        {money(account.credit_limit, account.currency)}
                      </td>
                      <td className="mono muted">{account.currency || "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Pager cursor={page.next} loading={page.loading} onMore={page.more} />
          </>
        ) : (
          <Empty
            title="Nothing under the threshold"
            hint="Every account in scope is funded above the selected balance."
          />
        )}
      </Panel>

      <p className="page-foot">
        Both prepaid and postpaid accounts are listed. Postpaid balances may go
        negative down to the credit limit; the threshold is compared literally.
      </p>
    </div>
  );
}

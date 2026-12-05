import { reports } from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { day, duration, int, isoDay, money, stamp } from "../format";
import { Banner, Button, Empty, Panel, Spinner, Stat, Tag } from "../components/ui";

export function Overview({ onNavigate }: { onNavigate: (route: string) => void }) {
  const { tenantId, canReport, tenantName } = useSession();
  const today = isoDay(0);

  const summary = useAsync(
    () =>
      canReport
        ? reports.summary({ tenantId, from: today, to: today, groupBy: "day" })
        : Promise.resolve(null),
    [tenantId, today, canReport],
  );

  const live = useAsync(
    () => (canReport ? reports.liveCalls({ tenantId }) : Promise.resolve(null)),
    [tenantId, canReport],
  );

  const low = useAsync(
    () => (canReport ? reports.lowBalance({ tenantId, threshold: 0, limit: 6 }) : Promise.resolve(null)),
    [tenantId, canReport],
  );

  const recent = useAsync(
    () =>
      canReport
        ? reports.cdrs({ tenantId, from: isoDay(-6), to: today, limit: 8 })
        : Promise.resolve(null),
    [tenantId, today, canReport],
  );

  if (!canReport) {
    return (
      <div className="page">
        <header className="page-head">
          <div>
            <h1 className="page-title">Overview</h1>
            <p className="page-sub">{tenantName}</p>
          </div>
        </header>
        <Banner tone="info">
          Your role has no reporting scope. Ask an administrator for the
          <code> reseller </code> or <code>admin</code> role to see call and
          money data.
        </Banner>
      </div>
    );
  }

  const totals = summary.data?.totals;
  const error = summary.error || live.error || low.error || recent.error;

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Operations overview</h1>
          <p className="page-sub">
            {tenantName} · UTC day {today}
          </p>
        </div>
        <Button
          onClick={() => {
            summary.reload();
            live.reload();
            low.reload();
            recent.reload();
          }}
        >
          Refresh
        </Button>
      </header>

      {error ? <Banner tone="error">{error}</Banner> : null}

      <div className="stat-row">
        <Stat
          label="Billed today"
          value={totals ? money(totals.amount_minor) : "—"}
          hint={totals ? `${int(totals.calls)} calls · ${duration(totals.seconds)}` : "no rated calls yet"}
          tone="signal"
        />
        <Stat
          label="Live calls"
          value={live.data ? int(live.data.calls.length) : "—"}
          hint="in the switching registry right now"
        />
        <Stat
          label="Accounts at or below zero"
          value={low.data ? int(low.data.accounts.length) : "—"}
          hint="balance ≤ 0, prepaid and postpaid"
          tone={low.data && low.data.accounts.length > 0 ? "warn" : "default"}
        />
        <Stat
          label="Recent CDR window"
          value={recent.data ? int(recent.data.cdrs.length) : "—"}
          hint="last 7 days, first page"
        />
      </div>

      <div className="split">
        <Panel
          title="Live calls"
          meta={live.data ? `${live.data.calls.length} active` : undefined}
          actions={
            <Button variant="quiet" onClick={() => onNavigate("live")}>
              Open
            </Button>
          }
        >
          {live.loading && !live.data ? (
            <Spinner label="Reading the switching registry" />
          ) : live.data && live.data.calls.length > 0 ? (
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Started</th>
                    <th>Account</th>
                    <th>Destination</th>
                    <th className="num">Elapsed</th>
                    <th className="num">Cap</th>
                  </tr>
                </thead>
                <tbody>
                  {live.data.calls.slice(0, 5).map((call) => (
                    <tr key={call.call_id}>
                      <td className="mono muted">{stamp(call.started_at_ms)}</td>
                      <td>{call.account_id}</td>
                      <td className="mono">{call.destination}</td>
                      <td className="num">{duration(call.elapsed_seconds)}</td>
                      <td className="num muted">{duration(call.max_seconds)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <Empty title="No calls in flight" hint="The registry is idle." />
          )}
        </Panel>

        <Panel
          title="Low balance"
          meta="threshold 0"
          actions={
            <Button variant="quiet" onClick={() => onNavigate("low-balance")}>
              Open
            </Button>
          }
        >
          {low.loading && !low.data ? (
            <Spinner label="Reading balances" />
          ) : low.data && low.data.accounts.length > 0 ? (
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Account</th>
                    <th>Kind</th>
                    <th className="num">Balance</th>
                    <th className="num">Credit</th>
                  </tr>
                </thead>
                <tbody>
                  {low.data.accounts.map((account) => (
                    <tr key={account.account_id}>
                      <td>{account.account_id}</td>
                      <td>
                        <Tag tone={account.kind === "postpaid" ? "warn" : "neutral"}>
                          {account.kind || "prepaid"}
                        </Tag>
                      </td>
                      <td className="num val-alarm">{money(account.balance, account.currency)}</td>
                      <td className="num muted">{money(account.credit_limit, account.currency)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <Empty title="No accounts below zero" hint="Every visible balance is funded." />
          )}
        </Panel>
      </div>

      <Panel
        title="Latest CDRs"
        meta="last 7 days, 8 newest"
        actions={
          <Button variant="quiet" onClick={() => onNavigate("cdrs")}>
            Search CDRs
          </Button>
        }
      >
        {recent.loading && !recent.data ? (
          <Spinner label="Reading CDRs" />
        ) : recent.data && recent.data.cdrs.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Started</th>
                  <th>Account</th>
                  <th>Destination</th>
                  <th>CLI</th>
                  <th className="num">Secs</th>
                  <th className="num">Amount</th>
                  <th>End</th>
                </tr>
              </thead>
              <tbody>
                {recent.data.cdrs.map((cdr) => (
                  <tr key={cdr.call_id}>
                    <td className="mono muted">{stamp(cdr.started_at_ms)}</td>
                    <td>{cdr.account_id}</td>
                    <td className="mono">{cdr.destination}</td>
                    <td className="mono muted">{cdr.cli || "—"}</td>
                    <td className="num">{int(cdr.charged_seconds)}</td>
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
        ) : (
          <Empty title="No CDRs in the window" hint={`Nothing rated between ${isoDay(-6)} and ${today}.`} />
        )}
      </Panel>

      <p className="page-foot">
        Money is shown in currency units; the platform stores integer minor units
        at 1/10000. {summary.data?.rows[0] ? `Day key ${day(Date.parse(summary.data.rows[0].key))}.` : ""}
      </p>
    </div>
  );
}

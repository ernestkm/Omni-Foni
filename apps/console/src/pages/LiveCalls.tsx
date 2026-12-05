import { useEffect, useState } from "react";
import { reports } from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { duration, int, stamp } from "../format";
import { Banner, Button, Empty, Panel, Spinner, Tag } from "../components/ui";

export function LiveCalls() {
  const { tenantId, canReport, tenantName } = useSession();
  const [auto, setAuto] = useState(true);

  const live = useAsync(
    () => (canReport ? reports.liveCalls({ tenantId }) : Promise.resolve(null)),
    [tenantId, canReport],
  );

  useEffect(() => {
    if (!auto) return;
    const timer = window.setInterval(() => live.reload(), 5000);
    return () => window.clearInterval(timer);
  }, [auto, live.reload]);

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Live calls</h1>
          <p className="page-sub">
            {tenantName} · switching registry snapshot
          </p>
        </div>
        <div className="head-actions">
          <label className="switch">
            <input
              type="checkbox"
              checked={auto}
              onChange={(e) => setAuto(e.target.checked)}
            />
            <span>Auto-refresh 5s</span>
          </label>
          <Button onClick={() => live.reload()}>Refresh now</Button>
        </div>
      </header>

      {live.error ? <Banner tone="error">{live.error}</Banner> : null}

      <Panel
        title="In flight"
        meta={live.data ? `${live.data.calls.length} call${live.data.calls.length === 1 ? "" : "s"}` : "—"}
      >
        {live.loading && !live.data ? (
          <Spinner label="Reading the switching registry" />
        ) : live.data && live.data.calls.length > 0 ? (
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
                  <th className="num">Elapsed</th>
                  <th className="num">Charged</th>
                  <th>Budget</th>
                </tr>
              </thead>
              <tbody>
                {live.data.calls.map((call) => {
                  const pct = call.max_seconds
                    ? Math.min(100, Math.round((call.charged_seconds / call.max_seconds) * 100))
                    : 0;
                  const critical = pct >= 85;
                  return (
                    <tr key={call.call_id}>
                      <td className="mono muted">{stamp(call.started_at_ms)}</td>
                      <td className="mono muted">{call.call_id.slice(0, 10)}</td>
                      <td>{call.account_id}</td>
                      <td className="mono">{call.destination}</td>
                      <td className="mono muted">{call.cli || "—"}</td>
                      <td className="mono muted">{call.trunk_id || "—"}</td>
                      <td className="num">{duration(call.elapsed_seconds)}</td>
                      <td className="num">{duration(call.charged_seconds)}</td>
                      <td className="budget-cell">
                        <div className="meter" aria-hidden="true">
                          <span
                            className={`meter-fill ${critical ? "is-critical" : ""}`}
                            style={{ width: `${pct}%` }}
                          />
                        </div>
                        <span className="budget-label">
                          {int(call.charged_seconds)} / {int(call.max_seconds)} s
                          {call.max_seconds === 0 ? <Tag tone="warn">unbounded</Tag> : null}
                        </span>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No calls in flight"
            hint="Start a call through the SIP edge and it appears here within five seconds."
          />
        )}
      </Panel>

      <p className="page-foot">
        Elapsed time is the registry's view at the moment of the last poll. Charged
        seconds advance per OCS tick; a call is terminated on exhaustion.
      </p>
    </div>
  );
}

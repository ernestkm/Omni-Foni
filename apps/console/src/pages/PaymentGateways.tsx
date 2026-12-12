import { useState } from "react";
import {
  paymentGateways,
  type PaymentGateway,
  type PaymentGatewayTest,
} from "../api";
import { useAsync } from "../useAsync";
import { Banner, Button, Empty, Panel, Spinner, Tag } from "../components/ui";

// Admin configuration and self-test for the payment gateway adapters.
// Credentials stay in the environment; this page reports presence only.

export function PaymentGateways() {
  const gateways = useAsync(() => paymentGateways.list(), []);
  const [busy, setBusy] = useState("");
  const [tests, setTests] = useState<Record<string, PaymentGatewayTest>>({});
  const [error, setError] = useState("");

  async function toggle(row: PaymentGateway) {
    if (!row.gateway) return;
    setBusy(row.gateway);
    setError("");
    try {
      await paymentGateways.update(row.gateway, !row.enabled);
      gateways.reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy("");
    }
  }

  async function test(row: PaymentGateway) {
    if (!row.gateway) return;
    setBusy("test:" + row.gateway);
    setError("");
    try {
      const result = await paymentGateways.test(row.gateway);
      setTests((prev) => ({ ...prev, [row.gateway as string]: result }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy("");
    }
  }

  return (
    <Panel
      title="Payment gateways"
      meta="Adapter switches, credential readiness and signed self-tests"
      actions={
        <Button variant="quiet" onClick={gateways.reload}>
          Reload
        </Button>
      }
    >
      {error ? <Banner>{error}</Banner> : null}
      {gateways.loading && !gateways.data ? (
        <Spinner label="Reading gateway settings" />
      ) : gateways.error ? (
        <Banner>{gateways.error}</Banner>
      ) : !gateways.data || gateways.data.length === 0 ? (
        <Empty title="No payment gateways configured" />
      ) : (
        <div className="table-wrap">
          <table className="grid-table">
            <thead>
              <tr>
                <th>Gateway</th>
                <th>Accepting events</th>
                <th>Credentials</th>
                <th>Webhook path</th>
                <th>Updated</th>
                <th>Self-test</th>
              </tr>
            </thead>
            <tbody>
              {gateways.data.map((row) => {
                const result = row.gateway ? tests[row.gateway] : undefined;
                return (
                  <tr key={row.gateway}>
                    <td className="strong">{row.gateway}</td>
                    <td>
                      <Button
                        variant={row.enabled ? "primary" : "quiet"}
                        disabled={busy === row.gateway}
                        onClick={() => toggle(row)}
                      >
                        {busy === row.gateway
                          ? "Saving…"
                          : row.enabled
                            ? "Enabled"
                            : "Disabled"}
                      </Button>
                    </td>
                    <td>
                      {row.ready ? (
                        <Tag tone="signal">ready</Tag>
                      ) : (
                        <Tag tone="alarm">missing</Tag>
                      )}
                      {!row.ready ? (
                        <span className="muted"> {row.missing?.join(", ")}</span>
                      ) : null}
                    </td>
                    <td className="mono muted">{row.webhook_path}</td>
                    <td className="muted">
                      {row.updated_at
                        ? `${row.updated_at.slice(0, 10)} ${row.updated_by ?? ""}`
                        : "default"}
                    </td>
                    <td>
                      <Button
                        disabled={busy === "test:" + row.gateway}
                        onClick={() => test(row)}
                      >
                        {busy === "test:" + row.gateway ? "Testing…" : "Run test"}
                      </Button>
                      {result ? (
                        <Tag tone={result.ready ? "signal" : "alarm"}>
                          {" "}
                          {result.ready ? "passed" : "failed"}
                        </Tag>
                      ) : null}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {Object.entries(tests).map(([gateway, result]) => (
        <div key={gateway} className="popout">
          <div className="popout-head">
            <span className="popout-title">{gateway} self-test</span>
            <span className="popout-meta">
              {result.ready ? "all checks passed" : "attention required"}
            </span>
          </div>
          <div className="popout-body">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Check</th>
                  <th>Result</th>
                  <th>Detail</th>
                </tr>
              </thead>
              <tbody>
                {(result.checks ?? []).map((check) => (
                  <tr key={check.name}>
                    <td>{check.name}</td>
                    <td>
                      {check.ok ? (
                        <Tag tone="signal">ok</Tag>
                      ) : (
                        <Tag tone="alarm">failed</Tag>
                      )}
                    </td>
                    <td className="muted">{check.detail || "–"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      ))}
    </Panel>
  );
}

import { type ReactNode } from "react";
import {
  assurance,

  fttx,
  mnogateway,
  paymentGateways,
  type Alarm,
  type AlarmGroup,
  type ChangeEvent,
  type FNOAdapter,
  type FNOOperation,
  type CarrierOperation,
  type MnoAdapter,
  type PaymentGateway,
} from "../api";
import { int, shortId, stamp, thisMonth } from "../format";
import { useAsync } from "../useAsync";
import { Banner, Empty, Panel, Spinner, Tag } from "../components/ui";

// One observability surface for the whole platform. Every section is a
// collapsible pop-out so an operator can keep the live signals open and the
// long-tail detail folded away.

function Popout({
  title,
  meta,
  children,
  open = false,
}: {
  title: string;
  meta?: ReactNode;
  children: ReactNode;
  open?: boolean;
}) {
  return (
    <details className="popout" open={open}>
      <summary className="popout-head">
        <span className="popout-title">{title}</span>
        {meta ? <span className="popout-meta">{meta}</span> : null}
        <span className="popout-chevron" aria-hidden="true" />
      </summary>
      <div className="popout-body">{children}</div>
    </details>
  );
}

interface Column<T> {
  header: string;
  cell: (row: T) => ReactNode;
}

function Rows<T>({
  rows,
  loading,
  error,
  empty,
  columns,
  rowKey,
}: {
  rows: T[] | undefined;
  loading: boolean;
  error: string;
  empty: string;
  columns: Column<T>[];
  rowKey: (row: T) => string;
}) {
  if (error) return <Banner>{error}</Banner>;
  if (loading && !rows) return <Spinner />;
  if (!rows || rows.length === 0) return <Empty title={empty} />;
  return (
    <div className="table-wrap">
      <table className="grid-table">
        <thead>
          <tr>
            {columns.map((column) => (
              <th key={column.header}>{column.header}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={rowKey(row)}>
              {columns.map((column) => (
                <td key={column.header}>{column.cell(row)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

const FACADES = [
  { name: "identity", path: "/api/identity/healthz" },
  { name: "reports", path: "/api/reports/healthz" },
  { name: "catalogue", path: "/api/catalogue/healthz" },
  { name: "routing", path: "/api/routing/healthz" },
  { name: "sbc", path: "/api/sbc/healthz" },
  { name: "compliance", path: "/api/compliance/healthz" },
  { name: "charging", path: "/api/charging/healthz" },
  { name: "mnogateway", path: "/api/mnogateway/healthz" },
  { name: "billing", path: "/api/billing/healthz" },
  { name: "payments", path: "/api/payments/healthz" },
];

interface Probe {
  name: string;
  path: string;
  ok: boolean;
  status: number;
}

async function probe(entry: { name: string; path: string }): Promise<Probe> {
  try {
    const res = await fetch(entry.path);
    return { ...entry, ok: res.ok, status: res.status };
  } catch {
    return { ...entry, ok: false, status: 0 };
  }
}

function HealthSection() {
  const health = useAsync(
    () => Promise.all(FACADES.map((f) => probe(f))),
    [],
  );
  const down = (health.data ?? []).filter((p) => !p.ok).length;
  return (
    <Popout
      title="Service health"
      meta={
        health.data
          ? down === 0
            ? `${health.data.length} facades up`
            : `${down} down`
          : "probing"
      }
      open
    >
      {health.loading && !health.data ? (
        <Spinner label="Probing facades" />
      ) : (
        <div className="health-grid">
          {(health.data ?? []).map((p) => (
            <div
              key={p.name}
              className={`health-cell ${p.ok ? "is-up" : "is-down"}`}
              title={p.path}
            >
              <span className="health-name">{p.name}</span>
              <span className="health-state">{p.ok ? "up" : p.status || "unreachable"}</span>
            </div>
          ))}
        </div>
      )}
    </Popout>
  );
}

function AdaptersSection() {
  const mno = useAsync(() => mnogateway.adapters(), []);
  const fno = useAsync(() => fttx.fnoAdapters(), []);
  return (
    <Popout title="Adapter and circuit health" meta="MNO + FNO">
      <div className="split">
        <div>
          <h3 className="subhead">Host MNO</h3>
          <Rows<MnoAdapter>
            rows={mno.data?.adapters}
            loading={mno.loading}
            error={mno.error}
            empty="No MNO adapters"
            rowKey={(row) => row.mno_code ?? ""}
            columns={[
              { header: "MNO", cell: (row) => row.mno_code },
              { header: "Kind", cell: (row) => row.adapter_kind },
              {
                header: "Circuit",
                cell: (row) => (
                  <Tag tone={row.circuit_state === "closed" ? "signal" : row.circuit_state === "half_open" ? "warn" : "alarm"}>
                    {row.circuit_state ?? "unknown"}
                  </Tag>
                ),
              },
            ]}
          />
        </div>
        <div>
          <h3 className="subhead">Fixed access (FNO)</h3>
          <Rows<FNOAdapter>
            rows={fno.data?.adapters}
            loading={fno.loading}
            error={fno.error}
            empty="No FNO adapters"
            rowKey={(row) => row.fno_code ?? ""}
            columns={[
              { header: "FNO", cell: (row) => row.fno_code },
              { header: "Kind", cell: (row) => row.adapter_kind },
              {
                header: "Circuit",
                cell: (row) => (
                  <Tag tone={row.circuit_state === "closed" ? "signal" : row.circuit_state === "half_open" ? "warn" : "alarm"}>
                    {row.circuit_state ?? "unknown"}
                  </Tag>
                ),
              },
            ]}
          />
        </div>
      </div>
    </Popout>
  );
}

function OperationsSection() {
  const mno = useAsync(() => mnogateway.operations({ limit: 20 }), []);
  const fno = useAsync(() => fttx.fnoOperations({ limit: 20 }), []);
  return (
    <Popout title="Gateway operations" meta="newest 20 per gateway">
      <h3 className="subhead">MNO outbox</h3>
      <Rows<CarrierOperation>
        rows={mno.data?.operations}
        loading={mno.loading}
        error={mno.error}
        empty="No MNO operations"
        rowKey={(row) => row.request_id ?? ""}
        columns={[
          { header: "Created", cell: (row) => stamp(row.created_at_ms ?? 0) },
          { header: "MNO", cell: (row) => row.mno_code },
          { header: "Operation", cell: (row) => row.operation },
          { header: "State", cell: (row) => <Tag tone={row.state === "succeeded" ? "signal" : row.state === "failed" || row.state === "dead" ? "alarm" : "warn"}>{row.state}</Tag> },
          { header: "Attempts", cell: (row) => int(row.attempt_count ?? 0) },
          { header: "Last error", cell: (row) => row.last_error ? shortId(row.last_error, 36) : "–" },
        ]}
      />
      <h3 className="subhead">FNO outbox</h3>
      <Rows<FNOOperation>
        rows={fno.data?.operations}
        loading={fno.loading}
        error={fno.error}
        empty="No FNO operations"
        rowKey={(row) => row.request_id ?? ""}
        columns={[
          { header: "Created", cell: (row) => stamp(row.created_at_ms ?? 0) },
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Operation", cell: (row) => row.operation },
          { header: "State", cell: (row) => <Tag tone={row.state === "succeeded" ? "signal" : row.state === "failed" || row.state === "dead" ? "alarm" : "warn"}>{row.state}</Tag> },
          { header: "Attempts", cell: (row) => int(row.attempt_count ?? 0) },
          { header: "Last error", cell: (row) => row.last_error ? shortId(row.last_error, 36) : "–" },
        ]}
      />
    </Popout>
  );
}

function AlarmsSection() {
  const alarms = useAsync(() => assurance.alarms({ state: "raised" }), []);
  const groups = useAsync(() => assurance.alarmGroups(), []);
  return (
    <Popout
      title="Alarms and groups"
      meta={alarms.data ? `${alarms.data.length} raised` : undefined}
    >
      <Rows<Alarm>
        rows={alarms.data}
        loading={alarms.loading}
        error={alarms.error}
        empty="No raised alarms"
        rowKey={(row) => row.alarm_id}
        columns={[
          { header: "Raised", cell: (row) => stamp(row.raised_at ? Date.parse(row.raised_at) : 0) },
          { header: "Severity", cell: (row) => <Tag tone={row.severity === "critical" ? "alarm" : row.severity === "major" ? "warn" : "neutral"}>{row.severity}</Tag> },
          { header: "Source", cell: (row) => row.source },
          { header: "Message", cell: (row) => row.message },
          { header: "Group", cell: (row) => shortId(row.alarm_group_id) },
          { header: "Service", cell: (row) => row.service_id ? shortId(row.service_id) : "–" },
        ]}
      />
      <Rows<AlarmGroup>
        rows={groups.data}
        loading={groups.loading}
        error={groups.error}
        empty="No alarm groups"
        rowKey={(row) => row.alarm_group_id}
        columns={[
          { header: "Correlation", cell: (row) => row.correlation_key },
          { header: "State", cell: (row) => <Tag tone={row.state === "active" ? "warn" : "signal"}>{row.state}</Tag> },
          { header: "Severity", cell: (row) => row.highest_severity },
          { header: "Alarms", cell: (row) => int(row.alarm_count) },
          { header: "Last raised", cell: (row) => stamp(row.last_raised_at ? Date.parse(row.last_raised_at) : 0) },
        ]}
      />
    </Popout>
  );
}

function DriftSection() {
  const period = thisMonth();
  const recon = useAsync(() => fttx.fnoReconciliation(period), [period]);
  const rows = recon.data?.comparison ?? [];
  const drifting = rows.filter((row) => row.drift).length;
  return (
    <Popout
      title="Wholesale drift"
      meta={`${period} · ${drifting} drifting`}
    >
      {recon.error ? <Banner>{recon.error}</Banner> : null}
      {recon.loading && !recon.data ? (
        <Spinner />
      ) : rows.length === 0 ? (
        <Empty title="Nothing settled or invoiced in this period" />
      ) : (
        <div className="table-wrap">
          <table className="grid-table">
            <thead>
              <tr>
                <th>FNO</th>
                <th>Settled</th>
                <th>Invoiced</th>
                <th>Delta</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => (
                <tr key={row.fno_code}>
                  <td>{row.fno_code}</td>
                  <td className="num">{row.settled_minor}</td>
                  <td className="num">{row.invoiced_minor}</td>
                  <td className="num">{row.delta_minor}</td>
                  <td>{row.drift ? <Tag tone="warn">drift</Tag> : <Tag tone="signal">matched</Tag>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Popout>
  );
}

function ChangesSection() {
  const changes = useAsync(() => assurance.changes({ limit: 25 }), []);
  return (
    <Popout title="Change trail" meta="newest configuration mutations">
      <Rows<ChangeEvent>
        rows={changes.data?.changes}
        loading={changes.loading}
        error={changes.error}
        empty="No recorded changes"
        rowKey={(row) => row.change_id}
        columns={[
          { header: "When", cell: (row) => stamp(Date.parse(row.occurred_at)) },
          { header: "Actor", cell: (row) => row.actor_email || row.actor_id || row.actor_type },
          { header: "Entity", cell: (row) => row.entity_type },
          { header: "Key", cell: (row) => <span className="mono">{shortId(row.entity_key, 28)}</span> },
          { header: "Action", cell: (row) => <Tag>{row.action}</Tag> },
          { header: "Source", cell: (row) => row.source },
        ]}
      />
    </Popout>
  );
}

function GatewayReadinessSection() {
  const gateways = useAsync(() => paymentGateways.list(), []);
  return (
    <Popout
      title="Payment gateway readiness"
      meta={gateways.data ? `${gateways.data.filter((g) => g.ready).length}/${gateways.data.length} ready` : undefined}
    >
      <Rows<PaymentGateway>
        rows={gateways.data}
        loading={gateways.loading}
        error={gateways.error}
        empty="No gateways"
        rowKey={(row) => row.gateway ?? ""}
        columns={[
          { header: "Gateway", cell: (row) => row.gateway },
          { header: "Enabled", cell: (row) => (row.enabled ? <Tag tone="signal">on</Tag> : <Tag>off</Tag>) },
          { header: "Ready", cell: (row) => (row.ready ? <Tag tone="signal">ready</Tag> : <Tag tone="alarm">missing</Tag>) },
          { header: "Missing", cell: (row) => row.missing?.join(", ") || "–" },
        ]}
      />
    </Popout>
  );
}

function RuntimeSection() {
  return (
    <Popout title="Telemetry pipeline" meta="where the signals go">
      <dl className="kv">
        <dt>Logs</dt>
        <dd>Structured JSON from every service, PII-redacted by <code>omnifoni/observability</code>.</dd>
        <dt>Traces</dt>
        <dd>OTLP/gRPC to Jaeger (<code>:4317</code>, UI <code>:16686</code> on the operator network), propagated across HTTP, gRPC and Kafka.</dd>
        <dt>Metrics</dt>
        <dd>Per-service OTLP meters; the health matrix above is the console-visible liveness view.</dd>
        <dt>Audit</dt>
        <dd>Catalogue/routing/SBC change trail, alarm groups, gateway outboxes and the billing drift comparison.</dd>
        <dt>Console</dt>
        <dd>
          Bundle <code>{document.querySelector("script[src]")?.getAttribute("src") ?? "inline"}</code> · tenant{" "}
          <code>{localStorage.getItem("omnifoni.tenant") ?? "session-scoped"}</code>
        </dd>
      </dl>
    </Popout>
  );
}

export function Observability() {
  return (
    <Panel title="Observability" meta="Every signal, one page · sections pop out">
      <div className="popout-stack">
        <HealthSection />
        <AdaptersSection />
        <OperationsSection />
        <AlarmsSection />
        <DriftSection />
        <ChangesSection />
        <GatewayReadinessSection />
        <RuntimeSection />
      </div>
    </Panel>
  );
}

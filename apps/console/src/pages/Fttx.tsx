import { useState, type FormEvent, type ReactNode } from "react";
import {
  fttx,
  type FNOAdapter,
  type FNOInvoice,
  type FNOOperation,
  type FNOOperationName,
  type FNOOperationState,
  type FNOReconciliation,
  type FTTXAccess,
  type FTTXAccessStatus,
  type FTTXRateCard,
  type FTTXType,
} from "../api";
import { int, money, shortId, stamp, thisMonth } from "../format";
import { useAsync } from "../useAsync";
import {
  Banner,
  Button,
  Empty,
  Field,
  Panel,
  Spinner,
  Stat,
  Tag,
} from "../components/ui";

// FTTx operating views: access inventory, FNO gateway operations, tariff
// components and wholesale reconciliation. Backed by the admin-only catalogue,
// mnogateway and billing HTTP facades.

const FTTX_TYPES: FTTXType[] = ["ftth", "fttp", "fttb", "fttc", "fttn", "ftta"];
const ACCESS_STATUSES: FTTXAccessStatus[] = [
  "available",
  "reserved",
  "provisioning",
  "active",
  "suspended",
  "ceased",
];
const FNO_OPERATIONS: FNOOperationName[] = [
  "check_coverage",
  "reserve_line",
  "provision_service",
  "modify_profile",
  "suspend_service",
  "resume_service",
  "cease_service",
  "query_diagnostics",
  "ingest_usage_feed",
];
const FNO_STATES: FNOOperationState[] = [
  "queued",
  "in_flight",
  "awaiting_callback",
  "succeeded",
  "failed",
  "dead",
];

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

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

function stateTone(
  state: string | undefined,
): "neutral" | "signal" | "warn" | "alarm" {
  switch (state) {
    case "active":
    case "succeeded":
      return "signal";
    case "provisioning":
    case "in_flight":
    case "awaiting_callback":
      return "warn";
    case "ceased":
    case "failed":
    case "dead":
      return "alarm";
    default:
      return "neutral";
  }
}

function AccessPanel() {
  const [type, setType] = useState<FTTXType | "">("");
  const [status, setStatus] = useState<FTTXAccessStatus | "">("");
  const [filter, setFilter] = useState<{ type: FTTXType | ""; status: FTTXAccessStatus | "" }>(
    { type: "", status: "" },
  );
  const accesses = useAsync(
    () =>
      fttx.accesses({
        fttx_type: filter.type || undefined,
        access_status: filter.status || undefined,
      }),
    [filter],
  );

  const emptyForm = {
    tenant_id: "",
    fttx_type: "ftth" as FTTXType,
    fno_code: "openserve",
    circuit_id: "",
    street_address: "",
    building_or_unit: "",
    erf_or_stand: "",
    cabinet_id: "",
    node_id: "",
    antenna_link_id: "",
    ont_serial: "",
    svlan: "",
    cvlan: "",
  };
  const [form, setForm] = useState(emptyForm);
  const [key, setKey] = useState(() => crypto.randomUUID());
  const [busy, setBusy] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  const [patch, setPatch] = useState({ id: "", status: "provisioning" as FTTXAccessStatus, reason: "" });

  async function create(e: FormEvent) {
    e.preventDefault();
    setBusy("create");
    setError("");
    setNotice("");
    try {
      await fttx.createAccess(
        {
          tenant_id: form.tenant_id.trim(),
          fttx_type: form.fttx_type,
          fno_code: form.fno_code.trim(),
          circuit_id: form.circuit_id.trim(),
          street_address: form.street_address.trim(),
          building_or_unit: form.building_or_unit.trim() || undefined,
          erf_or_stand: form.erf_or_stand.trim() || undefined,
          cabinet_id: form.cabinet_id.trim() || undefined,
          node_id: form.node_id.trim() || undefined,
          antenna_link_id: form.antenna_link_id.trim() || undefined,
          ont_serial: form.ont_serial.trim() || undefined,
          svlan: form.svlan === "" ? undefined : Number(form.svlan),
          cvlan: form.cvlan === "" ? undefined : Number(form.cvlan),
        },
        key,
      );
      setNotice("Access line created.");
      setForm(emptyForm);
      setKey(crypto.randomUUID());
      accesses.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy("");
    }
  }

  async function changeStatus(e: FormEvent) {
    e.preventDefault();
    setBusy("patch");
    setError("");
    setNotice("");
    try {
      await fttx.patchAccess(patch.id.trim(), {
        access_status: patch.status,
        reason: patch.reason.trim() || undefined,
      });
      setNotice(`Access ${shortId(patch.id.trim())} moved to ${patch.status}.`);
      setPatch({ id: "", status: "provisioning", reason: "" });
      accesses.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy("");
    }
  }

  return (
    <Panel
      title="FTTx access lines"
      meta="ONT/CPE, OLT/splitter, cabinet/node/antenna, VLANs and premises"
      actions={
        <Button variant="quiet" onClick={accesses.reload}>
          Reload
        </Button>
      }
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          setFilter({ type, status });
        }}
      >
        <Field label="Access type" htmlFor="fx-type">
          <select id="fx-type" className="input" value={type} onChange={(e) => setType(e.target.value as FTTXType | "")}>
            <option value="">Any type</option>
            {FTTX_TYPES.map((v) => (
              <option key={v} value={v}>{v}</option>
            ))}
          </select>
        </Field>
        <Field label="Status" htmlFor="fx-status">
          <select id="fx-status" className="input" value={status} onChange={(e) => setStatus(e.target.value as FTTXAccessStatus | "")}>
            <option value="">Any status</option>
            {ACCESS_STATUSES.map((v) => (
              <option key={v} value={v}>{v}</option>
            ))}
          </select>
        </Field>
        <Button variant="primary" type="submit">Filter</Button>
      </form>

      <Rows<FTTXAccess>
        rows={accesses.data}
        loading={accesses.loading}
        error={accesses.error}
        empty="No FTTx access lines"
        rowKey={(row) => row.access_id ?? ""}
        columns={[
          { header: "Type", cell: (row) => <Tag>{row.fttx_type}</Tag> },
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Circuit", cell: (row) => <span className="mono">{row.circuit_id}</span> },
          { header: "Status", cell: (row) => <Tag tone={stateTone(row.access_status)}>{row.access_status}</Tag> },
          { header: "Premises", cell: (row) => row.street_address || "–" },
          { header: "ONT", cell: (row) => row.ont_serial ?? "–" },
          { header: "VLANs", cell: (row) => `${row.svlan ?? "–"}/${row.cvlan ?? "–"}` },
          { header: "Created", cell: (row) => row.created_at?.slice(0, 10) ?? "–" },
        ]}
      />

      <form className="inline-form inline-form-wrap" onSubmit={create}>
        <Field label="Tenant" htmlFor="fx-tenant">
          <input id="fx-tenant" className="input" value={form.tenant_id} onChange={(e) => setForm({ ...form, tenant_id: e.target.value })} placeholder="tenant uuid" required />
        </Field>
        <Field label="Type" htmlFor="fx-form-type">
          <select id="fx-form-type" className="input" value={form.fttx_type} onChange={(e) => setForm({ ...form, fttx_type: e.target.value as FTTXType })}>
            {FTTX_TYPES.map((v) => (<option key={v} value={v}>{v}</option>))}
          </select>
        </Field>
        <Field label="FNO" htmlFor="fx-fno">
          <input id="fx-fno" className="input" value={form.fno_code} onChange={(e) => setForm({ ...form, fno_code: e.target.value })} required />
        </Field>
        <Field label="Circuit" htmlFor="fx-circuit">
          <input id="fx-circuit" className="input" value={form.circuit_id} onChange={(e) => setForm({ ...form, circuit_id: e.target.value })} required />
        </Field>
        <Field label="Street address" htmlFor="fx-street">
          <input id="fx-street" className="input" value={form.street_address} onChange={(e) => setForm({ ...form, street_address: e.target.value })} required />
        </Field>
        <Field label="Building/unit" htmlFor="fx-building">
          <input id="fx-building" className="input" value={form.building_or_unit} onChange={(e) => setForm({ ...form, building_or_unit: e.target.value })} />
        </Field>
        <Field label="Cabinet" htmlFor="fx-cabinet">
          <input id="fx-cabinet" className="input" value={form.cabinet_id} onChange={(e) => setForm({ ...form, cabinet_id: e.target.value })} />
        </Field>
        <Field label="Node" htmlFor="fx-node">
          <input id="fx-node" className="input" value={form.node_id} onChange={(e) => setForm({ ...form, node_id: e.target.value })} />
        </Field>
        <Field label="Antenna link" htmlFor="fx-antenna">
          <input id="fx-antenna" className="input" value={form.antenna_link_id} onChange={(e) => setForm({ ...form, antenna_link_id: e.target.value })} />
        </Field>
        <Field label="ONT serial" htmlFor="fx-ont">
          <input id="fx-ont" className="input" value={form.ont_serial} onChange={(e) => setForm({ ...form, ont_serial: e.target.value })} />
        </Field>
        <Field label="S-VLAN" htmlFor="fx-svlan">
          <input id="fx-svlan" className="input" type="number" min={0} max={4094} value={form.svlan} onChange={(e) => setForm({ ...form, svlan: e.target.value })} />
        </Field>
        <Field label="C-VLAN" htmlFor="fx-cvlan">
          <input id="fx-cvlan" className="input" type="number" min={0} max={4094} value={form.cvlan} onChange={(e) => setForm({ ...form, cvlan: e.target.value })} />
        </Field>
        <Button variant="primary" type="submit" disabled={busy === "create"}>
          {busy === "create" ? "Creating…" : "Create access line"}
        </Button>
      </form>

      <form className="inline-form inline-form-wrap" onSubmit={changeStatus}>
        <Field label="Access id" htmlFor="fx-patch-id">
          <input id="fx-patch-id" className="input" value={patch.id} onChange={(e) => setPatch({ ...patch, id: e.target.value })} placeholder="access uuid" required />
        </Field>
        <Field label="New status" htmlFor="fx-patch-status">
          <select id="fx-patch-status" className="input" value={patch.status} onChange={(e) => setPatch({ ...patch, status: e.target.value as FTTXAccessStatus })}>
            {ACCESS_STATUSES.map((v) => (<option key={v} value={v}>{v}</option>))}
          </select>
        </Field>
        <Field label="Reason" htmlFor="fx-patch-reason">
          <input id="fx-patch-reason" className="input" value={patch.reason} onChange={(e) => setPatch({ ...patch, reason: e.target.value })} />
        </Field>
        <Button variant="primary" type="submit" disabled={busy === "patch"}>
          {busy === "patch" ? "Applying…" : "Change status"}
        </Button>
      </form>
    </Panel>
  );
}

function FNOGatewayPanel() {
  const adapters = useAsync(() => fttx.fnoAdapters(), []);
  const [state, setState] = useState<FNOOperationState | "">("");
  const [filter, setFilter] = useState<FNOOperationState | "">("");
  const operations = useAsync(
    () => fttx.fnoOperations({ state: filter || undefined, limit: 25 }),
    [filter],
  );
  const [form, setForm] = useState<{
    fno_code: string;
    operation: FNOOperationName;
    subject_id: string;
    payload_json: string;
  }>({
    fno_code: "openserve",
    operation: "check_coverage",
    subject_id: "",
    payload_json: "{}",
  });
  const [key, setKey] = useState(() => crypto.randomUUID());
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const res = await fttx.submitFNO({
        fno_code: form.fno_code.trim(),
        operation: form.operation,
        idempotency_key: key,
        subject_id: form.subject_id.trim() || undefined,
        payload_json: form.payload_json,
      });
      setNotice(
        res.operation?.request_id
          ? `Operation ${shortId(res.operation.request_id)} ${res.replayed ? "replayed" : "queued"}.`
          : "Operation queued.",
      );
      setKey(crypto.randomUUID());
      operations.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Panel
      title="FNO gateway"
      meta="Adapter health and the durable fixed-access operation outbox"
      actions={
        <Button
          variant="quiet"
          onClick={() => {
            adapters.reload();
            operations.reload();
          }}
        >
          Reload
        </Button>
      }
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}
      <Rows<FNOAdapter>
        rows={adapters.data?.adapters}
        loading={adapters.loading}
        error={adapters.error}
        empty="No FNO adapters configured"
        rowKey={(row) => row.fno_code ?? ""}
        columns={[
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Adapter", cell: (row) => row.adapter_kind },
          { header: "Enabled", cell: (row) => (row.enabled ? <Tag tone="signal">enabled</Tag> : <Tag>disabled</Tag>) },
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

      <form className="inline-form inline-form-wrap" onSubmit={(e) => { e.preventDefault(); setFilter(state); }}>
        <Field label="Operation state" htmlFor="fno-state">
          <select id="fno-state" className="input" value={state} onChange={(e) => setState(e.target.value as FNOOperationState | "")}>
            <option value="">Any state</option>
            {FNO_STATES.map((v) => (<option key={v} value={v}>{v}</option>))}
          </select>
        </Field>
        <Button variant="primary" type="submit">Filter</Button>
      </form>

      <Rows<FNOOperation>
        rows={operations.data?.operations}
        loading={operations.loading}
        error={operations.error}
        empty="No FNO operations"
        rowKey={(row) => row.request_id ?? ""}
        columns={[
          { header: "Created", cell: (row) => stamp(row.created_at_ms ?? 0) },
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Operation", cell: (row) => row.operation },
          { header: "Subject", cell: (row) => row.subject_id || "–" },
          { header: "State", cell: (row) => <Tag tone={stateTone(row.state)}>{row.state}</Tag> },
          { header: "Attempts", cell: (row) => int(row.attempt_count ?? 0) },
          { header: "Last error", cell: (row) => <span className="muted" title={row.last_error}>{row.last_error ? shortId(row.last_error, 40) : "–"}</span> },
        ]}
      />

      <form className="inline-form inline-form-wrap" onSubmit={submit}>
        <Field label="FNO" htmlFor="fno-form-code">
          <input id="fno-form-code" className="input" value={form.fno_code} onChange={(e) => setForm({ ...form, fno_code: e.target.value })} required />
        </Field>
        <Field label="Operation" htmlFor="fno-form-op">
          <select id="fno-form-op" className="input" value={form.operation} onChange={(e) => setForm({ ...form, operation: e.target.value as FNOOperationName })}>
            {FNO_OPERATIONS.map((v) => (<option key={v} value={v}>{v}</option>))}
          </select>
        </Field>
        <Field label="Subject" htmlFor="fno-form-subject">
          <input id="fno-form-subject" className="input" value={form.subject_id} onChange={(e) => setForm({ ...form, subject_id: e.target.value })} placeholder="circuit / service / premises" />
        </Field>
        <Field label="Payload JSON" htmlFor="fno-form-payload">
          <input id="fno-form-payload" className="input" value={form.payload_json} onChange={(e) => setForm({ ...form, payload_json: e.target.value })} />
        </Field>
        <Button variant="primary" type="submit" disabled={busy}>
          {busy ? "Submitting…" : "Submit FNO operation"}
        </Button>
      </form>
    </Panel>
  );
}

function RateCardsPanel() {
  const rates = useAsync(() => fttx.rates(), []);
  const [form, setForm] = useState({
    fttx_type: "ftth" as FTTXType,
    speed_profile: "100/100",
    monthly_rental_minor: "",
    data_cap_bytes: "0",
    fup_throttle_kbps: "0",
    installation_minor: "0",
    activation_minor: "0",
    wholesale_rate_minor: "",
    retail_rate_minor: "",
  });
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await fttx.createRate({
        fttx_type: form.fttx_type,
        speed_profile: form.speed_profile.trim(),
        monthly_rental_minor: Number(form.monthly_rental_minor),
        data_cap_bytes: Number(form.data_cap_bytes),
        fup_throttle_kbps: Number(form.fup_throttle_kbps),
        installation_minor: Number(form.installation_minor),
        activation_minor: Number(form.activation_minor),
        wholesale_rate_minor: form.wholesale_rate_minor.trim(),
        retail_rate_minor: form.retail_rate_minor.trim(),
      });
      setNotice("Rate card created.");
      rates.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Panel
      title="FTTx tariffs"
      meta="Recurring line rental, quotas, FUP throttle and one-off fees (wholesale + retail)"
      actions={<Button variant="quiet" onClick={rates.reload}>Reload</Button>}
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}
      <Rows<FTTXRateCard>
        rows={rates.data}
        loading={rates.loading}
        error={rates.error}
        empty="No FTTx rate cards"
        rowKey={(row) => row.rate_id ?? ""}
        columns={[
          { header: "Type", cell: (row) => row.fttx_type },
          { header: "Profile", cell: (row) => row.speed_profile },
          { header: "Rental", cell: (row) => money(row.monthly_rental_minor ?? 0) },
          { header: "Cap", cell: (row) => (row.data_cap_bytes ? `${int(row.data_cap_bytes)} B` : "uncapped") },
          { header: "FUP", cell: (row) => (row.fup_throttle_kbps ? `${int(row.fup_throttle_kbps)} kbps` : "–") },
          { header: "Install", cell: (row) => money(row.installation_minor ?? 0) },
          { header: "Activation", cell: (row) => money(row.activation_minor ?? 0) },
          { header: "Wholesale", cell: (row) => row.wholesale_rate_minor },
          { header: "Retail", cell: (row) => row.retail_rate_minor },
          { header: "From", cell: (row) => row.effective_from?.slice(0, 10) ?? "–" },
        ]}
      />
      <form className="inline-form inline-form-wrap" onSubmit={submit}>
        <Field label="Type" htmlFor="fr-type">
          <select id="fr-type" className="input" value={form.fttx_type} onChange={(e) => setForm({ ...form, fttx_type: e.target.value as FTTXType })}>
            {FTTX_TYPES.map((v) => (<option key={v} value={v}>{v}</option>))}
          </select>
        </Field>
        <Field label="Speed profile" htmlFor="fr-profile">
          <input id="fr-profile" className="input" value={form.speed_profile} onChange={(e) => setForm({ ...form, speed_profile: e.target.value })} required />
        </Field>
        <Field label="Monthly rental (minor)" htmlFor="fr-rental">
          <input id="fr-rental" className="input" type="number" min={0} value={form.monthly_rental_minor} onChange={(e) => setForm({ ...form, monthly_rental_minor: e.target.value })} required />
        </Field>
        <Field label="Data cap (bytes, 0=uncapped)" htmlFor="fr-cap">
          <input id="fr-cap" className="input" type="number" min={0} value={form.data_cap_bytes} onChange={(e) => setForm({ ...form, data_cap_bytes: e.target.value })} />
        </Field>
        <Field label="FUP throttle (kbps)" htmlFor="fr-fup">
          <input id="fr-fup" className="input" type="number" min={0} value={form.fup_throttle_kbps} onChange={(e) => setForm({ ...form, fup_throttle_kbps: e.target.value })} />
        </Field>
        <Field label="Installation (minor)" htmlFor="fr-install">
          <input id="fr-install" className="input" type="number" min={0} value={form.installation_minor} onChange={(e) => setForm({ ...form, installation_minor: e.target.value })} />
        </Field>
        <Field label="Activation (minor)" htmlFor="fr-activation">
          <input id="fr-activation" className="input" type="number" min={0} value={form.activation_minor} onChange={(e) => setForm({ ...form, activation_minor: e.target.value })} />
        </Field>
        <Field label="Wholesale rate" htmlFor="fr-wholesale">
          <input id="fr-wholesale" className="input" value={form.wholesale_rate_minor} onChange={(e) => setForm({ ...form, wholesale_rate_minor: e.target.value })} required />
        </Field>
        <Field label="Retail rate" htmlFor="fr-retail">
          <input id="fr-retail" className="input" value={form.retail_rate_minor} onChange={(e) => setForm({ ...form, retail_rate_minor: e.target.value })} required />
        </Field>
        <Button variant="primary" type="submit" disabled={busy}>
          {busy ? "Creating…" : "Create rate card"}
        </Button>
      </form>
    </Panel>
  );
}

function WholesalePanel({ period, onPeriod }: { period: string; onPeriod: (p: string) => void }) {
  const invoices = useAsync(() => fttx.fnoInvoices(period), [period]);
  const comparison = useAsync(() => fttx.fnoReconciliation(period), [period]);
  const [form, setForm] = useState({ fno_code: "openserve", amount_minor: "", source: "console" });
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await fttx.putFNOInvoice({
        fno_code: form.fno_code.trim(),
        period,
        amount_minor: Number(form.amount_minor),
        source: form.source.trim() || undefined,
      });
      setNotice("FNO invoice recorded.");
      invoices.reload();
      comparison.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  const drifting = (comparison.data?.comparison ?? []).filter((row) => row.drift).length;

  return (
    <Panel
      title="FTTx wholesale settlement"
      meta={`FNO invoices vs settled wholesale totals for ${period || "–"}`}
      actions={
        <Button variant="quiet" onClick={() => { invoices.reload(); comparison.reload(); }}>
          Reload
        </Button>
      }
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}
      <div className="inline-form inline-form-wrap">
        <Field label="Period" htmlFor="fw-period" hint="YYYY-MM (UTC)">
          <input id="fw-period" className="input" value={period} onChange={(e) => onPeriod(e.target.value)} pattern="\d{4}-(0[1-9]|1[0-2])" />
        </Field>
      </div>
      <div className="stat-row">
        <Stat label="FNO invoices" value={int(invoices.data?.invoices?.length ?? 0)} />
        <Stat label="FNOs compared" value={int(comparison.data?.comparison?.length ?? 0)} />
        <Stat label="Drifting" value={int(drifting)} tone={drifting > 0 ? "warn" : "default"} hint="settled total differs from the invoice" />
      </div>

      <Rows<FNOInvoice>
        rows={invoices.data?.invoices}
        loading={invoices.loading}
        error={invoices.error}
        empty="No FNO invoices recorded"
        rowKey={(row) => row.invoice_id ?? ""}
        columns={[
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Period", cell: (row) => row.period },
          { header: "Amount", cell: (row) => money(row.amount_minor ?? 0) },
          { header: "Source", cell: (row) => row.source },
        ]}
      />

      <Rows<FNOReconciliation>
        rows={comparison.data?.comparison}
        loading={comparison.loading}
        error={comparison.error}
        empty="Nothing settled or invoiced in this period"
        rowKey={(row) => row.fno_code ?? ""}
        columns={[
          { header: "FNO", cell: (row) => row.fno_code },
          { header: "Settled", cell: (row) => money(row.settled_minor ?? 0) },
          { header: "Invoiced", cell: (row) => money(row.invoiced_minor ?? 0) },
          { header: "Delta", cell: (row) => money(row.delta_minor ?? 0) },
          { header: "Drift", cell: (row) => (row.drift ? <Tag tone="warn">drift</Tag> : <Tag tone="signal">matched</Tag>) },
        ]}
      />

      <form className="inline-form inline-form-wrap" onSubmit={submit}>
        <Field label="FNO" htmlFor="fw-fno">
          <input id="fw-fno" className="input" value={form.fno_code} onChange={(e) => setForm({ ...form, fno_code: e.target.value })} required />
        </Field>
        <Field label="Invoice amount (minor)" htmlFor="fw-amount">
          <input id="fw-amount" className="input" type="number" min={0} value={form.amount_minor} onChange={(e) => setForm({ ...form, amount_minor: e.target.value })} required />
        </Field>
        <Field label="Source" htmlFor="fw-source">
          <input id="fw-source" className="input" value={form.source} onChange={(e) => setForm({ ...form, source: e.target.value })} />
        </Field>
        <Button variant="primary" type="submit" disabled={busy}>
          {busy ? "Recording…" : "Record FNO invoice"}
        </Button>
      </form>
    </Panel>
  );
}

export function Fttx() {
  const [period, setPeriod] = useState(thisMonth());
  return (
    <>
      <AccessPanel />
      <FNOGatewayPanel />
      <RateCardsPanel />
      <WholesalePanel period={period} onPeriod={setPeriod} />
    </>
  );
}

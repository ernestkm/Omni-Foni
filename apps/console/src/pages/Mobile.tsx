import { useState, type FormEvent, type ReactNode } from "react";
import {
  billing,
  charging,
  mnogateway,
  mobile,
  type AllowanceBucket,
  type AllowanceBucketType,
  type CarrierOperation,
  type InvoiceLine,
  type MNOWholesaleInvoice,
  type MnoAdapter,
  type MobileResource,
  type OperationState,
  type RICAVerification,
  type WholesaleCommitment,
  type WholesaleSettlementLine,
  type WholesaleTotal,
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

// MVNE/MVNA/MVNX operating views. The admin-only HTTP facades on
// mnogateway (:50074), charging (:50073) and billing (:50075) back the
// adapter, bundle/OOB and settlement panels below.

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

function operationTone(
  state: string | undefined,
): "neutral" | "signal" | "warn" | "alarm" {
  switch (state) {
    case "succeeded":
      return "signal";
    case "failed":
    case "dead":
      return "alarm";
    case "in_flight":
    case "awaiting_callback":
      return "warn";
    default:
      return "neutral";
  }
}

const OPERATION_STATES: OperationState[] = [
  "queued",
  "in_flight",
  "awaiting_callback",
  "succeeded",
  "failed",
  "dead",
];

function AdaptersPanel() {
  const adapters = useAsync(() => mnogateway.adapters(), []);
  return (
    <Panel
      title="MNO adapters"
      meta="Host-carrier adapters and their circuit breakers"
      actions={
        <Button variant="quiet" onClick={adapters.reload}>
          Reload
        </Button>
      }
    >
      <Rows<MnoAdapter>
        rows={adapters.data?.adapters}
        loading={adapters.loading}
        error={adapters.error}
        empty="No MNO adapters configured"
        rowKey={(row) => row.mno_code ?? ""}
        columns={[
          { header: "MNO", cell: (row) => row.mno_code },
          { header: "Adapter", cell: (row) => row.adapter_kind },
          {
            header: "Enabled",
            cell: (row) =>
              row.enabled ? (
                <Tag tone="signal">enabled</Tag>
              ) : (
                <Tag>disabled</Tag>
              ),
          },
          {
            header: "Circuit",
            cell: (row) => (
              <Tag
                tone={
                  row.circuit_state === "closed"
                    ? "signal"
                    : row.circuit_state === "half_open"
                      ? "warn"
                      : "alarm"
                }
              >
                {row.circuit_state ?? "unknown"}
              </Tag>
            ),
          },
        ]}
      />
    </Panel>
  );
}

function OperationsPanel() {
  const [mno, setMno] = useState("");
  const [state, setState] = useState<OperationState | "">("");
  const [filter, setFilter] = useState<{ mno: string; state: OperationState | "" }>(
    { mno: "", state: "" },
  );
  const operations = useAsync(
    () =>
      mnogateway.operations({
        mno_code: filter.mno.trim() || undefined,
        state: filter.state || undefined,
        limit: 25,
      }),
    [filter],
  );

  function apply(e: FormEvent) {
    e.preventDefault();
    setFilter({ mno, state });
  }

  return (
    <Panel
      title="Carrier operations"
      meta="Durable MNO outbox, newest first"
      actions={
        <Button variant="quiet" onClick={operations.reload}>
          Reload
        </Button>
      }
    >
      <form className="inline-form inline-form-wrap" onSubmit={apply}>
        <Field label="MNO" htmlFor="op-mno">
          <input
            id="op-mno"
            className="input"
            value={mno}
            onChange={(e) => setMno(e.target.value)}
            placeholder="mtn"
          />
        </Field>
        <Field label="State" htmlFor="op-state">
          <select
            id="op-state"
            className="input"
            value={state}
            onChange={(e) => setState(e.target.value as OperationState | "")}
          >
            <option value="">Any state</option>
            {OPERATION_STATES.map((option) => (
              <option key={option} value={option}>
                {option}
              </option>
            ))}
          </select>
        </Field>
        <Button variant="primary" type="submit">
          Filter
        </Button>
      </form>
      <Rows<CarrierOperation>
        rows={operations.data?.operations}
        loading={operations.loading}
        error={operations.error}
        empty="No carrier operations"
        rowKey={(row) => row.request_id ?? ""}
        columns={[
          { header: "Created", cell: (row) => stamp(row.created_at_ms ?? 0) },
          { header: "MNO", cell: (row) => row.mno_code },
          { header: "Operation", cell: (row) => row.operation },
          { header: "Subject", cell: (row) => row.subject_id || "–" },
          {
            header: "State",
            cell: (row) => (
              <Tag tone={operationTone(row.state)}>{row.state}</Tag>
            ),
          },
          { header: "Attempts", cell: (row) => int(row.attempt_count ?? 0) },
          {
            header: "Last error",
            cell: (row) => (
              <span className="muted" title={row.last_error}>
                {row.last_error ? shortId(row.last_error, 40) : "–"}
              </span>
            ),
          },
        ]}
      />
    </Panel>
  );
}

function AllowancesPanel() {
  const [account, setAccount] = useState("");
  const [msisdn, setMsisdn] = useState("");
  const [query, setQuery] = useState<{ account: string; msisdn: string } | null>(
    null,
  );
  const allowances = useAsync(
    () =>
      query
        ? charging.allowances(query.account, {
            msisdn: query.msisdn || undefined,
          })
        : Promise.resolve({ buckets: [] as AllowanceBucket[] }),
    [query],
  );

  const [bucketType, setBucketType] =
    useState<AllowanceBucketType>("voice_seconds");
  const [units, setUnits] = useState("");
  const [priority, setPriority] = useState("5");
  const [cap, setCap] = useState("");
  const [busy, setBusy] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  async function run(label: string, fn: () => Promise<unknown>, done: string) {
    setBusy(label);
    setError("");
    setNotice("");
    try {
      await fn();
      setNotice(done);
      allowances.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy("");
    }
  }

  function lookup(e: FormEvent) {
    e.preventDefault();
    if (!account.trim()) {
      setError("account_id is required to look up allowances.");
      return;
    }
    setError("");
    setQuery({ account: account.trim(), msisdn: msisdn.trim() });
  }

  return (
    <Panel
      title="Bundles and out-of-bundle caps"
      meta="Prepaid allowance buckets consumed before the wallet"
      actions={
        <Button variant="quiet" onClick={allowances.reload}>
          Reload
        </Button>
      }
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}
      <form className="inline-form inline-form-wrap" onSubmit={lookup}>
        <Field label="Account" htmlFor="al-account">
          <input
            id="al-account"
            className="input"
            value={account}
            onChange={(e) => setAccount(e.target.value)}
            placeholder="account id"
            required
          />
        </Field>
        <Field label="MSISDN" htmlFor="al-msisdn" hint="Optional subscriber filter">
          <input
            id="al-msisdn"
            className="input"
            value={msisdn}
            onChange={(e) => setMsisdn(e.target.value)}
            placeholder="27821110000"
          />
        </Field>
        <Button variant="primary" type="submit">
          Look up
        </Button>
      </form>
      <Rows<AllowanceBucket>
        rows={allowances.data?.buckets}
        loading={allowances.loading}
        error={allowances.error}
        empty={query ? "No allowance buckets" : "Enter an account to list its buckets"}
        rowKey={(row) => row.bucket_id}
        columns={[
          { header: "Type", cell: (row) => row.bucket_type },
          { header: "MSISDN", cell: (row) => row.msisdn || "–" },
          { header: "Priority", cell: (row) => int(row.priority) },
          { header: "Granted", cell: (row) => int(row.granted_units) },
          { header: "Used", cell: (row) => int(row.used_units) },
          {
            header: "Remaining",
            cell: (row) =>
              int(row.granted_units + (row.rollover_units ?? 0) - row.used_units),
          },
          { header: "Expires", cell: (row) => stamp(row.expires_at_ms ?? 0) },
        ]}
      />

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          if (!account.trim()) {
            setError("account_id is required to grant an allowance.");
            return;
          }
          void run(
            "grant",
            () =>
              charging.grantAllowance({
                account_id: account.trim(),
                msisdn: msisdn.trim() || undefined,
                bucket_type: bucketType,
                granted_units: Number(units),
                priority: Number(priority),
              }),
            "Allowance granted.",
          );
        }}
      >
        <Field label="Bucket" htmlFor="al-bucket">
          <select
            id="al-bucket"
            className="input"
            value={bucketType}
            onChange={(e) => setBucketType(e.target.value as AllowanceBucketType)}
          >
            <option value="voice_seconds">voice_seconds</option>
            <option value="sms_units">sms_units</option>
            <option value="data_bytes">data_bytes</option>
          </select>
        </Field>
        <Field label="Units" htmlFor="al-units">
          <input
            id="al-units"
            className="input"
            type="number"
            min={0}
            value={units}
            onChange={(e) => setUnits(e.target.value)}
            required
          />
        </Field>
        <Field label="Priority" htmlFor="al-priority">
          <input
            id="al-priority"
            className="input"
            type="number"
            min={0}
            value={priority}
            onChange={(e) => setPriority(e.target.value)}
          />
        </Field>
        <Button variant="primary" type="submit" disabled={busy === "grant"}>
          {busy === "grant" ? "Granting…" : "Grant allowance"}
        </Button>
      </form>

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          if (!account.trim()) {
            setError("account_id is required to set a cap.");
            return;
          }
          void run(
            "cap",
            () =>
              charging.setOOBSpendCap({
                account_id: account.trim(),
                msisdn: msisdn.trim() || undefined,
                cap_minor: Number(cap),
              }),
            "Out-of-bundle cap updated.",
          );
        }}
      >
        <Field
          label="OOB cap (minor)"
          htmlFor="al-cap"
          hint="Negative removes the cap"
        >
          <input
            id="al-cap"
            className="input"
            type="number"
            value={cap}
            onChange={(e) => setCap(e.target.value)}
            required
          />
        </Field>
        <Button variant="primary" type="submit" disabled={busy === "cap"}>
          {busy === "cap" ? "Saving…" : "Set OOB cap"}
        </Button>
      </form>
    </Panel>
  );
}

function BillingPeriodPanel({
  period,
  onPeriod,
}: {
  period: string;
  onPeriod: (period: string) => void;
}) {
  const ledger = useAsync(() => billing.periodLedger(period), [period]);
  const accounts = useAsync(() => billing.accountsForPeriod(period), [period]);
  const [account, setAccount] = useState("");
  const [invoiceFor, setInvoiceFor] = useState("");
  const [rentalNotice, setRentalNotice] = useState("");
  const invoice = useAsync(
    () =>
      invoiceFor
        ? billing.invoice(invoiceFor, period)
        : Promise.resolve(undefined),
    [invoiceFor, period],
  );

  return (
    <Panel
      title="Billing period"
      meta="Rated-CDR ledger and invoice detail"
      actions={
        <Button variant="quiet" onClick={() => { ledger.reload(); accounts.reload(); invoice.reload(); }}>
          Reload
        </Button>
      }
    >
      {rentalNotice ? <Banner tone="ok">{rentalNotice}</Banner> : null}
      <div className="inline-form inline-form-wrap">
        <Field label="Period" htmlFor="bill-period" hint="YYYY-MM (UTC)">
          <input
            id="bill-period"
            className="input"
            value={period}
            onChange={(e) => onPeriod(e.target.value)}
            pattern="\d{4}-(0[1-9]|1[0-2])"
          />
        </Field>
        <Button
          variant="primary"
          onClick={async () => {
            try {
              const res = await billing.runFTTXRentals(period);
              setRentalNotice(
                `${res.created ?? 0} FTTx rental line(s) billed for ${res.period ?? period}.`,
              );
              ledger.reload();
              accounts.reload();
            } catch (err) {
              setRentalNotice(errorText(err));
            }
          }}
        >
          Bill FTTx rentals
        </Button>
      </div>
      <div className="stat-row">
        <Stat
          label="Ledger CDRs"
          value={ledger.data ? int(ledger.data.cdr_count ?? 0) : "–"}
          hint={ledger.error || undefined}
        />
        <Stat
          label="Ledger amount"
          value={ledger.data ? money(ledger.data.amount_sum ?? 0) : "–"}
        />
        <Stat
          label="Accounts with lines"
          value={accounts.data ? int(accounts.data.account_ids?.length ?? 0) : "–"}
        />
      </div>
      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          setInvoiceFor(account.trim());
        }}
      >
        <Field label="Invoice account" htmlFor="bill-account">
          <input
            id="bill-account"
            className="input"
            value={account}
            onChange={(e) => setAccount(e.target.value)}
            placeholder="account id"
          />
        </Field>
        <Button variant="primary" type="submit">
          Open invoice
        </Button>
      </form>
      {invoice.data ? (
        <div className="stat-row">
          <Stat label="Account" value={invoice.data.account_id ?? "–"} />
          <Stat label="Total" value={money(invoice.data.total_minor ?? 0)} />
          <Stat label="Lines" value={int(invoice.data.line_count ?? 0)} />
        </div>
      ) : null}
      <Rows<InvoiceLine>
        rows={invoice.data?.lines}
        loading={invoice.loading}
        error={invoice.error}
        empty={invoiceFor ? "No invoice lines" : "Enter an account to open its invoice"}
        rowKey={(row) => row.call_id ?? ""}
        columns={[
          { header: "Call", cell: (row) => row.call_id },
          { header: "Seconds", cell: (row) => int(row.charged_seconds ?? 0) },
          { header: "Rate/s", cell: (row) => row.rate_per_sec },
          { header: "Amount", cell: (row) => money(row.amount_minor ?? 0) },
        ]}
      />
    </Panel>
  );
}

function WholesaleSettlementsPanel({ period }: { period: string }) {
  const totals = useAsync(() => billing.wholesaleTotals(period), [period]);
  const invoices = useAsync(() => billing.mnoWholesaleInvoices(period), [period]);

  const [lookupId, setLookupId] = useState("");
  const [settlementId, setSettlementId] = useState("");
  const detail = useAsync(
    () =>
      settlementId
        ? billing.wholesaleSettlement(settlementId)
        : Promise.resolve(undefined),
    [settlementId],
  );

  const [mnoCode, setMnoCode] = useState("");
  const [amount, setAmount] = useState("");
  const [gen, setGen] = useState({
    mvna: "",
    mvno: "",
    mno: "",
    accounts: "",
    rate: "",
  });
  const [busy, setBusy] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  async function run(label: string, fn: () => Promise<unknown>, done: string) {
    setBusy(label);
    setError("");
    setNotice("");
    try {
      await fn();
      setNotice(done);
      totals.reload();
      invoices.reload();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy("");
    }
  }

  return (
    <Panel
      title="Wholesale settlements"
      meta={`MVNA/MVNO/MNO reconciliation for ${period || "–"}`}
      actions={
        <Button
          variant="quiet"
          onClick={() => {
            totals.reload();
            invoices.reload();
            detail.reload();
          }}
        >
          Reload
        </Button>
      }
    >
      {notice ? <Banner tone="ok">{notice}</Banner> : null}
      {error ? <Banner>{error}</Banner> : null}

      <Rows<WholesaleTotal>
        rows={totals.data?.totals}
        loading={totals.loading}
        error={totals.error}
        empty="No settlements in this period"
        rowKey={(row) => row.mno_code ?? ""}
        columns={[
          { header: "MNO", cell: (row) => row.mno_code },
          { header: "Settlements", cell: (row) => int(row.settlement_count ?? 0) },
          { header: "Amount", cell: (row) => money(row.amount_minor ?? 0) },
        ]}
      />

      <Rows<MNOWholesaleInvoice>
        rows={invoices.data?.invoices}
        loading={invoices.loading}
        error={invoices.error}
        empty="No host-MNO invoices recorded"
        rowKey={(row) => row.invoice_id ?? ""}
        columns={[
          { header: "MNO", cell: (row) => row.mno_code },
          { header: "Period", cell: (row) => row.period },
          { header: "Amount", cell: (row) => money(row.amount_minor ?? 0) },
          { header: "Source", cell: (row) => row.source },
        ]}
      />

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          void run(
            "mno-invoice",
            () =>
              billing.putMNOWholesaleInvoice({
                mno_code: mnoCode.trim(),
                period,
                amount_minor: Number(amount),
                source: "console",
              }),
            "Host-MNO invoice recorded.",
          );
        }}
      >
        <Field label="MNO" htmlFor="ws-mno">
          <input
            id="ws-mno"
            className="input"
            value={mnoCode}
            onChange={(e) => setMnoCode(e.target.value)}
            placeholder="mtn"
            required
          />
        </Field>
        <Field label="Invoice amount (minor)" htmlFor="ws-amount">
          <input
            id="ws-amount"
            className="input"
            type="number"
            min={0}
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
            required
          />
        </Field>
        <Button
          variant="primary"
          type="submit"
          disabled={busy === "mno-invoice"}
        >
          {busy === "mno-invoice" ? "Recording…" : "Record MNO invoice"}
        </Button>
      </form>

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          void run(
            "generate",
            async () => {
              const resp = await billing.generateWholesaleSettlement({
                mvna_tenant_id: gen.mvna.trim(),
                mvno_tenant_id: gen.mvno.trim(),
                mno_code: gen.mno.trim(),
                period,
                account_ids: gen.accounts
                  .split(",")
                  .map((s) => s.trim())
                  .filter(Boolean),
                wholesale_rate: gen.rate.trim(),
              });
              setSettlementId(resp.settlement?.settlement_id ?? "");
            },
            "Settlement rebuilt.",
          );
        }}
      >
        <Field label="MVNA tenant" htmlFor="ws-mvna">
          <input
            id="ws-mvna"
            className="input"
            value={gen.mvna}
            onChange={(e) => setGen({ ...gen, mvna: e.target.value })}
            placeholder="tenant uuid"
            required
          />
        </Field>
        <Field label="MVNO tenant" htmlFor="ws-mvno">
          <input
            id="ws-mvno"
            className="input"
            value={gen.mvno}
            onChange={(e) => setGen({ ...gen, mvno: e.target.value })}
            placeholder="tenant uuid"
            required
          />
        </Field>
        <Field label="MNO" htmlFor="ws-gen-mno">
          <input
            id="ws-gen-mno"
            className="input"
            value={gen.mno}
            onChange={(e) => setGen({ ...gen, mno: e.target.value })}
            placeholder="mtn"
            required
          />
        </Field>
        <Field
          label="Accounts"
          htmlFor="ws-accounts"
          hint="Comma-separated MVNO account ids"
        >
          <input
            id="ws-accounts"
            className="input"
            value={gen.accounts}
            onChange={(e) => setGen({ ...gen, accounts: e.target.value })}
            required
          />
        </Field>
        <Field
          label="Wholesale rate"
          htmlFor="ws-rate"
          hint="Minor units per unit"
        >
          <input
            id="ws-rate"
            className="input"
            value={gen.rate}
            onChange={(e) => setGen({ ...gen, rate: e.target.value })}
            placeholder="2"
            required
          />
        </Field>
        <Button
          variant="primary"
          type="submit"
          disabled={busy === "generate"}
        >
          {busy === "generate" ? "Rebuilding…" : "Rebuild settlement"}
        </Button>
      </form>

      <form
        className="inline-form inline-form-wrap"
        onSubmit={(e) => {
          e.preventDefault();
          setSettlementId(lookupId.trim());
        }}
      >
        <Field label="Settlement id" htmlFor="ws-lookup">
          <input
            id="ws-lookup"
            className="input"
            value={lookupId}
            onChange={(e) => setLookupId(e.target.value)}
            placeholder="settlement uuid"
          />
        </Field>
        <Button variant="primary" type="submit">
          Open settlement
        </Button>
      </form>
      {detail.data ? (
        <>
          <div className="stat-row">
            <Stat
              label="Settlement"
              value={shortId(detail.data.settlement?.settlement_id ?? "")}
            />
            <Stat label="MNO" value={detail.data.settlement?.mno_code ?? "–"} />
            <Stat
              label="Amount"
              value={money(detail.data.settlement?.amount_minor ?? 0)}
            />
            <Stat
              label="State"
              value={detail.data.settlement?.state ?? "–"}
            />
          </div>
          <Rows<WholesaleSettlementLine>
            rows={detail.data.lines}
            loading={detail.loading}
            error={detail.error}
            empty="No settlement lines"
            rowKey={(row) => row.call_id ?? ""}
            columns={[
              { header: "Call", cell: (row) => row.call_id },
              { header: "Account", cell: (row) => shortId(row.account_id ?? "") },
              { header: "Units", cell: (row) => int(row.units ?? 0) },
              { header: "Amount", cell: (row) => money(row.amount_minor ?? 0) },
            ]}
          />
        </>
      ) : (
        <Empty
          title={
            detail.error
              ? detail.error
              : settlementId
                ? "Loading settlement"
                : "Open or rebuild a settlement to see its lines"
          }
        />
      )}
    </Panel>
  );
}

export function Mobile() {
  const resources = useAsync(() => mobile.resources(), []);
  const rica = useAsync(() => mobile.rica(), []);
  const wholesale = useAsync(() => mobile.commitments(), []);
  const [period, setPeriod] = useState(thisMonth());
  return (
    <>
      <Panel
        title="Mobile inventory"
        meta="SIM cards, eSIM profiles and MSISDNs"
        actions={
          <Button variant="quiet" onClick={resources.reload}>
            Reload
          </Button>
        }
      >
        <Rows<MobileResource>
          rows={resources.data}
          loading={resources.loading}
          error={resources.error}
          empty="No mobile resources"
          rowKey={(row) => row.resource_id}
          columns={[
            { header: "Kind", cell: (row) => row.resource_kind },
            { header: "ICCID", cell: (row) => row.iccid ?? "–" },
            { header: "IMSI", cell: (row) => row.imsi ?? "–" },
            { header: "MSISDN", cell: (row) => row.msisdn ?? "–" },
            { header: "MNO", cell: (row) => row.mno_code || "–" },
            { header: "Lifecycle", cell: (row) => row.lifecycle_state },
            { header: "Port-in", cell: (row) => row.port_in_status },
          ]}
        />
      </Panel>

      <Panel
        title="RICA verifications"
        meta="Subscriber identity checks; document numbers are masked"
        actions={
          <Button variant="quiet" onClick={rica.reload}>
            Reload
          </Button>
        }
      >
        <Rows<RICAVerification>
          rows={rica.data}
          loading={rica.loading}
          error={rica.error}
          empty="No RICA verifications"
          rowKey={(row) => row.rica_verification_id}
          columns={[
            { header: "Party", cell: (row) => shortId(row.party_id) },
            { header: "Status", cell: (row) => row.status },
            { header: "Document", cell: (row) => `${row.document_type} ${row.document_reference_masked}` },
            { header: "Proof of address", cell: (row) => row.proof_of_address_status },
            { header: "Expires", cell: (row) => row.expires_at ?? "–" },
          ]}
        />
      </Panel>

      <Panel
        title="Wholesale pools"
        meta="MVNA commitments and their MVNO allocations"
        actions={
          <Button variant="quiet" onClick={wholesale.reload}>
            Reload
          </Button>
        }
      >
        <Rows<WholesaleCommitment>
          rows={wholesale.data}
          loading={wholesale.loading}
          error={wholesale.error}
          empty="No wholesale commitments"
          rowKey={(row) => row.commitment_id}
          columns={[
            { header: "Period", cell: (row) => row.period },
            { header: "MNO", cell: (row) => row.mno_code },
            { header: "Committed", cell: (row) => money(row.committed_minor, row.currency) },
            { header: "Allocated", cell: (row) => money(row.allocated_minor, row.currency) },
            { header: "Remaining", cell: (row) => money(row.remaining_minor, row.currency) },
            { header: "Tenant", cell: (row) => shortId(row.tenant_id) },
          ]}
        />
      </Panel>

      <AdaptersPanel />
      <OperationsPanel />
      <AllowancesPanel />
      <BillingPeriodPanel period={period} onPeriod={setPeriod} />
      <WholesaleSettlementsPanel period={period} />
    </>
  );
}

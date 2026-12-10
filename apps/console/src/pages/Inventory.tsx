import { useState, type FormEvent, type ReactNode } from "react";
import {
  inventory,
  ApiError,
  type ProductOffering,
  type ProductSpecification,
  type ResourceRow,
  type ResourceSpecification,
  type ServiceRow,
  type ServiceSpecification,
  type SpecificationState,
  type ServiceState,
  type ResourceState,
} from "../api";
import { useAsync } from "../useAsync";
import { useSession } from "../session";
import { Banner, Button, Empty, Field, Panel, Segmented, Spinner } from "../components/ui";

const TABS = ["catalog", "services", "resources"] as const;
type Tab = (typeof TABS)[number];
const TAB_OPTIONS = [
  { value: "catalog" as const, label: "Product catalog" },
  { value: "services" as const, label: "Services" },
  { value: "resources" as const, label: "Resources" },
];

const SPEC_STATES: readonly SpecificationState[] = ["draft", "active", "retired"];
const SERVICE_STATES: readonly ServiceState[] = ["pending", "active", "suspended", "terminated"];
const RESOURCE_STATES: readonly ResourceState[] = ["available", "reserved", "active", "retired"];

interface Column<T> {
  header: string;
  cell: (row: T) => ReactNode;
}

// EntityPanel is the shared list + create-form shell for one inventory entity.
function EntityPanel<T>({
  title,
  meta,
  onReload,
  createForm,
  rows,
  loading,
  columns,
  rowKey,
}: {
  title: string;
  meta: string;
  onReload: () => void;
  createForm: ReactNode;
  rows: T[] | undefined;
  loading: boolean;
  columns: Column<T>[];
  rowKey: (row: T) => string;
}) {
  return (
    <Panel
      title={title}
      meta={meta}
      actions={
        <Button variant="quiet" onClick={onReload}>
          Reload
        </Button>
      }
    >
      {createForm}
      {loading && !rows ? (
        <Spinner label={`Reading ${title.toLowerCase()}`} />
      ) : rows && rows.length > 0 ? (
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
      ) : (
        <Empty title={`No ${title.toLowerCase()}`} />
      )}
    </Panel>
  );
}

// StatePicker applies one lifecycle value to a row; the service validates the
// transition and the error banner reports a rejected one.
function StatePicker({
  value,
  options,
  busy,
  onApply,
}: {
  value: string;
  options: readonly string[];
  busy: boolean;
  onApply: (state: string) => void;
}) {
  // A null draft means "follow the row": after a reload the select shows the
  // stored state again instead of the value clicked in an earlier render.
  const [draft, setDraft] = useState<string | null>(null);
  const next = draft ?? value;
  return (
    <div className="inline-form">
      <select className="input" value={next} onChange={(e) => setDraft(e.target.value)}>
        {options.map((option) => (
          <option key={option} value={option}>
            {option}
          </option>
        ))}
      </select>
      <Button
        variant="quiet"
        disabled={busy || next === value}
        onClick={() => {
          onApply(next);
          setDraft(null);
        }}
      >
        {busy ? "Applying…" : "Apply"}
      </Button>
    </div>
  );
}

function stateCell<T>(
  row: T,
  stateOf: (row: T) => string,
  options: readonly string[],
  busyKey: string,
  busy: string,
  apply: (row: T, state: string) => void,
) {
  return (
    <StatePicker
      value={stateOf(row)}
      options={options}
      busy={busy === busyKey}
      onApply={(state) => apply(row, state)}
    />
  );
}

export function Inventory() {
  const { tenantId, tenantName } = useSession();
  const [tab, setTab] = useState<Tab>("catalog");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  const productSpecs = useAsync(() => inventory.productSpecifications(), []);
  const productOfferings = useAsync(() => inventory.productOfferings(), []);
  const serviceSpecs = useAsync(() => inventory.serviceSpecifications(), []);
  const services = useAsync(() => inventory.services(), []);
  const resourceSpecs = useAsync(() => inventory.resourceSpecifications(), []);
  const resources = useAsync(() => inventory.resources(), []);

  const [productSpecForm, setProductSpecForm] = useState({ name: "", description: "" });
  const [productOfferingForm, setProductOfferingForm] = useState({
    name: "",
    description: "",
    product_specification_id: "",
  });
  const [serviceSpecForm, setServiceSpecForm] = useState({ name: "", description: "" });
  const [serviceForm, setServiceForm] = useState({
    name: "",
    description: "",
    service_specification_id: "",
    product_offering_id: "",
    account_id: "",
  });
  const [resourceSpecForm, setResourceSpecForm] = useState({ name: "", description: "" });
  const [resourceForm, setResourceForm] = useState({
    name: "",
    description: "",
    resource_specification_id: "",
  });

  function report(err: unknown) {
    setNotice("");
    setError(
      err instanceof ApiError
        ? `${err.status} · ${err.message}`
        : err instanceof Error
          ? err.message
          : String(err),
    );
  }

  async function submit(
    key: string,
    work: () => Promise<unknown>,
    done: string,
    reload: () => void,
  ): Promise<boolean> {
    setBusy(key);
    setError("");
    setNotice("");
    try {
      await work();
      reload();
      setNotice(done);
      return true;
    } catch (err) {
      report(err);
      return false;
    } finally {
      setBusy("");
    }
  }

  function createProductSpec(event: FormEvent) {
    event.preventDefault();
    void submit(
      "ps",
      () =>
        inventory.createProductSpecification({
          name: productSpecForm.name.trim(),
          description: productSpecForm.description.trim(),
        }),
      "Product specification created.",
      productSpecs.reload,
    ).then((ok) => ok && setProductSpecForm({ name: "", description: "" }));
  }

  function createProductOffering(event: FormEvent) {
    event.preventDefault();
    void submit(
      "po",
      () =>
        inventory.createProductOffering({
          name: productOfferingForm.name.trim(),
          description: productOfferingForm.description.trim(),
          product_specification_id: productOfferingForm.product_specification_id,
        }),
      "Product offering created.",
      productOfferings.reload,
    ).then((ok) =>
      ok && setProductOfferingForm({ name: "", description: "", product_specification_id: "" }),
    );
  }

  function createServiceSpec(event: FormEvent) {
    event.preventDefault();
    void submit(
      "ss",
      () =>
        inventory.createServiceSpecification({
          name: serviceSpecForm.name.trim(),
          description: serviceSpecForm.description.trim(),
        }),
      "Service specification created.",
      serviceSpecs.reload,
    ).then((ok) => ok && setServiceSpecForm({ name: "", description: "" }));
  }

  function createService(event: FormEvent) {
    event.preventDefault();
    void submit(
      "svc",
      () =>
        inventory.createService({
          name: serviceForm.name.trim(),
          description: serviceForm.description.trim(),
          service_specification_id: serviceForm.service_specification_id,
          tenant_id: tenantId,
          ...(serviceForm.product_offering_id
            ? { product_offering_id: serviceForm.product_offering_id }
            : {}),
          ...(serviceForm.account_id ? { account_id: serviceForm.account_id } : {}),
        }),
      "Service created.",
      services.reload,
    ).then((ok) =>
      ok &&
      setServiceForm({
        name: "",
        description: "",
        service_specification_id: "",
        product_offering_id: "",
        account_id: "",
      }),
    );
  }

  function createResourceSpec(event: FormEvent) {
    event.preventDefault();
    void submit(
      "rs",
      () =>
        inventory.createResourceSpecification({
          name: resourceSpecForm.name.trim(),
          description: resourceSpecForm.description.trim(),
        }),
      "Resource specification created.",
      resourceSpecs.reload,
    ).then((ok) => ok && setResourceSpecForm({ name: "", description: "" }));
  }

  function createResource(event: FormEvent) {
    event.preventDefault();
    void submit(
      "res",
      () =>
        inventory.createResource({
          name: resourceForm.name.trim(),
          description: resourceForm.description.trim(),
          resource_specification_id: resourceForm.resource_specification_id,
        }),
      "Resource created.",
      resources.reload,
    ).then((ok) => ok && setResourceForm({ name: "", description: "", resource_specification_id: "" }));
  }

  function patchState(
    key: string,
    work: (state: string) => Promise<unknown>,
    reload: () => void,
    state: string,
  ) {
    void submit(key, () => work(state), `State set to ${state}.`, reload);
  }

  const specRows = productSpecs.data ?? [];
  const offeringRows = productOfferings.data ?? [];
  const serviceSpecRows = serviceSpecs.data ?? [];
  const resourceSpecRows = resourceSpecs.data ?? [];

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Inventory</h1>
          <p className="page-sub">
            {tenantName} · product catalogue, service inventory and resource inventory
          </p>
        </div>
      </header>

      {error ? (
        <Banner tone="error" onDismiss={() => setError("")}>
          {error}
        </Banner>
      ) : null}
      {notice ? (
        <Banner tone="ok" onDismiss={() => setNotice("")}>
          {notice}
        </Banner>
      ) : null}

      <Segmented options={TAB_OPTIONS} value={tab} onChange={setTab} label="Inventory sections" />

      {tab === "catalog" ? (
        <>
          <EntityPanel<ProductSpecification>
            title="Product specifications"
            meta={productSpecs.data ? `${productSpecs.data.length} visible` : "—"}
            onReload={productSpecs.reload}
            rows={productSpecs.data}
            loading={productSpecs.loading}
            rowKey={(row) => row.product_specification_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createProductSpec}>
                <Field label="Name" htmlFor="ps-name">
                  <input
                    id="ps-name"
                    className="input"
                    value={productSpecForm.name}
                    onChange={(e) => setProductSpecForm({ ...productSpecForm, name: e.target.value })}
                    required
                  />
                </Field>
                <Field label="Description" htmlFor="ps-desc">
                  <input
                    id="ps-desc"
                    className="input"
                    value={productSpecForm.description}
                    onChange={(e) =>
                      setProductSpecForm({ ...productSpecForm, description: e.target.value })
                    }
                  />
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "ps"}>
                  {busy === "ps" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              { header: "Description", cell: (row) => <span className="muted">{row.description || "—"}</span> },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    SPEC_STATES,
                    `ps-${row.product_specification_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `ps-${r.product_specification_id}`,
                        (s) =>
                          inventory.patchProductSpecification(r.product_specification_id, {
                            state: s as SpecificationState,
                          }),
                        productSpecs.reload,
                        state,
                      ),
                  ),
              },
              { header: "Created", cell: (row) => <span className="mono muted">{row.created_at.slice(0, 10)}</span> },
            ]}
          />

          <EntityPanel<ProductOffering>
            title="Product offerings"
            meta={productOfferings.data ? `${productOfferings.data.length} visible` : "—"}
            onReload={productOfferings.reload}
            rows={productOfferings.data}
            loading={productOfferings.loading}
            rowKey={(row) => row.product_offering_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createProductOffering}>
                <Field label="Name" htmlFor="po-name">
                  <input
                    id="po-name"
                    className="input"
                    value={productOfferingForm.name}
                    onChange={(e) =>
                      setProductOfferingForm({ ...productOfferingForm, name: e.target.value })
                    }
                    required
                  />
                </Field>
                <Field label="Product specification" htmlFor="po-spec">
                  <select
                    id="po-spec"
                    className="input"
                    value={productOfferingForm.product_specification_id}
                    onChange={(e) =>
                      setProductOfferingForm({
                        ...productOfferingForm,
                        product_specification_id: e.target.value,
                      })
                    }
                    required
                  >
                    <option value="">Select…</option>
                    {specRows.map((row) => (
                      <option key={row.product_specification_id} value={row.product_specification_id}>
                        {row.name} ({row.state})
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="Description" htmlFor="po-desc">
                  <input
                    id="po-desc"
                    className="input"
                    value={productOfferingForm.description}
                    onChange={(e) =>
                      setProductOfferingForm({ ...productOfferingForm, description: e.target.value })
                    }
                  />
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "po"}>
                  {busy === "po" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              {
                header: "Product specification",
                cell: (row) => <span className="mono muted">{row.product_specification_id}</span>,
              },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    SPEC_STATES,
                    `po-${row.product_offering_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `po-${r.product_offering_id}`,
                        (s) =>
                          inventory.patchProductOffering(r.product_offering_id, {
                            state: s as SpecificationState,
                          }),
                        productOfferings.reload,
                        state,
                      ),
                  ),
              },
            ]}
          />
        </>
      ) : null}

      {tab === "services" ? (
        <>
          <EntityPanel<ServiceSpecification>
            title="Service specifications"
            meta={serviceSpecs.data ? `${serviceSpecs.data.length} visible` : "—"}
            onReload={serviceSpecs.reload}
            rows={serviceSpecs.data}
            loading={serviceSpecs.loading}
            rowKey={(row) => row.service_specification_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createServiceSpec}>
                <Field label="Name" htmlFor="ss-name">
                  <input
                    id="ss-name"
                    className="input"
                    value={serviceSpecForm.name}
                    onChange={(e) => setServiceSpecForm({ ...serviceSpecForm, name: e.target.value })}
                    required
                  />
                </Field>
                <Field label="Description" htmlFor="ss-desc">
                  <input
                    id="ss-desc"
                    className="input"
                    value={serviceSpecForm.description}
                    onChange={(e) =>
                      setServiceSpecForm({ ...serviceSpecForm, description: e.target.value })
                    }
                  />
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "ss"}>
                  {busy === "ss" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    SPEC_STATES,
                    `ss-${row.service_specification_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `ss-${r.service_specification_id}`,
                        (s) =>
                          inventory.patchServiceSpecification(r.service_specification_id, {
                            state: s as SpecificationState,
                          }),
                        serviceSpecs.reload,
                        state,
                      ),
                  ),
              },
            ]}
          />

          <EntityPanel<ServiceRow>
            title="Services"
            meta={services.data ? `${services.data.length} visible` : "—"}
            onReload={services.reload}
            rows={services.data}
            loading={services.loading}
            rowKey={(row) => row.service_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createService}>
                <Field label="Name" htmlFor="svc-name">
                  <input
                    id="svc-name"
                    className="input"
                    value={serviceForm.name}
                    onChange={(e) => setServiceForm({ ...serviceForm, name: e.target.value })}
                    required
                  />
                </Field>
                <Field label="Service specification" htmlFor="svc-spec">
                  <select
                    id="svc-spec"
                    className="input"
                    value={serviceForm.service_specification_id}
                    onChange={(e) =>
                      setServiceForm({ ...serviceForm, service_specification_id: e.target.value })
                    }
                    required
                  >
                    <option value="">Select…</option>
                    {serviceSpecRows.map((row) => (
                      <option key={row.service_specification_id} value={row.service_specification_id}>
                        {row.name} ({row.state})
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="Product offering" htmlFor="svc-offer" hint="Optional">
                  <select
                    id="svc-offer"
                    className="input"
                    value={serviceForm.product_offering_id}
                    onChange={(e) =>
                      setServiceForm({ ...serviceForm, product_offering_id: e.target.value })
                    }
                  >
                    <option value="">None</option>
                    {offeringRows.map((row) => (
                      <option key={row.product_offering_id} value={row.product_offering_id}>
                        {row.name} ({row.state})
                      </option>
                    ))}
                  </select>
                </Field>
                <Field label="Account" htmlFor="svc-account" hint="Optional charging account id">
                  <input
                    id="svc-account"
                    className="input"
                    value={serviceForm.account_id}
                    onChange={(e) => setServiceForm({ ...serviceForm, account_id: e.target.value })}
                  />
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "svc"}>
                  {busy === "svc" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              { header: "Tenant", cell: (row) => <span className="mono muted">{row.tenant_id}</span> },
              { header: "Account", cell: (row) => <span className="mono muted">{row.account_id ?? "—"}</span> },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    SERVICE_STATES,
                    `svc-${row.service_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `svc-${r.service_id}`,
                        (s) => inventory.patchService(r.service_id, { state: s as ServiceState }),
                        services.reload,
                        state,
                      ),
                  ),
              },
            ]}
          />
        </>
      ) : null}

      {tab === "resources" ? (
        <>
          <EntityPanel<ResourceSpecification>
            title="Resource specifications"
            meta={resourceSpecs.data ? `${resourceSpecs.data.length} visible` : "—"}
            onReload={resourceSpecs.reload}
            rows={resourceSpecs.data}
            loading={resourceSpecs.loading}
            rowKey={(row) => row.resource_specification_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createResourceSpec}>
                <Field label="Name" htmlFor="rs-name">
                  <input
                    id="rs-name"
                    className="input"
                    value={resourceSpecForm.name}
                    onChange={(e) => setResourceSpecForm({ ...resourceSpecForm, name: e.target.value })}
                    required
                  />
                </Field>
                <Field label="Description" htmlFor="rs-desc">
                  <input
                    id="rs-desc"
                    className="input"
                    value={resourceSpecForm.description}
                    onChange={(e) =>
                      setResourceSpecForm({ ...resourceSpecForm, description: e.target.value })
                    }
                  />
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "rs"}>
                  {busy === "rs" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    SPEC_STATES,
                    `rs-${row.resource_specification_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `rs-${r.resource_specification_id}`,
                        (s) =>
                          inventory.patchResourceSpecification(r.resource_specification_id, {
                            state: s as SpecificationState,
                          }),
                        resourceSpecs.reload,
                        state,
                      ),
                  ),
              },
            ]}
          />

          <EntityPanel<ResourceRow>
            title="Resources"
            meta={resources.data ? `${resources.data.length} visible` : "—"}
            onReload={resources.reload}
            rows={resources.data}
            loading={resources.loading}
            rowKey={(row) => row.resource_id}
            createForm={
              <form className="inline-form inline-form-wrap" onSubmit={createResource}>
                <Field label="Name" htmlFor="res-name">
                  <input
                    id="res-name"
                    className="input"
                    value={resourceForm.name}
                    onChange={(e) => setResourceForm({ ...resourceForm, name: e.target.value })}
                    required
                  />
                </Field>
                <Field label="Resource specification" htmlFor="res-spec">
                  <select
                    id="res-spec"
                    className="input"
                    value={resourceForm.resource_specification_id}
                    onChange={(e) =>
                      setResourceForm({ ...resourceForm, resource_specification_id: e.target.value })
                    }
                    required
                  >
                    <option value="">Select…</option>
                    {resourceSpecRows.map((row) => (
                      <option key={row.resource_specification_id} value={row.resource_specification_id}>
                        {row.name} ({row.state})
                      </option>
                    ))}
                  </select>
                </Field>
                <Button variant="primary" type="submit" disabled={busy === "res"}>
                  {busy === "res" ? "Creating…" : "Create"}
                </Button>
              </form>
            }
            columns={[
              { header: "Name", cell: (row) => <span className="strong">{row.name}</span> },
              {
                header: "Resource specification",
                cell: (row) => <span className="mono muted">{row.resource_specification_id}</span>,
              },
              { header: "State", cell: (row) => row.state },
              {
                header: "Lifecycle",
                cell: (row) =>
                  stateCell(
                    row,
                    (r) => r.state,
                    RESOURCE_STATES,
                    `res-${row.resource_id}`,
                    busy,
                    (r, state) =>
                      patchState(
                        `res-${r.resource_id}`,
                        (s) => inventory.patchResource(r.resource_id, { state: s as ResourceState }),
                        resources.reload,
                        state,
                      ),
                  ),
              },
            ]}
          />
        </>
      ) : null}
    </div>
  );
}

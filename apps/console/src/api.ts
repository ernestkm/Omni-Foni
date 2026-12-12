// API client for the HTTP facades the console is allowed to talk to:
// identity (:50056), reports (:50062), catalogue (:50065), routing (:50066),
// SBC policy (:50067), compliance (:50068), charging (:50073), MNO gateway
// (:50074) and billing (:50075).
// In development Vite proxies all prefixes; in production Caddy strips them.
// Reports paths therefore keep the service's own /reports and
// /scheduled-reports prefixes.

// Wire shapes are generated from the OpenAPI contracts in api/openapi by
// `npm run api-types` (checked by `make api-check`). This file owns the
// client behaviour and the ergonomic query objects, not the schemas.
import type { components as IdentitySchemas } from "./generated/identity";
import type { paths as ReportsPaths, components as ReportsSchemas } from "./generated/reports";
import type { components as CatalogueSchemas } from "./generated/catalogue";
import type { components as RoutingSchemas } from "./generated/routing";
import type { components as SbcSchemas } from "./generated/sbc";
import type { components as ComplianceSchemas } from "./generated/compliance";
import type { components as ChargingSchemas } from "./generated/charging";
import type { components as MnogatewaySchemas } from "./generated/mnogateway";
import type { components as BillingSchemas } from "./generated/billing";
import type { components as PaymentsSchemas } from "./generated/payments";

type Identity = IdentitySchemas["schemas"];
type Reports = ReportsSchemas["schemas"];
type Catalogue = CatalogueSchemas["schemas"];
type Routing = RoutingSchemas["schemas"];
type Sbc = SbcSchemas["schemas"];
type Compliance = ComplianceSchemas["schemas"];
type Charging = ChargingSchemas["schemas"];
type Mnogateway = MnogatewaySchemas["schemas"];
type Billing = BillingSchemas["schemas"];
type Payments = PaymentsSchemas["schemas"];

const IDENTITY = "/api/identity";
const REPORTS = "/api/reports";
const CATALOGUE = "/api/catalogue";
const ROUTING = "/api/routing";
const SBC = "/api/sbc";
const COMPLIANCE = "/api/compliance";
const CHARGING = "/api/charging";
const MNOGATEWAY = "/api/mnogateway";
const BILLING = "/api/billing";
const PAYMENTS_ADMIN = "/api/payments-admin";

let bearer: string | null = null;

export function setBearer(token: string | null) {
  bearer = token;
}

export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function call<T>(url: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (bearer) headers.set("Authorization", `Bearer ${bearer}`);
  if (init.body && !headers.has("Content-Type")) {
    headers.set("Content-Type", "application/json");
  }
  let res: Response;
  try {
    res = await fetch(url, { ...init, headers });
  } catch {
    throw new ApiError(0, "network unreachable — is the platform up?");
  }
  if (!res.ok) {
    const text = (await res.text()).trim();
    throw new ApiError(res.status, text || `${res.status} ${res.statusText}`);
  }
  if (res.status === 204) return undefined as T;
  const body = await res.text();
  if (!body) return undefined as T;
  return JSON.parse(body) as T;
}

function post<T>(url: string, body: unknown): Promise<T> {
  return call<T>(url, { method: "POST", body: JSON.stringify(body) });
}

function patch<T>(url: string, body: unknown): Promise<T> {
  return call<T>(url, { method: "PATCH", body: JSON.stringify(body) });
}

export type QueryValue =
  | string
  | number
  | boolean
  | undefined
  | null
  | readonly (string | number)[];

export type Query = Record<string, QueryValue>;

// Arrays repeat the key (?account_id=a&account_id=b) because the reports
// facade reads repeated parameters, not a comma-joined list.
export function qs(params: Query): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "" || v === false) continue;
    if (Array.isArray(v)) {
      for (const item of v) {
        if (item === undefined || item === null || item === "") continue;
        p.append(k, String(item));
      }
      continue;
    }
    p.set(k, String(v));
  }
  const s = p.toString();
  return s ? `?${s}` : "";
}

// ---------------------------------------------------------------- identity

// Starts the OIDC authorization-code flow; the identity callback returns to
// the console with the session in the URL fragment.
export function ssoLoginURL(): string {
  return `${IDENTITY}/oidc/login`;
}

export type Role = Identity["Role"];
export type Me = Identity["Me"];
export type Tenant = Identity["Tenant"];
export type UserRow = Identity["User"];
export type AccountRow = Identity["Account"];
export type CommissionAccount = Identity["CommissionAccount"];
export type Commission = Identity["Commission"];
export type SessionCreated = Identity["Session"];
export type PasswordResetRequest = Identity["PasswordResetRequest"];
export type PasswordResetConfirm = Identity["PasswordResetConfirm"];

export const identity = {
  bootstrap: (tenantName: string, email: string, password: string) =>
    post<Identity["BootstrapResult"]>(`${IDENTITY}/bootstrap`, {
      tenant_name: tenantName,
      email,
      password,
    }),
  login: (email: string, password: string, totpCode?: string) =>
    post<SessionCreated>(`${IDENTITY}/sessions`, {
      email,
      password,
      ...(totpCode ? { totp_code: totpCode } : {}),
    }),
  requestPasswordReset: (email: string) =>
    post<void>(`${IDENTITY}/password-reset`, { email }),
  confirmPasswordReset: (token: string, newPassword: string) =>
    post<void>(`${IDENTITY}/password-reset/confirm`, {
      token,
      new_password: newPassword,
    }),
  me: () => call<Me>(`${IDENTITY}/me`),
  tenants: () => call<Tenant[]>(`${IDENTITY}/tenants`),
  users: (tenantId?: string) =>
    call<UserRow[]>(`${IDENTITY}/users${qs({ tenant_id: tenantId })}`),
  accounts: (tenantId: string) =>
    call<AccountRow[]>(`${IDENTITY}/accounts${qs({ tenant_id: tenantId })}`),
  createTenant: (name: string) =>
    post<Identity["TenantCreated"]>(`${IDENTITY}/tenants`, { name }),
  createUser: (body: Identity["CreateUserRequest"]) =>
    post<Identity["UserCreated"]>(`${IDENTITY}/users`, body),
  changePassword: (currentPassword: string, newPassword: string) =>
    post<void>(`${IDENTITY}/me/password`, {
      current_password: currentPassword,
      new_password: newPassword,
    }),
  resetUserPassword: (userId: string, newPassword: string) =>
    post<void>(`${IDENTITY}/users/${userId}/password`, {
      new_password: newPassword,
    }),
  getMFA: () => call<Identity["MFAStatus"]>(`${IDENTITY}/me/mfa`),
  enrollMFA: () => post<Identity["MFAEnrollment"]>(`${IDENTITY}/me/mfa`, {}),
  confirmMFA: (code: string) =>
    post<Identity["MFAStatus"]>(`${IDENTITY}/me/mfa/confirm`, { code }),
  disableMFA: (password: string) =>
    call<void>(`${IDENTITY}/me/mfa`, {
      method: "DELETE",
      body: JSON.stringify({ password }),
    }),
  createAccount: (accountId: string, tenantId: string) =>
    post<Identity["Account"]>(`${IDENTITY}/accounts`, {
      account_id: accountId,
      tenant_id: tenantId,
    }),
  commission: (tenantId: string, period: string) =>
    call<Commission>(
      `${IDENTITY}/commission${qs({ tenant_id: tenantId, period })}`,
    ),
};

// -------------------------------------------------------------- compliance
// Legal-hold administration across every hold-owning database; admin only.

export type LegalHoldGroup = Compliance["LegalHoldGroup"];
export type LegalHoldList = Compliance["LegalHoldList"];
export type LegalHoldCreate = Compliance["LegalHoldCreate"];
export type LegalHoldDatabaseResult = Compliance["DatabaseResult"];
export type LegalHoldWriteResult = Compliance["LegalHoldWriteResult"];

export const compliance = {
  legalHolds: (filter: { classId?: string; reference?: string; active?: boolean } = {}) =>
    call<LegalHoldList>(
      `${COMPLIANCE}/legal-holds${qs({
        class_id: filter.classId,
        reference: filter.reference,
        active: filter.active ? "true" : undefined,
      })}`,
    ),
  createLegalHold: (body: LegalHoldCreate) =>
    post<LegalHoldWriteResult>(`${COMPLIANCE}/legal-holds`, body),
  releaseLegalHold: (reference: string) =>
    post<LegalHoldWriteResult>(
      `${COMPLIANCE}/legal-holds/${encodeURIComponent(reference)}/release`,
      {},
    ),
};

// ----------------------------------------------------------------- reports

export type Cdr = Reports["Cdr"];
export type CdrPage = Reports["CdrPage"];
export type SummaryRow = Reports["SummaryRow"];
export type Summary = Reports["Summary"];
export type Payment = Reports["Payment"];
export type PaymentPage = Reports["PaymentPage"];
export type Charge = Reports["Charge"];
export type ChargePage = Reports["ChargePage"];
export type Balance = Reports["Balance"];
export type LowBalancePage = Reports["BalancePage"];
export type LiveCall = Reports["LiveCall"];
export type QualityRow = Reports["QualityRow"];
export type QualityReport = Reports["QualityReport"];
export type SloEvaluation = Reports["SloEvaluation"];
export type SloTargets = Reports["SloTargets"];
export type QoSSLOTargetBody = Reports["QoSSLOTargetInput"];
export type QoSSLOTargetView = Reports["QoSSLOTargetView"];
export type Schedule = Reports["Schedule"];
export type Artifact = Reports["Artifact"];
export type ScheduleBody = Reports["ScheduleInput"];

// The summary grouping enum lives on the query parameter, not a schema.
export type SummaryGroup = NonNullable<
  ReportsPaths["/reports/summary"]["get"]["parameters"]["query"]
>["group_by"];

// QoS grouping is also a query-parameter enum (day/destination/account/trunk/prefix).
export type QualityGroup = NonNullable<
  ReportsPaths["/reports/qos"]["get"]["parameters"]["query"]
>["group_by"];

export interface CdrQuery {
  tenantId: string;
  from: string;
  to: string;
  accountIds?: string[];
  destinationPrefix?: string;
  endReason?: string;
  limit?: number;
  cursor?: string;
}

function cdrParams(q: CdrQuery): Query {
  return {
    tenant_id: q.tenantId,
    from: q.from,
    to: q.to,
    account_id: q.accountIds,
    destination_prefix: q.destinationPrefix,
    end_reason: q.endReason,
    limit: q.limit,
    cursor: q.cursor,
  };
}

export const reports = {
  cdrs: (q: CdrQuery) =>
    call<CdrPage>(`${REPORTS}/reports/cdrs${qs(cdrParams(q))}`),
  summary: (
    q: {
      tenantId: string;
      from: string;
      to: string;
      groupBy: SummaryGroup;
      prefixLen?: number;
      accountIds?: string[];
    },
  ) =>
    call<Summary>(
      `${REPORTS}/reports/summary${qs({
        tenant_id: q.tenantId,
        from: q.from,
        to: q.to,
        group_by: q.groupBy,
        prefix_len: q.prefixLen,
        account_id: q.accountIds,
      })}`,
    ),
  payments: (q: {
    tenantId: string;
    from: string;
    to: string;
    accountIds?: string[];
    limit?: number;
    cursor?: string;
  }) =>
    call<PaymentPage>(
      `${REPORTS}/reports/payments${qs({
        tenant_id: q.tenantId,
        from: q.from,
        to: q.to,
        account_id: q.accountIds,
        limit: q.limit,
        cursor: q.cursor,
      })}`,
    ),
  charges: (q: {
    tenantId: string;
    from: string;
    to: string;
    accountIds?: string[];
    limit?: number;
    cursor?: string;
  }) =>
    call<ChargePage>(
      `${REPORTS}/reports/charges${qs({
        tenant_id: q.tenantId,
        from: q.from,
        to: q.to,
        account_id: q.accountIds,
        limit: q.limit,
        cursor: q.cursor,
      })}`,
    ),
  lowBalance: (q: {
    tenantId: string;
    threshold?: number;
    accountIds?: string[];
    limit?: number;
    cursor?: string;
  }) =>
    call<LowBalancePage>(
      `${REPORTS}/reports/low-balance${qs({
        tenant_id: q.tenantId,
        threshold: q.threshold,
        account_id: q.accountIds,
        limit: q.limit,
        cursor: q.cursor,
      })}`,
    ),
  liveCalls: (q: { tenantId: string; accountIds?: string[] }) =>
    call<Reports["LiveCalls"]>(
      `${REPORTS}/reports/live-calls${qs({
        tenant_id: q.tenantId,
        account_id: q.accountIds,
      })}`,
    ),
  qos: (q: {
    tenantId: string;
    from: string;
    to: string;
    groupBy: QualityGroup;
    prefixLen?: number;
    accountIds?: string[];
    destinationPrefix?: string;
  }) =>
    call<QualityReport>(
      `${REPORTS}/reports/qos${qs({
        tenant_id: q.tenantId,
        from: q.from,
        to: q.to,
        group_by: q.groupBy,
        prefix_len: q.groupBy === "prefix" ? q.prefixLen : undefined,
        account_id: q.accountIds,
        destination_prefix: q.destinationPrefix,
      })}`,
    ),
  schedules: (q: { tenantId: string }) =>
    call<Reports["ScheduleList"]>(
      `${REPORTS}/scheduled-reports${qs({ tenant_id: q.tenantId })}`,
    ),
  createSchedule: (tenantId: string, body: ScheduleBody) =>
    post<Schedule>(`${REPORTS}/scheduled-reports${qs({ tenant_id: tenantId })}`, body),
  replaceSchedule: (tenantId: string, id: string, body: ScheduleBody) =>
    patch<Schedule>(`${REPORTS}/scheduled-reports/${id}${qs({ tenant_id: tenantId })}`, body),
  deleteSchedule: (tenantId: string, id: string) =>
    call<void>(`${REPORTS}/scheduled-reports/${id}${qs({ tenant_id: tenantId })}`, {
      method: "DELETE",
    }),
  runSchedule: (tenantId: string, id: string) =>
    post<Reports["RunAccepted"]>(
      `${REPORTS}/scheduled-reports/${id}/run${qs({ tenant_id: tenantId })}`,
      {},
    ),
  artifacts: (tenantId: string, id: string) =>
    call<Reports["ArtifactList"]>(
      `${REPORTS}/scheduled-reports/${id}/artifacts${qs({ tenant_id: tenantId })}`,
    ),
  qosSlo: (q: { tenantId?: string }) =>
    call<QoSSLOTargetView>(`${REPORTS}/qos-slo-targets${qs({ tenant_id: q.tenantId })}`),
  putQosSlo: (tenantId: string | undefined, body: QoSSLOTargetBody) =>
    call<QoSSLOTargetView>(
      `${REPORTS}/qos-slo-targets${qs({ tenant_id: tenantId })}`,
      { method: "PUT", body: JSON.stringify(body) },
    ),
  deleteQosSlo: (tenantId: string | undefined) =>
    call<void>(`${REPORTS}/qos-slo-targets${qs({ tenant_id: tenantId })}`, {
      method: "DELETE",
    }),
};

// --------------------------------------------------------------- catalogue

export type Rate = Catalogue["Rate"];

export const catalogue = {
  rates: (prefix?: string) =>
    call<Catalogue["RateList"]>(
      `${CATALOGUE}/rates${qs({ prefix, limit: 1000 })}`,
    ),
  putRate: (prefix: string, ratePerSec: string) =>
    post<Rate>(`${CATALOGUE}/rates`, { prefix, rate_per_sec: ratePerSec }),
  deleteRate: (prefix: string) =>
    call<void>(`${CATALOGUE}/rates/${encodeURIComponent(prefix)}`, {
      method: "DELETE",
    }),
};

// -------------------------------------------------------------- inventory
// SID inventory on the catalogue facade: product catalogue, service inventory
// and resource inventory. Every route is admin-only at the service.

export type ProductSpecification = Catalogue["ProductSpecification"];
export type ProductOffering = Catalogue["ProductOffering"];
export type ServiceSpecification = Catalogue["ServiceSpecification"];
export type ResourceSpecification = Catalogue["ResourceSpecification"];
export type ServiceRow = Catalogue["Service"];
export type ResourceRow = Catalogue["Resource"];
export type SpecificationState = Catalogue["SpecificationState"];
export type ServiceState = Catalogue["ServiceState"];
export type ResourceState = Catalogue["ResourceState"];

const INVENTORY = {
  productSpecifications: `${CATALOGUE}/product-specifications`,
  productOfferings: `${CATALOGUE}/product-offerings`,
  serviceSpecifications: `${CATALOGUE}/service-specifications`,
  resourceSpecifications: `${CATALOGUE}/resource-specifications`,
  services: `${CATALOGUE}/services`,
  resources: `${CATALOGUE}/resources`,
};

export const inventory = {
  productSpecifications: () =>
    call<ProductSpecification[]>(INVENTORY.productSpecifications),
  createProductSpecification: (body: Catalogue["ProductSpecificationCreate"]) =>
    post<ProductSpecification>(INVENTORY.productSpecifications, body),
  patchProductSpecification: (id: string, body: Catalogue["ProductSpecificationPatch"]) =>
    patch<ProductSpecification>(`${INVENTORY.productSpecifications}/${id}`, body),

  productOfferings: () =>
    call<ProductOffering[]>(INVENTORY.productOfferings),
  createProductOffering: (body: Catalogue["ProductOfferingCreate"]) =>
    post<ProductOffering>(INVENTORY.productOfferings, body),
  patchProductOffering: (id: string, body: Catalogue["ProductOfferingPatch"]) =>
    patch<ProductOffering>(`${INVENTORY.productOfferings}/${id}`, body),

  serviceSpecifications: () =>
    call<ServiceSpecification[]>(INVENTORY.serviceSpecifications),
  createServiceSpecification: (body: Catalogue["ServiceSpecificationCreate"]) =>
    post<ServiceSpecification>(INVENTORY.serviceSpecifications, body),
  patchServiceSpecification: (id: string, body: Catalogue["ServiceSpecificationPatch"]) =>
    patch<ServiceSpecification>(`${INVENTORY.serviceSpecifications}/${id}`, body),

  resourceSpecifications: () =>
    call<ResourceSpecification[]>(INVENTORY.resourceSpecifications),
  createResourceSpecification: (body: Catalogue["ResourceSpecificationCreate"]) =>
    post<ResourceSpecification>(INVENTORY.resourceSpecifications, body),
  patchResourceSpecification: (id: string, body: Catalogue["ResourceSpecificationPatch"]) =>
    patch<ResourceSpecification>(`${INVENTORY.resourceSpecifications}/${id}`, body),

  services: () => call<ServiceRow[]>(INVENTORY.services),
  createService: (body: Catalogue["ServiceCreate"]) =>
    post<ServiceRow>(INVENTORY.services, body),
  patchService: (id: string, body: Catalogue["ServicePatch"]) =>
    patch<ServiceRow>(`${INVENTORY.services}/${id}`, body),

  resources: () => call<ResourceRow[]>(INVENTORY.resources),
  createResource: (body: Catalogue["ResourceCreate"]) =>
    post<ResourceRow>(INVENTORY.resources, body),
  patchResource: (id: string, body: Catalogue["ResourcePatch"]) =>
    patch<ResourceRow>(`${INVENTORY.resources}/${id}`, body),
};

// ------------------------------------------------------------------- ITIL
// Configuration management plus incident and problem management live on the
// catalogue facade; the contract is api/openapi/catalogue.json.

export type ConfigurationItem = Catalogue["ConfigurationItem"];
export type CIRelationship = Catalogue["CIRelationship"];
export type CIImpact = Catalogue["ConfigurationItemImpact"];
export type Incident = Catalogue["Incident"];
export type IncidentEvent = Catalogue["IncidentEvent"];
export type Problem = Catalogue["Problem"];
export type ProblemEvent = Catalogue["ProblemEvent"];

export type IncidentDraft = {
  title: string;
  description: string;
  severity: "info" | "minor" | "major" | "critical";
  owner: string;
  cis: { ci_id: string; impact: "primary" | "affected" }[];
};

export type ProblemDraft = {
  title: string;
  description: string;
  severity: "info" | "minor" | "major" | "critical";
  owner: string;
  incident_ids: string[];
};

export type ConfigurationItemDraft = {
  name: string;
  description: string;
  ci_type: "service" | "resource" | "network" | "application" | "hardware" | "other";
};

// The catalogue create routes are idempotent on (tenant, idempotency_key).
function idempotencyKey(): string {
  return crypto.randomUUID();
}

export const itil = {
  incidents: (tenantId: string) =>
    call<Incident[]>(`${CATALOGUE}/incidents${qs({ tenant_id: tenantId })}`),
  createIncident: (tenantId: string, draft: IncidentDraft) =>
    post<Incident>(`${CATALOGUE}/incidents`, {
      tenant_id: tenantId,
      idempotency_key: idempotencyKey(),
      ...draft,
    }),
  patchIncident: (id: string, body: Partial<{ state: string; owner: string; severity: string; cis: IncidentDraft["cis"] }>) =>
    patch<Incident>(`${CATALOGUE}/incidents/${id}`, body),
  incidentEvents: (id: string) =>
    call<IncidentEvent[]>(`${CATALOGUE}/incidents/${id}/events`),

  problems: (tenantId: string) =>
    call<Problem[]>(`${CATALOGUE}/problems${qs({ tenant_id: tenantId })}`),
  createProblem: (tenantId: string, draft: ProblemDraft) =>
    post<Problem>(`${CATALOGUE}/problems`, {
      tenant_id: tenantId,
      idempotency_key: idempotencyKey(),
      ...draft,
    }),
  patchProblem: (id: string, body: Partial<{ state: string; owner: string; root_cause: string; workaround: string }>) =>
    patch<Problem>(`${CATALOGUE}/problems/${id}`, body),
  problemEvents: (id: string) =>
    call<ProblemEvent[]>(`${CATALOGUE}/problems/${id}/events`),

  configurationItems: (tenantId: string) =>
    call<ConfigurationItem[]>(`${CATALOGUE}/configuration-items${qs({ tenant_id: tenantId })}`),
  createConfigurationItem: (tenantId: string, draft: ConfigurationItemDraft) =>
    post<ConfigurationItem>(`${CATALOGUE}/configuration-items`, {
      tenant_id: tenantId,
      ...draft,
    }),
  patchConfigurationItem: (id: string, body: Partial<{ name: string; description: string; status: string }>) =>
    patch<ConfigurationItem>(`${CATALOGUE}/configuration-items/${id}`, body),
  ciImpact: (id: string) =>
    call<CIImpact>(`${CATALOGUE}/configuration-items/${id}/impact`),

  relationships: (tenantId: string) =>
    call<CIRelationship[]>(`${CATALOGUE}/ci-relationships${qs({ tenant_id: tenantId })}`),
  createRelationship: (
    fromCiId: string,
    toCiId: string,
    relationshipType: "depends_on" | "part_of" | "connected_to",
  ) =>
    post<CIRelationship>(`${CATALOGUE}/ci-relationships`, {
      from_ci_id: fromCiId,
      to_ci_id: toCiId,
      relationship_type: relationshipType,
    }),
  deleteRelationship: (id: string) =>
    call<void>(`${CATALOGUE}/ci-relationships/${id}`, { method: "DELETE" }),
};

// ----------------------------------------------------------------- routing

export type RouteRule = Routing["Route"];
export type LcrRoute = Routing["LcrRoute"];
export type Trunk = Routing["Trunk"];

export const routing = {
  routes: () => call<Routing["RouteList"]>(`${ROUTING}/routes`),
  putRoute: (prefix: string, trunkId: string) =>
    post<Routing["RouteInput"]>(`${ROUTING}/routes`, {
      prefix,
      trunk_id: trunkId,
    }),
  deleteRoute: (prefix: string) =>
    call<void>(`${ROUTING}/routes/${encodeURIComponent(prefix)}`, {
      method: "DELETE",
    }),

  lcr: () => call<Routing["LcrList"]>(`${ROUTING}/lcr`),
  putLcr: (prefix: string, trunkId: string, costPerSec: number) =>
    post<Routing["LcrInput"]>(
      `${ROUTING}/lcr`,
      { prefix, trunk_id: trunkId, cost_per_sec: costPerSec },
    ),
  deleteLcr: (prefix: string, trunkId: string) =>
    call<void>(
      `${ROUTING}/lcr${qs({ prefix, trunk_id: trunkId })}`,
      { method: "DELETE" },
    ),

  trunks: () => call<Routing["TrunkList"]>(`${ROUTING}/trunks`),
  putTrunk: (trunkId: string, enabled: boolean, targetUri: string) =>
    post<Routing["TrunkInput"]>(`${ROUTING}/trunks`, {
      trunk_id: trunkId,
      enabled,
      target_uri: targetUri,
    }),
  deleteTrunk: (trunkId: string) =>
    call<void>(`${ROUTING}/trunks/${encodeURIComponent(trunkId)}`, {
      method: "DELETE",
    }),
};

// --------------------------------------------------------------------- sbc

export type BarringRule = Sbc["BarringRule"];
export type TrunkLimit = Sbc["TrunkLimit"];

export const sbc = {
  barringRules: () => call<Sbc["BarringRuleList"]>(`${SBC}/barring-rules`),
  putBarringRule: (
    matchType: "destination" | "cli",
    prefix: string,
    action: "allow" | "deny",
  ) =>
    post<Sbc["BarringRuleInput"]>(`${SBC}/barring-rules`, {
      match_type: matchType,
      prefix,
      action,
    }),
  deleteBarringRule: (matchType: string, prefix: string) =>
    call<void>(
      `${SBC}/barring-rules${qs({ match_type: matchType, prefix })}`,
      { method: "DELETE" },
    ),

  trunkLimits: () => call<Sbc["TrunkLimitList"]>(`${SBC}/trunk-limits`),
  putTrunkLimit: (trunkId: string, maxCalls: number) =>
    post<Sbc["TrunkLimitInput"]>(`${SBC}/trunk-limits`, {
      trunk_id: trunkId,
      max_calls: maxCalls,
    }),
  deleteTrunkLimit: (trunkId: string) =>
    call<void>(`${SBC}/trunk-limits/${encodeURIComponent(trunkId)}`, {
      method: "DELETE",
    }),
};

// Authenticated file download: a plain <a href> cannot carry the bearer token,
// so fetch the bytes and hand the browser a blob URL.
export async function download(
  url: string,
  filename: string,
  contentType = "text/csv",
): Promise<void> {
  const headers = new Headers();
  if (bearer) headers.set("Authorization", `Bearer ${bearer}`);
  const res = await fetch(url, { headers });
  if (!res.ok) {
    const text = (await res.text()).trim();
    throw new ApiError(res.status, text || `${res.status} ${res.statusText}`);
  }
  const blob = new Blob([await res.blob()], { type: contentType });
  const href = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = href;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(href);
}

export function reportsUrl(path: string, params: Query): string {
  return `${REPORTS}${path}${qs(params)}`;
}

// ------------------------------------------------------------------ mobile
// Mobile (MVNE) read views: SIM/eSIM/MSISDN inventory, RICA verification
// state and MVNA wholesale pools. Every route is admin-gated at the service.

export type MobileResource = Catalogue["MobileResource"];
export type RICAVerification = Identity["RICAVerification"];
export type WholesaleCommitment = Identity["WholesaleCommitment"];

export const mobile = {
  resources: () => call<MobileResource[]>(`${CATALOGUE}/mobile-resources`),
  rica: () => call<RICAVerification[]>(`${IDENTITY}/rica-verifications`),
  commitments: () =>
    call<WholesaleCommitment[]>(`${IDENTITY}/wholesale-commitments`),
};

// ---------------------------------------------------------------- charging
// Bundle buckets and out-of-bundle caps (admin-only at the service).

export type AllowanceBucket = Charging["AllowanceBucket"];
export type AllowanceBucketType = Charging["AllowanceBucketType"];
export type AllowanceList = Charging["AllowanceList"];
export type OOBSpendCap = Charging["SetOOBSpendCapResponse"];

export const charging = {
  allowances: (
    accountId: string,
    params: { msisdn?: string; bucket_type?: AllowanceBucketType } = {},
  ) =>
    call<AllowanceList>(
      `${CHARGING}/allowances${qs({ account_id: accountId, ...params })}`,
    ),
  grantAllowance: (body: Charging["GrantAllowanceRequest"]) =>
    post<Charging["GrantAllowanceResponse"]>(`${CHARGING}/allowances`, body),
  setOOBSpendCap: (body: Charging["SetOOBSpendCapRequest"]) =>
    post<OOBSpendCap>(`${CHARGING}/oob-cap`, body),
};

// ------------------------------------------------------------- mno gateway
// Adapter health and the durable carrier-operation inbox (admin-only).

export type MnoAdapter = Mnogateway["AdapterInfo"];
export type CarrierOperation = Mnogateway["Operation"];
export type OperationState = NonNullable<CarrierOperation["state"]>;

export const mnogateway = {
  operations: (
    params: {
      mno_code?: string;
      state?: OperationState;
      limit?: number;
      cursor?: string;
    } = {},
  ) =>
    call<Mnogateway["ListOperationsResponse"]>(
      `${MNOGATEWAY}/operations${qs(params)}`,
    ),
  operation: (id: string) =>
    call<CarrierOperation>(`${MNOGATEWAY}/operations/${encodeURIComponent(id)}`),
  submitOperation: (body: Mnogateway["SubmitOperationRequest"]) =>
    post<Mnogateway["SubmitOperationResponse"]>(
      `${MNOGATEWAY}/operations`,
      body,
    ),
  adapters: () =>
    call<Mnogateway["ListAdaptersResponse"]>(`${MNOGATEWAY}/adapters`),
};

// ----------------------------------------------------------------- billing
// Invoices, the period ledger and MVNA/MVNO/MNO settlements (admin-only).

export type PeriodLedger = Billing["GetPeriodLedgerResponse"];
export type InvoiceLine = Billing["InvoiceLine"];
export type WholesaleTotal = Billing["WholesaleTotal"];
export type MNOWholesaleInvoice = Billing["MNOWholesaleInvoice"];
export type WholesaleSettlement = Billing["WholesaleSettlement"];
export type WholesaleSettlementDetail = Billing["GetWholesaleSettlementResponse"];
export type WholesaleSettlementLine = Billing["WholesaleSettlementLine"];

export const billing = {
  invoice: (accountId: string, period: string) =>
    call<Billing["GetInvoiceResponse"]>(
      `${BILLING}/invoices/${encodeURIComponent(accountId)}${qs({ period })}`,
    ),
  invoicesByAccounts: (accountIds: string[], period: string) =>
    call<Billing["GetInvoicesByAccountsResponse"]>(
      `${BILLING}/invoices${qs({ account_ids: accountIds.join(","), period })}`,
    ),
  periodLedger: (period: string) =>
    call<PeriodLedger>(`${BILLING}/period-ledger${qs({ period })}`),
  accountsForPeriod: (period: string) =>
    call<Billing["ListAccountsForPeriodResponse"]>(
      `${BILLING}/accounts${qs({ period })}`,
    ),
  generateWholesaleSettlement: (
    body: Billing["GenerateWholesaleSettlementRequest"],
  ) =>
    post<Billing["GenerateWholesaleSettlementResponse"]>(
      `${BILLING}/wholesale-settlements`,
      body,
    ),
  wholesaleSettlement: (id: string) =>
    call<WholesaleSettlementDetail>(
      `${BILLING}/wholesale-settlements/${encodeURIComponent(id)}`,
    ),
  wholesaleTotals: (period: string) =>
    call<Billing["ListWholesaleTotalsResponse"]>(
      `${BILLING}/wholesale-totals${qs({ period })}`,
    ),
  putMNOWholesaleInvoice: (
    body: Billing["PutMNOWholesaleInvoiceRequest"],
  ) =>
    post<Billing["PutMNOWholesaleInvoiceResponse"]>(
      `${BILLING}/mno-invoices`,
      body,
    ),
  mnoWholesaleInvoices: (period: string) =>
    call<Billing["ListMNOWholesaleInvoicesResponse"]>(
      `${BILLING}/mno-invoices${qs({ period })}`,
    ),
  runFTTXRentals: (period: string) =>
    post<Billing["FTTXRentalRun"]>(`${BILLING}/fttx-rentals/run${qs({ period })}`, {}),
};

// --------------------------------------------------------------------- fttx
// Fixed-access inventory, FNO gateway operations, rate cards and wholesale
// reconciliation. Every route is admin-gated at the service.

export type FTTXAccess = Catalogue["FTTXAccess"];
export type FTTXAccessCreate = Catalogue["FTTXAccessCreateRequest"];
export type FTTXAccessPatch = Catalogue["FTTXAccessPatchRequest"];
export type FTTXAccessEvent = Catalogue["FTTXAccessEvent"];
export type FTTXType = Catalogue["FTTXType"];
export type FTTXAccessStatus = Catalogue["FTTXAccessStatus"];
export type FTTXRateCard = Catalogue["FTTXRateCard"];
export type FTTXRateCardCreate = Catalogue["FTTXRateCardCreate"];
export type FNOAdapter = Mnogateway["FNOAdapter"];
export type FNOOperation = Mnogateway["FNOOperation"];
export type FNOOperationState = NonNullable<FNOOperation["state"]>;
export type FNOOperationName = NonNullable<
  Mnogateway["FNOOperationSubmitRequest"]["operation"]
>;
export type FNOInvoice = Billing["FNOInvoice"];
export type FNOReconciliation = Billing["FNOReconciliation"];

export const fttx = {
  accesses: (params: Query = {}) =>
    call<FTTXAccess[]>(`${CATALOGUE}/fttx-accesses${qs(params)}`),
  access: (id: string) =>
    call<FTTXAccess>(`${CATALOGUE}/fttx-accesses/${encodeURIComponent(id)}`),
  createAccess: (body: FTTXAccessCreate, idempotencyKey: string) =>
    call<FTTXAccess>(`${CATALOGUE}/fttx-accesses`, {
      method: "POST",
      headers: { "Idempotency-Key": idempotencyKey },
      body: JSON.stringify(body),
    }),
  patchAccess: (id: string, body: FTTXAccessPatch) =>
    call<FTTXAccess>(`${CATALOGUE}/fttx-accesses/${encodeURIComponent(id)}`, {
      method: "PATCH",
      body: JSON.stringify(body),
    }),
  accessEvents: (id: string) =>
    call<FTTXAccessEvent[]>(
      `${CATALOGUE}/fttx-accesses/${encodeURIComponent(id)}/events`,
    ),
  rates: (params: Query = {}) =>
    call<FTTXRateCard[]>(`${CATALOGUE}/fttx-rates${qs(params)}`),
  createRate: (body: FTTXRateCardCreate) =>
    post<FTTXRateCard>(`${CATALOGUE}/fttx-rates`, body),

  fnoAdapters: () =>
    call<Mnogateway["FNOAdapterList"]>(`${MNOGATEWAY}/fno-adapters`),
  fnoOperations: (params: Query = {}) =>
    call<Mnogateway["FNOOperationList"]>(`${MNOGATEWAY}/fno-operations${qs(params)}`),
  submitFNO: (body: Mnogateway["FNOOperationSubmitRequest"]) =>
    post<Mnogateway["FNOOperationSubmitResponse"]>(`${MNOGATEWAY}/fno-operations`, body),

  fnoInvoices: (period: string) =>
    call<Billing["FNOInvoiceList"]>(`${BILLING}/fno-invoices${qs({ period })}`),
  putFNOInvoice: (body: Billing["FNOInvoicePutRequest"]) =>
    post<Billing["FNOInvoicePutResponse"]>(`${BILLING}/fno-invoices`, body),
  fnoReconciliation: (period: string) =>
    call<Billing["FNOReconciliationList"]>(
      `${BILLING}/fno-reconciliation${qs({ period })}`,
    ),
};

// ---------------------------------------------------------------- assurance
// Cross-service operational views use these catalogue reads.

export type Alarm = Catalogue["Alarm"];
export type AlarmGroup = Catalogue["AlarmGroup"];
export type ChangeEvent = Catalogue["ChangeEvent"];

export const assurance = {
  alarms: (params: Query = {}) =>
    call<Alarm[]>(`${CATALOGUE}/alarms${qs(params)}`),
  alarmGroups: (params: Query = {}) =>
    call<AlarmGroup[]>(`${CATALOGUE}/alarm-groups${qs(params)}`),
  changes: (params: Query = {}) =>
    call<Catalogue["ChangeList"]>(`${CATALOGUE}/changes${qs(params)}`),
};

// -------------------------------------------------------- payment gateways
// Admin configuration and self-test of the gateway adapters. Credentials stay
// in the environment; the facade reports presence only.

export type PaymentGateway = Payments["PaymentGateway"];
export type PaymentGatewayTest = Payments["PaymentGatewayTest"];

export const paymentGateways = {
  list: () => call<PaymentGateway[]>(`${PAYMENTS_ADMIN}/payment-gateways`),
  update: (gateway: string, enabled: boolean) =>
    call<PaymentGateway>(
      `${PAYMENTS_ADMIN}/payment-gateways/${encodeURIComponent(gateway)}`,
      { method: "PUT", body: JSON.stringify({ enabled }) },
    ),
  test: (gateway: string) =>
    post<PaymentGatewayTest>(
      `${PAYMENTS_ADMIN}/payment-gateways/${encodeURIComponent(gateway)}/test`,
      {},
    ),
};

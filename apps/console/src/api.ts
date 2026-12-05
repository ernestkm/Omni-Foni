// API client for the HTTP facades the console is allowed to talk to:
// identity (:50056), reports (:50062), catalogue (:50065) and routing (:50066).
// In development Vite proxies all prefixes; in production Caddy strips them.
// Reports paths therefore keep the service's own /reports and
// /scheduled-reports prefixes.

const IDENTITY = "/api/identity";
const REPORTS = "/api/reports";
const CATALOGUE = "/api/catalogue";
const ROUTING = "/api/routing";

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
  return (await res.json()) as T;
}

function post<T>(url: string, body: unknown): Promise<T> {
  return call<T>(url, { method: "POST", body: JSON.stringify(body) });
}

function patch<T>(url: string, body: unknown): Promise<T> {
  return call<T>(url, { method: "PATCH", body: JSON.stringify(body) });
}

export type Query = Record<string, string | number | boolean | undefined | null>;

export function qs(params: Query): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "" || v === false) continue;
    p.set(k, String(v));
  }
  const s = p.toString();
  return s ? `?${s}` : "";
}

// ---------------------------------------------------------------- identity

export type Role = "admin" | "reseller" | "user";

export interface Me {
  user_id: string;
  email: string;
  role: Role;
  tenant_id: string;
}

export interface Tenant {
  tenant_id: string;
  name: string;
  created_at: string;
}

export interface UserRow {
  user_id: string;
  tenant_id: string;
  email: string;
  role: Role;
  created_at: string;
}

export interface AccountRow {
  account_id: string;
  tenant_id: string;
}

export interface CommissionAccount {
  account_id: string;
  total_minor: number;
  line_count: number;
}

export interface Commission {
  tenant_id: string;
  period: string;
  total_minor: number;
  accounts: CommissionAccount[];
}

export interface SessionCreated {
  user_id: string;
  session_token: string;
}

export const identity = {
  bootstrap: (tenantName: string, email: string, password: string) =>
    post<{ tenant_id: string; user_id: string; session_token: string }>(
      `${IDENTITY}/bootstrap`,
      { tenant_name: tenantName, email, password },
    ),
  login: (email: string, password: string) =>
    post<SessionCreated>(`${IDENTITY}/sessions`, { email, password }),
  me: () => call<Me>(`${IDENTITY}/me`),
  tenants: () => call<Tenant[]>(`${IDENTITY}/tenants`),
  users: (tenantId?: string) =>
    call<UserRow[]>(`${IDENTITY}/users${qs({ tenant_id: tenantId })}`),
  accounts: (tenantId: string) =>
    call<AccountRow[]>(`${IDENTITY}/accounts${qs({ tenant_id: tenantId })}`),
  createTenant: (name: string) =>
    post<{ tenant_id: string }>(`${IDENTITY}/tenants`, { name }),
  createUser: (body: {
    tenant_id: string;
    email: string;
    password: string;
    role: Role;
  }) => post<{ user_id: string; session_token: string }>(`${IDENTITY}/users`, body),
  createAccount: (accountId: string, tenantId: string) =>
    post<{ account_id: string; tenant_id: string }>(`${IDENTITY}/accounts`, {
      account_id: accountId,
      tenant_id: tenantId,
    }),
  commission: (tenantId: string, period: string) =>
    call<Commission>(
      `${IDENTITY}/commission${qs({ tenant_id: tenantId, period })}`,
    ),
};

// ----------------------------------------------------------------- reports

export interface Cdr {
  call_id: string;
  account_id: string;
  destination: string;
  cli: string;
  started_at_ms: number;
  ended_at_ms: number;
  charged_seconds: number;
  end_reason: string;
  trunk_id: string;
  rate_per_sec: string;
  amount_minor: number;
  rate_missing: boolean;
}

export interface CdrPage {
  cdrs: Cdr[];
  next_cursor: string;
}

export interface SummaryRow {
  key: string;
  calls: number;
  seconds: number;
  amount_minor: number;
}

export interface Summary {
  rows: SummaryRow[];
  totals: SummaryRow;
}

export interface Payment {
  payment_id: number;
  event_id: string;
  account_id: string;
  gateway: string;
  amount_minor: number;
  status: string;
  created_at_ms: number;
}

export interface PaymentPage {
  payments: Payment[];
  next_cursor: string;
}

export interface Charge {
  session_id: string;
  account_id: string;
  charged_seconds: number;
  amount_minor: number;
  balance_after: number;
  last_charged_at_ms: number;
}

export interface ChargePage {
  charges: Charge[];
  next_cursor: string;
}

export interface Balance {
  account_id: string;
  kind: string;
  balance: number;
  credit_limit: number;
  currency: string;
}

export interface LowBalancePage {
  accounts: Balance[];
  next_cursor: string;
}

export interface LiveCall {
  call_id: string;
  session_id: string;
  account_id: string;
  destination: string;
  cli: string;
  trunk_id: string;
  started_at_ms: number;
  elapsed_seconds: number;
  max_seconds: number;
  charged_seconds: number;
}

export interface Schedule {
  schedule_id: string;
  tenant_id: string;
  account_ids: string[];
  report_kind: string;
  window_kind: string;
  group_by: string;
  prefix_len: number;
  frequency: string;
  at_hour: number;
  at_minute: number;
  weekday: number | null;
  day_of_month: number | null;
  enabled: boolean;
  created_by: string;
  recipient_email: string;
  created_at: string;
  updated_at: string;
}

export interface Artifact {
  artifact_id: string;
  schedule_id: string;
  slot_key: string;
  period_from: string;
  period_to: string;
  row_count: number;
  created_at: string;
}

export type SummaryGroup = "day" | "destination" | "account" | "trunk" | "prefix";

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
    account_ids: q.accountIds?.join(","),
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
        account_ids: q.accountIds?.join(","),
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
        account_ids: q.accountIds?.join(","),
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
        account_ids: q.accountIds?.join(","),
        limit: q.limit,
        cursor: q.cursor,
      })}`,
    ),
  lowBalance: (q: {
    tenantId: string;
    threshold?: number;
    limit?: number;
    cursor?: string;
  }) =>
    call<LowBalancePage>(
      `${REPORTS}/reports/low-balance${qs({
        tenant_id: q.tenantId,
        threshold: q.threshold,
        limit: q.limit,
        cursor: q.cursor,
      })}`,
    ),
  liveCalls: (q: { tenantId: string }) =>
    call<{ calls: LiveCall[] }>(
      `${REPORTS}/reports/live-calls${qs({ tenant_id: q.tenantId })}`,
    ),
  schedules: (q: { tenantId: string }) =>
    call<{ schedules: Schedule[] }>(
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
    post<{ artifact_id: string }>(
      `${REPORTS}/scheduled-reports/${id}/run${qs({ tenant_id: tenantId })}`,
      {},
    ),
  artifacts: (tenantId: string, id: string) =>
    call<{ artifacts: Artifact[] }>(
      `${REPORTS}/scheduled-reports/${id}/artifacts${qs({ tenant_id: tenantId })}`,
    ),
};

export interface ScheduleBody {
  report_kind: string;
  window_kind: string;
  group_by?: string;
  prefix_len?: number;
  frequency: string;
  at_hour: number;
  at_minute: number;
  weekday?: number | null;
  day_of_month?: number | null;
  enabled?: boolean;
  account_ids?: string[];
}

// --------------------------------------------------------------- catalogue

export interface Rate {
  prefix: string;
  rate_per_sec: string;
}

export const catalogue = {
  rates: (prefix?: string) =>
    call<{ rates: Rate[]; count: number }>(
      `${CATALOGUE}/rates${qs({ prefix, limit: 1000 })}`,
    ),
  putRate: (prefix: string, ratePerSec: string) =>
    post<Rate>(`${CATALOGUE}/rates`, { prefix, rate_per_sec: ratePerSec }),
  deleteRate: (prefix: string) =>
    call<void>(`${CATALOGUE}/rates/${encodeURIComponent(prefix)}`, {
      method: "DELETE",
    }),
};

// ----------------------------------------------------------------- routing

export interface RouteRule {
  prefix: string;
  trunk_id: string;
  created_at: string;
}

export interface LcrRoute {
  prefix: string;
  trunk_id: string;
  cost_per_sec: number;
  enabled: boolean;
  target_uri: string;
}

export interface Trunk {
  trunk_id: string;
  enabled: boolean;
  target_uri: string;
  updated_at: string;
}

export const routing = {
  routes: () =>
    call<{ routes: RouteRule[]; count: number }>(`${ROUTING}/routes`),
  putRoute: (prefix: string, trunkId: string) =>
    post<{ prefix: string; trunk_id: string }>(`${ROUTING}/routes`, {
      prefix,
      trunk_id: trunkId,
    }),
  deleteRoute: (prefix: string) =>
    call<void>(`${ROUTING}/routes/${encodeURIComponent(prefix)}`, {
      method: "DELETE",
    }),

  lcr: () =>
    call<{ lcr_routes: LcrRoute[]; count: number }>(`${ROUTING}/lcr`),
  putLcr: (prefix: string, trunkId: string, costPerSec: number) =>
    post<{ prefix: string; trunk_id: string; cost_per_sec: number }>(
      `${ROUTING}/lcr`,
      { prefix, trunk_id: trunkId, cost_per_sec: costPerSec },
    ),
  deleteLcr: (prefix: string, trunkId: string) =>
    call<void>(
      `${ROUTING}/lcr${qs({ prefix, trunk_id: trunkId })}`,
      { method: "DELETE" },
    ),

  trunks: () =>
    call<{ trunks: Trunk[]; count: number }>(`${ROUTING}/trunks`),
  putTrunk: (trunkId: string, enabled: boolean, targetUri: string) =>
    post<Trunk>(`${ROUTING}/trunks`, {
      trunk_id: trunkId,
      enabled,
      target_uri: targetUri,
    }),
  deleteTrunk: (trunkId: string) =>
    call<void>(`${ROUTING}/trunks/${encodeURIComponent(trunkId)}`, {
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

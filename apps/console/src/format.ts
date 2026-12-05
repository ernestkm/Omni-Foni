// Money in this platform is integer minor units at 1/10000 of the currency
// unit (see AGENTS.md). Rates are decimals of those minor units per second.

const MONEY = new Intl.NumberFormat("en-US", {
  minimumFractionDigits: 2,
  maximumFractionDigits: 4,
});

const INT = new Intl.NumberFormat("en-US", { maximumFractionDigits: 0 });

export function money(minor: number | string, currency = ""): string {
  const n = typeof minor === "string" ? Number(minor) : minor;
  if (!Number.isFinite(n)) return String(minor);
  const body = MONEY.format(Math.abs(n) / 10_000);
  const sign = n < 0 ? "−" : "";
  return `${sign}${body}${currency ? ` ${currency}` : ""}`;
}

export function int(n: number | string): string {
  const v = typeof n === "string" ? Number(n) : n;
  return Number.isFinite(v) ? INT.format(v) : String(n);
}

export function rate(value: string): string {
  const n = Number(value);
  return Number.isFinite(n) ? n.toFixed(6) : value;
}

export function duration(totalSeconds: number): string {
  const s = Math.max(0, Math.round(totalSeconds));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  if (h > 0) return `${h}h ${String(m).padStart(2, "0")}m`;
  if (m > 0) return `${m}m ${String(sec).padStart(2, "0")}s`;
  return `${sec}s`;
}

const DATE_TIME = new Intl.DateTimeFormat("en-GB", {
  year: "numeric",
  month: "short",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
  timeZone: "UTC",
});

const DATE_ONLY = new Intl.DateTimeFormat("en-GB", {
  year: "numeric",
  month: "short",
  day: "2-digit",
  timeZone: "UTC",
});

export function stamp(ms: number): string {
  if (!ms) return "—";
  return DATE_TIME.format(new Date(ms)).replace(",", "");
}

export function day(ms: number): string {
  if (!ms) return "—";
  return DATE_ONLY.format(new Date(ms));
}

export function isoDay(offsetDays = 0): string {
  const d = new Date();
  d.setUTCDate(d.getUTCDate() + offsetDays);
  return d.toISOString().slice(0, 10);
}

export function thisMonth(): string {
  return new Date().toISOString().slice(0, 7);
}

export function clock(now: Date): string {
  return now.toISOString().slice(11, 19);
}

export function shortId(id: string, head = 8): string {
  if (!id) return "—";
  return id.length <= head + 1 ? id : `${id.slice(0, head)}…`;
}

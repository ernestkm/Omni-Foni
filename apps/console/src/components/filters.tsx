import { identity } from "../api";
import { useAsync } from "../useAsync";
import { isoDay } from "../format";
import { Field } from "./ui";

export function DateRange({
  from,
  to,
  onFrom,
  onTo,
}: {
  from: string;
  to: string;
  onFrom: (value: string) => void;
  onTo: (value: string) => void;
}) {
  const presets: Array<{ label: string; from: string; to: string }> = [
    { label: "Today", from: isoDay(0), to: isoDay(0) },
    { label: "7 days", from: isoDay(-6), to: isoDay(0) },
    { label: "30 days", from: isoDay(-29), to: isoDay(0) },
  ];
  return (
    <div className="range">
      <Field label="From" htmlFor="from">
        <input
          id="from"
          className="input input-date"
          type="date"
          value={from}
          max={to}
          onChange={(e) => onFrom(e.target.value)}
        />
      </Field>
      <Field label="To" htmlFor="to">
        <input
          id="to"
          className="input input-date"
          type="date"
          value={to}
          min={from}
          onChange={(e) => onTo(e.target.value)}
        />
      </Field>
      <div className="range-presets">
        {presets.map((preset) => (
          <button
            key={preset.label}
            type="button"
            className={`chip ${from === preset.from && to === preset.to ? "is-on" : ""}`}
            onClick={() => {
              onFrom(preset.from);
              onTo(preset.to);
            }}
          >
            {preset.label}
          </button>
        ))}
      </div>
    </div>
  );
}

export function AccountFilter({
  tenantId,
  value,
  onChange,
}: {
  tenantId: string;
  value: string;
  onChange: (value: string) => void;
}) {
  const { data } = useAsync(
    () => (tenantId ? identity.accounts(tenantId) : Promise.resolve([])),
    [tenantId],
  );
  return (
    <Field label="Account" htmlFor="account">
      <select
        id="account"
        className="input"
        value={value}
        onChange={(e) => onChange(e.target.value)}
      >
        <option value="">All accounts</option>
        {(data ?? []).map((account) => (
          <option key={account.account_id} value={account.account_id}>
            {account.account_id}
          </option>
        ))}
      </select>
    </Field>
  );
}

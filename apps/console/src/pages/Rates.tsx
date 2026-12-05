import { useState, type FormEvent } from "react";
import { catalogue, ApiError, type Rate } from "../api";
import { useAsync } from "../useAsync";
import { money, rate } from "../format";
import { Banner, Button, Empty, Field, Panel, Spinner, Tag } from "../components/ui";

export function Rates() {
  const [filter, setFilter] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [editing, setEditing] = useState<string | null>(null);
  const [prefix, setPrefix] = useState("");
  const [perSec, setPerSec] = useState("");

  const rates = useAsync(
    () => catalogue.rates(filter.trim() || undefined),
    [filter],
  );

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

  function resetForm() {
    setEditing(null);
    setPrefix("");
    setPerSec("");
  }

  function startEdit(row: Rate) {
    setEditing(row.prefix);
    setPrefix(row.prefix);
    setPerSec(row.rate_per_sec);
    setNotice("");
    setError("");
  }

  async function save(event: FormEvent) {
    event.preventDefault();
    setBusy("save");
    setError("");
    setNotice("");
    try {
      await catalogue.putRate(prefix.trim(), perSec.trim());
      setNotice(
        editing ? `Rate ${prefix.trim()} updated.` : `Rate ${prefix.trim()} created.`,
      );
      resetForm();
      rates.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function remove(row: Rate) {
    if (!window.confirm(`Delete the rate for prefix ${row.prefix}?`)) return;
    setBusy(`del-${row.prefix}`);
    setError("");
    setNotice("");
    try {
      await catalogue.deleteRate(row.prefix);
      if (editing === row.prefix) resetForm();
      setNotice(`Rate ${row.prefix} deleted.`);
      rates.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  const rows = rates.data?.rates ?? [];

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Rates</h1>
          <p className="page-sub">
            Catalogue sell rates · longest-prefix match · minor units per second
          </p>
        </div>
        <Button variant="quiet" onClick={rates.reload}>
          Reload
        </Button>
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

      <Panel
        title={editing ? `Edit rate · ${editing}` : "New rate"}
        meta="prefix → rate per second"
        actions={
          editing ? (
            <Button variant="quiet" onClick={resetForm}>
              Cancel edit
            </Button>
          ) : undefined
        }
      >
        <form className="inline-form" onSubmit={save}>
          <Field
            label="Prefix"
            htmlFor="rate-prefix"
            hint="Digits with an optional leading +, 1–20 characters."
          >
            <input
              id="rate-prefix"
              className="input mono"
              value={prefix}
              onChange={(e) => setPrefix(e.target.value)}
              placeholder="2782"
              disabled={editing !== null}
              required
            />
          </Field>
          <Field
            label="Rate per second"
            htmlFor="rate-value"
            hint="Minor units (1/10000) per second, up to six decimals."
          >
            <input
              id="rate-value"
              className="input mono"
              inputMode="decimal"
              value={perSec}
              onChange={(e) => setPerSec(e.target.value)}
              placeholder="0.010000"
              required
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "save"}>
            {busy === "save" ? "Saving…" : editing ? "Save changes" : "Add rate"}
          </Button>
        </form>
        <p className="form-note">
          Charging bills <span className="mono">ROUND(seconds × rate)</span> per call.
          The longest matching prefix wins, so <span className="mono">2782</span>{" "}
          overrides <span className="mono">27</span>.
        </p>
      </Panel>

      <Panel
        title="Rate card"
        meta={rates.data ? `${rates.data.count} prefixes` : "—"}
        actions={
          <input
            className="input mono"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
            placeholder="Filter prefix…"
            aria-label="Filter by prefix"
          />
        }
      >
        {rates.loading && !rates.data ? (
          <Spinner label="Reading the rate card" />
        ) : rates.error ? (
          <Banner tone="error">{rates.error}</Banner>
        ) : rows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Prefix</th>
                  <th className="num">Per second</th>
                  <th className="num">Per minute</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => (
                  <tr key={row.prefix} className={editing === row.prefix ? "is-current" : ""}>
                    <td className="mono strong">{row.prefix}</td>
                    <td className="num mono">{rate(row.rate_per_sec)}</td>
                    <td className="num mono muted">
                      {money(Number(row.rate_per_sec) * 60)}
                    </td>
                    <td className="actions-cell">
                      <Button variant="quiet" onClick={() => startEdit(row)}>
                        Edit
                      </Button>
                      <Button
                        variant="danger"
                        onClick={() => remove(row)}
                        disabled={busy === `del-${row.prefix}`}
                      >
                        {busy === `del-${row.prefix}` ? "Deleting…" : "Delete"}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No rates match"
            hint="Add a prefix above; switching denies calls with no catalogue rate (no_rate)."
          />
        )}
      </Panel>

      <p className="page-foot">
        Rates live in the catalogue service and are global. The console reaches it
        through an admin-only HTTP facade. <Tag tone="neutral">minor units</Tag>
      </p>
    </div>
  );
}

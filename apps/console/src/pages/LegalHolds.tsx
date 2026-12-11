import { useState, type FormEvent } from "react";
import { compliance, ApiError } from "../api";
import { useAsync } from "../useAsync";
import { Banner, Button, Empty, Field, Panel, Spinner, Tag } from "../components/ui";

export function LegalHolds() {
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [activeOnly, setActiveOnly] = useState(false);
  const [form, setForm] = useState({ class_id: "", reference: "", reason: "" });

  const holds = useAsync(() => compliance.legalHolds({ active: activeOnly }), [activeOnly]);
  const rows = holds.data?.holds ?? [];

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

  async function create(event: FormEvent) {
    event.preventDefault();
    setBusy("create");
    setError("");
    setNotice("");
    try {
      const result = await compliance.createLegalHold({
        class_id: form.class_id.trim(),
        reference: form.reference.trim(),
        reason: form.reason.trim(),
      });
      const failed = result.databases.filter((entry) => entry.error);
      if (failed.length > 0) {
        setError(`Hold applied with errors: ${failed.map((f) => `${f.database}: ${f.error}`).join("; ")}`);
      } else {
        setNotice(`Hold ${result.reference} applied to ${result.databases.length} databases.`);
      }
      setForm({ class_id: "", reference: "", reason: "" });
      holds.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function release(reference: string) {
    setBusy(`release-${reference}`);
    setError("");
    setNotice("");
    try {
      const result = await compliance.releaseLegalHold(reference);
      const released = result.databases.reduce((sum, entry) => sum + entry.affected, 0);
      setNotice(`Released ${reference}: ${released} rows across ${result.databases.length} databases.`);
      holds.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Legal holds</h1>
          <p className="page-sub">
            POPIA holds across every retention context · admin only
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

      <Panel
        title="Holds"
        meta={holds.data ? `${holds.data.count} references` : "—"}
        actions={
          <div className="inline-form">
            <Button
              variant="quiet"
              onClick={() => setActiveOnly(!activeOnly)}
            >
              {activeOnly ? "Show all" : "Active only"}
            </Button>
            <Button variant="quiet" onClick={holds.reload}>
              Reload
            </Button>
          </div>
        }
      >
        <form className="inline-form inline-form-wrap" onSubmit={create}>
          <Field label="Class" htmlFor="hold-class" hint="Data class id from the compliance manifest.">
            <input
              id="hold-class"
              className="input"
              value={form.class_id}
              onChange={(e) => setForm({ ...form, class_id: e.target.value })}
              placeholder="identity"
              required
            />
          </Field>
          <Field label="Reference" htmlFor="hold-reference" hint="Case reference; release uses it.">
            <input
              id="hold-reference"
              className="input"
              value={form.reference}
              onChange={(e) => setForm({ ...form, reference: e.target.value })}
              placeholder="CASE-2026-001"
              required
            />
          </Field>
          <Field label="Reason" htmlFor="hold-reason">
            <input
              id="hold-reason"
              className="input"
              value={form.reason}
              onChange={(e) => setForm({ ...form, reason: e.target.value })}
              placeholder="Litigation"
              required
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "create"}>
            {busy === "create" ? "Applying…" : "Apply hold"}
          </Button>
        </form>

        {holds.loading && !holds.data ? (
          <Spinner label="Reading holds" />
        ) : rows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Reference</th>
                  <th>Class</th>
                  <th>Reason</th>
                  <th>State</th>
                  <th>Started</th>
                  <th>Databases</th>
                  <th>Action</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((hold) => (
                  <tr key={hold.reference}>
                    <td className="strong">{hold.reference}</td>
                    <td className="mono muted">{hold.class_id}</td>
                    <td className="muted">{hold.reason}</td>
                    <td>
                      {hold.released_at ? (
                        <Tag tone="neutral">released</Tag>
                      ) : (
                        <Tag tone="warn">active</Tag>
                      )}
                    </td>
                    <td className="mono muted">{hold.started_at.slice(0, 10)}</td>
                    <td className="mono muted">{hold.databases.length}</td>
                    <td>
                      <Button
                        variant="quiet"
                        disabled={hold.released_at != null || busy === `release-${hold.reference}`}
                        onClick={() => release(hold.reference)}
                      >
                        {busy === `release-${hold.reference}` ? "Releasing…" : "Release"}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty title="No legal holds" hint="Nothing is paused by a hold right now." />
        )}
      </Panel>
    </div>
  );
}

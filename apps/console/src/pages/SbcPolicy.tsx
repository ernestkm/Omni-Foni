import { useState, type FormEvent } from "react";
import {
  sbc,
  ApiError,
  type BarringRule,
  type TrunkLimit,
} from "../api";
import { useAsync } from "../useAsync";
import { Banner, Button, Empty, Field, Panel, Spinner, Tag } from "../components/ui";

const MATCH_TYPES = ["destination", "cli"] as const;
const ACTIONS = ["deny", "allow"] as const;

export function SbcPolicy() {
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  const [matchType, setMatchType] = useState<(typeof MATCH_TYPES)[number]>("destination");
  const [prefix, setPrefix] = useState("");
  const [action, setAction] = useState<(typeof ACTIONS)[number]>("deny");

  const [trunkId, setTrunkId] = useState("");
  const [maxCalls, setMaxCalls] = useState("");

  const rules = useAsync(() => sbc.barringRules(), []);
  const limits = useAsync(() => sbc.trunkLimits(), []);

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

  async function saveRule(event: FormEvent) {
    event.preventDefault();
    setBusy("rule");
    setError("");
    setNotice("");
    try {
      await sbc.putBarringRule(matchType, prefix.trim(), action);
      setNotice(`Barring ${matchType} ${prefix.trim()} set to ${action}.`);
      setPrefix("");
      rules.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeRule(row: BarringRule) {
    if (
      !window.confirm(
        `Delete the ${row.match_type} barring rule for ${row.prefix}?`,
      )
    )
      return;
    setBusy(`rule-${row.id}`);
    setError("");
    setNotice("");
    try {
      await sbc.deleteBarringRule(row.match_type, row.prefix);
      setNotice(`${row.match_type} ${row.prefix} removed.`);
      rules.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function saveLimit(event: FormEvent) {
    event.preventDefault();
    setBusy("limit");
    setError("");
    setNotice("");
    try {
      const calls = Number(maxCalls);
      await sbc.putTrunkLimit(trunkId.trim(), calls);
      setNotice(`Trunk ${trunkId.trim()} capped at ${calls} concurrent calls.`);
      setTrunkId("");
      setMaxCalls("");
      limits.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeLimit(row: TrunkLimit) {
    if (!window.confirm(`Remove the concurrent limit on trunk ${row.trunk_id}?`))
      return;
    setBusy(`limit-${row.trunk_id}`);
    setError("");
    setNotice("");
    try {
      await sbc.deleteTrunkLimit(row.trunk_id);
      setNotice(`Trunk ${row.trunk_id} is uncapped again.`);
      limits.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  const ruleRows = rules.data?.barring_rules ?? [];
  const limitRows = limits.data?.trunk_limits ?? [];

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">SBC policy</h1>
          <p className="page-sub">
            Barring and trunk caps · checked before every outbound call
          </p>
        </div>
        <Button
          variant="quiet"
          onClick={() => {
            rules.reload();
            limits.reload();
          }}
        >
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

      <Panel title="Barring rule" meta="match type → prefix → action">
        <form className="inline-form" onSubmit={saveRule}>
          <Field label="Match" htmlFor="barring-match">
            <select
              id="barring-match"
              className="input"
              value={matchType}
              onChange={(e) =>
                setMatchType(e.target.value as (typeof MATCH_TYPES)[number])
              }
            >
              {MATCH_TYPES.map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
          </Field>
          <Field
            label="Prefix"
            htmlFor="barring-prefix"
            hint="Digits with an optional leading +, 1–20 characters."
          >
            <input
              id="barring-prefix"
              className="input mono"
              value={prefix}
              onChange={(e) => setPrefix(e.target.value)}
              placeholder="2782"
              required
            />
          </Field>
          <Field label="Action" htmlFor="barring-action">
            <select
              id="barring-action"
              className="input"
              value={action}
              onChange={(e) => setAction(e.target.value as (typeof ACTIONS)[number])}
            >
              {ACTIONS.map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "rule"}>
            {busy === "rule" ? "Saving…" : "Save rule"}
          </Button>
        </form>
        <p className="form-note">
          The longest matching prefix wins, so an <span className="mono">allow</span>{" "}
          on <span className="mono">2782</span> overrides a{" "}
          <span className="mono">deny</span> on <span className="mono">27</span>.
          Saving the same match type and prefix again changes the action.
        </p>
      </Panel>

      <Panel
        title="Barring rules"
        meta={rules.data ? `${rules.data.count} rules` : "—"}
      >
        {rules.loading && !rules.data ? (
          <Spinner label="Reading barring rules" />
        ) : rules.error ? (
          <Banner tone="error">{rules.error}</Banner>
        ) : ruleRows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Match</th>
                  <th>Prefix</th>
                  <th>Action</th>
                  <th>Created</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {ruleRows.map((row) => (
                  <tr key={row.id}>
                    <td className="mono">{row.match_type}</td>
                    <td className="mono strong">{row.prefix}</td>
                    <td>
                      <Tag tone={row.action === "deny" ? "alarm" : "signal"}>
                        {row.action}
                      </Tag>
                    </td>
                    <td className="muted">{new Date(row.created_at).toLocaleString()}</td>
                    <td className="actions-cell">
                      <Button
                        variant="danger"
                        onClick={() => removeRule(row)}
                        disabled={busy === `rule-${row.id}`}
                      >
                        {busy === `rule-${row.id}` ? "Deleting…" : "Delete"}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No barring rules"
            hint="Without a rule, calls are neither blocked by destination nor by caller id."
          />
        )}
      </Panel>

      <Panel title="Trunk limit" meta="concurrent calls per trunk">
        <form className="inline-form" onSubmit={saveLimit}>
          <Field label="Trunk" htmlFor="limit-trunk">
            <input
              id="limit-trunk"
              className="input mono"
              value={trunkId}
              onChange={(e) => setTrunkId(e.target.value)}
              placeholder="t1"
              required
            />
          </Field>
          <Field label="Max calls" htmlFor="limit-max" hint="Positive whole number.">
            <input
              id="limit-max"
              className="input mono"
              inputMode="numeric"
              value={maxCalls}
              onChange={(e) => setMaxCalls(e.target.value)}
              placeholder="100"
              required
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "limit"}>
            {busy === "limit" ? "Saving…" : "Save limit"}
          </Button>
        </form>
        <p className="form-note">
          The slot is reserved in the same transaction that enforces the cap, so a
          start past the limit is denied with{" "}
          <span className="mono">trunk_limit_exceeded</span> and never reserves.
        </p>
      </Panel>

      <Panel
        title="Trunk limits"
        meta={limits.data ? `${limits.data.count} trunks` : "—"}
      >
        {limits.loading && !limits.data ? (
          <Spinner label="Reading trunk limits" />
        ) : limits.error ? (
          <Banner tone="error">{limits.error}</Banner>
        ) : limitRows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Trunk</th>
                  <th className="num">Max calls</th>
                  <th className="num">Active</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {limitRows.map((row) => (
                  <tr key={row.trunk_id}>
                    <td className="mono strong">{row.trunk_id}</td>
                    <td className="num mono">{row.max_calls}</td>
                    <td className="num mono muted">{row.active_calls}</td>
                    <td className="actions-cell">
                      <Button
                        variant="danger"
                        onClick={() => removeLimit(row)}
                        disabled={busy === `limit-${row.trunk_id}`}
                      >
                        {busy === `limit-${row.trunk_id}` ? "Deleting…" : "Delete"}
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No trunk limits"
            hint="A trunk without a limit accepts any number of concurrent calls."
          />
        )}
      </Panel>

      <p className="page-foot">
        Policy lives in the SBC service and is global. The console reaches it
        through an admin-only HTTP facade; every change is written to the
        change-control trail. <Tag tone="neutral">fail closed</Tag>
      </p>
    </div>
  );
}

import { useState, type FormEvent } from "react";
import {
  routing,
  ApiError,
  type LcrRoute,
  type RouteRule,
  type Trunk,
} from "../api";
import { useAsync } from "../useAsync";
import { int } from "../format";
import { Banner, Button, Empty, Field, Panel, Spinner, Tag } from "../components/ui";

type TrunkForm = { trunk_id: string; target_uri: string; enabled: boolean };
type RuleForm = { prefix: string; trunk_id: string };
type LcrForm = { prefix: string; trunk_id: string; cost: string };

const EMPTY_TRUNK: TrunkForm = { trunk_id: "", target_uri: "", enabled: true };
const EMPTY_RULE: RuleForm = { prefix: "", trunk_id: "" };
const EMPTY_LCR: LcrForm = { prefix: "", trunk_id: "", cost: "" };

export function Routes() {
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  const trunks = useAsync(() => routing.trunks(), []);
  const rules = useAsync(() => routing.routes(), []);
  const lcr = useAsync(() => routing.lcr(), []);

  const [trunkForm, setTrunkForm] = useState<TrunkForm>(EMPTY_TRUNK);
  const [editTrunk, setEditTrunk] = useState<string | null>(null);
  const [ruleForm, setRuleForm] = useState<RuleForm>(EMPTY_RULE);
  const [editRule, setEditRule] = useState<string | null>(null);
  const [lcrForm, setLcrForm] = useState<LcrForm>(EMPTY_LCR);
  const [editLcr, setEditLcr] = useState<string | null>(null);

  const trunkRows = trunks.data?.trunks ?? [];
  const ruleRows = rules.data?.routes ?? [];
  const lcrRows = lcr.data?.lcr_routes ?? [];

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

  function reloadAll() {
    trunks.reload();
    rules.reload();
    lcr.reload();
  }

  // ------------------------------------------------------------------ trunks

  function startTrunk(row: Trunk) {
    setEditTrunk(row.trunk_id);
    setTrunkForm({
      trunk_id: row.trunk_id,
      target_uri: row.target_uri,
      enabled: row.enabled,
    });
    setNotice("");
    setError("");
  }

  async function saveTrunk(event: FormEvent) {
    event.preventDefault();
    setBusy("trunk");
    setError("");
    setNotice("");
    try {
      await routing.putTrunk(
        trunkForm.trunk_id.trim(),
        trunkForm.enabled,
        trunkForm.target_uri.trim(),
      );
      setNotice(`Trunk ${trunkForm.trunk_id.trim()} saved.`);
      setEditTrunk(null);
      setTrunkForm(EMPTY_TRUNK);
      reloadAll();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function toggleTrunk(row: Trunk) {
    setBusy(`trunk-${row.trunk_id}`);
    setError("");
    setNotice("");
    try {
      await routing.putTrunk(row.trunk_id, !row.enabled, row.target_uri);
      setNotice(`Trunk ${row.trunk_id} ${row.enabled ? "disabled" : "enabled"}.`);
      reloadAll();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeTrunk(row: Trunk) {
    if (!window.confirm(`Delete trunk ${row.trunk_id}? Routes pointing at it stop resolving.`)) {
      return;
    }
    setBusy(`trunk-${row.trunk_id}`);
    setError("");
    setNotice("");
    try {
      await routing.deleteTrunk(row.trunk_id);
      if (editTrunk === row.trunk_id) {
        setEditTrunk(null);
        setTrunkForm(EMPTY_TRUNK);
      }
      setNotice(`Trunk ${row.trunk_id} deleted.`);
      reloadAll();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  // --------------------------------------------------------------- dial plan

  function startRule(row: RouteRule) {
    setEditRule(row.prefix);
    setRuleForm({ prefix: row.prefix, trunk_id: row.trunk_id });
    setNotice("");
    setError("");
  }

  async function saveRule(event: FormEvent) {
    event.preventDefault();
    setBusy("rule");
    setError("");
    setNotice("");
    try {
      await routing.putRoute(ruleForm.prefix.trim(), ruleForm.trunk_id);
      setNotice(`Dial-plan rule ${ruleForm.prefix.trim()} saved.`);
      setEditRule(null);
      setRuleForm(EMPTY_RULE);
      rules.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeRule(row: RouteRule) {
    if (!window.confirm(`Delete the dial-plan rule for ${row.prefix}?`)) return;
    setBusy(`rule-${row.prefix}`);
    setError("");
    setNotice("");
    try {
      await routing.deleteRoute(row.prefix);
      if (editRule === row.prefix) {
        setEditRule(null);
        setRuleForm(EMPTY_RULE);
      }
      setNotice(`Rule ${row.prefix} deleted.`);
      rules.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  // --------------------------------------------------------------------- lcr

  function lcrKey(row: LcrRoute) {
    return `${row.prefix}|${row.trunk_id}`;
  }

  function startLcr(row: LcrRoute) {
    setEditLcr(lcrKey(row));
    setLcrForm({
      prefix: row.prefix,
      trunk_id: row.trunk_id,
      cost: String(row.cost_per_sec),
    });
    setNotice("");
    setError("");
  }

  async function saveLcr(event: FormEvent) {
    event.preventDefault();
    setBusy("lcr");
    setError("");
    setNotice("");
    const cost = Number(lcrForm.cost);
    if (!Number.isInteger(cost) || cost <= 0) {
      setError("Cost per second must be a positive integer in minor units.");
      setBusy("");
      return;
    }
    try {
      await routing.putLcr(lcrForm.prefix.trim(), lcrForm.trunk_id, cost);
      setNotice(`LCR candidate ${lcrForm.prefix.trim()} saved.`);
      setEditLcr(null);
      setLcrForm(EMPTY_LCR);
      lcr.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeLcr(row: LcrRoute) {
    if (!window.confirm(`Delete the LCR candidate ${row.prefix} via ${row.trunk_id}?`)) {
      return;
    }
    setBusy(`lcr-${lcrKey(row)}`);
    setError("");
    setNotice("");
    try {
      await routing.deleteLcr(row.prefix, row.trunk_id);
      if (editLcr === lcrKey(row)) {
        setEditLcr(null);
        setLcrForm(EMPTY_LCR);
      }
      setNotice(`LCR candidate ${row.prefix} deleted.`);
      lcr.reload();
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
          <h1 className="page-title">Routes</h1>
          <p className="page-sub">
            Dial plan, least-cost candidates and trunks · switching resolves via LCR
          </p>
        </div>
        <Button variant="quiet" onClick={reloadAll}>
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
        title={editTrunk ? `Edit trunk · ${editTrunk}` : "New trunk"}
        meta="where calls are relayed"
        actions={
          editTrunk ? (
            <Button
              variant="quiet"
              onClick={() => {
                setEditTrunk(null);
                setTrunkForm(EMPTY_TRUNK);
              }}
            >
              Cancel edit
            </Button>
          ) : undefined
        }
      >
        <form className="inline-form inline-form-wrap" onSubmit={saveTrunk}>
          <Field label="Trunk ID" htmlFor="trunk-id">
            <input
              id="trunk-id"
              className="input mono"
              value={trunkForm.trunk_id}
              onChange={(e) => setTrunkForm({ ...trunkForm, trunk_id: e.target.value })}
              placeholder="carrier-a"
              disabled={editTrunk !== null}
              required
            />
          </Field>
          <Field
            label="Target URI"
            htmlFor="trunk-uri"
            hint="SIP URI Kamailio relays to, e.g. sip:freeswitch:5080."
          >
            <input
              id="trunk-uri"
              className="input mono"
              value={trunkForm.target_uri}
              onChange={(e) => setTrunkForm({ ...trunkForm, target_uri: e.target.value })}
              placeholder="sip:carrier.example.net:5060"
              required
            />
          </Field>
          <Field label="Enabled" htmlFor="trunk-enabled" hint="Only enabled trunks with a target are selectable.">
            <input
              id="trunk-enabled"
              type="checkbox"
              className="checkbox"
              checked={trunkForm.enabled}
              onChange={(e) => setTrunkForm({ ...trunkForm, enabled: e.target.checked })}
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "trunk"}>
            {busy === "trunk" ? "Saving…" : editTrunk ? "Save changes" : "Add trunk"}
          </Button>
        </form>

        {trunks.loading && !trunks.data ? (
          <Spinner label="Reading trunks" />
        ) : trunkRows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Trunk</th>
                  <th>Target</th>
                  <th>State</th>
                  <th>Updated</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {trunkRows.map((row) => (
                  <tr key={row.trunk_id} className={editTrunk === row.trunk_id ? "is-current" : ""}>
                    <td className="mono strong">{row.trunk_id}</td>
                    <td className="mono muted">{row.target_uri || "—"}</td>
                    <td>
                      {row.enabled ? (
                        <Tag tone="signal">enabled</Tag>
                      ) : (
                        <Tag tone="warn">disabled</Tag>
                      )}
                    </td>
                    <td className="mono muted">{row.updated_at.slice(0, 10)}</td>
                    <td className="actions-cell">
                      <Button variant="quiet" onClick={() => startTrunk(row)}>
                        Edit
                      </Button>
                      <Button
                        variant="quiet"
                        onClick={() => toggleTrunk(row)}
                        disabled={busy === `trunk-${row.trunk_id}`}
                      >
                        {row.enabled ? "Disable" : "Enable"}
                      </Button>
                      <Button
                        variant="danger"
                        onClick={() => removeTrunk(row)}
                        disabled={busy === `trunk-${row.trunk_id}`}
                      >
                        Delete
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No trunks"
            hint="Add a trunk before creating dial-plan rules or LCR candidates."
          />
        )}
      </Panel>

      <Panel
        title={editRule ? `Edit dial-plan rule · ${editRule}` : "Dial plan"}
        meta={rules.data ? `${rules.data.count} rules` : "—"}
      >
        <form className="inline-form" onSubmit={saveRule}>
          <Field label="Prefix" htmlFor="rule-prefix" hint="Longest prefix wins.">
            <input
              id="rule-prefix"
              className="input mono"
              value={ruleForm.prefix}
              onChange={(e) => setRuleForm({ ...ruleForm, prefix: e.target.value })}
              placeholder="2782"
              disabled={editRule !== null}
              required
            />
          </Field>
          <Field label="Trunk" htmlFor="rule-trunk">
            <select
              id="rule-trunk"
              className="input"
              value={ruleForm.trunk_id}
              onChange={(e) => setRuleForm({ ...ruleForm, trunk_id: e.target.value })}
              required
            >
              <option value="">Select trunk…</option>
              {trunkRows.map((trunk) => (
                <option key={trunk.trunk_id} value={trunk.trunk_id}>
                  {trunk.trunk_id}
                  {trunk.enabled ? "" : " (disabled)"}
                </option>
              ))}
            </select>
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "rule"}>
            {busy === "rule" ? "Saving…" : editRule ? "Save changes" : "Add rule"}
          </Button>
          {editRule ? (
            <Button
              variant="quiet"
              onClick={() => {
                setEditRule(null);
                setRuleForm(EMPTY_RULE);
              }}
            >
              Cancel
            </Button>
          ) : null}
        </form>

        {rules.loading && !rules.data ? (
          <Spinner label="Reading the dial plan" />
        ) : ruleRows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Prefix</th>
                  <th>Trunk</th>
                  <th>Created</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {ruleRows.map((row) => (
                  <tr key={row.prefix} className={editRule === row.prefix ? "is-current" : ""}>
                    <td className="mono strong">{row.prefix}</td>
                    <td className="mono">{row.trunk_id}</td>
                    <td className="mono muted">{row.created_at.slice(0, 10)}</td>
                    <td className="actions-cell">
                      <Button variant="quiet" onClick={() => startRule(row)}>
                        Edit
                      </Button>
                      <Button
                        variant="danger"
                        onClick={() => removeRule(row)}
                        disabled={busy === `rule-${row.prefix}`}
                      >
                        Delete
                      </Button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No dial-plan rules"
            hint="Switching denies unrouted destinations with no_route."
          />
        )}
      </Panel>

      <Panel
        title={editLcr ? "Edit LCR candidate" : "Least-cost routing"}
        meta={lcr.data ? `${lcr.data.count} candidates` : "—"}
      >
        <form className="inline-form inline-form-wrap" onSubmit={saveLcr}>
          <Field label="Prefix" htmlFor="lcr-prefix">
            <input
              id="lcr-prefix"
              className="input mono"
              value={lcrForm.prefix}
              onChange={(e) => setLcrForm({ ...lcrForm, prefix: e.target.value })}
              placeholder="2782"
              disabled={editLcr !== null}
              required
            />
          </Field>
          <Field label="Trunk" htmlFor="lcr-trunk">
            <select
              id="lcr-trunk"
              className="input"
              value={lcrForm.trunk_id}
              onChange={(e) => setLcrForm({ ...lcrForm, trunk_id: e.target.value })}
              disabled={editLcr !== null}
              required
            >
              <option value="">Select trunk…</option>
              {trunkRows.map((trunk) => (
                <option key={trunk.trunk_id} value={trunk.trunk_id}>
                  {trunk.trunk_id}
                  {trunk.enabled ? "" : " (disabled)"}
                </option>
              ))}
            </select>
          </Field>
          <Field
            label="Cost per second"
            htmlFor="lcr-cost"
            hint="Minor units (1/10000) per second, positive integer."
          >
            <input
              id="lcr-cost"
              className="input mono"
              type="number"
              min={1}
              step={1}
              value={lcrForm.cost}
              onChange={(e) => setLcrForm({ ...lcrForm, cost: e.target.value })}
              placeholder="10"
              required
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "lcr"}>
            {busy === "lcr" ? "Saving…" : editLcr ? "Save changes" : "Add candidate"}
          </Button>
          {editLcr ? (
            <Button
              variant="quiet"
              onClick={() => {
                setEditLcr(null);
                setLcrForm(EMPTY_LCR);
              }}
            >
              Cancel
            </Button>
          ) : null}
        </form>
        <p className="form-note">
          <span className="mono">ResolveLcr</span> picks the cheapest enabled
          candidate for the number. Ties break longest prefix, then trunk id.
        </p>

        {lcr.loading && !lcr.data ? (
          <Spinner label="Reading LCR candidates" />
        ) : lcrRows.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Prefix</th>
                  <th>Trunk</th>
                  <th className="num">Cost / s</th>
                  <th>Target</th>
                  <th>Selectable</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {lcrRows.map((row) => {
                  const selectable = row.enabled && row.target_uri !== "";
                  return (
                    <tr
                      key={lcrKey(row)}
                      className={editLcr === lcrKey(row) ? "is-current" : ""}
                    >
                      <td className="mono strong">{row.prefix}</td>
                      <td className="mono">{row.trunk_id}</td>
                      <td className="num">{int(row.cost_per_sec)}</td>
                      <td className="mono muted">{row.target_uri || "—"}</td>
                      <td>
                        {selectable ? (
                          <Tag tone="signal">yes</Tag>
                        ) : (
                          <Tag tone="warn">{row.enabled ? "no target" : "trunk disabled"}</Tag>
                        )}
                      </td>
                      <td className="actions-cell">
                        <Button variant="quiet" onClick={() => startLcr(row)}>
                          Edit
                        </Button>
                        <Button
                          variant="danger"
                          onClick={() => removeLcr(row)}
                          disabled={busy === `lcr-${lcrKey(row)}`}
                        >
                          Delete
                        </Button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No LCR candidates"
            hint="Without a candidate ResolveLcr returns an empty trunk and switching denies no_route."
          />
        )}
      </Panel>

      <p className="page-foot">
        Routes live in the routing service and are global. The console reaches it
        through an admin-only HTTP facade; switching reads the same tables over gRPC.
      </p>
    </div>
  );
}

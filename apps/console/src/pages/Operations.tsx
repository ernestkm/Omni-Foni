import { Fragment, useMemo, useState, type FormEvent } from "react";
import {
  itil,
  ApiError,
  type CIImpact,
  type CIRelationship,
  type ConfigurationItem,
  type Incident,
  type IncidentEvent,
  type Problem,
  type ProblemEvent,
} from "../api";
import { useAsync } from "../useAsync";
import { useSession } from "../session";
import { Banner, Button, Empty, Field, Panel, Segmented, Spinner, Tag } from "../components/ui";

const TABS = ["incidents", "problems", "cmdb"] as const;
type Tab = (typeof TABS)[number];

const SEVERITIES = ["info", "minor", "major", "critical"] as const;
const INCIDENT_STATES = ["new", "acknowledged", "in_progress", "resolved", "closed"] as const;
const PROBLEM_STATES = ["new", "investigating", "known_error", "resolved", "closed"] as const;
const CI_TYPES = ["service", "resource", "network", "application", "hardware", "other"] as const;
const CI_STATUSES = ["active", "maintenance", "retired"] as const;
const RELATIONSHIP_TYPES = ["depends_on", "part_of", "connected_to"] as const;

function severityTone(severity: string) {
  if (severity === "critical") return "alarm" as const;
  if (severity === "major") return "warn" as const;
  return "signal" as const;
}

export function Operations() {
  const { tenantId, tenantName } = useSession();
  const [tab, setTab] = useState<Tab>("incidents");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");

  const incidents = useAsync(() => itil.incidents(tenantId), [tenantId]);
  const problems = useAsync(() => itil.problems(tenantId), [tenantId]);
  const cis = useAsync(() => itil.configurationItems(tenantId), [tenantId]);
  const relationships = useAsync(() => itil.relationships(tenantId), [tenantId]);

  const incidentRows = incidents.data ?? [];
  const problemRows = problems.data ?? [];
  const ciRows = cis.data ?? [];
  const relationshipRows = relationships.data ?? [];

  const [incidentHistory, setIncidentHistory] = useState<Record<string, IncidentEvent[]>>({});
  const [problemHistory, setProblemHistory] = useState<Record<string, ProblemEvent[]>>({});
  const [impactFor, setImpactFor] = useState<string | null>(null);
  const [impactNames, setImpactNames] = useState<CIImpact["impacted"]>([]);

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
    incidents.reload();
    problems.reload();
    cis.reload();
    relationships.reload();
  }

  // ---------------------------------------------------------------- incidents

  const [incidentForm, setIncidentForm] = useState({
    title: "",
    description: "",
    severity: "major" as (typeof SEVERITIES)[number],
    owner: "",
    primary: "",
    affected: [] as string[],
  });
  const [incidentDraft, setIncidentDraft] = useState<Record<string, { state: string; owner: string }>>({});

  async function createIncident(event: FormEvent) {
    event.preventDefault();
    setBusy("incident-create");
    setError("");
    setNotice("");
    const affected = incidentForm.affected.filter((id) => id !== incidentForm.primary);
    try {
      const incident = await itil.createIncident(tenantId, {
        title: incidentForm.title.trim(),
        description: incidentForm.description.trim(),
        severity: incidentForm.severity,
        owner: incidentForm.owner.trim(),
        cis: [
          ...(incidentForm.primary
            ? [{ ci_id: incidentForm.primary, impact: "primary" as const }]
            : []),
          ...affected.map((id) => ({ ci_id: id, impact: "affected" as const })),
        ],
      });
      setNotice(`Incident ${incident.incident_id} opened.`);
      setIncidentForm({ ...incidentForm, title: "", description: "", owner: "", primary: "", affected: [] });
      incidents.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  function incidentState(id: string, row: Incident) {
    return incidentDraft[id]?.state ?? row.state;
  }

  function incidentOwner(id: string, row: Incident) {
    return incidentDraft[id]?.owner ?? row.owner;
  }

  async function saveIncident(row: Incident) {
    setBusy(`incident-${row.incident_id}`);
    setError("");
    setNotice("");
    const draft = incidentDraft[row.incident_id];
    try {
      const updated = await itil.patchIncident(row.incident_id, {
        ...(draft?.state && draft.state !== row.state ? { state: draft.state } : {}),
        ...(draft?.owner !== undefined && draft.owner !== row.owner ? { owner: draft.owner } : {}),
      });
      setNotice(`Incident updated: ${updated.state}.`);
      setIncidentDraft((current) => {
        const next = { ...current };
        delete next[row.incident_id];
        return next;
      });
      incidents.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function loadIncidentHistory(row: Incident) {
    setBusy(`history-${row.incident_id}`);
    setError("");
    try {
      const events = await itil.incidentEvents(row.incident_id);
      setIncidentHistory((current) => ({ ...current, [row.incident_id]: events }));
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  // ----------------------------------------------------------------- problems

  const [problemForm, setProblemForm] = useState({
    title: "",
    description: "",
    severity: "major" as (typeof SEVERITIES)[number],
    owner: "",
    incidents: [] as string[],
  });
  const [problemDraft, setProblemDraft] = useState<
    Record<string, { state: string; owner: string; root_cause: string; workaround: string }>
  >({});

  async function createProblem(event: FormEvent) {
    event.preventDefault();
    setBusy("problem-create");
    setError("");
    setNotice("");
    try {
      const problem = await itil.createProblem(tenantId, {
        title: problemForm.title.trim(),
        description: problemForm.description.trim(),
        severity: problemForm.severity,
        owner: problemForm.owner.trim(),
        incident_ids: problemForm.incidents,
      });
      setNotice(`Problem ${problem.problem_id} opened.`);
      setProblemForm({ ...problemForm, title: "", description: "", owner: "", incidents: [] });
      problems.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  function problemValue<K extends "state" | "owner" | "root_cause" | "workaround">(
    id: string,
    row: Problem,
    key: K,
  ): Problem[K] {
    const draft = problemDraft[id];
    if (draft && draft[key] !== undefined) return draft[key] as Problem[K];
    return row[key];
  }

  async function saveProblem(row: Problem) {
    setBusy(`problem-${row.problem_id}`);
    setError("");
    setNotice("");
    const draft = problemDraft[row.problem_id];
    const body: Record<string, string> = {};
    if (draft?.state && draft.state !== row.state) body.state = draft.state;
    if (draft?.owner !== undefined && draft.owner !== row.owner) body.owner = draft.owner;
    if (draft?.root_cause !== undefined && draft.root_cause !== row.root_cause) body.root_cause = draft.root_cause;
    if (draft?.workaround !== undefined && draft.workaround !== row.workaround) body.workaround = draft.workaround;
    try {
      const updated = await itil.patchProblem(row.problem_id, body);
      setNotice(`Problem updated: ${updated.state}.`);
      setProblemDraft((current) => {
        const next = { ...current };
        delete next[row.problem_id];
        return next;
      });
      problems.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function loadProblemHistory(row: Problem) {
    setBusy(`history-${row.problem_id}`);
    setError("");
    try {
      const events = await itil.problemEvents(row.problem_id);
      setProblemHistory((current) => ({ ...current, [row.problem_id]: events }));
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  // --------------------------------------------------------------------- cmdb

  const [ciForm, setCiForm] = useState({
    name: "",
    description: "",
    ci_type: "service" as (typeof CI_TYPES)[number],
  });
  const [ciDraft, setCiDraft] = useState<Record<string, { status: string }>>({});
  const [relationshipForm, setRelationshipForm] = useState({
    from: "",
    to: "",
    type: "depends_on" as (typeof RELATIONSHIP_TYPES)[number],
  });

  const ciNames = useMemo(() => {
    const map: Record<string, string> = {};
    for (const ci of ciRows) map[ci.ci_id] = ci.name;
    return map;
  }, [ciRows]);

  async function createCI(event: FormEvent) {
    event.preventDefault();
    setBusy("ci-create");
    setError("");
    setNotice("");
    try {
      const ci = await itil.createConfigurationItem(tenantId, {
        name: ciForm.name.trim(),
        description: ciForm.description.trim(),
        ci_type: ciForm.ci_type,
      });
      setNotice(`Configuration item ${ci.name} created.`);
      setCiForm({ ...ciForm, name: "", description: "" });
      cis.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function saveCI(row: ConfigurationItem) {
    setBusy(`ci-${row.ci_id}`);
    setError("");
    setNotice("");
    const status = ciDraft[row.ci_id]?.status ?? row.status;
    try {
      const updated = await itil.patchConfigurationItem(row.ci_id, {
        ...(status !== row.status ? { status } : {}),
      });
      setNotice(`Configuration item ${updated.name}: ${updated.status}.`);
      setCiDraft((current) => {
        const next = { ...current };
        delete next[row.ci_id];
        return next;
      });
      cis.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function showImpact(row: ConfigurationItem) {
    setBusy(`impact-${row.ci_id}`);
    setError("");
    setImpactFor(null);
    try {
      const impact = await itil.ciImpact(row.ci_id);
      setImpactFor(row.ci_id);
      setImpactNames(impact.impacted);
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function createRelationship(event: FormEvent) {
    event.preventDefault();
    setBusy("relationship-create");
    setError("");
    setNotice("");
    try {
      await itil.createRelationship(relationshipForm.from, relationshipForm.to, relationshipForm.type);
      setNotice("Relationship created.");
      setRelationshipForm({ ...relationshipForm, from: "", to: "" });
      relationships.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function removeRelationship(row: CIRelationship) {
    if (
      !window.confirm(
        `Delete ${row.relationship_type} between ${ciNames[row.from_ci_id] ?? row.from_ci_id} and ` +
          `${ciNames[row.to_ci_id] ?? row.to_ci_id}?`,
      )
    ) {
      return;
    }
    setBusy(`relationship-${row.relationship_id}`);
    setError("");
    setNotice("");
    try {
      await itil.deleteRelationship(row.relationship_id);
      setNotice("Relationship deleted.");
      relationships.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  // --------------------------------------------------------------------- view

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Operations</h1>
          <p className="page-sub">
            Incidents, problems and the configuration management database · {tenantName || "tenant"}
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

      <Segmented
        options={[
          { value: "incidents", label: "Incidents" },
          { value: "problems", label: "Problems" },
          { value: "cmdb", label: "CMDB" },
        ]}
        value={tab}
        onChange={(value) => setTab(value as Tab)}
      />

      {tab === "incidents" ? (
        <>
          <Panel title="Open incident" meta="idempotent create, affected configuration items optional">
            <form className="inline-form inline-form-wrap" onSubmit={createIncident}>
              <Field label="Title" htmlFor="incident-title">
                <input
                  id="incident-title"
                  className="input"
                  value={incidentForm.title}
                  onChange={(e) => setIncidentForm({ ...incidentForm, title: e.target.value })}
                  placeholder="SIP trunk down"
                  required
                />
              </Field>
              <Field label="Severity" htmlFor="incident-severity">
                <select
                  id="incident-severity"
                  className="input"
                  value={incidentForm.severity}
                  onChange={(e) =>
                    setIncidentForm({
                      ...incidentForm,
                      severity: e.target.value as (typeof SEVERITIES)[number],
                    })
                  }
                >
                  {SEVERITIES.map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Owner" htmlFor="incident-owner">
                <input
                  id="incident-owner"
                  className="input"
                  value={incidentForm.owner}
                  onChange={(e) => setIncidentForm({ ...incidentForm, owner: e.target.value })}
                  placeholder="noc"
                />
              </Field>
              <Field label="Primary CI" htmlFor="incident-primary">
                <select
                  id="incident-primary"
                  className="input"
                  value={incidentForm.primary}
                  onChange={(e) => setIncidentForm({ ...incidentForm, primary: e.target.value })}
                >
                  <option value="">none</option>
                  {ciRows.map((ci) => (
                    <option key={ci.ci_id} value={ci.ci_id}>
                      {ci.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Affected CIs" htmlFor="incident-affected" hint="Ctrl/Cmd-click to select more than one.">
                <select
                  id="incident-affected"
                  className="input"
                  multiple
                  value={incidentForm.affected}
                  onChange={(e) =>
                    setIncidentForm({
                      ...incidentForm,
                      affected: Array.from(e.target.selectedOptions, (o) => o.value),
                    })
                  }
                >
                  {ciRows.map((ci) => (
                    <option key={ci.ci_id} value={ci.ci_id}>
                      {ci.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Description" htmlFor="incident-description">
                <input
                  id="incident-description"
                  className="input"
                  value={incidentForm.description}
                  onChange={(e) =>
                    setIncidentForm({ ...incidentForm, description: e.target.value })
                  }
                />
              </Field>
              <Button variant="primary" type="submit" disabled={busy === "incident-create"}>
                {busy === "incident-create" ? "Opening…" : "Open incident"}
              </Button>
            </form>
          </Panel>

          <Panel title="Incidents" meta={incidents.data ? `${incidentRows.length} shown` : "—"}>
            {incidents.loading && !incidents.data ? (
              <Spinner label="Reading incidents" />
            ) : incidents.error ? (
              <Banner tone="error">{incidents.error}</Banner>
            ) : incidentRows.length === 0 ? (
              <Empty title="No incidents" hint="Open one above, or let monitoring raise one." />
            ) : (
              <div className="table-wrap">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>Title</th>
                      <th>Severity</th>
                      <th>State</th>
                      <th>Owner</th>
                      <th>CIs</th>
                      <th className="actions-col">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {incidentRows.map((row) => (
                      <Fragment key={row.incident_id}>
                        <tr key={row.incident_id}>
                          <td className="strong">{row.title}</td>
                          <td>
                            <Tag tone={severityTone(row.severity)}>{row.severity}</Tag>
                          </td>
                          <td>
                            <select
                              className="input"
                              aria-label={`State for ${row.title}`}
                              value={incidentState(row.incident_id, row)}
                              onChange={(e) =>
                                setIncidentDraft((current) => ({
                                  ...current,
                                  [row.incident_id]: {
                                    state: e.target.value,
                                    owner: incidentOwner(row.incident_id, row),
                                  },
                                }))
                              }
                            >
                              {INCIDENT_STATES.map((value) => (
                                <option key={value} value={value}>
                                  {value}
                                </option>
                              ))}
                            </select>
                          </td>
                          <td>
                            <input
                              className="input"
                              aria-label={`Owner for ${row.title}`}
                              value={incidentOwner(row.incident_id, row)}
                              onChange={(e) =>
                                setIncidentDraft((current) => ({
                                  ...current,
                                  [row.incident_id]: {
                                    state: incidentState(row.incident_id, row),
                                    owner: e.target.value,
                                  },
                                }))
                              }
                            />
                          </td>
                          <td className="muted">
                            {row.cis.length === 0
                              ? "—"
                              : row.cis.map((ci) => `${ci.name} (${ci.impact})`).join(", ")}
                          </td>
                          <td className="actions-cell">
                            <Button
                              variant="quiet"
                              onClick={() => saveIncident(row)}
                              disabled={busy === `incident-${row.incident_id}`}
                            >
                              Save
                            </Button>
                            <Button
                              variant="quiet"
                              onClick={() => loadIncidentHistory(row)}
                              disabled={busy === `history-${row.incident_id}`}
                            >
                              History
                            </Button>
                          </td>
                        </tr>
                        {incidentHistory[row.incident_id] ? (
                          <tr key={`${row.incident_id}-history`}>
                            <td colSpan={6} className="muted">
                              {incidentHistory[row.incident_id]
                                .map((event) => `${event.from_state ?? "—"} → ${event.to_state}`)
                                .join(" · ")}
                            </td>
                          </tr>
                        ) : null}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>
        </>
      ) : null}

      {tab === "problems" ? (
        <>
          <Panel title="Open problem" meta="link the incidents it explains">
            <form className="inline-form inline-form-wrap" onSubmit={createProblem}>
              <Field label="Title" htmlFor="problem-title">
                <input
                  id="problem-title"
                  className="input"
                  value={problemForm.title}
                  onChange={(e) => setProblemForm({ ...problemForm, title: e.target.value })}
                  placeholder="Carrier outage"
                  required
                />
              </Field>
              <Field label="Severity" htmlFor="problem-severity">
                <select
                  id="problem-severity"
                  className="input"
                  value={problemForm.severity}
                  onChange={(e) =>
                    setProblemForm({
                      ...problemForm,
                      severity: e.target.value as (typeof SEVERITIES)[number],
                    })
                  }
                >
                  {SEVERITIES.map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Owner" htmlFor="problem-owner">
                <input
                  id="problem-owner"
                  className="input"
                  value={problemForm.owner}
                  onChange={(e) => setProblemForm({ ...problemForm, owner: e.target.value })}
                  placeholder="problem-mgr"
                />
              </Field>
              <Field label="Incidents" htmlFor="problem-incidents" hint="Ctrl/Cmd-click to select more than one.">
                <select
                  id="problem-incidents"
                  className="input"
                  multiple
                  value={problemForm.incidents}
                  onChange={(e) =>
                    setProblemForm({
                      ...problemForm,
                      incidents: Array.from(e.target.selectedOptions, (o) => o.value),
                    })
                  }
                >
                  {incidentRows.map((incident) => (
                    <option key={incident.incident_id} value={incident.incident_id}>
                      {incident.title} · {incident.state}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Description" htmlFor="problem-description">
                <input
                  id="problem-description"
                  className="input"
                  value={problemForm.description}
                  onChange={(e) => setProblemForm({ ...problemForm, description: e.target.value })}
                />
              </Field>
              <Button variant="primary" type="submit" disabled={busy === "problem-create"}>
                {busy === "problem-create" ? "Opening…" : "Open problem"}
              </Button>
            </form>
          </Panel>

          <Panel title="Problems" meta={problems.data ? `${problemRows.length} shown` : "—"}>
            {problems.loading && !problems.data ? (
              <Spinner label="Reading problems" />
            ) : problems.error ? (
              <Banner tone="error">{problems.error}</Banner>
            ) : problemRows.length === 0 ? (
              <Empty title="No problems" hint="Open one above once incidents share a root cause." />
            ) : (
              <div className="table-wrap">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>Title</th>
                      <th>State</th>
                      <th>Owner</th>
                      <th>Root cause</th>
                      <th>Workaround</th>
                      <th>Incidents</th>
                      <th className="actions-col">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {problemRows.map((row) => (
                      <Fragment key={row.problem_id}>
                        <tr key={row.problem_id}>
                          <td className="strong">{row.title}</td>
                          <td>
                            <select
                              className="input"
                              aria-label={`State for ${row.title}`}
                              value={problemValue(row.problem_id, row, "state")}
                              onChange={(e) =>
                                setProblemDraft((current) => ({
                                  ...current,
                                  [row.problem_id]: {
                                    state: e.target.value,
                                    owner: problemValue(row.problem_id, row, "owner"),
                                    root_cause: problemValue(row.problem_id, row, "root_cause"),
                                    workaround: problemValue(row.problem_id, row, "workaround"),
                                  },
                                }))
                              }
                            >
                              {PROBLEM_STATES.map((value) => (
                                <option key={value} value={value}>
                                  {value}
                                </option>
                              ))}
                            </select>
                          </td>
                          <td>
                            <input
                              className="input"
                              aria-label={`Owner for ${row.title}`}
                              value={problemValue(row.problem_id, row, "owner")}
                              onChange={(e) =>
                                setProblemDraft((current) => ({
                                  ...current,
                                  [row.problem_id]: {
                                    state: problemValue(row.problem_id, row, "state"),
                                    owner: e.target.value,
                                    root_cause: problemValue(row.problem_id, row, "root_cause"),
                                    workaround: problemValue(row.problem_id, row, "workaround"),
                                  },
                                }))
                              }
                            />
                          </td>
                          <td>
                            <input
                              className="input"
                              aria-label={`Root cause for ${row.title}`}
                              value={problemValue(row.problem_id, row, "root_cause")}
                              onChange={(e) =>
                                setProblemDraft((current) => ({
                                  ...current,
                                  [row.problem_id]: {
                                    state: problemValue(row.problem_id, row, "state"),
                                    owner: problemValue(row.problem_id, row, "owner"),
                                    root_cause: e.target.value,
                                    workaround: problemValue(row.problem_id, row, "workaround"),
                                  },
                                }))
                              }
                            />
                          </td>
                          <td>
                            <input
                              className="input"
                              aria-label={`Workaround for ${row.title}`}
                              value={problemValue(row.problem_id, row, "workaround")}
                              onChange={(e) =>
                                setProblemDraft((current) => ({
                                  ...current,
                                  [row.problem_id]: {
                                    state: problemValue(row.problem_id, row, "state"),
                                    owner: problemValue(row.problem_id, row, "owner"),
                                    root_cause: problemValue(row.problem_id, row, "root_cause"),
                                    workaround: e.target.value,
                                  },
                                }))
                              }
                            />
                          </td>
                          <td className="muted">
                            {row.incidents.length === 0
                              ? "—"
                              : row.incidents.map((incident) => incident.title).join(", ")}
                          </td>
                          <td className="actions-cell">
                            <Button
                              variant="quiet"
                              onClick={() => saveProblem(row)}
                              disabled={busy === `problem-${row.problem_id}`}
                            >
                              Save
                            </Button>
                            <Button
                              variant="quiet"
                              onClick={() => loadProblemHistory(row)}
                              disabled={busy === `history-${row.problem_id}`}
                            >
                              History
                            </Button>
                          </td>
                        </tr>
                        {problemHistory[row.problem_id] ? (
                          <tr key={`${row.problem_id}-history`}>
                            <td colSpan={7} className="muted">
                              {problemHistory[row.problem_id]
                                .map((event) => `${event.from_state ?? "—"} → ${event.to_state}`)
                                .join(" · ")}
                            </td>
                          </tr>
                        ) : null}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>
        </>
      ) : null}

      {tab === "cmdb" ? (
        <>
          <Panel title="New configuration item" meta="configuration, change-audited">
            <form className="inline-form inline-form-wrap" onSubmit={createCI}>
              <Field label="Name" htmlFor="ci-name">
                <input
                  id="ci-name"
                  className="input"
                  value={ciForm.name}
                  onChange={(e) => setCiForm({ ...ciForm, name: e.target.value })}
                  placeholder="Voice platform"
                  required
                />
              </Field>
              <Field label="Type" htmlFor="ci-type">
                <select
                  id="ci-type"
                  className="input"
                  value={ciForm.ci_type}
                  onChange={(e) =>
                    setCiForm({ ...ciForm, ci_type: e.target.value as (typeof CI_TYPES)[number] })
                  }
                >
                  {CI_TYPES.map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Description" htmlFor="ci-description">
                <input
                  id="ci-description"
                  className="input"
                  value={ciForm.description}
                  onChange={(e) => setCiForm({ ...ciForm, description: e.target.value })}
                />
              </Field>
              <Button variant="primary" type="submit" disabled={busy === "ci-create"}>
                {busy === "ci-create" ? "Creating…" : "Create CI"}
              </Button>
            </form>
          </Panel>

          <Panel title="Configuration items" meta={cis.data ? `${ciRows.length} shown` : "—"}>
            {cis.loading && !cis.data ? (
              <Spinner label="Reading configuration items" />
            ) : cis.error ? (
              <Banner tone="error">{cis.error}</Banner>
            ) : ciRows.length === 0 ? (
              <Empty title="No configuration items" hint="Create one above to model the estate." />
            ) : (
              <div className="table-wrap">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>Name</th>
                      <th>Type</th>
                      <th>Status</th>
                      <th>Created</th>
                      <th className="actions-col">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {ciRows.map((row) => (
                      <Fragment key={row.ci_id}>
                        <tr key={row.ci_id}>
                          <td className="strong">{row.name}</td>
                          <td className="mono">{row.ci_type}</td>
                          <td>
                            <select
                              className="input"
                              aria-label={`Status for ${row.name}`}
                              value={ciDraft[row.ci_id]?.status ?? row.status}
                              onChange={(e) =>
                                setCiDraft((current) => ({
                                  ...current,
                                  [row.ci_id]: { status: e.target.value },
                                }))
                              }
                              disabled={row.status === "retired"}
                            >
                              {CI_STATUSES.map((value) => (
                                <option key={value} value={value}>
                                  {value}
                                </option>
                              ))}
                            </select>
                          </td>
                          <td className="muted">{new Date(row.created_at).toLocaleString()}</td>
                          <td className="actions-cell">
                            <Button
                              variant="quiet"
                              onClick={() => saveCI(row)}
                              disabled={busy === `ci-${row.ci_id}` || row.status === "retired"}
                            >
                              Save
                            </Button>
                            <Button
                              variant="quiet"
                              onClick={() => showImpact(row)}
                              disabled={busy === `impact-${row.ci_id}`}
                            >
                              Impact
                            </Button>
                          </td>
                        </tr>
                        {impactFor === row.ci_id ? (
                          <tr key={`${row.ci_id}-impact`}>
                            <td colSpan={5} className="muted">
                              {impactNames.length === 0
                                ? "Nothing depends on this item."
                                : impactNames
                                    .map((ci) => `${ci.name} (depth ${ci.depth})`)
                                    .join(" · ")}
                            </td>
                          </tr>
                        ) : null}
                      </Fragment>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>

          <Panel title="Relationship" meta="depends_on / part_of drive impact">
            <form className="inline-form inline-form-wrap" onSubmit={createRelationship}>
              <Field label="From" htmlFor="relationship-from">
                <select
                  id="relationship-from"
                  className="input"
                  value={relationshipForm.from}
                  onChange={(e) => setRelationshipForm({ ...relationshipForm, from: e.target.value })}
                  required
                >
                  <option value="">select a CI</option>
                  {ciRows.map((ci) => (
                    <option key={ci.ci_id} value={ci.ci_id}>
                      {ci.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="Type" htmlFor="relationship-type">
                <select
                  id="relationship-type"
                  className="input"
                  value={relationshipForm.type}
                  onChange={(e) =>
                    setRelationshipForm({
                      ...relationshipForm,
                      type: e.target.value as (typeof RELATIONSHIP_TYPES)[number],
                    })
                  }
                >
                  {RELATIONSHIP_TYPES.map((value) => (
                    <option key={value} value={value}>
                      {value}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label="To" htmlFor="relationship-to">
                <select
                  id="relationship-to"
                  className="input"
                  value={relationshipForm.to}
                  onChange={(e) => setRelationshipForm({ ...relationshipForm, to: e.target.value })}
                  required
                >
                  <option value="">select a CI</option>
                  {ciRows.map((ci) => (
                    <option key={ci.ci_id} value={ci.ci_id}>
                      {ci.name}
                    </option>
                  ))}
                </select>
              </Field>
              <Button variant="primary" type="submit" disabled={busy === "relationship-create"}>
                {busy === "relationship-create" ? "Creating…" : "Create relationship"}
              </Button>
            </form>
          </Panel>

          <Panel
            title="Relationships"
            meta={relationships.data ? `${relationshipRows.length} shown` : "—"}
          >
            {relationships.loading && !relationships.data ? (
              <Spinner label="Reading relationships" />
            ) : relationships.error ? (
              <Banner tone="error">{relationships.error}</Banner>
            ) : relationshipRows.length === 0 ? (
              <Empty title="No relationships" hint="Model dependencies so impact analysis can walk them." />
            ) : (
              <div className="table-wrap">
                <table className="grid-table">
                  <thead>
                    <tr>
                      <th>From</th>
                      <th>Type</th>
                      <th>To</th>
                      <th className="actions-col">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {relationshipRows.map((row) => (
                      <tr key={row.relationship_id}>
                        <td className="strong">{ciNames[row.from_ci_id] ?? row.from_ci_id}</td>
                        <td className="mono">{row.relationship_type}</td>
                        <td>{ciNames[row.to_ci_id] ?? row.to_ci_id}</td>
                        <td className="actions-cell">
                          <Button
                            variant="danger"
                            onClick={() => removeRelationship(row)}
                            disabled={busy === `relationship-${row.relationship_id}`}
                          >
                            Delete
                          </Button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Panel>
        </>
      ) : null}
    </div>
  );
}

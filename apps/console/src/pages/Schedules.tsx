import { useState } from "react";
import {
  download,
  reports,
  reportsUrl,
  type Artifact,
  type Schedule,
  type ScheduleBody,
} from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { int, stamp } from "../format";
import {
  Banner,
  Button,
  Empty,
  Field,
  Panel,
  Spinner,
  Tag,
} from "../components/ui";

const REPORT_KINDS: ReadonlyArray<{
  value: ScheduleBody["report_kind"];
  label: string;
}> = [
  { value: "cdrs", label: "CDR detail" },
  { value: "summary", label: "Rating summary" },
  { value: "payments", label: "Payments" },
  { value: "charges", label: "OCS charges" },
  { value: "low_balance", label: "Low balance" },
  { value: "qos", label: "Call quality" },
];

// QoS schedules require a group; prefix is shared with summary but the other
// four are QoS-only (matching the server's scheduler validation).
const QOS_GROUPS: ReadonlyArray<{
  value: NonNullable<ScheduleBody["group_by"]>;
  label: string;
}> = [
  { value: "day", label: "By day" },
  { value: "destination", label: "By destination" },
  { value: "account", label: "By account" },
  { value: "trunk", label: "By trunk" },
  { value: "prefix", label: "By dial prefix" },
];

const WINDOWS: ReadonlyArray<{
  value: ScheduleBody["window_kind"];
  label: string;
}> = [
  { value: "last_day", label: "Last day" },
  { value: "last_week", label: "Last week" },
  { value: "last_month", label: "Last month" },
  { value: "previous_month", label: "Previous month" },
];

const WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function cadence(s: Schedule): string {
  const time = `${String(s.at_hour).padStart(2, "0")}:${String(s.at_minute).padStart(2, "0")} UTC`;
  if (s.frequency === "weekly") return `Weekly · ${WEEKDAYS[s.weekday ?? 0]} ${time}`;
  if (s.frequency === "monthly") return `Monthly · day ${s.day_of_month ?? 1} ${time}`;
  return `Daily · ${time}`;
}

function bodyOf(s: Schedule, enabled: boolean): ScheduleBody {
  return {
    report_kind: s.report_kind,
    window_kind: s.window_kind,
    group_by: s.group_by || "none",
    prefix_len: s.prefix_len || 3,
    frequency: s.frequency,
    at_hour: s.at_hour,
    at_minute: s.at_minute,
    weekday: s.weekday,
    day_of_month: s.day_of_month,
    enabled,
    account_ids: s.account_ids ?? [],
  };
}

function emptyForm(): ScheduleBody {
  return {
    report_kind: "cdrs",
    window_kind: "last_day",
    frequency: "daily",
    at_hour: 6,
    at_minute: 0,
    weekday: 1,
    day_of_month: 1,
    group_by: "none",
    prefix_len: 3,
    enabled: true,
    account_ids: [],
  };
}

export function Schedules() {
  const { tenantId, tenantName } = useSession();
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState<ScheduleBody>(emptyForm);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [openId, setOpenId] = useState("");

  const list = useAsync(() => reports.schedules({ tenantId }), [tenantId]);

  const update = (patch: Partial<ScheduleBody>) => setForm((f) => ({ ...f, ...patch }));

  // Keep group_by valid for the selected kind: QoS needs one of its five
  // groups, summary only understands none/prefix, and the others take none.
  function changeKind(kind: ScheduleBody["report_kind"]) {
    setForm((f) => {
      const group = f.group_by ?? "none";
      let next: NonNullable<ScheduleBody["group_by"]>;
      if (kind === "qos") {
        next = group === "none" ? "day" : group;
      } else if (kind === "summary") {
        next = group === "prefix" ? "prefix" : "none";
      } else {
        next = "none";
      }
      return { ...f, report_kind: kind, group_by: next };
    });
  }

  async function create() {
    setBusy(true);
    setError("");
    try {
      await reports.createSchedule(tenantId, form);
      setCreating(false);
      setForm(emptyForm());
      list.reload();
      setNotice("Schedule created.");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function toggle(schedule: Schedule) {
    setError("");
    try {
      await reports.replaceSchedule(tenantId, schedule.schedule_id, bodyOf(schedule, !schedule.enabled));
      list.reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function remove(schedule: Schedule) {
    if (!window.confirm(`Delete the ${schedule.report_kind} schedule? Artifacts remain readable until pruned.`)) {
      return;
    }
    setError("");
    try {
      await reports.deleteSchedule(tenantId, schedule.schedule_id);
      if (openId === schedule.schedule_id) setOpenId("");
      list.reload();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  async function run(schedule: Schedule) {
    setError("");
    setBusy(true);
    try {
      const result = await reports.runSchedule(tenantId, schedule.schedule_id);
      setNotice(`Render queued · artifact ${result.artifact_id.slice(0, 8)}`);
      setOpenId(schedule.schedule_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="page">
      <header className="page-head">
        <div>
          <h1 className="page-title">Scheduled reports</h1>
          <p className="page-sub">
            {tenantName} · recurring CSV renders delivered to the schedule owner
          </p>
        </div>
        <Button variant="primary" onClick={() => setCreating((v) => !v)}>
          {creating ? "Close form" : "New schedule"}
        </Button>
      </header>

      {error ? <Banner tone="error" onDismiss={() => setError("")}>{error}</Banner> : null}
      {notice ? <Banner tone="ok" onDismiss={() => setNotice("")}>{notice}</Banner> : null}
      {list.error ? <Banner tone="error">{list.error}</Banner> : null}

      {creating ? (
        <Panel title="New schedule" meta="captured against this tenant's accounts">
          <div className="form-grid">
            <Field label="Report" htmlFor="report-kind">
              <select
                id="report-kind"
                className="input"
                value={form.report_kind}
                onChange={(e) =>
                  changeKind(e.target.value as ScheduleBody["report_kind"])
                }
              >
                {REPORT_KINDS.map((kind) => (
                  <option key={kind.value} value={kind.value}>
                    {kind.label}
                  </option>
                ))}
              </select>
            </Field>

            <Field label="Window" htmlFor="window-kind">
              <select
                id="window-kind"
                className="input"
                value={form.window_kind}
                onChange={(e) =>
                  update({
                    window_kind: e.target.value as ScheduleBody["window_kind"],
                  })
                }
              >
                {WINDOWS.map((window) => (
                  <option key={window.value} value={window.value}>
                    {window.label}
                  </option>
                ))}
              </select>
            </Field>

            <Field label="Frequency" htmlFor="frequency">
              <select
                id="frequency"
                className="input"
                value={form.frequency}
                onChange={(e) =>
                  update({
                    frequency: e.target.value as ScheduleBody["frequency"],
                  })
                }
              >
                <option value="daily">Daily</option>
                <option value="weekly">Weekly</option>
                <option value="monthly">Monthly</option>
              </select>
            </Field>

            <div className="form-pair">
              <Field label="Hour (UTC)" htmlFor="at-hour">
                <input
                  id="at-hour"
                  className="input"
                  type="number"
                  min={0}
                  max={23}
                  value={form.at_hour}
                  onChange={(e) => update({ at_hour: Number(e.target.value) || 0 })}
                />
              </Field>
              <Field label="Minute" htmlFor="at-minute">
                <input
                  id="at-minute"
                  className="input"
                  type="number"
                  min={0}
                  max={59}
                  value={form.at_minute}
                  onChange={(e) => update({ at_minute: Number(e.target.value) || 0 })}
                />
              </Field>
            </div>

            {form.frequency === "weekly" ? (
              <Field label="Weekday" htmlFor="weekday">
                <select
                  id="weekday"
                  className="input"
                  value={form.weekday ?? 1}
                  onChange={(e) => update({ weekday: Number(e.target.value) })}
                >
                  {WEEKDAYS.map((label, index) => (
                    <option key={label} value={index}>
                      {label}
                    </option>
                  ))}
                </select>
              </Field>
            ) : null}

            {form.frequency === "monthly" ? (
              <Field label="Day of month" htmlFor="day-of-month" hint="1–31">
                <input
                  id="day-of-month"
                  className="input"
                  type="number"
                  min={1}
                  max={31}
                  value={form.day_of_month ?? 1}
                  onChange={(e) => update({ day_of_month: Number(e.target.value) || 1 })}
                />
              </Field>
            ) : null}

            {form.report_kind === "summary" ? (
              <>
                <Field label="Summary grouping" htmlFor="sched-group">
                  <select
                    id="sched-group"
                    className="input"
                    value={form.group_by ?? "none"}
                    onChange={(e) =>
                      update({
                        group_by: e.target.value as NonNullable<
                          ScheduleBody["group_by"]
                        >,
                      })
                    }
                  >
                    <option value="none">Totals only</option>
                    <option value="prefix">By dial prefix</option>
                  </select>
                </Field>
                {form.group_by === "prefix" ? (
                  <Field label="Prefix length" htmlFor="sched-prefix">
                    <input
                      id="sched-prefix"
                      className="input"
                      type="number"
                      min={1}
                      max={15}
                      value={form.prefix_len ?? 3}
                      onChange={(e) => update({ prefix_len: Number(e.target.value) || 3 })}
                    />
                  </Field>
                ) : null}
              </>
            ) : null}

            {form.report_kind === "qos" ? (
              <>
                <Field label="Quality grouping" htmlFor="sched-qos-group">
                  <select
                    id="sched-qos-group"
                    className="input"
                    value={form.group_by ?? "none"}
                    onChange={(e) =>
                      update({
                        group_by: e.target.value as NonNullable<
                          ScheduleBody["group_by"]
                        >,
                      })
                    }
                  >
                    <option value="none" disabled>
                      Select a grouping
                    </option>
                    {QOS_GROUPS.map((group) => (
                      <option key={group.value} value={group.value}>
                        {group.label}
                      </option>
                    ))}
                  </select>
                </Field>
                {form.group_by === "prefix" ? (
                  <Field label="Prefix length" htmlFor="sched-qos-prefix">
                    <input
                      id="sched-qos-prefix"
                      className="input"
                      type="number"
                      min={1}
                      max={15}
                      value={form.prefix_len ?? 3}
                      onChange={(e) => update({ prefix_len: Number(e.target.value) || 3 })}
                    />
                  </Field>
                ) : null}
              </>
            ) : null}
          </div>

          <p className="form-note">
            Account scope defaults to every account in this tenant at creation
            time. Weekly uses the weekday; monthly uses the day of month. Missed
            slots are skipped, never backfilled.
          </p>

          <div className="form-actions">
            <Button variant="primary" onClick={create} disabled={busy}>
              {busy ? "Creating…" : "Create schedule"}
            </Button>
            <Button
              onClick={() => {
                setCreating(false);
                setForm(emptyForm());
              }}
            >
              Cancel
            </Button>
          </div>
        </Panel>
      ) : null}

      <Panel
        title="Schedules"
        meta={list.data ? `${int(list.data.schedules.length)} configured` : "—"}
        actions={
          <Button variant="quiet" onClick={list.reload}>
            Reload
          </Button>
        }
      >
        {list.loading && !list.data ? (
          <Spinner label="Reading the scheduler" />
        ) : list.data && list.data.schedules.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Report</th>
                  <th>Window</th>
                  <th>Cadence</th>
                  <th>Owner</th>
                  <th>State</th>
                  <th className="actions-col">Actions</th>
                </tr>
              </thead>
              <tbody>
                {list.data.schedules.map((schedule) => (
                  <tr key={schedule.schedule_id} className={schedule.enabled ? "" : "is-muted"}>
                    <td>
                      <span className="strong">{schedule.report_kind}</span>
                      {schedule.report_kind === "summary" && schedule.group_by === "prefix" ? (
                        <span className="muted"> · prefix {schedule.prefix_len}</span>
                      ) : null}
                      {schedule.report_kind === "qos" ? (
                        <span className="muted">
                          {" "}
                          · {schedule.group_by}
                          {schedule.group_by === "prefix" ? ` ${schedule.prefix_len}` : ""}
                        </span>
                      ) : null}
                    </td>
                    <td className="mono muted">{schedule.window_kind}</td>
                    <td>{cadence(schedule)}</td>
                    <td className="muted">{schedule.recipient_email || "—"}</td>
                    <td>
                      <Tag tone={schedule.enabled ? "signal" : "neutral"}>
                        {schedule.enabled ? "enabled" : "paused"}
                      </Tag>
                    </td>
                    <td className="actions-cell">
                      <Button variant="quiet" onClick={() => run(schedule)} disabled={busy}>
                        Run now
                      </Button>
                      <Button
                        variant="quiet"
                        onClick={() => setOpenId(openId === schedule.schedule_id ? "" : schedule.schedule_id)}
                      >
                        Artifacts
                      </Button>
                      <Button variant="quiet" onClick={() => toggle(schedule)}>
                        {schedule.enabled ? "Pause" : "Resume"}
                      </Button>
                      <Button variant="quiet" className="danger-text" onClick={() => remove(schedule)}>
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
            title="No schedules yet"
            hint="Create a recurring CSV render for CDRs, summaries, payments, balances or call quality."
          />
        )}
      </Panel>

      {openId ? <ArtifactList tenantId={tenantId} scheduleId={openId} onClose={() => setOpenId("")} /> : null}

      <p className="page-foot">
        Artifacts cap at 10,000 data rows and are pruned after the retention
        window. The owner also receives an emailed link at render time.
      </p>
    </div>
  );
}

function ArtifactList({
  tenantId,
  scheduleId,
  onClose,
}: {
  tenantId: string;
  scheduleId: string;
  onClose: () => void;
}) {
  const [nonce, setNonce] = useState(0);
  const [error, setError] = useState("");
  const artifacts = useAsync(
    () => reports.artifacts(tenantId, scheduleId),
    [tenantId, scheduleId, nonce],
  );

  async function save(artifact: Artifact) {
    setError("");
    try {
      await download(
        reportsUrl(`/scheduled-reports/${scheduleId}/artifacts/${artifact.artifact_id}/download`, {
          tenant_id: tenantId,
        }),
        `reports-scheduled-${artifact.slot_key}.csv`,
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  return (
    <Panel
      title="Artifacts"
      meta={scheduleId.slice(0, 8)}
      actions={
        <div className="panel-actions">
          <Button variant="quiet" onClick={() => setNonce((n) => n + 1)}>
            Refresh
          </Button>
          <Button variant="quiet" onClick={onClose}>
            Close
          </Button>
        </div>
      }
    >
      {error ? <Banner tone="error">{error}</Banner> : null}
      {artifacts.loading && !artifacts.data ? (
        <Spinner label="Listing artifacts" />
      ) : artifacts.data && artifacts.data.artifacts.length > 0 ? (
        <div className="table-wrap">
          <table className="grid-table">
            <thead>
              <tr>
                <th>Slot</th>
                <th>Period</th>
                <th className="num">Rows</th>
                <th>Rendered</th>
                <th className="actions-col">Download</th>
              </tr>
            </thead>
            <tbody>
              {artifacts.data.artifacts.map((artifact) => (
                <tr key={artifact.artifact_id}>
                  <td className="mono">{artifact.slot_key}</td>
                  <td className="mono muted">
                    {artifact.period_from.slice(0, 10)} → {artifact.period_to.slice(0, 10)}
                  </td>
                  <td className="num">{int(artifact.row_count)}</td>
                  <td className="mono muted">{stamp(Date.parse(artifact.created_at))}</td>
                  <td className="actions-cell">
                    <Button variant="quiet" onClick={() => save(artifact)}>
                      CSV
                    </Button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <Empty title="No artifacts yet" hint="Use Run now to render the first one." />
      )}
    </Panel>
  );
}

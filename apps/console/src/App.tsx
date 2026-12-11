import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { useSession } from "./session";
import { Icon, type IconName } from "./components/ui";
import { Login } from "./pages/Login";
import { Overview } from "./pages/Overview";
import { Cdrs } from "./pages/Cdrs";
import { Summary } from "./pages/Summary";
import { CallQuality } from "./pages/CallQuality";
import { Payments } from "./pages/Payments";
import { Charges } from "./pages/Charges";
import { LowBalance } from "./pages/LowBalance";
import { LiveCalls } from "./pages/LiveCalls";
import { Schedules } from "./pages/Schedules";
import { Directory } from "./pages/Directory";
import { Rates } from "./pages/Rates";
import { Routes } from "./pages/Routes";
import { SbcPolicy } from "./pages/SbcPolicy";
import { Operations } from "./pages/Operations";
import { Inventory } from "./pages/Inventory";
import { Mobile } from "./pages/Mobile";
import { Fttx } from "./pages/Fttx";
import { LegalHolds } from "./pages/LegalHolds";
import { ResetPassword } from "./pages/ResetPassword";

interface Route {
  id: string;
  label: string;
  icon: IconName;
  needsReport: boolean;
  adminOnly?: boolean;
  render: (navigate: (id: string) => void) => ReactNode;
}

const ROUTES: Route[] = [
  { id: "overview", label: "Overview", icon: "pulse", needsReport: false, render: (nav) => <Overview onNavigate={nav} /> },
  { id: "live", label: "Live calls", icon: "phone", needsReport: true, render: () => <LiveCalls /> },
  { id: "cdrs", label: "CDRs", icon: "rows", needsReport: true, render: () => <Cdrs /> },
  { id: "summary", label: "Rating summary", icon: "chart", needsReport: true, render: () => <Summary /> },
  { id: "call-quality", label: "Call quality", icon: "pulse", needsReport: true, render: () => <CallQuality /> },
  { id: "payments", label: "Payments", icon: "card", needsReport: true, render: () => <Payments /> },
  { id: "charges", label: "OCS charges", icon: "bolt", needsReport: true, render: () => <Charges /> },
  { id: "low-balance", label: "Low balance", icon: "alert", needsReport: true, render: () => <LowBalance /> },
  { id: "schedules", label: "Scheduled reports", icon: "clock", needsReport: true, render: () => <Schedules /> },
  { id: "rates", label: "Rates", icon: "tag", needsReport: false, adminOnly: true, render: () => <Rates /> },
  { id: "routes", label: "Routes", icon: "route", needsReport: false, adminOnly: true, render: () => <Routes /> },
  { id: "sbc", label: "SBC policy", icon: "shield", needsReport: false, adminOnly: true, render: () => <SbcPolicy /> },
  { id: "inventory", label: "Inventory", icon: "rows", needsReport: false, adminOnly: true, render: () => <Inventory /> },
  { id: "mobile", label: "Mobile", icon: "rows", needsReport: false, adminOnly: true, render: () => <Mobile /> },
  { id: "fttx", label: "FTTx", icon: "route", needsReport: false, adminOnly: true, render: () => <Fttx /> },
  { id: "operations", label: "Operations", icon: "wrench", needsReport: false, adminOnly: true, render: () => <Operations /> },
  { id: "holds", label: "Legal holds", icon: "shield", needsReport: false, adminOnly: true, render: () => <LegalHolds /> },
  { id: "directory", label: "Directory", icon: "users", needsReport: false, render: () => <Directory /> },
];

function readHash(): string {
  const raw = window.location.hash.replace(/^#\/?/, "").split("?")[0];
  return ROUTES.some((r) => r.id === raw) ? raw : "overview";
}

export function App() {
  const {
    status,
    me,
    tenants,
    tenantId,
    tenantName,
    signOut,
    selectTenant,
    isAdmin,
    canReport,
  } = useSession();
  const [route, setRoute] = useState<string>(readHash);
  const [railOpen, setRailOpen] = useState(false);

  useEffect(() => {
    const onHash = () => setRoute(readHash());
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  const navigate = useCallback((id: string) => {
    window.location.hash = `#/${id}`;
    setRailOpen(false);
  }, []);

  const visible = useMemo(
    () =>
      ROUTES.filter(
        (r) => (!r.needsReport || canReport) && (!r.adminOnly || isAdmin),
      ),
    [canReport, isAdmin],
  );

  useEffect(() => {
    if (status !== "ready") return;
    const current = ROUTES.find((r) => r.id === route);
    if (
      !current ||
      (current.needsReport && !canReport) ||
      (current.adminOnly && !isAdmin)
    ) {
      navigate("overview");
    }
  }, [status, route, canReport, isAdmin, navigate]);

  // A mailed reset link lands on #reset=<token>, which is not a console route.
  if (window.location.hash.startsWith("#reset=")) {
    const token = window.location.hash.slice("#reset=".length);
    return <ResetPassword token={token} />;
  }

  if (status === "loading") {
    return (
      <div className="boot">
        <div className="boot-mark">
          <svg viewBox="0 0 32 32" width="40" height="40">
            <path
              d="M2 17h5l2.5-9 4.5 17 3-13 2.5 5H30"
              fill="none"
              stroke="currentColor"
              strokeWidth="2"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          </svg>
        </div>
        <p className="boot-label">Establishing operator session</p>
      </div>
    );
  }

  if (status === "anon" || !me) {
    return <Login />;
  }

  const active = ROUTES.find((r) => r.id === route) ?? ROUTES[0];

  return (
    <div className={`shell ${railOpen ? "rail-open" : ""}`}>
      <aside className="rail">
        <div className="rail-head">
          <span className="brand-mark small" aria-hidden="true">
            <svg viewBox="0 0 32 32" width="26" height="26">
              <path
                d="M2 17h5l2.5-9 4.5 17 3-13 2.5 5H30"
                fill="none"
                stroke="currentColor"
                strokeWidth="2"
                strokeLinecap="round"
                strokeLinejoin="round"
              />
            </svg>
          </span>
          <div className="rail-brand">
            <span className="brand-word">Omni-Foní</span>
            <span className="rail-sub">Operations console</span>
          </div>
        </div>

        <nav className="rail-nav" aria-label="Console sections">
          <p className="rail-label">Telemetry</p>
          {visible
            .filter((r) => ["overview", "live", "cdrs", "summary", "call-quality"].includes(r.id))
            .map((item) => (
              <button
                key={item.id}
                type="button"
                className={`rail-link ${item.id === active.id ? "is-on" : ""}`}
                aria-current={item.id === active.id ? "page" : undefined}
                onClick={() => navigate(item.id)}
              >
                <Icon name={item.icon} />
                <span>{item.label}</span>
              </button>
            ))}

          <p className="rail-label">Money</p>
          {visible
            .filter((r) => ["payments", "charges", "low-balance", "schedules"].includes(r.id))
            .map((item) => (
              <button
                key={item.id}
                type="button"
                className={`rail-link ${item.id === active.id ? "is-on" : ""}`}
                aria-current={item.id === active.id ? "page" : undefined}
                onClick={() => navigate(item.id)}
              >
                <Icon name={item.icon} />
                <span>{item.label}</span>
              </button>
            ))}

          {visible.some((r) => ["rates", "routes", "sbc", "inventory", "mobile", "fttx"].includes(r.id)) ? (
            <>
              <p className="rail-label">Network</p>
              {visible
                .filter((r) => ["rates", "routes", "sbc", "inventory", "mobile", "fttx"].includes(r.id))
                .map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    className={`rail-link ${item.id === active.id ? "is-on" : ""}`}
                    aria-current={item.id === active.id ? "page" : undefined}
                    onClick={() => navigate(item.id)}
                  >
                    <Icon name={item.icon} />
                    <span>{item.label}</span>
                  </button>
                ))}
            </>
          ) : null}

          {visible.some((r) => ["operations", "holds"].includes(r.id)) ? (
            <>
              <p className="rail-label">Assurance</p>
              {visible
                .filter((r) => ["operations", "holds"].includes(r.id))
                .map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    className={`rail-link ${item.id === active.id ? "is-on" : ""}`}
                    aria-current={item.id === active.id ? "page" : undefined}
                    onClick={() => navigate(item.id)}
                  >
                    <Icon name={item.icon} />
                    <span>{item.label}</span>
                  </button>
                ))}
            </>
          ) : null}

          <p className="rail-label">Tenancy</p>
          {visible
            .filter((r) => r.id === "directory")
            .map((item) => (
              <button
                key={item.id}
                type="button"
                className={`rail-link ${item.id === active.id ? "is-on" : ""}`}
                aria-current={item.id === active.id ? "page" : undefined}
                onClick={() => navigate(item.id)}
              >
                <Icon name={item.icon} />
                <span>{item.label}</span>
              </button>
            ))}
        </nav>

        <div className="rail-foot">
          <div className="rail-user">
            <span className="rail-user-email" title={me.email}>
              {me.email}
            </span>
            <span className="rail-user-role">{me.role}</span>
          </div>
          <button type="button" className="rail-signout" onClick={signOut}>
            <Icon name="exit" />
            <span>Sign out</span>
          </button>
        </div>
      </aside>

      <div className="main">
        <header className="topbar">
          <button
            type="button"
            className="rail-toggle"
            aria-expanded={railOpen}
            aria-label="Toggle navigation"
            onClick={() => setRailOpen((v) => !v)}
          >
            <Icon name="rows" size={18} />
          </button>

          <div className="topbar-tenant">
            {isAdmin && tenants.length > 0 ? (
              <label className="tenant-picker">
                <span className="tenant-picker-label">Tenant</span>
                <select
                  className="tenant-select"
                  value={tenantId}
                  onChange={(e) => selectTenant(e.target.value)}
                >
                  {tenants.map((tenant) => (
                    <option key={tenant.tenant_id} value={tenant.tenant_id}>
                      {tenant.name}
                    </option>
                  ))}
                </select>
              </label>
            ) : (
              <span className="tenant-static">{tenantName}</span>
            )}
            <span className="tenant-id mono">{tenantId ? tenantId.slice(0, 8) : "—"}</span>
          </div>

          <div className="topbar-status">
            <span className="status-dot" aria-hidden="true" />
            <span className="status-text">
              {canReport ? "reporting scope active" : "identity-only scope"}
            </span>
          </div>
        </header>

        <main className="content">{active.render(navigate)}</main>
      </div>

      <button
        type="button"
        className="rail-scrim"
        aria-hidden={!railOpen}
        tabIndex={-1}
        onClick={() => setRailOpen(false)}
      />
    </div>
  );
}

import { useState, type FormEvent } from "react";
import { ApiError, identity, ssoLoginURL } from "../api";
import { useSession } from "../session";
import { Banner, Button, Field } from "../components/ui";

type Mode = "signin" | "bootstrap" | "forgot";

export function Login() {
  const { signIn } = useSession();
  const [mode, setMode] = useState<Mode>("signin");
  const [tenantName, setTenantName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [totpCode, setTotpCode] = useState("");
  const [mfaPrompt, setMfaPrompt] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function submit(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    setNotice("");
    try {
      if (mode === "forgot") {
        await identity.requestPasswordReset(email.trim());
        // The server answers 202 whether or not the address exists, so the
        // message must not claim that mail was sent.
        setNotice("If that address belongs to an account, a reset link is on its way. The link expires shortly and can be used once.");
        return;
      }
      const token =
        mode === "bootstrap"
          ? (await identity.bootstrap(tenantName.trim(), email.trim(), password)).session_token
          : (await identity.login(email.trim(), password, totpCode.trim() || undefined)).session_token;
      await signIn(token);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setError("Password reset by email is not configured on this platform. Ask an administrator to reset your password.");
      } else if (err instanceof ApiError && err.status === 409) {
        setError("This platform is already bootstrapped. Sign in with an existing operator account.");
      } else if (err instanceof ApiError && err.status === 401) {
        setMfaPrompt(true);
        setError("Email, password or one-time code is not recognised.");
      } else {
        setError(err instanceof Error ? err.message : "Sign-in failed.");
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="auth">
      <aside className="auth-brand">
        <div className="auth-brand-top">
          <span className="brand-mark" aria-hidden="true">
            <svg viewBox="0 0 32 32" width="34" height="34">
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
          <span className="brand-word">Omni-Foní</span>
        </div>

        <div className="auth-copy">
          <p className="eyebrow">Operations console</p>
          <h1>
            Every call,
            <br />
            every charge,
            <br />
            <em>reconciled.</em>
          </h1>
          <p className="auth-lede">
            The operator surface for the Omni-Foní BSS/OCS stack: live call
            state, CDR search, rating summaries, payment settlement and the
            money triangle between billing, payments and the ledger.
          </p>
        </div>

        <dl className="auth-facts">
          <div>
            <dt>Switching</dt>
            <dd>OCS-authorised, SBC and fraud gated</dd>
          </div>
          <div>
            <dt>Mediation</dt>
            <dd>at-least-once CDR ledger, deduped on write</dd>
          </div>
          <div>
            <dt>Reconciliation</dt>
            <dd>ledger vs invoice vs recorded payments</dd>
          </div>
        </dl>

        <p className="auth-foot">
          Clean-room, FOSS-only BSS. Operator access is scoped by tenant and role.
        </p>
      </aside>

      <main className="auth-panel">
        <div className="auth-form-wrap">
          {mode === "forgot" ? null : (
            <div className="auth-tabs" role="tablist" aria-label="Access mode">
              <button
                type="button"
                role="tab"
                aria-selected={mode === "signin"}
                className={mode === "signin" ? "is-on" : ""}
                onClick={() => {
                  setMode("signin");
                  setError("");
                  setNotice("");
                }}
              >
                Sign in
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={mode === "bootstrap"}
                className={mode === "bootstrap" ? "is-on" : ""}
                onClick={() => {
                  setMode("bootstrap");
                  setError("");
                  setNotice("");
                }}
              >
                First run
              </button>
            </div>
          )}

          <h2>
            {mode === "signin"
              ? "Operator sign-in"
              : mode === "bootstrap"
                ? "Bootstrap the platform"
                : "Reset your password"}
          </h2>
          <p className="auth-sub">
            {mode === "signin"
              ? "Use the credentials issued by your platform administrator. Sessions expire after 24 hours."
              : mode === "bootstrap"
                ? "Creates the first tenant and its admin account. This route closes permanently once any user exists."
                : "Enter the email on your account. If it exists, a single-use link arrives by mail."}
          </p>

          {error ? <Banner tone="error">{error}</Banner> : null}
          {notice ? <Banner tone="info">{notice}</Banner> : null}

          <form onSubmit={submit} className="auth-form">
            {mode === "bootstrap" ? (
              <Field label="Tenant name" htmlFor="tenant">
                <input
                  id="tenant"
                  className="input"
                  value={tenantName}
                  onChange={(e) => setTenantName(e.target.value)}
                  placeholder="Northwind Telecom"
                  autoComplete="organization"
                  required
                />
              </Field>
            ) : null}

            <Field label="Email" htmlFor="email">
              <input
                id="email"
                className="input"
                type="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="ops@example.com"
                autoComplete="username"
                required
              />
            </Field>

            {mode === "forgot" ? null : (
            <Field
              label="Password"
              htmlFor="password"
              hint={mode === "bootstrap" ? "Minimum 8 characters." : undefined}
            >
              <input
                id="password"
                className="input"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete={mode === "bootstrap" ? "new-password" : "current-password"}
                minLength={8}
                required
              />
            </Field>
            )}

            {mode === "signin" && mfaPrompt ? (
              <Field
                label="One-time code"
                htmlFor="totp"
                hint="Six digits from your authenticator app."
              >
                <input
                  id="totp"
                  className="input"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  value={totpCode}
                  onChange={(e) => setTotpCode(e.target.value)}
                />
              </Field>
            ) : null}

            <Button
              variant="primary"
              className="auth-submit"
              disabled={busy}
              type="submit"
            >
              {busy
                ? "Working…"
                : mode === "signin"
                  ? "Enter the console"
                  : mode === "bootstrap"
                    ? "Create tenant and admin"
                    : "Send reset link"}
            </Button>

            {mode === "signin" ? (
              <>
                <Button
                  type="button"
                  variant="quiet"
                  onClick={() => {
                    window.location.href = ssoLoginURL();
                  }}
                >
                  Sign in with SSO
                </Button>
                <Button
                  type="button"
                  variant="quiet"
                  onClick={() => {
                    setMode("forgot");
                    setError("");
                    setNotice("");
                    setPassword("");
                    setMfaPrompt(false);
                  }}
                >
                  Forgot password?
                </Button>
              </>
            ) : null}

            {mode === "forgot" ? (
              <Button
                type="button"
                variant="quiet"
                onClick={() => {
                  setMode("signin");
                  setError("");
                  setNotice("");
                }}
              >
                Back to sign-in
              </Button>
            ) : null}
          </form>

          <p className="auth-legal">
            Access is logged. Identity sessions are opaque bearer tokens held in
            this tab only.
          </p>
        </div>
      </main>
    </div>
  );
}

import { useState, type FormEvent } from "react";
import { ApiError, identity } from "../api";
import { Banner, Button, Field } from "../components/ui";

// Standalone page reached from the mailed link (#reset=<token>). It is shown
// before the session gate: the visitor is anonymous by definition.
export function ResetPassword({ token }: { token: string }) {
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    setError("");
    if (password !== confirm) {
      setError("The two passwords do not match.");
      return;
    }
    setBusy(true);
    try {
      await identity.confirmPasswordReset(token, password);
      setDone(true);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) {
        setError("Password reset by email is not configured on this platform.");
      } else if (err instanceof ApiError && err.status === 400) {
        setError("This reset link is invalid, expired or already used. Request a new one.");
      } else {
        setError(err instanceof Error ? err.message : "Reset failed.");
      }
    } finally {
      setBusy(false);
    }
  }

  function backToSignIn() {
    window.location.hash = "";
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
          <p className="eyebrow">Account recovery</p>
          <h1>
            One link,
            <br />
            one use,
            <br />
            <em>then it is spent.</em>
          </h1>
          <p className="auth-lede">
            Reset links expire quickly and are consumed the moment a new password
            is saved. Every existing session for the account is revoked.
          </p>
        </div>

        <p className="auth-foot">
          Clean-room, FOSS-only BSS. Operator access is scoped by tenant and role.
        </p>
      </aside>

      <main className="auth-panel">
        <div className="auth-form-wrap">
          <h2>Choose a new password</h2>
          <p className="auth-sub">
            Minimum 8 characters. Signing in again is required on every device.
          </p>

          {error ? <Banner tone="error">{error}</Banner> : null}
          {done ? (
            <Banner tone="ok">
              Password changed. All previous sessions were signed out.
            </Banner>
          ) : null}

          {done ? (
            <Button variant="primary" className="auth-submit" onClick={backToSignIn}>
              Back to sign-in
            </Button>
          ) : (
            <form onSubmit={submit} className="auth-form">
              <Field label="New password" htmlFor="new-password" hint="Minimum 8 characters.">
                <input
                  id="new-password"
                  className="input"
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  autoComplete="new-password"
                  minLength={8}
                  required
                />
              </Field>
              <Field label="Repeat password" htmlFor="repeat-password">
                <input
                  id="repeat-password"
                  className="input"
                  type="password"
                  value={confirm}
                  onChange={(e) => setConfirm(e.target.value)}
                  autoComplete="new-password"
                  minLength={8}
                  required
                />
              </Field>
              <Button
                variant="primary"
                className="auth-submit"
                disabled={busy}
                type="submit"
              >
                {busy ? "Saving…" : "Set password"}
              </Button>
              <Button type="button" variant="quiet" onClick={backToSignIn}>
                Back to sign-in
              </Button>
            </form>
          )}
        </div>
      </main>
    </div>
  );
}

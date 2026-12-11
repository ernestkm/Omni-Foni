import { useState, type FormEvent } from "react";
import { identity, ApiError, type Role } from "../api";
import { useSession } from "../session";
import { useAsync } from "../useAsync";
import { day } from "../format";
import { Banner, Button, Empty, Field, Panel, Spinner, Tag } from "../components/ui";

export function Directory() {
  const { tenantId, tenantName, me, isAdmin, canManage, reloadTenants } = useSession();
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");

  const tenants = useAsync(
    () => (isAdmin ? identity.tenants() : Promise.resolve([])),
    [isAdmin],
  );
  const users = useAsync(() => identity.users(isAdmin ? undefined : tenantId), [isAdmin, tenantId]);
  const accounts = useAsync(
    () => (tenantId ? identity.accounts(tenantId) : Promise.resolve([])),
    [tenantId],
  );

  const [tenantNameInput, setTenantNameInput] = useState("");
  const [newUser, setNewUser] = useState({
    tenant_id: "",
    email: "",
    password: "",
    role: "reseller" as Role,
  });
  const [newAccountId, setNewAccountId] = useState("");
  const [myPassword, setMyPassword] = useState({ current: "", next: "", confirm: "" });
  const [resetUser, setResetUser] = useState({ user_id: "", password: "" });
  const [mfaCode, setMfaCode] = useState("");
  const [mfaPassword, setMfaPassword] = useState("");
  const [mfaEnrollment, setMfaEnrollment] = useState<{ secret: string; otpauth_uri: string } | null>(null);
  const [busy, setBusy] = useState("");
  const mfa = useAsync(() => identity.getMFA(), []);

  const tenantOptions = tenants.data ?? [];

  function report(err: unknown) {
    setNotice("");
    setError(err instanceof ApiError ? `${err.status} · ${err.message}` : err instanceof Error ? err.message : String(err));
  }

  async function createTenant(event: FormEvent) {
    event.preventDefault();
    setBusy("tenant");
    setError("");
    try {
      await identity.createTenant(tenantNameInput.trim());
      setTenantNameInput("");
      tenants.reload();
      await reloadTenants();
      setNotice("Tenant registered.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function createUser(event: FormEvent) {
    event.preventDefault();
    setBusy("user");
    setError("");
    try {
      await identity.createUser({
        tenant_id: newUser.tenant_id || tenantId,
        email: newUser.email.trim(),
        password: newUser.password,
        role: newUser.role,
      });
      setNewUser({ tenant_id: "", email: "", password: "", role: "reseller" });
      users.reload();
      setNotice("User created. They can sign in immediately.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function createAccount(event: FormEvent) {
    event.preventDefault();
    setBusy("account");
    setError("");
    try {
      await identity.createAccount(newAccountId.trim(), tenantId);
      setNewAccountId("");
      accounts.reload();
      setNotice("Account registered to tenant.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function changePassword(event: FormEvent) {
    event.preventDefault();
    if (myPassword.next !== myPassword.confirm) {
      setNotice("");
      setError("The new passwords do not match.");
      return;
    }
    setBusy("password");
    setError("");
    try {
      await identity.changePassword(myPassword.current, myPassword.next);
      setMyPassword({ current: "", next: "", confirm: "" });
      setNotice("Password changed. Your other sessions were signed out.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function resetPassword(event: FormEvent) {
    event.preventDefault();
    setBusy("reset");
    setError("");
    try {
      await identity.resetUserPassword(resetUser.user_id, resetUser.password);
      setResetUser({ user_id: "", password: "" });
      setNotice("Password reset. That user's sessions were signed out.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function enrollMFA() {
    setBusy("mfa-enroll");
    setError("");
    try {
      setMfaEnrollment(await identity.enrollMFA());
      mfa.reload();
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function confirmMFA(event: FormEvent) {
    event.preventDefault();
    setBusy("mfa-confirm");
    setError("");
    try {
      await identity.confirmMFA(mfaCode.trim());
      setMfaCode("");
      setMfaEnrollment(null);
      mfa.reload();
      setNotice("Two-factor authentication enabled.");
    } catch (err) {
      report(err);
    } finally {
      setBusy("");
    }
  }

  async function disableMFA(event: FormEvent) {
    event.preventDefault();
    setBusy("mfa-disable");
    setError("");
    try {
      await identity.disableMFA(mfaPassword);
      setMfaPassword("");
      mfa.reload();
      setNotice("Two-factor authentication disabled.");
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
          <h1 className="page-title">Directory</h1>
          <p className="page-sub">
            {tenantName} · tenants, operators and the account registry
          </p>
        </div>
        <span className="role-chip">
          {me?.email} · <strong>{me?.role}</strong>
        </span>
      </header>

      {error ? <Banner tone="error" onDismiss={() => setError("")}>{error}</Banner> : null}
      {notice ? <Banner tone="ok" onDismiss={() => setNotice("")}>{notice}</Banner> : null}

      {isAdmin ? (
        <Panel
          title="Tenants"
          meta={tenants.data ? `${tenants.data.length} registered` : "—"}
          actions={
            <Button variant="quiet" onClick={tenants.reload}>
              Reload
            </Button>
          }
        >
          <form className="inline-form" onSubmit={createTenant}>
            <Field label="New tenant name" htmlFor="tenant-name">
              <input
                id="tenant-name"
                className="input"
                value={tenantNameInput}
                onChange={(e) => setTenantNameInput(e.target.value)}
                placeholder="Northwind Telecom"
                required
              />
            </Field>
            <Button variant="primary" type="submit" disabled={busy === "tenant"}>
              {busy === "tenant" ? "Creating…" : "Add tenant"}
            </Button>
          </form>

          {tenants.loading && !tenants.data ? (
            <Spinner label="Reading tenants" />
          ) : tenants.data && tenants.data.length > 0 ? (
            <div className="table-wrap">
              <table className="grid-table">
                <thead>
                  <tr>
                    <th>Tenant</th>
                    <th>Name</th>
                    <th>Tenant ID</th>
                    <th>Created</th>
                  </tr>
                </thead>
                <tbody>
                  {tenants.data.map((tenant) => (
                    <tr key={tenant.tenant_id} className={tenant.tenant_id === tenantId ? "is-current" : ""}>
                      <td>
                        {tenant.tenant_id === tenantId ? <Tag tone="signal">in scope</Tag> : <span className="muted">—</span>}
                      </td>
                      <td className="strong">{tenant.name}</td>
                      <td className="mono muted">{tenant.tenant_id}</td>
                      <td className="mono muted">{tenant.created_at.slice(0, 10)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : (
            <Empty title="No tenants" hint="Bootstrap creates the first tenant and admin." />
          )}
        </Panel>
      ) : null}

      <Panel
        title="Operators"
        meta={users.data ? `${users.data.length} visible` : "—"}
        actions={
          <Button variant="quiet" onClick={users.reload}>
            Reload
          </Button>
        }
      >
        {isAdmin ? (
          <form className="inline-form inline-form-wrap" onSubmit={createUser}>
            <Field label="Tenant" htmlFor="user-tenant">
              <select
                id="user-tenant"
                className="input"
                value={newUser.tenant_id || tenantId}
                onChange={(e) => setNewUser({ ...newUser, tenant_id: e.target.value })}
                required
              >
                {tenantOptions.map((tenant) => (
                  <option key={tenant.tenant_id} value={tenant.tenant_id}>
                    {tenant.name}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Email" htmlFor="user-email">
              <input
                id="user-email"
                className="input"
                type="email"
                value={newUser.email}
                onChange={(e) => setNewUser({ ...newUser, email: e.target.value })}
                placeholder="ops@example.com"
                required
              />
            </Field>
            <Field label="Password" htmlFor="user-password" hint="≥ 8 characters">
              <input
                id="user-password"
                className="input"
                type="password"
                minLength={8}
                value={newUser.password}
                onChange={(e) => setNewUser({ ...newUser, password: e.target.value })}
                required
              />
            </Field>
            <Field label="Role" htmlFor="user-role">
              <select
                id="user-role"
                className="input"
                value={newUser.role}
                onChange={(e) => setNewUser({ ...newUser, role: e.target.value as Role })}
              >
                <option value="reseller">Reseller</option>
                <option value="user">User</option>
                <option value="admin">Admin</option>
              </select>
            </Field>
            <Button variant="primary" type="submit" disabled={busy === "user"}>
              {busy === "user" ? "Creating…" : "Create user"}
            </Button>
          </form>
        ) : (
          <p className="form-note">
            Only administrators can create operators. Your view is scoped to{" "}
            {tenantName}.
          </p>
        )}

        {isAdmin ? (
          <form className="inline-form inline-form-wrap" onSubmit={resetPassword}>
            <Field label="Operator" htmlFor="reset-user">
              <select
                id="reset-user"
                className="input"
                value={resetUser.user_id}
                onChange={(e) => setResetUser({ ...resetUser, user_id: e.target.value })}
                required
              >
                <option value="">Select an operator…</option>
                {(users.data ?? []).map((user) => (
                  <option key={user.user_id} value={user.user_id}>
                    {user.email}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="New password" htmlFor="reset-password" hint="≥ 8 characters">
              <input
                id="reset-password"
                className="input"
                type="password"
                minLength={8}
                value={resetUser.password}
                onChange={(e) => setResetUser({ ...resetUser, password: e.target.value })}
                required
              />
            </Field>
            <Button type="submit" disabled={busy === "reset"}>
              {busy === "reset" ? "Resetting…" : "Reset password"}
            </Button>
          </form>
        ) : null}

        {users.loading && !users.data ? (
          <Spinner label="Reading operators" />
        ) : users.data && users.data.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Email</th>
                  <th>Role</th>
                  <th>Tenant</th>
                  <th>Created</th>
                </tr>
              </thead>
              <tbody>
                {users.data.map((user) => (
                  <tr key={user.user_id}>
                    <td className="strong">{user.email}</td>
                    <td>
                      <Tag tone={user.role === "admin" ? "signal" : user.role === "reseller" ? "warn" : "neutral"}>
                        {user.role}
                      </Tag>
                    </td>
                    <td className="mono muted">{user.tenant_id}</td>
                    <td className="mono muted">{user.created_at.slice(0, 10)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty title="No operators visible" />
        )}
      </Panel>

      <Panel title="My password" meta={me?.email ?? ""}>
        <form className="inline-form inline-form-wrap" onSubmit={changePassword}>
          <Field label="Current password" htmlFor="pw-current">
            <input
              id="pw-current"
              className="input"
              type="password"
              autoComplete="current-password"
              value={myPassword.current}
              onChange={(e) => setMyPassword({ ...myPassword, current: e.target.value })}
              required
            />
          </Field>
          <Field label="New password" htmlFor="pw-next" hint="≥ 8 characters">
            <input
              id="pw-next"
              className="input"
              type="password"
              minLength={8}
              autoComplete="new-password"
              value={myPassword.next}
              onChange={(e) => setMyPassword({ ...myPassword, next: e.target.value })}
              required
            />
          </Field>
          <Field label="Confirm new password" htmlFor="pw-confirm">
            <input
              id="pw-confirm"
              className="input"
              type="password"
              minLength={8}
              autoComplete="new-password"
              value={myPassword.confirm}
              onChange={(e) => setMyPassword({ ...myPassword, confirm: e.target.value })}
              required
            />
          </Field>
          <Button variant="primary" type="submit" disabled={busy === "password"}>
            {busy === "password" ? "Changing…" : "Change password"}
          </Button>
        </form>
      </Panel>

      <Panel title="Two-factor authentication" meta={mfa.data?.enabled ? "enabled" : "disabled"}>
        {mfa.data?.enabled ? (
          <form className="inline-form inline-form-wrap" onSubmit={disableMFA}>
            <Field label="Password" htmlFor="mfa-password" hint="Required to disable.">
              <input
                id="mfa-password"
                className="input"
                type="password"
                autoComplete="current-password"
                value={mfaPassword}
                onChange={(e) => setMfaPassword(e.target.value)}
                required
              />
            </Field>
            <Button type="submit" disabled={busy === "mfa-disable"}>
              {busy === "mfa-disable" ? "Disabling…" : "Disable MFA"}
            </Button>
          </form>
        ) : mfaEnrollment ? (
          <>
            <p className="form-note">
              Add the secret to your authenticator app, then confirm with a six-digit code.
            </p>
            <p className="mono">{mfaEnrollment.secret}</p>
            <p className="mono muted">{mfaEnrollment.otpauth_uri}</p>
            <form className="inline-form inline-form-wrap" onSubmit={confirmMFA}>
              <Field label="Code" htmlFor="mfa-code">
                <input
                  id="mfa-code"
                  className="input"
                  inputMode="numeric"
                  autoComplete="one-time-code"
                  value={mfaCode}
                  onChange={(e) => setMfaCode(e.target.value)}
                  required
                />
              </Field>
              <Button variant="primary" type="submit" disabled={busy === "mfa-confirm"}>
                {busy === "mfa-confirm" ? "Confirming…" : "Confirm"}
              </Button>
            </form>
          </>
        ) : (
          <Button onClick={enrollMFA} disabled={busy === "mfa-enroll"}>
            {busy === "mfa-enroll" ? "Starting…" : "Enable MFA"}
          </Button>
        )}
      </Panel>

      <Panel
        title="Account registry"
        meta={accounts.data ? `${accounts.data.length} accounts in ${tenantName}` : "—"}
        actions={
          <Button variant="quiet" onClick={accounts.reload}>
            Reload
          </Button>
        }
      >
        {canManage ? (
          <form className="inline-form" onSubmit={createAccount}>
            <Field
              label="Charging account ID"
              htmlFor="account-id"
              hint="Must match the account id used by switching and charging."
            >
              <input
                id="account-id"
                className="input"
                value={newAccountId}
                onChange={(e) => setNewAccountId(e.target.value)}
                placeholder="acc-0001"
                required
              />
            </Field>
            <Button variant="primary" type="submit" disabled={busy === "account"}>
              {busy === "account" ? "Registering…" : `Register in ${tenantName}`}
            </Button>
          </form>
        ) : null}

        {accounts.loading && !accounts.data ? (
          <Spinner label="Reading the registry" />
        ) : accounts.data && accounts.data.length > 0 ? (
          <div className="table-wrap">
            <table className="grid-table">
              <thead>
                <tr>
                  <th>Account</th>
                  <th>Tenant</th>
                </tr>
              </thead>
              <tbody>
                {accounts.data.map((account) => (
                  <tr key={account.account_id}>
                    <td className="strong">{account.account_id}</td>
                    <td className="mono muted">{account.tenant_id}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <Empty
            title="No accounts in this tenant"
            hint="Register the charging account id before rating or reporting on it."
          />
        )}
      </Panel>

      <p className="page-foot">
        Identity owns tenancy only. Balances, rates and call state stay in
        charging, catalogue and switching. Created {day(Date.now())}.
      </p>
    </div>
  );
}

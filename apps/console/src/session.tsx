import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import { identity, setBearer, type Me, type Tenant } from "./api";

const TOKEN_KEY = "omnifoni.console.token";
const TENANT_KEY = "omnifoni.console.tenant";

type Status = "loading" | "anon" | "ready";

interface SessionValue {
  status: Status;
  me: Me | null;
  tenants: Tenant[];
  tenantId: string;
  tenantName: string;
  error: string;
  signIn: (token: string) => Promise<void>;
  signOut: () => void;
  selectTenant: (tenantId: string) => void;
  isAdmin: boolean;
  canManage: boolean;
  canReport: boolean;
  reloadTenants: () => Promise<void>;
}

const SessionContext = createContext<SessionValue | null>(null);

export function SessionProvider({ children }: { children: ReactNode }) {
  const [status, setStatus] = useState<Status>("loading");
  const [me, setMe] = useState<Me | null>(null);
  const [tenants, setTenants] = useState<Tenant[]>([]);
  const [tenantId, setTenantId] = useState<string>(
    () => window.localStorage.getItem(TENANT_KEY) ?? "",
  );
  const [error, setError] = useState("");

  const clear = useCallback(() => {
    setBearer(null);
    setMe(null);
    setTenants([]);
    setStatus("anon");
    window.sessionStorage.removeItem(TOKEN_KEY);
  }, []);

  const hydrate = useCallback(async () => {
    const current = await identity.me();
    setMe(current);
    if (current.role === "admin") {
      const list = await identity.tenants();
      setTenants(list);
      const saved = window.localStorage.getItem(TENANT_KEY) ?? "";
      const valid = list.some((t) => t.tenant_id === saved);
      const chosen = valid ? saved : (list[0]?.tenant_id ?? current.tenant_id);
      setTenantId(chosen);
      if (chosen) window.localStorage.setItem(TENANT_KEY, chosen);
    } else {
      setTenants([]);
      setTenantId(current.tenant_id);
    }
    setStatus("ready");
  }, []);

  useEffect(() => {
    const token = window.sessionStorage.getItem(TOKEN_KEY);
    if (!token) {
      setStatus("anon");
      return;
    }
    setBearer(token);
    hydrate().catch(() => {
      setError("");
      clear();
    });
  }, [hydrate, clear]);

  const signIn = useCallback(
    async (token: string) => {
      setBearer(token);
      window.sessionStorage.setItem(TOKEN_KEY, token);
      try {
        await hydrate();
        setError("");
      } catch (err) {
        clear();
        throw err;
      }
    },
    [hydrate, clear],
  );

  // The OIDC callback returns to the console with the session in the
  // fragment; consume it once, then drop it from the URL.
  useEffect(() => {
    const match = window.location.hash.match(/^#sso=(.+)$/);
    if (!match) return;
    const token = decodeURIComponent(match[1]);
    window.history.replaceState(null, "", window.location.pathname);
    signIn(token).catch(() => {
      // signIn clears the session when the token is rejected.
    });
  }, [signIn]);

  const selectTenant = useCallback((next: string) => {
    setTenantId(next);
    if (next) window.localStorage.setItem(TENANT_KEY, next);
  }, []);

  const reloadTenants = useCallback(async () => {
    if (!me || me.role !== "admin") return;
    const list = await identity.tenants();
    setTenants(list);
    if (!list.some((t) => t.tenant_id === tenantId)) {
      const fallback = list[0]?.tenant_id ?? "";
      setTenantId(fallback);
      if (fallback) window.localStorage.setItem(TENANT_KEY, fallback);
    }
  }, [me, tenantId]);

  const value = useMemo<SessionValue>(() => {
    const role = me?.role ?? "user";
    return {
      status,
      me,
      tenants,
      tenantId,
      tenantName:
        tenants.find((t) => t.tenant_id === tenantId)?.name ??
        (tenantId ? `Tenant ${tenantId.slice(0, 8)}` : me ? "no tenant" : ""),
      error,
      signIn,
      signOut: clear,
      selectTenant,
      isAdmin: role === "admin",
      canManage: role === "admin" || role === "reseller",
      // Every signed-in role can open reports: users are scoped to their
      // explicit account grants by the reports facade.
      canReport: true,
      reloadTenants,
    };
  }, [
    status,
    me,
    tenants,
    tenantId,
    error,
    signIn,
    clear,
    selectTenant,
    reloadTenants,
  ]);

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionValue {
  const ctx = useContext(SessionContext);
  if (!ctx) throw new Error("useSession outside SessionProvider");
  return ctx;
}

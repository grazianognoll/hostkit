"use client";

import { createContext, useContext, useEffect } from "react";
import { usePathname } from "next/navigation";
import { api, SESSION_EXPIRED, storeCsrf } from "../lib/api";
import { safeRedirect } from "../lib/safe-redirect.mjs";
import { useApi } from "./use-api";

const SessionContext = createContext(null);
export function useSession() { return useContext(SessionContext); }

export function SessionProvider({ children }) {
  const path = usePathname();
  const publicPage = path === "/login" || path === "/setup" || path === "/signup" || path === "/auth/reset-password" || path === "/auth/forgot-password" || path.startsWith("/mfa/");
  const identity = useApi(publicPage ? null : "/api/me", { interval: 60000 });
  const user = identity.data?.user || identity.data;
  const profile = useApi(user ? "/api/me/profile" : null);

  useEffect(() => {
    function expire() {
      if (publicPage) return;
      const next = safeRedirect(location.pathname + location.search);
      window.location.replace(next ? "/login?next=" + encodeURIComponent(next) : "/login");
    }
    window.addEventListener(SESSION_EXPIRED, expire);
    return () => window.removeEventListener(SESSION_EXPIRED, expire);
  }, [publicPage]);

  async function leave(endpoint) {
    try { await api(endpoint, { method: "POST", redirectOnUnauthorized: false }); }
    catch (error) { if (error.status !== 401) throw error; }
    storeCsrf(null);
    sessionStorage.removeItem("hostkit_enrollment_csrf");
    sessionStorage.removeItem("hostkit_enrollment_next");
    window.location.replace("/login");
  }

  const value = {
    user, role: user?.role, username: user?.username, profile: profile.data,
    impersonating: profile.data?.impersonating === true,
    loading: identity.loading || profile.loading,
    error: identity.error || profile.error,
    refresh() { return user ? profile.refresh() : identity.refresh(); },
    logout: () => leave("/api/auth/logout"),
    async stopImpersonation() {
      const tenantId = profile.data?.tenant_id;
      try {
        const result = await api("/api/admin/impersonation/stop", { method: "POST", redirectOnUnauthorized: false });
        storeCsrf(result?.csrf_token || null);
        sessionStorage.removeItem("hostkit_enrollment_csrf");
        sessionStorage.removeItem("hostkit_enrollment_next");
        window.location.replace(tenantId ? `/admin/tenants/${tenantId}` : "/admin/dashboard");
      } catch (error) {
        if (error.status === 401) {
          window.location.replace("/login");
          return;
        }
        throw error;
      }
    },
  };
  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

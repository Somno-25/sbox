import React, { createContext, useCallback, useContext, useEffect, useState } from "react";
import { api, getAuthToken, setAuthToken, setUnauthorizedHandler } from "@/lib/api";
import type { AuthStatusResponse } from "@/types/api";

interface AuthContextValue {
  loading: boolean;
  error: string | null;
  status: AuthStatusResponse | null;
  refresh: () => Promise<AuthStatusResponse | null>;
  logout: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

declare global {
  interface Window {
    __PANEL_AUTH_BOOTSTRAP__?: AuthStatusResponse;
  }
}

function consumeAuthBootstrap(): AuthStatusResponse | null {
  if (typeof window === "undefined") return null;
  const raw = window.__PANEL_AUTH_BOOTSTRAP__;
  if (!raw || typeof raw !== "object" || typeof raw.initialized !== "boolean") {
    return null;
  }
  try {
    delete window.__PANEL_AUTH_BOOTSTRAP__;
  } catch {
    window.__PANEL_AUTH_BOOTSTRAP__ = undefined;
  }
  // If cookie auth was not present on HTML load but a sessionStorage bearer token exists,
  // defer to /auth/status so bearer-only sessions are still verified properly.
  if (!raw.authenticated && getAuthToken()) {
    return null;
  }
  return raw;
}

export function AuthProvider({ children }: { children: React.ReactNode }) {
  const [initialBootstrap] = useState<AuthStatusResponse | null>(() => consumeAuthBootstrap());
  const [loading, setLoading] = useState<boolean>(() => initialBootstrap === null);
  const [error, setError] = useState<string | null>(null);
  const [status, setStatus] = useState<AuthStatusResponse | null>(() => initialBootstrap);

  const refresh = useCallback(async () => {
    try {
      setError(null);
      const data = await api.getAuthStatus();
      setStatus(data);
      return data;
    } catch (err) {
      const message = err instanceof Error ? err.message : "无法连接到面板后端";
      setError(message);
      return null;
    } finally {
      setLoading(false);
    }
  }, []);

  const logout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // Ignore logout network errors; clear client session regardless
    } finally {
      setAuthToken(null);
      setStatus((prev) => (prev ? { ...prev, authenticated: false } : prev));
    }
  }, []);

  useEffect(() => {
    if (initialBootstrap) return;
    void refresh();
  }, [initialBootstrap, refresh]);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      setStatus((prev) => (prev ? { ...prev, authenticated: false } : prev));
    });
    return () => setUnauthorizedHandler(null);
  }, []);

  return (
    <AuthContext.Provider value={{ loading, error, status, refresh, logout }}>
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used within AuthProvider");
  return ctx;
}

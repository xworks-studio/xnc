import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { Navigate } from "react-router-dom";
import { api, TOKEN_KEY, USER_KEY } from "./api";
import { AuthContext } from "./authContext";
import { useAuth } from "./useAuth";
import type { LoginResponse, UserDTO } from "./types";

function storedUser(): UserDTO | null {
  if (!localStorage.getItem(TOKEN_KEY)) return null;
  try {
    const raw = localStorage.getItem(USER_KEY);
    return raw ? (JSON.parse(raw) as UserDTO) : null;
  } catch {
    return null;
  }
}

async function fetchAuthMe(token: string, signal?: AbortSignal): Promise<UserDTO | null> {
  try {
    const res = await fetch("/api/auth/me", {
      headers: { Authorization: `Bearer ${token}` },
      signal,
    });
    if (!res || !res.ok) return null;
    const body = (await res.json()) as { user?: Partial<UserDTO> } | null;
    const u = body?.user;
    if (!u || typeof u.id !== "string" || typeof u.email !== "string") return null;
    return {
      id: u.id,
      email: u.email,
      display_name: typeof u.display_name === "string" ? u.display_name : "",
      is_admin: typeof u.is_admin === "boolean" ? u.is_admin : undefined,
      last_login_at: u.last_login_at,
    };
  } catch {
    return null;
  }
}

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<UserDTO | null>(storedUser);

  useEffect(() => {
    const token = localStorage.getItem(TOKEN_KEY);
    if (!token) return;
    const ac = new AbortController();
    void fetchAuthMe(token, ac.signal).then((fresh) => {
      if (ac.signal.aborted || !fresh) return;
      if (localStorage.getItem(TOKEN_KEY) !== token) return;
      localStorage.setItem(USER_KEY, JSON.stringify(fresh));
      setUser(fresh);
    });
    return () => ac.abort();
  }, []);

  const login = useCallback(async (email: string, password: string) => {
    const res = await api<LoginResponse>("/api/auth/login", {
      method: "POST",
      body: JSON.stringify({ email, password }),
    });
    localStorage.setItem(TOKEN_KEY, res.token);
    const fresh = (await fetchAuthMe(res.token)) ?? res.user;
    localStorage.setItem(USER_KEY, JSON.stringify(fresh));
    setUser(fresh);
  }, []);

  const logout = useCallback(() => {
    localStorage.removeItem(TOKEN_KEY);
    localStorage.removeItem(USER_KEY);
    setUser(null);
  }, []);

  const updateUser = useCallback((next: UserDTO) => {
    const prev = storedUser();
    const merged: UserDTO =
      next.is_admin === undefined && prev?.is_admin !== undefined
        ? { ...next, is_admin: prev.is_admin }
        : next;
    localStorage.setItem(USER_KEY, JSON.stringify(merged));
    setUser(merged);
  }, []);

  const value = useMemo(
    () => ({ user, login, logout, updateUser }),
    [user, login, logout, updateUser],
  );
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function LoginGuard({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  if (!user) return <Navigate to="/login" replace />;
  return <>{children}</>;
}

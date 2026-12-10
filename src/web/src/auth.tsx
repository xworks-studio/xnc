import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import { Navigate } from "react-router-dom";
import { api, TOKEN_KEY } from "./api";
import type { LoginResponse, UserDTO } from "./types";

const USER_KEY = "xnc_user";

export interface Auth {
  user: UserDTO | null;
  login: (email: string, password: string) => Promise<void>;
  logout: () => void;
  updateUser: (user: UserDTO) => void;
}

const AuthContext = createContext<Auth | null>(null);

function storedUser(): UserDTO | null {
  if (!localStorage.getItem(TOKEN_KEY)) return null;
  try {
    const raw = localStorage.getItem(USER_KEY);
    return raw ? (JSON.parse(raw) as UserDTO) : null;
  } catch {
    return null;
  }
}

/** 从 /api/auth/me 静默拉取最新用户信息（补齐 is_admin 等服务端真值）。
 *  网络错误、非 2xx（含 401）或非预期 JSON 均返回 null，不触发强制跳转。 */
async function fetchAuthMe(token: string): Promise<UserDTO | null> {
  try {
    const res = await fetch("/api/auth/me", {
      headers: { Authorization: `Bearer ${token}` },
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

  // 挂载时若已登录，后台拉取 /api/auth/me 以同步最新的 is_admin / display_name。
  useEffect(() => {
    const token = localStorage.getItem(TOKEN_KEY);
    if (!token) return;
    let cancelled = false;
    void fetchAuthMe(token).then((fresh) => {
      if (cancelled || !fresh) return;
      // 仅在仍持有同一会话 token 时回写，避免登出后的迟到响应复活用户态。
      if (localStorage.getItem(TOKEN_KEY) !== token) return;
      localStorage.setItem(USER_KEY, JSON.stringify(fresh));
      setUser(fresh);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  const login = useCallback(async (email: string, password: string) => {
    const res = await api<LoginResponse>("/api/auth/login", {
      method: "POST",
      body: JSON.stringify({ email, password }),
    });
    localStorage.setItem(TOKEN_KEY, res.token);
    // 登录后立刻拉一次 /api/auth/me，确保 user.is_admin 立即可用于 RBAC 导航。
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
    // PATCH /api/auth/me 若未带 is_admin，保留已知值以免丢失管理员导航态。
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

export function useAuth(): Auth {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside <AuthProvider>");
  return ctx;
}

/** Blocks a subtree unless a session (token + user) exists. */
export function LoginGuard({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  if (!user) return <Navigate to="/login" replace />;
  return <>{children}</>;
}

// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from "vitest";
import { api, APIError, TOKEN_KEY, USER_KEY } from "./api";

describe("api()", () => {
  afterEach(() => {
    localStorage.clear();
    vi.restoreAllMocks();
  });

  it("attaches bearer token and parses JSON response", async () => {
    localStorage.setItem(TOKEN_KEY, "tok-123");
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ ok: true }), { status: 200 }),
    );
    const res = await api<{ ok: boolean }>("/api/test", {
      method: "POST",
      body: JSON.stringify({ a: 1 }),
    });
    expect(res.ok).toBe(true);
    const [, init] = fetchMock.mock.calls[0];
    const headers = init?.headers as Headers;
    expect(headers.get("Authorization")).toBe("Bearer tok-123");
    expect(headers.get("Content-Type")).toBe("application/json");
  });

  it("clears both token and user on 401 when not throw mode", async () => {
    localStorage.setItem(TOKEN_KEY, "tok-123");
    localStorage.setItem(USER_KEY, JSON.stringify({ id: "u1", email: "a@b.c", display_name: "A" }));
    const assignMock = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { pathname: "/nodes", assign: assignMock },
    });
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("", { status: 401 }));
    await expect(api("/api/nodes")).rejects.toThrow(APIError);
    expect(localStorage.getItem(TOKEN_KEY)).toBeNull();
    expect(localStorage.getItem(USER_KEY)).toBeNull();
    expect(assignMock).toHaveBeenCalledWith("/login");
  });

  it("rethrows structured APIError on 401 when on401 is throw", async () => {
    localStorage.setItem(TOKEN_KEY, "tok-123");
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ error: { code: "BAD_PASS", message: "wrong password" } }), {
        status: 401,
      }),
    );
    await expect(api("/api/auth/password", { on401: "throw" })).rejects.toMatchObject({
      code: "BAD_PASS",
      message: "wrong password",
    });
    expect(localStorage.getItem(TOKEN_KEY)).toBe("tok-123");
  });

  it("returns undefined for 204 and empty 200 responses", async () => {
    vi.spyOn(globalThis, "fetch")
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
      .mockResolvedValueOnce(new Response("", { status: 200 }));
    expect(await api("/api/a")).toBeUndefined();
    expect(await api("/api/b")).toBeUndefined();
  });
});

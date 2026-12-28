// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import Audit from "./Audit";

function flush() {
  return new Promise((r) => setTimeout(r, 0));
}

describe("Audit page", () => {
  beforeEach(() => {
    (globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("does not lock Refresh button after clicking same action preset", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.startsWith("/api/nodes")) {
        return new Response(JSON.stringify([]), { status: 200 });
      }
      return new Response(JSON.stringify([]), { status: 200 });
    });

    const el = document.createElement("div");
    document.body.appendChild(el);
    const root = createRoot(el);
    await act(async () => {
      root.render(
        <MemoryRouter>
          <Audit />
        </MemoryRouter>,
      );
      await flush();
    });

    const allBtn = [...el.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "All actions",
    );
    const refreshBtn = [...el.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === "Refresh",
    ) as HTMLButtonElement | undefined;
    expect(allBtn).toBeTruthy();
    expect(refreshBtn?.disabled).toBe(false);

    await act(async () => {
      allBtn?.click();
      await flush();
    });
    expect(refreshBtn?.disabled).toBe(false);

    await act(async () => {
      root.unmount();
    });
    el.remove();
  });
});

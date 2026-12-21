// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DerivedClickPopoverOption } from "./DerivedClickPopoverOption";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("DerivedClickPopoverOption", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  const settle = async () => {
    for (let i = 0; i < 5; i++) await act(async () => {});
  };

  it("defaults to on and writes an explicit false through ui_labs with the expected null", async () => {
    const writes: unknown[] = [];
    let choice: boolean | null = null;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
        if (init?.method === "PUT") {
          const body = JSON.parse(String(init.body));
          writes.push(body);
          choice = body.sidebar_derived_click_popover;
          return Response.json({ manager: "assistant", sidebar_derived_click_popover: choice });
        }
        return Response.json({ manager: "assistant", sidebar_derived_click_popover: choice });
      }),
    );
    await act(async () => {
      root.render(<DerivedClickPopoverOption manager="assistant" />);
    });
    await settle();

    const box = host.querySelector<HTMLElement>("[data-sidebar-derived-click-popover]")!;
    const toggle = box.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    await act(async () => toggle.click());
    await settle();
    expect(writes).toEqual([
      { sidebar_derived_click_popover: false, expected_ui_labs: { sidebar_derived_click_popover: null } },
    ]);
    expect(toggle.getAttribute("aria-checked")).toBe("false");
  });

  it("honors an explicit manager false", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => Response.json({ manager: "assistant", sidebar_derived_click_popover: false })),
    );
    await act(async () => {
      root.render(<DerivedClickPopoverOption manager="assistant" />);
    });
    await settle();
    const toggle = host.querySelector<HTMLButtonElement>("[data-sidebar-derived-click-popover] [role='switch']")!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
  });
});

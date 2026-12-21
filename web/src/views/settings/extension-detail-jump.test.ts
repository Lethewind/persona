// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import {
  isInstalledExtensionEnabled,
  listManagerInstalledExtensions,
  resolveExtensionDetailJump,
  type InstalledExtensionState,
} from "./extension-detail-jump";

afterEach(() => {
  reset();
  vi.unstubAllGlobals();
});

describe("extension-detail-jump", () => {
  it("resolves host five-section extension detail routes strictly isolated by manager when two managers share an extension ID", () => {
    const catalog: InstalledExtensionState[] = [
      { id: "shared-ext", manager: "mgr-alpha", enabled: true, status: "running" },
      { id: "shared-ext", manager: "mgr-beta", enabled: true, status: "stopped" },
    ];

    const alpha = resolveExtensionDetailJump("mgr-alpha", "shared-ext", catalog);
    const beta = resolveExtensionDetailJump("mgr-beta", "shared-ext", catalog);

    expect(alpha).toEqual({
      managerId: "mgr-alpha",
      extensionId: "shared-ext",
      route: {
        scope: { kind: "owned", manager: "mgr-alpha" },
        view: { kind: "extension", id: "shared-ext" },
        filter: "all",
      },
      href: "/settings?tab=integrations&manager=mgr-alpha&integration=ext%3Ashared-ext%40mgr-alpha",
    });

    expect(beta).toEqual({
      managerId: "mgr-beta",
      extensionId: "shared-ext",
      route: {
        scope: { kind: "owned", manager: "mgr-beta" },
        view: { kind: "extension", id: "shared-ext" },
        filter: "all",
      },
      href: "/settings?tab=integrations&manager=mgr-beta&integration=ext%3Ashared-ext%40mgr-beta",
    });
  });

  it("never leaks an extension from another manager when disabled or absent on the target manager", () => {
    const catalog: InstalledExtensionState[] = [
      { id: "shared-ext", manager: "mgr-alpha", enabled: true, status: "running" },
      { id: "shared-ext", manager: "mgr-beta", enabled: false, status: "disabled" },
    ];

    expect(resolveExtensionDetailJump("mgr-alpha", "shared-ext", catalog)).not.toBeNull();
    expect(resolveExtensionDetailJump("mgr-beta", "shared-ext", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-gamma", "shared-ext", catalog)).toBeNull();
  });

  it("respects catalogManagerId so unscoped entries from one manager never match another manager", () => {
    const unscopedAlphaCatalog: InstalledExtensionState[] = [
      { id: "search-pack", enabled: true, status: "running" },
    ];

    expect(
      resolveExtensionDetailJump("mgr-alpha", "search-pack", unscopedAlphaCatalog, {
        catalogManagerId: "mgr-alpha",
      }),
    ).toMatchObject({
      managerId: "mgr-alpha",
      extensionId: "search-pack",
    });

    expect(
      resolveExtensionDetailJump("mgr-beta", "search-pack", unscopedAlphaCatalog, {
        catalogManagerId: "mgr-alpha",
      }),
    ).toBeNull();
  });

  it("treats disabled flag or disabled status as unavailable while allowing enabled extensions in needs_setup/error/stopped states", () => {
    expect(isInstalledExtensionEnabled({ id: "a", enabled: true, status: "running" })).toBe(true);
    expect(isInstalledExtensionEnabled({ id: "a", enabled: true, status: "stopped" })).toBe(true);
    expect(isInstalledExtensionEnabled({ id: "a", enabled: true, status: "needs_setup" })).toBe(true);
    expect(isInstalledExtensionEnabled({ id: "a", enabled: true, status: "error" })).toBe(true);
    expect(isInstalledExtensionEnabled({ id: "a", status: "running" })).toBe(true);

    expect(isInstalledExtensionEnabled({ id: "a", enabled: false, status: "running" })).toBe(false);
    expect(isInstalledExtensionEnabled({ id: "a", enabled: true, status: "disabled" })).toBe(false);
    expect(isInstalledExtensionEnabled({ id: "a", status: "disabled" })).toBe(false);
  });

  it("fails closed when manager, extension ID, or catalog is missing or malformed", () => {
    const catalog: InstalledExtensionState[] = [{ id: "search-pack", manager: "mgr-alpha", enabled: true, status: "running" }];
    expect(resolveExtensionDetailJump("", "search-pack", catalog)).toBeNull();
    expect(resolveExtensionDetailJump(undefined, "search-pack", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "bad/id", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "bad@id", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr/bad", "search-pack", catalog)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "search-pack", null)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "search-pack", undefined)).toBeNull();
    expect(resolveExtensionDetailJump("mgr-alpha", "search-pack", [])).toBeNull();
  });

  it("fetches installed extensions with explicit manager header and supports both new and legacy payloads", async () => {
    const headers: Array<string | null> = [];
    const urls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        urls.push(url);
        headers.push(new Headers(init?.headers).get(MANAGER_HEADER));
        if (url.endsWith("/extensions")) {
          return new Response(JSON.stringify({ extensions: [{ id: "ext-new", manager: "mgr-a", enabled: true, status: "running" }] }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ plugins: [{ id: "ext-old", enabled: true, status: "stopped" }] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }),
    );

    Object.assign(getState(), { features: ["extensions"] });
    const modern = await listManagerInstalledExtensions("mgr-a");
    expect(modern).toEqual({
      managerId: "mgr-a",
      extensions: [{ id: "ext-new", manager: "mgr-a", enabled: true, status: "running" }],
    });
    expect(urls[0]).toMatch(/\/api\/v1\/extensions$/);
    expect(headers[0]).toBe("mgr-a");

    Object.assign(getState(), { features: [] });
    const legacy = await listManagerInstalledExtensions("mgr-b");
    expect(legacy).toEqual({
      managerId: "mgr-b",
      extensions: [{ id: "ext-old", enabled: true, status: "stopped" }],
    });
    expect(urls[1]).toMatch(/\/api\/v1\/plugins$/);
    expect(headers[1]).toBe("mgr-b");
  });
});

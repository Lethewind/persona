import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const store = vi.hoisted(() => ({
  readOnlySession: false,
  machines: [{ id: "m1", name: "Target", online: true, preview_url: true }],
}));

const routing = vi.hoisted(() => ({
  config: {
    version: 1,
    revision: 3,
    default_action: "open_local",
    rules: [{
      id: "rule_in_app",
      action: "open_machine",
      open_mode: "in_app",
      host_pattern: "^(10\\.0\\.0\\.5|devbox\\.example)$",
      target_machine_id: "m1",
      allow_private_network: true,
    }],
  },
  load: vi.fn(async () => null),
}));

vi.mock("./store", () => ({ getState: () => store }));
vi.mock("./link-routing-store", () => ({
  getLinkRoutingConfig: () => routing.config,
  loadLinkRoutingConfig: routing.load,
}));
vi.mock("../ui/atoms", () => ({ toast: vi.fn() }));
vi.mock("../i18n", () => ({ t: (key: string) => key }));

const originalWindow = (globalThis as { window?: unknown }).window;

import { closePanel, getPanel } from "./panel";
import { handleLinkRoutingClick } from "./link-routing-interaction";

function setWindow(bridge?: unknown) {
  (globalThis as { window?: unknown }).window = {
    ...(bridge ? { personaDesktop: bridge } : {}),
    addEventListener() {},
    removeEventListener() {},
  };
}

afterEach(() => {
  closePanel();
  if (originalWindow === undefined) delete (globalThis as { window?: unknown }).window;
  else (globalThis as { window?: unknown }).window = originalWindow;
});

describe("automatic in_app rules use the tunnel-aware execution and fall back to remote preview", () => {
  beforeEach(() => {
    closePanel();
    store.readOnlySession = false;
  });

  it("routes an automatic in_app rule for a private explicit-port URL through the shared execution path", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
    const close = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: true as const }));
    setWindow({ portTunnel: { open, close }, openExternalURL });

    const claimed = await handleLinkRoutingClick({
      url: "http://10.0.0.5:3000/private",
      context: { surface: "message", sourceMachineId: "m1", sessionId: "s1" },
      openLocal: vi.fn(),
    });
    expect(claimed).toBe(true);
    await vi.waitFor(() => expect(getPanel()?.kind).toBe("preview"));
    expect(open).not.toHaveBeenCalled();
    expect(openExternalURL).not.toHaveBeenCalled();
    expect(getPanel()).toMatchObject({
      kind: "preview",
      mid: "m1",
      sid: "",
      url: "http://10.0.0.5:3000/private",
      allowPrivateNetwork: true,
      sourceMid: "m1",
      sourceSid: "s1",
    });
  });

  it("falls back to remote preview for a public explicit-port URL matched by an automatic in_app rule", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
    const close = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: true as const }));
    setWindow({ portTunnel: { open, close }, openExternalURL });

    const claimed = await handleLinkRoutingClick({
      url: "http://devbox.example:8443/app",
      context: { surface: "message", sourceMachineId: "m1", sessionId: "s1" },
      openLocal: vi.fn(),
    });
    expect(claimed).toBe(true);
    await vi.waitFor(() => expect(getPanel()?.kind).toBe("preview"));
    expect(open).not.toHaveBeenCalled();
    expect(openExternalURL).not.toHaveBeenCalled();
    expect(getPanel()).toMatchObject({ kind: "preview", mid: "m1", sid: "", url: "http://devbox.example:8443/app" });
  });
});

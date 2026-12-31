import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { closePanel, getPanel } from "./panel";
import {
  desktopPortTunnelAvailable,
  openLinkInAppBrowser,
  openLinkInAppOrTunnel,
  tunnelPortForURL,
} from "./link-routing-execution";

const originalWindow = (globalThis as { window?: unknown }).window;

function setDesktopBridge(bridge: unknown) {
  (globalThis as { window?: unknown }).window = {
    personaDesktop: bridge,
    addEventListener() {},
    removeEventListener() {},
  };
}

afterEach(() => {
  if (originalWindow === undefined) delete (globalThis as { window?: unknown }).window;
  else (globalThis as { window?: unknown }).window = originalWindow;
});

describe("openLinkInAppBrowser", () => {
  beforeEach(() => closePanel());

  it("keeps the target machine and source comment owner separate for cross-machine rules", () => {
    openLinkInAppBrowser({
      machineId: "target-mac",
      sourceMachineId: "source-mac",
      sourceSessionId: "source-session",
      url: "https://docs.example.com/guide",
      allowPrivateNetwork: true,
    });
    expect(getPanel()).toEqual({
      kind: "preview",
      mid: "target-mac",
      sid: "",
      cwd: "",
      url: "https://docs.example.com/guide",
      allowPrivateNetwork: true,
      sourceMid: "source-mac",
      sourceSid: "source-session",
    });
  });

  it("never pairs a source session id with the target machine when the source machine is unknown", () => {
    openLinkInAppBrowser({
      machineId: "target-mac",
      sourceSessionId: "source-session",
      url: "https://docs.example.com/guide",
    });
    expect(getPanel()).toEqual({
      kind: "preview",
      mid: "target-mac",
      sid: "",
      cwd: "",
      url: "https://docs.example.com/guide",
    });
  });
});

describe("tunnelPortForURL", () => {
  it("accepts only plain HTTP loopback targets with an explicit port", () => {
    expect(tunnelPortForURL("http://localhost:5173/docs")).toBe(5173);
    expect(tunnelPortForURL("http://127.0.0.1:3000/")).toBe(3000);
    expect(tunnelPortForURL("http://127.8.9.10:4173/")).toBe(4173);
    expect(tunnelPortForURL("http://[::1]:4173/")).toBe(4173);
    expect(tunnelPortForURL("http://app.localhost:8080/")).toBe(8080);
    expect(tunnelPortForURL("http://localhost:80/")).toBe(80);
    // Non-loopback explicit ports, HTTPS loopback (dev certificate hostname mismatch) and default/missing ports fall
    // back to the in-app remote preview and its existing URL policy and private-network confirmation.
    expect(tunnelPortForURL("http://devbox.example:8443/app")).toBeUndefined();
    expect(tunnelPortForURL("http://10.0.0.5:3000/")).toBeUndefined();
    expect(tunnelPortForURL("http://192.168.1.20:5173/")).toBeUndefined();
    expect(tunnelPortForURL("https://localhost:5173/")).toBeUndefined();
    expect(tunnelPortForURL("https://127.0.0.1:5173/")).toBeUndefined();
    expect(tunnelPortForURL("http://localhost/")).toBeUndefined();
    expect(tunnelPortForURL("https://docs.example.com/guide")).toBeUndefined();
    expect(tunnelPortForURL("ftp://localhost:21/")).toBeUndefined();
    expect(tunnelPortForURL("http://user:secret@localhost:5173/")).toBeUndefined();
    expect(tunnelPortForURL("not a url")).toBeUndefined();
  });
});

describe("openLinkInAppOrTunnel", () => {
  beforeEach(() => closePanel());

  it("degrades to the in-app remote preview in a pure web environment", async () => {
    delete (globalThis as { window?: unknown }).window;
    expect(desktopPortTunnelAvailable()).toBe(false);
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      sourceMachineId: "source-mac",
      sourceSessionId: "source-session",
      url: "http://localhost:5173/docs?q=1",
    });
    expect(result).toBe("in_app");
    expect(getPanel()).toEqual({
      kind: "preview",
      mid: "target-mac",
      sid: "",
      cwd: "",
      url: "http://localhost:5173/docs?q=1",
      sourceMid: "source-mac",
      sourceSid: "source-session",
    });
  });

  it("degrades to the in-app remote preview on an older desktop shell without portTunnel", async () => {
    const openExternalURL = vi.fn(async () => ({ ok: true }));
    setDesktopBridge({ openExternalURL });
    expect(desktopPortTunnelAvailable()).toBe(false);
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      url: "http://localhost:5173/",
    });
    expect(result).toBe("in_app");
    expect(openExternalURL).not.toHaveBeenCalled();
    expect(getPanel()?.kind).toBe("preview");
  });

  it("opens a desktop loopback tunnel and hands only the local loopback URL to the system browser", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
    const close = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async (_url: string) => ({ ok: true as const }));
    setDesktopBridge({ portTunnel: { open, close }, openExternalURL });
    expect(desktopPortTunnelAvailable()).toBe(true);

    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      sourceMachineId: "source-mac",
      sourceSessionId: "source-session",
      url: "http://localhost:5173/docs?q=1#section",
    });

    expect(result).toBe("tunnel");
    expect(open).toHaveBeenCalledWith({ machineId: "target-mac", port: 5173 });
    expect(openExternalURL).toHaveBeenCalledWith("http://127.0.0.1:43210/docs?q=1#section");
    expect(openExternalURL.mock.calls[0]![0]).not.toContain("localhost");
    expect(close).not.toHaveBeenCalled();
    expect(getPanel()).toBeNull();
  });

  it("falls back to the remote preview when the tunnel refuses or fails", async () => {
    for (const open of [
      vi.fn(async () => ({ ok: false as const, reason: "denied" as const })),
      vi.fn(async () => { throw new Error("bridge failed"); }),
    ]) {
      closePanel();
      const close = vi.fn(async () => undefined);
      const openExternalURL = vi.fn(async () => ({ ok: true as const }));
      setDesktopBridge({ portTunnel: { open, close }, openExternalURL });
      const result = await openLinkInAppOrTunnel({
        machineId: "target-mac",
        sourceMachineId: "source-mac",
        sourceSessionId: "source-session",
        url: "http://127.0.0.1:5173/app",
      });
      expect(result).toBe("in_app");
      expect(openExternalURL).not.toHaveBeenCalled();
      expect(getPanel()).toMatchObject({
        kind: "preview",
        mid: "target-mac",
        sid: "",
        url: "http://127.0.0.1:5173/app",
        sourceMid: "source-mac",
        sourceSid: "source-session",
      });
    }
  });

  it("closes an exclusively created tunnel and falls back when the system browser refuses the local URL", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210, reused: false }));
    const close = vi.fn(async () => undefined);
    const closeIfUnused = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: false as const, error: "failed" as const }));
    setDesktopBridge({ portTunnel: { open, close, closeIfUnused }, openExternalURL });
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      url: "http://localhost:5173/",
    });
    expect(result).toBe("in_app");
    expect(closeIfUnused).toHaveBeenCalledWith({ machineId: "target-mac", port: 5173 });
    expect(close).not.toHaveBeenCalled();
    expect(getPanel()?.kind).toBe("preview");
  });

  it("leaves a reused shared tunnel intact and falls back when the system browser refuses the local URL", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210, reused: true }));
    const close = vi.fn(async () => undefined);
    const closeIfUnused = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: false as const, error: "failed" as const }));
    setDesktopBridge({ portTunnel: { open, close, closeIfUnused }, openExternalURL });
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      sourceMachineId: "source-mac",
      sourceSessionId: "source-session",
      url: "http://localhost:5173/docs",
    });
    expect(result).toBe("in_app");
    expect(close).not.toHaveBeenCalled();
    expect(closeIfUnused).not.toHaveBeenCalled();
    expect(getPanel()).toMatchObject({
      kind: "preview",
      mid: "target-mac",
      url: "http://localhost:5173/docs",
      sourceMid: "source-mac",
      sourceSid: "source-session",
    });
  });

  it("keeps an older desktop shell tunnel alive after a failed browser launch instead of closing a possibly shared listener", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
    const close = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: false as const, error: "failed" as const }));
    setDesktopBridge({ portTunnel: { open, close }, openExternalURL });
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      url: "http://localhost:5173/",
    });
    expect(result).toBe("in_app");
    expect(close).not.toHaveBeenCalled();
    expect(getPanel()?.kind).toBe("preview");
  });

  it("does not tunnel a public URL without a port", async () => {
    const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
    const close = vi.fn(async () => undefined);
    const openExternalURL = vi.fn(async () => ({ ok: true as const }));
    setDesktopBridge({ portTunnel: { open, close }, openExternalURL });
    const result = await openLinkInAppOrTunnel({
      machineId: "target-mac",
      url: "https://docs.example.com/guide",
    });
    expect(result).toBe("in_app");
    expect(open).not.toHaveBeenCalled();
    expect(openExternalURL).not.toHaveBeenCalled();
    expect(getPanel()).toMatchObject({ kind: "preview", mid: "target-mac", url: "https://docs.example.com/guide" });
  });

  it("falls back to the in-app remote preview for private/public explicit ports and HTTPS loopback", async () => {
    for (const url of [
      "http://10.0.0.5:3000/private",
      "http://192.168.1.20:5173/",
      "http://devbox.example:8443/app",
      "https://localhost:5173/secure",
    ]) {
      closePanel();
      const open = vi.fn(async () => ({ ok: true as const, localPort: 43210 }));
      const close = vi.fn(async () => undefined);
      const openExternalURL = vi.fn(async () => ({ ok: true as const }));
      setDesktopBridge({ portTunnel: { open, close }, openExternalURL });
      const result = await openLinkInAppOrTunnel({
        machineId: "target-mac",
        sourceMachineId: "source-mac",
        sourceSessionId: "source-session",
        url,
        allowPrivateNetwork: url.startsWith("http://10.") ? true : undefined,
      });
      expect(result).toBe("in_app");
      expect(open).not.toHaveBeenCalled();
      expect(openExternalURL).not.toHaveBeenCalled();
      expect(getPanel()).toMatchObject({
        kind: "preview",
        mid: "target-mac",
        sid: "",
        url,
        sourceMid: "source-mac",
        sourceSid: "source-session",
        ...(url.startsWith("http://10.") ? { allowPrivateNetwork: true } : {}),
      });
    }
  });
});

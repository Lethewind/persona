// @vitest-environment jsdom
// A Linux computer's desktop on the live screen (#18142): the page connects to the VNC port its node reported (never a
// fixed 5900), through the hub's port relay with the page's own token, and a password-only sign-in (VNC
// Authentication) asks for no account. A Mac keeps its Screen Sharing on 5900.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { webVideo } from "./video";

const rfbs = vi.hoisted(() => [] as (EventTarget & { sent: unknown[] })[]);
const hub = vi.hoisted(() => ({ machines: [] as unknown[], desktop: null as unknown, asked: [] as string[] }));
vi.mock("@novnc/novnc", () => ({
  default: class extends EventTarget {
    viewOnly = true;
    sent: unknown[] = [];
    constructor() {
      super();
      rfbs.push(this);
    }
    sendCredentials(c: unknown) {
      this.sent.push(c);
    }
    disconnect() {}
  },
}));
vi.mock("../../views/theme", () => ({}));
vi.mock("./aes", () => ({ ensureSubtleAES: () => {} }));
vi.mock("../../lib/api", async (actual) => {
  const real = await actual<typeof import("../../lib/api")>();
  const { mockUrlSignResponse } = await import("../../test/url-sign-fixture");
  return {
    ...real,
    api: async (path: string, init?: { json?: unknown }) => {
      if (path === "/auth/url-sign") return mockUrlSignResponse(init);
      hub.asked.push(path);
      if (path === "/machines") return { machines: hub.machines };
      if (path.endsWith("/desktop")) {
        if (!hub.desktop) throw new real.ApiError(404, "off", {});
        return hub.desktop;
      }
      return { enabled: true, screen_sharing: true };
    },
  };
});
// The video chunk (#6558), so a desktop that advertises the hardware video channel needs no WebCodecs here.
vi.mock("./VideoPicture", () => ({
  probeHere: async () => ({ codecs: ["h264"] }),
  VideoChannel: () => null,
  FallbackLine: () => null,
  MobileDataCard: () => null,
}));
import { ScreenView } from "./ScreenView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const sockets: string[] = [];
class FakeSocket {
  constructor(url: string) {
    sockets.push(url);
  }
  close() {}
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const fire = (type: string, detail?: unknown) => act(() => void rfbs.at(-1)!.dispatchEvent(new CustomEvent(type, { detail })));
const open = async (mid: string) => {
  act(() => root.render(<ScreenView target={{ mid, token: "tok", embedded: false, name: mid, keep: "", unlock: false }} />));
  await flush();
};

beforeEach(() => {
  rfbs.length = 0;
  sockets.length = 0;
  hub.asked.length = 0;
  hub.desktop = null;
  vi.stubGlobal("WebSocket", FakeSocket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("ScreenView on a Linux desktop", () => {
  it("asks the node again and connects to the port it reported", async () => {
    hub.machines = [{ id: "box", name: "Box", home: "/home/me", online: true, desktop: { vnc: true, port: 5900 } }];
    hub.desktop = { vnc: true, port: 5901, version: "RFB 003.008", security_types: [2] };
    await open("box");
    expect(hub.asked).toContain("/machines/box/desktop");
    expect(hub.asked.some((p) => p.endsWith("/computer") || p.endsWith("/browser"))).toBe(false);
    expect(rfbs).toHaveLength(1);
    expect(sockets).toHaveLength(1);
    expect(sockets[0]).toContain("/api/v1/machines/box/ports/5901/connect?sig=v1.test");
    expect(sockets[0]).not.toContain("token=");
    expect(sockets[0]).not.toContain("pair=");
  });

  it("asks only for the password when the server wants no account (VNC Authentication)", async () => {
    hub.machines = [{ id: "box", name: "Box", home: "/home/me", online: true, desktop: { vnc: true } }];
    hub.desktop = { vnc: true, port: 5905, security_types: [2] };
    await open("box");
    fire("credentialsrequired", { types: ["password"] });
    expect(host.querySelector('input[autocomplete="username"]')).toBeNull();
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_signin_title"));
    const password = host.querySelector<HTMLInputElement>('input[type="password"]')!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(password, "secret");
      password.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const submit = host.querySelector<HTMLButtonElement>('form button[type="submit"]')!;
    expect(submit.disabled).toBe(false);
    act(() => host.querySelector("form")!.requestSubmit());
    expect(rfbs.at(-1)!.sent).toEqual([{ username: "", password: "secret" }]);
  });

  it("asks for the account too when the server does (VeNCrypt Plain), guessing it from /home", async () => {
    hub.machines = [{ id: "box", name: "Box", home: "/home/me", online: true, desktop: { vnc: true } }];
    hub.desktop = { vnc: true, port: 5900, security_types: [19] };
    await open("box");
    fire("credentialsrequired", { types: ["username", "password"] });
    expect(host.querySelector<HTMLInputElement>('input[autocomplete="username"]')?.value).toBe("me");
  });

  it("says why there is nothing to connect to", async () => {
    hub.machines = [{ id: "box", name: "Box", online: true, desktop: { vnc: true } }];
    hub.desktop = { vnc: false };
    await open("box");
    expect(rfbs).toHaveLength(0);
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_no_server"));

    act(() => root.unmount());
    root = createRoot(host);
    hub.desktop = { vnc: true, port: 5900, security_types: [18] };
    await open("box");
    expect(rfbs).toHaveLength(0);
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_unsupported"));

    // XVP ahead of VNC Authentication: noVNC would pick XVP, whose target this form never asks for.
    act(() => root.unmount());
    root = createRoot(host);
    hub.desktop = { vnc: true, port: 5900, security_types: [22, 2] };
    await open("box");
    expect(rfbs).toHaveLength(0);
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_unsupported"));

    act(() => root.unmount());
    root = createRoot(host);
    hub.desktop = null;
    await open("box");
    expect(rfbs).toHaveLength(0);
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_off"));
  });

  it("keeps nothing in the app's keychain for a desktop, as its sign-in says (embedded app)", async () => {
    const posted: unknown[] = [];
    vi.stubGlobal("webkit", { messageHandlers: { screen: { postMessage: (m: unknown) => posted.push(m) } } });
    hub.machines = [{ id: "box", name: "Box", home: "/home/me", online: true, desktop: { vnc: true } }];
    hub.desktop = { vnc: true, port: 5900, security_types: [2] };
    act(() => root.render(<ScreenView target={{ mid: "box", token: "tok", embedded: true, name: "box", keep: "phone", unlock: false }} />));
    await flush();
    fire("credentialsrequired", { types: ["password"] });
    const asks = () => posted.filter((m) => typeof m === "object" && m !== null && "credentials" in m);
    // The form straight away: no kept sign-in asked for, and no Remember switch.
    expect(asks()).toEqual([]);
    expect(host.querySelector('input[type="checkbox"]')).toBeNull();
    expect(host.textContent).toContain(t("screen-share-screenview.desktop_signin_hint", { name: "Box" }));
    const password = host.querySelector<HTMLInputElement>('input[type="password"]')!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(password, "secret");
      password.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => host.querySelector("form")!.requestSubmit());
    fire("connect");
    expect(asks()).toEqual([]);
  });

  it("keeps a Mac on its Screen Sharing port", async () => {
    hub.machines = [{ id: "mac", name: "Mac", home: "/Users/me", online: true }];
    await open("mac");
    expect(hub.asked.some((p) => p.endsWith("/desktop"))).toBe(false);
    expect(sockets[0]).toContain("/api/v1/machines/mac/ports/5900/connect");
  });
});

describe("ScreenView on a Windows desktop with the hardware video channel", () => {
  it("binds the video channel to the RFB connection when the desktop advertises screen_video", async () => {
    webVideo.plays = true;
    hub.machines = [{ id: "win", name: "Win", online: true, desktop: { vnc: true, port: 5900 } }];
    hub.desktop = {
      vnc: true,
      port: 5900,
      version: "RFB 003.008",
      security_types: [2],
      screen_video: { version: 1, codecs: ["h264"], permission: "granted" },
    };
    await open("win");
    expect(rfbs).toHaveLength(1);
    expect(sockets[0]).toContain("pair=");
  });

  it("carries no pair for a desktop that advertises no video", async () => {
    webVideo.plays = true;
    hub.machines = [{ id: "box", name: "Box", online: true, desktop: { vnc: true, port: 5900 } }];
    hub.desktop = { vnc: true, port: 5900, version: "RFB 003.008", security_types: [2] };
    await open("box");
    expect(sockets[0]).not.toContain("pair=");
  });
});

// @vitest-environment jsdom
// D7: a `#token=…` address pasted into the address bar of an already open sign-in page changes only the fragment.
// App's hashchange listener must take the token, wipe it from the address bar immediately, and run the same join as
// a link opened at load (success -> Joining/entered; rejection -> the Login page receives the error). The Login view
// itself is stubbed here; its form and error rendering are covered in Login.test.tsx.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const authMock = vi.hoisted(() => ({ openLinkedToken: vi.fn<(token: string) => Promise<void>>() }));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("./lib/auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./lib/auth")>()),
  openLinkedToken: authMock.openLinkedToken,
}));

vi.mock("./views/Login", () => ({
  Login: ({ error = "" }: { error?: string; onDone?: () => void }) => (
    <div data-testid="login-stub">
      <input aria-label="login field" />
      <p role="alert">{error}</p>
    </div>
  ),
}));

import { ApiError } from "./lib/api";
import { t } from "./i18n";
import { App } from "./App";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async (times = 12) => {
  await act(async () => {
    for (let i = 0; i < times; i++) await Promise.resolve();
  });
};

beforeEach(() => {
  authMock.openLinkedToken.mockReset();
  localStorage.clear();
  history.replaceState(null, "", "/");
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response("{}", { headers: { "Content-Type": "application/json" } })),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function pasteHash(hash: string) {
  history.pushState(null, "", `/${hash}`);
  window.dispatchEvent(new HashChangeEvent("hashchange"));
}

describe("address-bar token on the open sign-in page (D7)", () => {
  it("strips the token from the address bar and joins with it", async () => {
    authMock.openLinkedToken.mockReturnValue(new Promise<void>(() => {}));
    await act(async () => root.render(<App />));
    await flush();
    expect(host.querySelector("[data-testid='login-stub']")).not.toBeNull();

    await act(async () => {
      pasteHash("#token=jp_d7example");
    });
    await vi.waitFor(() => expect(authMock.openLinkedToken).toHaveBeenCalledWith("jp_d7example"));
    // the credential is gone from the address bar synchronously, not after the exchange
    expect(location.hash).toBe("");
    expect(location.href).not.toContain("token=");
    // the join is in progress: the full-screen Joining state is shown
    expect(host.textContent).toContain(t("app.joining"));
  });

  it("strips a second pasted token even while the first join is in flight (round-2 finding 1)", async () => {
    authMock.openLinkedToken.mockImplementation(() => new Promise<void>(() => {}));
    await act(async () => root.render(<App />));
    await flush();
    expect(host.querySelector("[data-testid='login-stub']")).not.toBeNull();

    await act(async () => {
      pasteHash("#token=jp_first");
    });
    await vi.waitFor(() => expect(authMock.openLinkedToken).toHaveBeenCalledWith("jp_first"));
    expect(authMock.openLinkedToken).toHaveBeenCalledTimes(1);
    expect(location.href).not.toContain("jp_first");
    expect(host.textContent).toContain(t("app.joining"));

    // A second paste while the first join is still pending: the second token must still be removed from the URL.
    await act(async () => {
      pasteHash("#token=jp_second");
      for (let i = 0; i < 6; i++) await Promise.resolve();
    });
    expect(location.hash).toBe("");
    expect(location.href).not.toContain("jp_first");
    expect(location.href).not.toContain("jp_second");
    // the in-flight guard skips the redundant second join, but the cleanup already happened
    expect(authMock.openLinkedToken).toHaveBeenCalledTimes(1);
  });

  it("passes the link error to the Login page when the hash token is rejected", async () => {
    authMock.openLinkedToken.mockRejectedValueOnce(new ApiError(401, "Unauthorized", {}));
    await act(async () => root.render(<App />));
    await flush();

    await act(async () => {
      pasteHash("#token=jp_bad");
      for (let i = 0; i < 12; i++) await Promise.resolve();
    });

    expect(authMock.openLinkedToken).toHaveBeenCalledWith("jp_bad");
    expect(location.href).not.toContain("token=");
    const alert = host.querySelector("[data-testid='login-stub'] [role='alert']")!;
    expect(alert.textContent).toContain(t("app.link_token_invalid"));
    expect(host.querySelector("[data-testid='login-stub'] input")).not.toBeNull();
  });

  it("leaves a non-token fragment alone and does not join", async () => {
    await act(async () => root.render(<App />));
    await flush();

    await act(async () => {
      pasteHash("#settings-providers");
      for (let i = 0; i < 6; i++) await Promise.resolve();
    });

    expect(authMock.openLinkedToken).not.toHaveBeenCalled();
    expect(location.hash).toBe("#settings-providers");
    expect(host.querySelector("[data-testid='login-stub']")).not.toBeNull();
  });
});

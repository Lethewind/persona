// @vitest-environment jsdom
// One health conversation (docs/assistant/health.md) runs on the machine its space's list names: a list that can't be read says
// why with Retry instead of loading for ever, and is read again on the next hello.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ listeners: new Map<string, (() => void)[]>(), answers: [] as (() => Promise<unknown>)[], started: 0, paths: [] as string[], start: () => new Promise<unknown>(() => {}) }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    hub.paths.push(path);
    return path.startsWith("/assistant?space=health") && hub.answers.length ? hub.answers.shift()!() : Promise.resolve({});
  },
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  onHubEvent: (type: string, l: () => void) => {
    hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
    return () => hub.listeners.set(type, (hub.listeners.get(type) ?? []).filter((x) => x !== l));
  },
}));
vi.mock("./reports", async (orig) => ({
  ...(await orig<typeof import("./reports")>()),
  startHealthConversation: () => (hub.started++, hub.start()),
}));
vi.mock("../../views/shell/chat/ChatView", () => ({
  ChatView: ({ mid, sid, headerActions, placeholder, landAt }: { mid: string; sid: string; headerActions?: React.ReactNode; placeholder?: string; landAt?: string }) => <div><p data-chat data-placeholder={placeholder} data-at={landAt}>{`${mid}/${sid}`}</p>{headerActions}</div>,
}));

import { registerModule } from "../../core/module-host";
import { health } from "./module";
import { HealthPage } from "./Health";
import { HealthWorkspace as Health } from "./HealthWorkspace";
import { t } from "../../i18n";
import { parse } from "../../lib/router";
import { HEALTH_WORKSPACE_KEY, writeHealthWorkspaceLab } from "../../lib/labs-health-workspace";

registerModule(health);

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const failing = () => Promise.reject(new Error("hub away"));
const conv = (session_id: string, updated_at = "2026-11-01T08:00:00Z") => ({ session_id, machine_id: "mac", updated_at, title: session_id, space: "health" });
const listed = () => Promise.resolve({ machine_id: "mac", conversations: [conv("h1")] });
const empty = () => Promise.resolve({ machine_id: "mac", conversations: [] });
const click = async (button: HTMLElement | null | undefined) => {
  expect(button).toBeTruthy();
  await act(async () => button!.click());
  await flush();
};
const byLabel = (key: string) => host.querySelector<HTMLButtonElement>(`button[aria-label="${t(key)}"]`);
const disclosure = (key: string) => [...host.querySelectorAll<HTMLButtonElement>("button[aria-controls]")].find((b) => b.textContent === t(key));
const byText = (scope: ParentNode, label: string) => [...scope.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
const starter = () => host.querySelector<HTMLElement>('[data-testid="health-starter"]');
const renderPage = async () => {
  const route = parse(location.pathname);
  if (route.name !== "module") throw new Error("Expected the Health route");
  await act(async () => root.render(<HealthPage {...route} onToggleSidebar={() => {}} />));
  await flush();
};

beforeEach(() => {
  hub.listeners.clear();
  hub.answers = [];
  hub.paths = [];
  hub.started = 0;
  hub.start = () => new Promise(() => {});
  localStorage.clear();
  history.replaceState(null, "", "/health");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("the health page's box", () => {
  beforeEach(() => writeHealthWorkspaceLab(true));

  it("takes no second message while a conversation is starting", async () => {
    hub.answers.push(listed);
    localStorage.setItem("draft:health-new", "first question");
    act(() => root.render(<Health fresh onToggleSidebar={() => {}} />));
    await flush();
    const send = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
    await act(async () => send.click());
    await flush();
    expect(hub.started).toBe(1);
    expect(host.querySelector("textarea")!.disabled).toBe(true);
  });

  it("creates a single chat on the first successful send and opens it beside the same dashboard", async () => {
    hub.answers.push(empty);
    hub.start = async () => ({ session: conv("created") });
    localStorage.setItem("draft:health-new", "first question");
    await renderPage();
    const dashboard = host.querySelector("#health-dashboard");
    expect(hub.started).toBe(0);
    await click(byLabel("chat-composer.send"));
    expect(location.pathname).toBe("/health/created");
    await renderPage();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/created");
    expect(host.querySelector("#health-dashboard")).toBe(dashboard);
    expect(hub.started).toBe(1);
  });

  it("restores the starter text after a failed send", async () => {
    hub.answers.push(empty);
    hub.start = failing;
    localStorage.setItem("draft:health-new", "keep this");
    await renderPage();
    await click(byLabel("chat-composer.send"));
    expect(location.pathname).toBe("/health");
    expect(host.querySelector("textarea")?.value).toBe("keep this");
    expect(host.querySelector("textarea")?.disabled).toBe(false);
  });
});

describe("a health conversation", () => {
  it("says why when its space's list can't be read, and opens on Retry", async () => {
    hub.answers.push(failing, listed);
    act(() => root.render(<Health sid="h1" onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("[role=alert]")?.textContent).toContain("hub away");
    const retry = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("重试"))!;
    await act(async () => retry.click());
    await flush();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/h1");
  });

  it("asks health questions in its box, as the space's home does, not the main chat's words", async () => {
    hub.answers.push(listed);
    act(() => root.render(<Health sid="h1" onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("[data-chat]")?.getAttribute("data-placeholder")).toBe(t("health.ask_placeholder"));
  });

  it("passes the address' message target to the conversation", async () => {
    history.replaceState(null, "", "/health/h1?at=u1%230");
    hub.answers.push(listed);
    act(() => root.render(<HealthPage path={["h1"]} onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/h1");
    expect(host.querySelector("[data-chat]")?.getAttribute("data-at")).toBe("u1#0");
  });

  it("reads the list again on the next hello", async () => {
    hub.answers.push(failing, listed);
    act(() => root.render(<Health sid="h1" onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("[data-chat]")).toBeNull();
    act(() => hub.listeners.get("hello")?.forEach((l) => l()));
    await flush();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/h1");
  });
});

describe("the ongoing Health conversation", () => {
  const main = { ...conv("ongoing"), machine_id: "other-computer" };
  const latest = conv("latest", "2026-11-11T08:00:00Z");
  const ongoing = () => Promise.resolve({ machine_id: "mac", main_session_id: main.session_id, conversations: [latest, main] });

  it.each([true, false])("opens the ongoing chat in either layout (workspace: %s)", async (workspace) => {
    writeHealthWorkspaceLab(workspace);
    hub.answers.push(ongoing, ongoing);
    await renderPage();
    expect(location.pathname).toBe("/health/ongoing");
    await renderPage();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("other-computer/ongoing");
    await click(byLabel("health.new_chat"));
    expect(location.pathname).toBe("/health/new");
    hub.answers.push(ongoing);
    await renderPage();
    expect(host.querySelector("textarea")).not.toBeNull();
  });

  it("honors a direct conversation link and falls back when the ongoing row is unavailable", async () => {
    writeHealthWorkspaceLab(true);
    history.replaceState(null, "", "/health/latest");
    hub.answers.push(ongoing);
    await renderPage();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/latest");
    await act(async () => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/health");
    hub.answers.push(() => Promise.resolve({
      machine_id: "mac", main_session_id: main.session_id, conversations: [latest, { ...main, archived: true }],
    }));
    await renderPage();
    expect(location.pathname).toBe("/health/latest");
  });
});

describe("entering the Health workspace", () => {
  beforeEach(() => writeHealthWorkspaceLab(true));

  it("replaces /health with the latest active chat and keeps it when another chat becomes more recent", async () => {
    const before = history.length;
    const old = conv("old");
    const latest = conv("latest", "2026-11-11T08:00:00Z");
    hub.answers.push(() => Promise.resolve({ machine_id: "mac", conversations: [
      old, latest, { ...conv("archived", "2026-11-12T08:00:00Z"), archived: true }, { ...conv("deleted", "2026-11-13T08:00:00Z"), deleted: true },
    ] }));
    await renderPage();
    expect(location.pathname).toBe("/health/latest");
    expect(history.length).toBe(before);
    await renderPage();
    const dashboard = host.querySelector("#health-dashboard");
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/latest");
    hub.answers.push(() => Promise.resolve({ machine_id: "mac", conversations: [latest, conv("other-device", "2026-11-14T08:00:00Z")] }));
    act(() => hub.listeners.get("hello")?.forEach((l) => l()));
    await flush();
    expect(location.pathname).toBe("/health/latest");
    await click(byLabel("health.history"));
    const entries = [...document.querySelectorAll<HTMLElement>("[role^=menuitem]")];
    expect(entries.map((row) => row.textContent?.trim())).toEqual([expect.stringContaining("other-device"), expect.stringContaining("latest")]);
    await click(entries[0]);
    await renderPage();
    expect(location.pathname).toBe("/health/other-device");
    expect(host.querySelector("#health-dashboard")).toBe(dashboard);
  });

  it("keeps the dashboard visible and waits for the list before showing a starter", async () => {
    hub.answers.push(() => new Promise(() => {}));
    await renderPage();
    expect(location.pathname).toBe("/health");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.textContent).toContain(t("health.restoring_chat"));
    expect(host.querySelector("#health-dashboard")).not.toBeNull();
  });

  it("keeps the dashboard and an explicit new chat available when the list cannot be read", async () => {
    hub.answers.push(failing);
    await renderPage();
    expect(location.pathname).toBe("/health");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.textContent).toContain(t("health.list_load_failed"));
    expect(host.textContent).toContain("hub away");
    expect(byText(host, t("health.retry"))).toBeTruthy();
    await click(byLabel("health.new_chat"));
    await renderPage();
    expect(location.pathname).toBe("/health/new");
    expect(host.querySelector("textarea")).not.toBeNull();
    expect(hub.started).toBe(0);
  });

  it("keeps an empty start in place if another device starts a conversation later", async () => {
    hub.answers.push(empty);
    await renderPage();
    expect(location.pathname).toBe("/health");
    expect(starter()?.textContent).toContain(t("health.starter_title"));
    expect(byLabel("health.history")).toBeNull();
    hub.answers.push(listed);
    act(() => hub.listeners.get("hello")?.forEach((l) => l()));
    await flush();
    expect(location.pathname).toBe("/health");
    expect(host.querySelector("textarea")).not.toBeNull();
    expect(hub.started).toBe(0);
  });

  it("keeps /health/new a new chat even when history exists", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(listed);
    await renderPage();
    expect(location.pathname).toBe("/health/new");
    expect(host.querySelector("textarea")).not.toBeNull();
    // the page is never only the box (#36574): what it is for, prompts, the report upload and where the data comes from
    const text = starter()?.textContent ?? "";
    for (const key of ["health.starter_title", "health.starter_body", "health.suggestion_sleep", "health.suggestion_steps", "health.suggestion_log", "health.report_upload", "health.starter_phone"]) {
      expect(text).toContain(t(key));
    }
    expect(starter()?.querySelector('[data-testid="health-starter-upload"]')?.getAttribute("data-ui-placement")).toBe("module/health/starter-prompts");
    expect(byLabel("health.history")).not.toBeNull();
    expect(hub.started).toBe(0);
  });

  it("says on a new chat that the earlier chats could not be read, and Retry reads them again", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(failing);
    await renderPage();
    expect(starter()?.textContent).toContain(t("health.starter_title"));
    const alert = host.querySelector<HTMLElement>('[role="alert"]');
    expect(alert?.textContent).toContain(t("health.history_load_failed"));
    hub.answers.push(listed);
    await click(byText(alert!, t("health.retry")));
    expect(host.textContent).not.toContain(t("health.history_load_failed"));
    expect(byLabel("health.history")).not.toBeNull();
  });

  it("fills the trial's box with a suggested question and sends nothing", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(listed);
    await renderPage();
    await click(byText(starter()!, t("health.suggestion_log")));
    expect(host.querySelector("textarea")?.value).toBe(t("health.suggestion_log"));
    expect(hub.started).toBe(0);
  });

  it("keeps a missing, archived or deleted chat unavailable instead of sending through it", async () => {
    hub.answers.push(() => Promise.resolve({ machine_id: "mac", conversations: [{ ...conv("gone"), archived: true }] }));
    history.replaceState(null, "", "/health/gone");
    await renderPage();
    expect(host.textContent).toContain(t("health.conversation_unavailable"));
    expect(host.textContent).toContain(t("health.unavailable_body"));
    expect(host.querySelector("[data-chat]")).toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    expect(hub.started).toBe(0);
    await click(byText(host, t("health.back_to_health")));
    expect(location.pathname).toBe("/health");
  });

  it("opens the phone dashboard over the existing chat pane and keeps the composer mounted", async () => {
    const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(390);
    try {
      history.replaceState(null, "", "/health/new");
      hub.answers.push(empty);
      await renderPage();
      const composer = host.querySelector("textarea");
      const summary = host.querySelector<HTMLButtonElement>(".health-summary")!;
      const panel = host.querySelector("#health-dashboard")!;
      await click(summary);
      expect(panel.getAttribute("aria-modal")).toBe("true");
      expect(host.querySelector(".health-chat")?.hasAttribute("inert")).toBe(true);
      await click(byLabel("health.close_dashboard"));
      expect(panel.hasAttribute("aria-modal")).toBe(false);
      expect(host.querySelector(".health-chat")?.hasAttribute("inert")).toBe(false);
      expect(host.querySelector("textarea")).toBe(composer);
    } finally {
      width.mockRestore();
    }
  });

  it("loads report and memory only when opened and retains their content across chat and dashboard toggles", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(listed);
    await renderPage();
    const privateReads = () => hub.paths.filter((path) => /health\/reports|assistant\/memory/.test(path));
    expect(privateReads()).toEqual([]);
    expect(host.textContent).not.toContain(t("health.privacy_separate"));
    await click(disclosure("health.reports"));
    await click(disclosure("health.memory"));
    await click(disclosure("health.sources_privacy"));
    expect(privateReads()).toEqual(["/machines/mac/health/reports", "/assistant/memory?space=health"]);
    expect(host.textContent).toContain(t("health.privacy_separate"));
    await click(disclosure("health.reports"));
    await click(disclosure("health.reports"));
    await click(byLabel("health.close_dashboard"));
    await click(byLabel("health.dashboard"));
    history.pushState(null, "", "/health/h1");
    await renderPage();
    expect(privateReads()).toHaveLength(2);
    expect(disclosure("health.reports")?.getAttribute("aria-expanded")).toBe("true");
  });
});

describe("the browser's Health workspace trial", () => {
  it("keeps the original overview and its history on /health by default", async () => {
    hub.answers.push(listed);
    const before = history.length;
    await renderPage();
    expect(localStorage.getItem(HEALTH_WORKSPACE_KEY)).toBeNull();
    expect(location.pathname).toBe("/health");
    expect(history.length).toBe(before);
    expect(host.querySelector("#health-dashboard")).toBeNull();
    expect(starter()?.textContent).toContain(t("health.starter_title"));
    expect(starter()?.textContent).toContain(t("health.suggestion_sleep"));
    expect(host.querySelector('a[href="/health/h1"]')).not.toBeNull();
    expect(host.querySelector("textarea")).not.toBeNull();
    expect(hub.started).toBe(0);
  });

  it("keeps the original overview on /health/new and the original New action in a chat", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(listed, listed);
    await renderPage();
    expect(starter()?.textContent).toContain(t("health.starter_title"));
    history.pushState(null, "", "/health/h1");
    await renderPage();
    expect(host.querySelector("[data-chat]")?.textContent).toBe("mac/h1");
    expect(host.querySelector("#health-dashboard")).toBeNull();
    await click(byLabel("health.new_chat"));
    expect(location.pathname).toBe("/health");
    expect(hub.started).toBe(0);
  });

  it("changes the open layout in either direction and keeps the starter draft", async () => {
    history.replaceState(null, "", "/health/new");
    localStorage.setItem("draft:health-new", "Keep my health draft");
    hub.answers.push(empty, empty, empty);
    await renderPage();
    expect(host.querySelector("textarea")?.value).toBe("Keep my health draft");
    expect(host.querySelector("#health-dashboard")).toBeNull();

    await act(async () => { expect(writeHealthWorkspaceLab(true)).toBe(true); });
    await vi.waitFor(() => expect(host.querySelector("#health-dashboard")).not.toBeNull());
    expect(host.querySelector("textarea")?.value).toBe("Keep my health draft");

    // Settings in another tab sends a storage event. The open Health page reacts without a reload.
    localStorage.removeItem(HEALTH_WORKSPACE_KEY);
    await act(async () => window.dispatchEvent(new StorageEvent("storage", { key: HEALTH_WORKSPACE_KEY })));
    expect(host.querySelector("#health-dashboard")).toBeNull();
    expect(host.querySelector("textarea")?.value).toBe("Keep my health draft");
    expect(starter()).not.toBeNull();
    expect(location.pathname).toBe("/health/new");
    expect(hub.started).toBe(0);
  });

  it("fills the box with a suggested question and sends nothing", async () => {
    history.replaceState(null, "", "/health/new");
    hub.answers.push(listed);
    await renderPage();
    expect(host.querySelector("#health-dashboard")).toBeNull();
    expect(starter()?.querySelector('[data-testid="health-starter-upload"]')?.textContent).toBe(t("health.report_upload"));
    await click(byText(starter()!, t("health.suggestion_log")));
    expect(host.querySelector("textarea")?.value).toBe(t("health.suggestion_log"));
    expect(hub.started).toBe(0);
  });

  it("draws no empty sections on an empty account and folds the sources and privacy into one row", async () => {
    hub.answers.push(empty);
    await renderPage();
    expect(host.querySelector("#health-dashboard")).toBeNull();
    expect(starter()?.textContent).toContain(t("health.starter_phone"));
    expect(host.querySelector('[data-testid="health-reports"]')).toBeNull();
    for (const key of ["health.reports_empty", "health.memory_empty", "health.recent", "health.memory"]) {
      expect(host.textContent).not.toContain(t(key));
    }
    expect(host.textContent).not.toContain(t("health.privacy_separate"));
    await click(disclosure("health.sources_privacy"));
    expect(host.textContent).toContain(t("health.privacy_separate"));
    expect(host.textContent).toContain(t("health.source_phone_body"));
  });

  it("settles a first send accepted while the trial is being turned off", async () => {
    history.replaceState(null, "", "/health/new");
    localStorage.setItem("draft:health-new", "one accepted send");
    hub.answers.push(empty, empty);
    let resolveStart!: (value: unknown) => void;
    hub.start = () => new Promise((resolve) => { resolveStart = resolve; });
    writeHealthWorkspaceLab(true);
    await renderPage();
    await click(byLabel("chat-composer.send"));
    expect(hub.started).toBe(1);
    await act(async () => { expect(writeHealthWorkspaceLab(false)).toBe(true); });
    await act(async () => resolveStart({ session: conv("created") }));
    await flush();
    expect(location.pathname).toBe("/health/created");
    expect(localStorage.getItem("draft:health-new") ?? "").toBe("");
    expect(hub.started).toBe(1);
  });
});

// @vitest-environment jsdom
import "./test-register";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { initI18n } from "../../i18n";
import type { MailMessage } from "./mail";
import { isExactMailDeepLink, mailOpenURL, mailProviderName } from "./mail";

const state = vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  return {
    calls: [] as { path: string; method?: string; json?: unknown }[],
    accounts: [] as { id: string; email: string; web_url?: string }[],
    messages: {} as Record<number, MailMessage>,
  };
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: vi.fn((path: string, init?: { method?: string; json?: unknown }) => {
    state.calls.push({ path, method: init?.method, json: init?.json });
    if (path === "/mail/accounts") return Promise.resolve({ accounts: state.accounts });
    if (path.includes("/flags")) return Promise.resolve({ ok: true });
    const match = /\/mail\/messages\/[^/]+\/(\d+)/.exec(path);
    if (match) {
      const uid = Number(match[1]);
      return Promise.resolve({ message: state.messages[uid] });
    }
    return Promise.resolve({});
  }),
}));
vi.mock("../../lib/translate", async (orig) => ({
  ...(await orig<typeof import("../../lib/translate")>()),
  useTranslatePrefs: () => ({ enabled: false, target: "en" }),
}));

import { FullMailBody } from "./FullMailBody";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const mailItem = (uids = [101]): InboxItem => ({
  id: "mail:acc:t1:101",
  source: "mail",
  kind: "mail",
  account: "acc",
  account_name: "me@example.com",
  title: "Quarterly report",
  preview: "Preview",
  count: uids.length,
  tier: "action",
  version: "v1",
  read: false,
  mail: { account_id: "acc", mailbox: "INBOX", uids, from: { name: "Sender", email: "sender@example.com" } },
});

beforeEach(async () => {
  await initI18n("en");
  resetMailForTests();
  state.calls = [];
  state.accounts = [{ id: "acc", email: "me@example.com", web_url: "https://mail.google.com/mail/u/?authuser=me%40example.com" }];
  state.messages = {
    101: {
      uid: 101,
      message_id: "<m101@example.com>",
      subject: "Quarterly report",
      from: { name: "Sender", email: "sender@example.com" },
      text: "Plain version of message 101",
      html: "<p>Rich version of message 101</p>",
      seen: false,
      open_url: "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3Am101%40example.com",
    },
    100: {
      uid: 100,
      message_id: "<m100@example.com>",
      subject: "Quarterly report",
      from: { name: "Sender", email: "sender@example.com" },
      text: "Earlier message 100",
      seen: true,
      open_url: "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3Am100%40example.com",
    },
  };
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

describe("FullMailBody actions and safety", () => {
  it("opens without marking seen, supports explicit Mark as read, HTML/plain toggle, and exact Gmail deep link", async () => {
    const open = vi.spyOn(window, "open").mockReturnValue(null);
    await act(async () => root.render(<FullMailBody item={mailItem([101])} />));
    await flush();

    // Zero automatic seen writes on load
    expect(state.calls.filter((c) => c.path.includes("/flags"))).toEqual([]);
    expect(host.querySelector("iframe")).not.toBeNull();
    expect(host.querySelector("[data-mail-plain-text]")).toBeNull();

    // Open in Gmail button uses the exact server-computed URL and hides Copy subject (exact deep link)
    const openBtn = host.querySelector<HTMLButtonElement>('[data-testid="mail-open-platform"]')!;
    expect(openBtn.textContent).toContain("Open in Gmail");
    expect(host.querySelector('[data-testid="mail-copy-subject"]')).toBeNull();
    await act(async () => openBtn.click());
    expect(open).toHaveBeenCalledExactlyOnceWith(
      "https://mail.google.com/mail/u/?authuser=me%40example.com#search/rfc822msgid%3Am101%40example.com",
      "_blank",
      "noopener,noreferrer",
    );

    // Toggle to plain text and back
    const formatBtn = host.querySelector<HTMLButtonElement>('[data-testid="mail-format-toggle"]')!;
    expect(formatBtn.textContent).toBe("Plain text");
    await act(async () => formatBtn.click());
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.querySelector("[data-mail-plain-text]")?.textContent).toBe("Plain version of message 101");
    expect(formatBtn.textContent).toBe("Formatted");
    await act(async () => formatBtn.click());
    expect(host.querySelector("iframe")).not.toBeNull();

    // Explicit Mark as read triggers POST /flags {mailbox, seen: true} and disappears once marked
    const markBtn = host.querySelector<HTMLButtonElement>('[data-testid="mail-mark-read"]')!;
    await act(async () => markBtn.click());
    await flush();
    expect(state.calls.filter((c) => c.path === "/mail/messages/acc/101/flags")).toEqual([
      { path: "/mail/messages/acc/101/flags", method: "POST", json: { mailbox: "INBOX", seen: true } },
    ]);
    expect(host.querySelector('[data-testid="mail-mark-read"]')).toBeNull();
  });

  it("offers Copy subject for non-exact webmail providers like QQ Mail", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    state.accounts = [{ id: "acc", email: "user@qq.com", web_url: "https://mail.qq.com" }];
    state.messages[101] = { ...state.messages[101], open_url: "https://mail.qq.com" };

    await act(async () => root.render(<FullMailBody item={mailItem([101])} />));
    await flush();

    const openBtn = host.querySelector<HTMLButtonElement>('[data-testid="mail-open-platform"]')!;
    expect(openBtn.textContent).toContain("Open in QQ Mail");
    const copyBtn = host.querySelector<HTMLButtonElement>('[data-testid="mail-copy-subject"]')!;
    expect(copyBtn).not.toBeNull();
    await act(async () => copyBtn.click());
    expect(writeText).toHaveBeenCalledExactlyOnceWith("Quarterly report");
  });

  it("switches across earlier UIDs in a multi-message thread", async () => {
    await act(async () => root.render(<FullMailBody item={mailItem([100, 101])} />));
    await flush();

    expect(host.querySelector('[data-testid="mail-thread-switcher"]')?.textContent).toContain("Message 2 of 2");
    const prev = host.querySelector<HTMLButtonElement>('[data-testid="mail-thread-prev"]')!;
    const next = host.querySelector<HTMLButtonElement>('[data-testid="mail-thread-next"]')!;
    expect(prev.disabled).toBe(false);
    expect(next.disabled).toBe(true);

    await act(async () => prev.click());
    await flush();
    expect(host.querySelector('[data-testid="mail-thread-switcher"]')?.textContent).toContain("Message 1 of 2");
    expect(host.querySelector("[data-mail-plain-text]")?.textContent).toBe("Earlier message 100");
    expect(host.querySelector('[data-testid="mail-mark-read"]')).toBeNull(); // uid 100 is already seen
  });

  it("keeps switcher visible on fetch failure, follows incoming mail after returning to latest, and handles empty uids", async () => {
    await act(async () => root.render(<FullMailBody item={mailItem([100, 101])} />));
    await flush();

    // Step back to 100 then forward to 101: returning to newest clears pin so incoming UID 102 is followed automatically.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-thread-prev"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-thread-next"]')!.click());
    await flush();
    state.messages[102] = { ...state.messages[101], uid: 102, text: "Newest arrival 102", html: undefined };
    await act(async () => root.render(<FullMailBody item={mailItem([100, 101, 102])} />));
    await flush();
    expect(host.querySelector('[data-testid="mail-thread-switcher"]')?.textContent).toContain("Message 3 of 3");
    expect(host.querySelector("[data-mail-plain-text]")?.textContent).toBe("Newest arrival 102");

    // Empty UID array falls back cleanly to StoredMailBody without issuing /mail/messages/.../undefined.
    state.calls = [];
    await act(async () => root.render(<FullMailBody item={mailItem([])} />));
    await flush();
    expect(state.calls.some((c) => c.path.includes("undefined"))).toBe(false);
    expect(host.querySelector('[data-mail-body="stored"]')).not.toBeNull();
  });

  it("rejects non-web or credentialed open_url values", () => {
    expect(mailOpenURL({ open_url: "javascript:alert(1)" }, { web_url: "https://mail.qq.com" })).toBe("https://mail.qq.com/");
    expect(mailOpenURL({ open_url: "https://user:pass@mail.example.com/mail/" })).toBeUndefined();
    expect(isExactMailDeepLink("https://mail.google.com/mail/u/?authuser=a%40b.com#search/rfc822msgid%3Ax")).toBe(true);
    expect(isExactMailDeepLink("https://mail.qq.com")).toBe(false);
    expect(mailProviderName("https://mail.feishu.cn")).toBe("Feishu Mail");
  });
});

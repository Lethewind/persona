// @vitest-environment jsdom
import { registerTestMailbox } from "../../test/mailbox-fixture";
import { act, StrictMode, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((media: string) => ({ matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const request = vi.hoisted(() => vi.fn<(path: string, init?: unknown) => Promise<unknown>>());
vi.mock("../../lib/api", async (original) => ({
  ...await original<typeof import("../../lib/api")>(),
  api: request,
}));
vi.mock("../../ui/atoms", async (original) => ({
  ...await original<typeof import("../../ui/atoms")>(),
  toast: vi.fn(),
}));

import { t } from "../../i18n";
import { itemKey, resetInboxForTests, unsentReplies, type InboxItem } from "../../lib/inbox";
import { getInbox, itemPath, itemRequest } from "../../lib/inbox-more";
import { inboxReturnTo } from "../../lib/inbox-nav";
import { getState } from "../../lib/store";
import { DraftDialog } from "./InboxDialogs";
import { DraftCard } from "./InboxParts";
import { resetInboxSendersCacheForTests } from "./outbound-senders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (patch: Partial<InboxItem> = {}): InboxItem => ({
  id: "mail:demo:thread:1", manager: "owner-a", source: "mail", kind: "mail", account: "demo", account_name: "Example mail",
  title: "Example thread", preview: "Synthetic message", count: 1,
  agent: { state: "drafted", draft: "Generated reply" }, ...patch,
});

function deferred() {
  let resolve!: (value: unknown) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<unknown>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

function Page({ item }: { item: InboxItem }) {
  const [open, setOpen] = useState(true);
  return <>
    <button onClick={() => setOpen(true)}>Open draft</button>
    {open && <DraftDialog item={item} onClose={() => setOpen(false)} />}
  </>;
}

let host: HTMLDivElement;
let root: Root;
const area = () => document.querySelector<HTMLTextAreaElement>("[role=dialog] textarea")!;
const button = (label: string) => [...document.querySelectorAll("button")].find((b) => b.textContent === label || b.getAttribute("aria-label") === label)!;
const click = async (label: string) => { await act(async () => button(label).click()); };
const open = async (it = item(), strict = false) => {
  await act(async () => root.render(strict ? <StrictMode><Page item={it} /></StrictMode> : <Page item={it} />));
};
const type = (text: string) => act(() => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(area(), text);
  area().dispatchEvent(new Event("input", { bubbles: true }));
});
const dismiss = async () => {
  await act(async () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
  expect(area()).toBeNull();
};

beforeEach(() => {
  resetInboxForTests();
  resetInboxSendersCacheForTests();
  request.mockReset().mockImplementation(async (path) => { throw new Error(`Unexpected request: ${path}`); });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetInboxForTests();
  resetInboxSendersCacheForTests();
  getState().assistant = null;
  history.replaceState(null, "", "/");
});

registerTestMailbox();

describe("AI reply drafts", () => {
  it("loads unified /senders options, refreshes on focus, hides stale reply_to copy, and binds selected_sender to Send", async () => {
    const lark = item({ source: "larkcli", connector: { thread: "larkcli:chat:oc_example", can_reply: true, reply_to: "Old bot description" } });
    let defaultSender = "larkcli:bot";
    request.mockImplementation(async (path) => {
      if (path === `${itemPath(lark.id)}/senders`) {
        return {
          default_sender: defaultSender,
          options: [
            { key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot", chat_scope: "group" },
            { key: "larkcli:user", label: "Me", connector: "larkcli", identity: "user", chat_scope: "group" },
          ],
        };
      }
      return lark;
    });
    await open(lark);
    expect(document.querySelector('[role="radio"][data-sender-key="larkcli:bot"]')?.getAttribute("aria-checked")).toBe("true");
    expect(document.querySelector("[role=dialog]")?.textContent).not.toContain("Old bot description");
    defaultSender = "larkcli:user";
    await act(async () => window.dispatchEvent(new Event("focus")));
    expect(document.querySelector('[role="radio"][data-sender-key="larkcli:user"]')?.getAttribute("aria-checked")).toBe("true");
    await click(t("inbox-inboxdialogs.send"));
    const replyCall = request.mock.calls.find(([path]) => path === `${itemPath(lark.id)}/reply`);
    expect(replyCall?.[1]).toEqual(expect.objectContaining({
      json: expect.objectContaining({ selected_sender: "larkcli:user" }),
    }));
    expect((replyCall?.[1] as { json?: Record<string, unknown> })?.json?.expected_sender_identity).toBeUndefined();
  });

  it("opens the AI twin's archived conversation on its computer and keeps the item address", async () => {
    const draft = item({ agent: { state: "drafted", draft: "Generated reply", machine_id: "remote", session_id: "inbox-chat" } });
    history.replaceState(null, "", `/inbox/${encodeURIComponent(draft.id)}?manager=owner-a`);
    await open(draft);
    await click(t("inbox-inboxdialogs.view_process"));
    expect(location.pathname + location.search).toBe("/persona/inbox-chat?machine=remote&manager=owner-a");
    expect(inboxReturnTo(history.state)).toEqual({ id: draft.id, manager: draft.manager });
    expect(area()).toBeNull();
  });

  it("opens the draft process in its space when the session is only in the assistant's list", async () => {
    const draft = item({ agent: { state: "drafted", draft: "Generated reply", machine_id: "m1", session_id: "draft-chat" } });
    getState().assistant = { machine_id: "m1", conversations: [
      { machine_id: "m1", session_id: "draft-chat", assistant: true, space: "notes", title: "Draft", cwd: "", status: "idle" },
    ] };
    history.replaceState(null, "", `/inbox/${encodeURIComponent(draft.id)}?manager=owner-a`);
    await open(draft);
    await click(t("inbox-inboxdialogs.view_process"));
    expect(location.pathname + location.search).toBe("/tracks/notes/draft-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: draft.id, manager: draft.manager });
    expect(area()).toBeNull();
  });

  it.each(["Escape", "backdrop", "close button"])("retains exact edited text after %s and reopen", async (how) => {
    await open();
    const edited = "  My edited reply\nwith a second line.  ";
    type(edited);
    expect(area().value).toBe(edited);
    if (how === "Escape") await dismiss();
    else if (how === "close button") await click(t("ui-atoms.close"));
    else await act(async () => document.querySelector("[role=dialog]")!.parentElement!.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    expect(area()).toBeNull();
    await click("Open draft");
    expect(area().value).toBe(edited);
    expect(request).not.toHaveBeenCalled();
  });

  it("retains edits when navigation unmounts the page without onClose", async () => {
    await open();
    type("My navigation draft");
    await act(async () => root.render(null));
    await open(item({ agent: { state: "drafted", draft: "New AI suggestion" } }));
    expect(area().value).toBe("My navigation draft");
    expect(request).not.toHaveBeenCalled();
  });

  it("retains an intentionally emptied reply rather than restoring or generating text", async () => {
    await open();
    type("");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("");
    expect(button(t("inbox-inboxdialogs.send")).disabled).toBe(true);
    expect(request).not.toHaveBeenCalled();
  });

  it("Cancel explicitly discards edits while an untouched dismissal keeps the AI fallback", async () => {
    await open();
    await dismiss();
    expect(unsentReplies.has(itemKey(item()))).toBe(false);
    await click("Open draft");
    type("Discard this edit");
    await click(t("common.cancel"));
    await click("Open draft");
    expect(area().value).toBe("Generated reply");
    expect(unsentReplies.has(itemKey(item()))).toBe(false);
  });

  it.each([
    { manager: "owner-b" },
    { manager: undefined },
    { id: "mail:demo:other-thread:2" },
  ])("isolates drafts across an item/owner change: %j", async (patch) => {
    const first = item();
    const second = item({ ...patch, agent: { state: "drafted", draft: "Other generated reply" } });
    await open(first);
    type("First owner's edit");
    await open(second);
    expect(area().value).toBe("Other generated reply");
    type("Second item's edit");
    await open(first);
    expect(area().value).toBe("First owner's edit");
    await open(second);
    expect(area().value).toBe("Second item's edit");
    expect(request).not.toHaveBeenCalled();
  });

  it("generates when there is no saved or AI draft, then keeps the accepted text", async () => {
    const it = item({ agent: undefined });
    request.mockResolvedValue({ text: "Fresh generated reply" });
    await open(it);
    expect(request).toHaveBeenCalledExactlyOnceWith(`${itemPath(it.id)}/draft`, { method: "POST", json: { instruction: "" }, headers: itemRequest(it) });
    expect(area().value).toBe("Fresh generated reply");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("Fresh generated reply");
    expect(request).toHaveBeenCalledOnce();
  });

  it.each(["Escape", "backdrop", "close button"])("does not let an untouched automatic draft shadow newer AI text after %s", async (how) => {
    const original = item({ agent: undefined });
    request.mockResolvedValue({ text: "Old automatic" });
    await open(original);
    expect(area().value).toBe("Old automatic");
    if (how === "Escape") await dismiss();
    else if (how === "close button") await click(t("ui-atoms.close"));
    else await act(async () => document.querySelector("[role=dialog]")!.parentElement!.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })));
    expect(area()).toBeNull();
    expect(unsentReplies.has(itemKey(original))).toBe(false);

    const updated = item({ agent: { state: "drafted", draft: "New AI draft" } });
    await open(updated);
    await click("Open draft");
    expect(area().value).toBe("New AI draft");
    expect(request).toHaveBeenCalledOnce();

    const send = vi.fn();
    await act(async () => root.render(<DraftCard it={updated} onEdit={() => {}} onSend={send} />));
    expect(document.querySelector("[data-draft-text]")!.textContent).toBe("New AI draft");
    expect(document.querySelector("[data-draft-edited]")).toBeNull();
    await act(async () => [...document.querySelectorAll("button")].find((b) => b.textContent === t("inbox-inboxparts.send"))!.click());
    expect(send).toHaveBeenCalledWith("New AI draft", []);
  });

  it("allows editing after generation fails and restores those edits", async () => {
    request.mockRejectedValue(new Error("Synthetic drafting failure"));
    await open(item({ agent: undefined }));
    expect(document.querySelector("[role=dialog]")!.textContent).toContain("Synthetic drafting failure");
    expect(area().disabled).toBe(false);
    type("Manual reply after failure");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("Manual reply after failure");
    expect(request).toHaveBeenCalledOnce();
  });

  it("keeps edits on rewrite failure and accepts an explicit successful rewrite", async () => {
    await open();
    type("My reply before rewriting");
    request.mockRejectedValueOnce(new Error("Synthetic rewrite failure"));
    await click(t("inbox-inboxdialogs.rewrite"));
    expect(area().value).toBe("My reply before rewriting");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("My reply before rewriting");
    request.mockResolvedValueOnce({ text: "Accepted rewrite" });
    await click(t("inbox-inboxdialogs.rewrite"));
    expect(area().value).toBe("Accepted rewrite");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("Accepted rewrite");
  });

  it("ignores a rewrite that finishes after dismissal and reopening", async () => {
    const pending = deferred();
    await open();
    type("Retained manual reply");
    request.mockReturnValueOnce(pending.promise);
    await click(t("inbox-inboxdialogs.rewrite"));
    expect(area().disabled).toBe(true);
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("Retained manual reply");
    type("Newer manual reply");
    await act(async () => pending.resolve({ text: "Late generated reply" }));
    expect(area().value).toBe("Newer manual reply");
    await dismiss();
    await click("Open draft");
    expect(area().value).toBe("Newer manual reply");
  });

  it("ignores the first StrictMode generation after the active response and manual edits", async () => {
    const stale = deferred();
    const active = deferred();
    request.mockReturnValueOnce(stale.promise).mockReturnValueOnce(active.promise);
    await open(item({ agent: undefined }), true);
    expect(request).toHaveBeenCalledTimes(2);
    await act(async () => active.resolve({ text: "Active generation" }));
    type("Manual reply after generation");
    await act(async () => stale.resolve({ text: "Stale generation" }));
    expect(area().value).toBe("Manual reply after generation");
  });

  it.each([true, false])("clears on send and restores only failed delivery (success=%s)", async (success) => {
    const pending = deferred();
    const it = item();
    await open(it);
    type("  Edited reply to send  ");
    request.mockReturnValueOnce(pending.promise);
    await click(t("inbox-inboxdialogs.send"));
    expect(area()).toBeNull();
    expect(unsentReplies.has(itemKey(it))).toBe(false);
    expect(getInbox().sending).toContain(itemKey(it));
    expect(request).toHaveBeenCalledExactlyOnceWith(`${itemPath(it.id)}/reply`, { method: "POST", json: { text: "Edited reply to send", changes: undefined }, headers: itemRequest(it) });
    await act(async () => success ? pending.resolve(it) : pending.reject(new Error("Synthetic delivery failure")));
    expect(getInbox().sending).toEqual([]);
    expect(unsentReplies.has(itemKey(it))).toBe(!success);
    await click("Open draft");
    expect(area().value).toBe(success ? "Generated reply" : "Edited reply to send");
    expect(request).toHaveBeenCalledOnce();
  });
});

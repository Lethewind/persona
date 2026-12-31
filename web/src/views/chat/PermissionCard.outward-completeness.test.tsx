// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setConfirmationEnabled } from "../../lib/approval-confirmation";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { resetChatTapGuardForTest } from "./card-tap-guard";
import { InteractionCard } from "./Interactions";

const api = vi.hoisted(() => ({ calls: [] as Array<Record<string, unknown>> }));
vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: vi.fn(async (_path: string, init: { json: Record<string, unknown> }) => {
    api.calls.push(init.json);
    return {};
  }),
}));
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const base: Interaction = {
  id: "ix_outbound", machine_id: "m", session_id: "s", kind: "permission", tool_name: "message_send",
  summary: "Send note to Ops", outward_write: true, no_hand_back: true,
};

function show(overrides: Partial<Interaction> = {}) {
  const ix = { ...base, ...overrides };
  Object.assign(getState(), {
    interactions: [ix], answered: {},
    sessions: { m: [{ machine_id: "m", session_id: "s", capabilities: { approve: true } } as Session] },
  });
  act(() => root.render(<InteractionCard ix={ix} />));
  return ix;
}

const allowButton = () => host.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
const bodyBlock = () => host.querySelector<HTMLElement>("[data-message-preview-body]");
const flush = async () => { for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); }); };

beforeEach(() => {
  api.calls.length = 0;
  resetChatTapGuardForTest();
  setConfirmationEnabled(false);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); setConfirmationEnabled(true); });

describe("outbound message completeness on the card", () => {
  it("shows the full multi-paragraph body in place and allows", async () => {
    show({ message_preview: { body: "First.\n\nSecond.\n\nLast marker ZEBRA." } });
    await flush();
    const body = bodyBlock()!;
    expect(body.textContent).toContain("Last marker ZEBRA.");
    expect(body.className).not.toMatch(/line-clamp-/);
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("blocks click and Enter for a truncated body, with confirmation on or off", async () => {
    setConfirmationEnabled(true);
    show({ message_preview: { body: "prefix", truncated: true, attachments: ["a.pdf"] } });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
    // The confirmation panel must not open for a body that cannot be approved.
    expect(host.querySelector("[data-permission-action='confirm']")).toBeNull();

    setConfirmationEnabled(false);
    const card = host.querySelector<HTMLElement>("[data-card-keys]")!;
    act(() => card.focus());
    await act(async () => {
      card.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("blocks a missing body but keeps Deny available", async () => {
    show({ message_preview: { body: "   " } });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    const deny = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent?.startsWith(t("chat-interactions.deny")))!;
    act(() => deny.click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ allow: false });
  });

  it("shows subject and every attachment name for a textless complete preview and allows", async () => {
    show({ message_preview: { subject: "Weekly digest", attachments: ["quarterly-report.pdf", "budget.xlsx"] } });
    await flush();
    expect(host.querySelector("[data-message-preview-subject]")?.textContent).toContain("Weekly digest");
    const names = host.querySelector("[data-message-preview-attachments]")?.textContent ?? "";
    expect(names).toContain("quarterly-report.pdf");
    expect(names).toContain("budget.xlsx");
    expect(host.querySelector("[data-message-preview-no-body]")).not.toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("shows the edited draft after collapsing the editor and submits that text", async () => {
    show({ editable_text: "Original draft", message_preview: { body: "Original draft" } });
    await flush();
    const editButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.edit_text")))!;
    act(() => editButton.click());
    await flush();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-permission-text] textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "New draft ZEBRA");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const hideButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.hide_edit")))!;
    act(() => hideButton.click());
    await flush();
    expect(bodyBlock()?.textContent).toBe("New draft ZEBRA");
    act(() => allowButton().click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ allow: true, edited_text: "New draft ZEBRA" });
  });

  it("falls back to the canonical preview body when the edited draft is blank", async () => {
    show({ editable_text: "Original draft", message_preview: { body: "Original draft" } });
    await flush();
    const editButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.edit_text")))!;
    act(() => editButton.click());
    await flush();
    const textarea = host.querySelector<HTMLTextAreaElement>("[data-permission-text] textarea")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setter.call(textarea, "   ");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const hideButton = [...host.querySelectorAll<HTMLButtonElement>("[data-permission-text] button")]
      .find((b) => b.textContent?.includes(t("chat-interactions.hide_edit")))!;
    act(() => hideButton.click());
    await flush();
    expect(bodyBlock()?.textContent).toBe("Original draft");
    expect(allowButton().disabled).toBe(true);
  });

  it("keeps truncation metadata visible and allows the complete editable draft", async () => {
    show({
      editable_text: "Complete draft ZEBRA",
      message_preview: { body: "cut prefix", truncated: true, truncation_reason: "preview_cap", original_runes: 9001 },
    });
    await flush();
    expect(bodyBlock()?.textContent).toBe("Complete draft ZEBRA");
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    const note = host.querySelector("[data-message-preview-truncated-note]")!;
    expect(note.textContent).toContain("preview_cap");
    expect(note.textContent).toContain("9001");
    expect(note.getAttribute("data-message-preview-truncation-reason")).toBe("preview_cap");
    expect(note.getAttribute("data-message-preview-original-runes")).toBe("9001");
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });
});

it("shows subject, body and attachment names together when the message has text", async () => {
  show({
    message_preview: {
      subject: "Weekly digest",
      body: "Please review the report.",
      attachments: ["report.pdf", "report.pdf"],
    },
  });
  await flush();
  const block = host.querySelector("[data-message-preview]")!;
  expect(block.querySelector("[data-message-preview-subject]")?.textContent).toContain("Weekly digest");
  expect(block.querySelector("[data-message-preview-body]")?.textContent).toContain("Please review the report.");
  const attachments = block.querySelector("[data-message-preview-attachments]")!.textContent ?? "";
  expect(attachments.match(/report\.pdf/g)).toHaveLength(2);
  expect(allowButton().disabled).toBe(false);
});

describe("non-message outward writes and exact owner proposals", () => {
  it("allows a taint pivot shell outward write with no gated command or message metadata, even when review is required", async () => {
    for (const tool_name of ["Bash", "exec_command", "shell"]) {
      api.calls.length = 0;
      show({
        id: `ix_taint_${tool_name}`, tool_name, outward_write: true, decision_class: "outward", requires_review: true,
        summary: "Tainted session (external content) requested shell pivot: git push origin main",
        tool_input: { command: "git push origin main" },
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
      expect(allowButton().disabled).toBe(false);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([{ allow: true }]);
    }
  });

  it("allows a built-in device control outward write with no gated command or message metadata", async () => {
    show({
      id: "ix_computer_run", tool_name: "computer_run", outward_write: true, decision_class: "outward",
      summary: "Run the device action", tool_input: { action: "tap" },
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([{ allow: true }]);
  });

  it("allows an exact owner proposal without a preview and keeps owner reply enabled", async () => {
    show({
      id: "ix_owner", tool_name: "message_send", outward_write: true, owner_proposal: true,
      approval_batch_id: "batch_1", owner_approval_phrases: ["approve"],
      summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
    const reply = host.querySelector<HTMLButtonElement>('[data-permission-action="reply"]')!;
    expect(reply.disabled).toBe(false);
    act(() => reply.click());
    await flush();
    expect(api.calls.at(-1)).toMatchObject({ text: "approve", approval_reply_to: "ix_owner" });

    api.calls.length = 0;
    show({
      id: "ix_owner_tool", tool_name: "propose_external_actions", outward_write: true, owner_proposal: true,
      summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).toBeNull();
    expect(allowButton().disabled).toBe(false);
  });

  it("still blocks an exact owner proposal that carries a blank editable draft string", async () => {
    show({
      id: "ix_owner_blank", tool_name: "propose_external_actions", outward_write: true, owner_proposal: true,
      editable_text: "   ", approval_batch_id: "batch_1", summary: "Exact owner proposal", no_hand_back: true,
    });
    await flush();
    expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
    expect(allowButton().disabled).toBe(true);
    act(() => allowButton().click());
    await flush();
    expect(api.calls).toEqual([]);
  });

  it("still blocks a real message card missing a preview and a non-blank draft", async () => {
    for (const tool_name of ["message_send", "larkx_send", "mail_send", "collab_send"]) {
      api.calls.length = 0;
      show({ id: `ix_missing_${tool_name}`, tool_name, outward_write: true });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a degraded gated Lark card without a preview", async () => {
    for (const tool_name of ["飞书", "Bash"]) { // i18n-ignore: server-supplied gated command title
      api.calls.length = 0;
      show({
        id: `ix_lark_${tool_name}`, tool_name, outward_write: true, decision_class: "outward",
        summary: "Send a message to a Lark chat",
        gated_command: { risk: "write", references: ["lark"], line_count: 1 },
      });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a generic MCP outward connector and an unknown outward write without a preview", async () => {
    for (const tool_name of ["mcp__feishu__send_message", "mcp__slack__post_message", "remote_vcs"]) {
      api.calls.length = 0;
      show({ id: `ix_connector_${tool_name}`, tool_name, outward_write: true, decision_class: "outward" });
      await flush();
      expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
      expect(allowButton().disabled).toBe(true);
      act(() => allowButton().click());
      await flush();
      expect(api.calls).toEqual([]);
    }
  });

  it("blocks a built-in non-message outward write that carries a blank draft or message metadata", async () => {
    for (const tool_name of ["Bash", "computer_run"]) {
      for (const extra of [
        { editable_text: "   " },
        { sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" as const }] },
        { default_sender: "larkcli:bot" },
        { draft_sha256: "abc123" },
      ]) {
        api.calls.length = 0;
        show({ id: `ix_meta_${tool_name}`, tool_name, outward_write: true, summary: "Outward write", ...extra });
        await flush();
        expect(host.querySelector("[data-message-preview-blocked]")).not.toBeNull();
        expect(allowButton().disabled).toBe(true);
        act(() => allowButton().click());
        await flush();
        expect(api.calls).toEqual([]);
      }
    }
  });
});

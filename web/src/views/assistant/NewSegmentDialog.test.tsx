// @vitest-environment jsdom
// A switch left in "active" is the designed idle state of #14488/#14601: the new segment is live and its handoff
// waits for the first real message. The dialog must not present that as a stuck "wait for the current activity".
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

const read = vi.hoisted(() => vi.fn());
vi.mock("../../lib/conversation-switch", async (orig) => {
  const real = await orig<typeof import("../../lib/conversation-switch")>();
  return { ...real, conversationSwitchState: read };
});
vi.mock("../../lib/store", () => ({
  useStore: (selector: (s: unknown) => unknown) => selector({ assistant: { leaders: [] } }),
}));

import { NewSegmentDialog } from "./NewSegmentDialog";
import { t } from "../../i18n";

const SESSION = { machine_id: "hub", session_id: "c1", title: "Demo", assistant: true } as Session;

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  read.mockReset();
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const optionButtons = () => Array.from(document.querySelectorAll<HTMLButtonElement>("button")).filter(
  (b) => b.textContent?.includes(t("assistant-assistantchat.segment_summary"))
    || b.textContent?.includes(t("assistant-assistantchat.segment_none")),
);

describe("NewSegmentDialog switch phase", () => {
  it("explains an active idle segment instead of reporting it as busy", async () => {
    read.mockResolvedValue({ enabled: true, epoch: 11, reference_carry: true, switch: { operation_id: "op1", phase: "active" } });
    const onClose = vi.fn();
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={onClose} />));
    await flush();
    expect(document.body.textContent).toContain(t("assistant-assistantchat.segment_active_ready"));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));
    const buttons = optionButtons();
    expect(buttons).toHaveLength(2);
    expect(buttons.every((b) => b.disabled)).toBe(true);
  });

  it("keeps the busy warning for a switch still preparing", async () => {
    read.mockResolvedValue({ enabled: true, epoch: 10, switch: { operation_id: "op2", phase: "preparing" } });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();
    expect(document.body.textContent).toContain(t("assistant-assistantchat.segment_busy"));
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_active_ready"));
    expect(optionButtons().every((b) => b.disabled)).toBe(true);
  });

  it("enables both choices when no switch is open", async () => {
    read.mockResolvedValue({ enabled: true, epoch: 11, switch: null });
    act(() => root.render(<NewSegmentDialog open session={SESSION} blocked={false} onClose={() => {}} />));
    await flush();
    expect(document.body.textContent).not.toContain(t("assistant-assistantchat.segment_busy"));
    expect(optionButtons().every((b) => !b.disabled)).toBe(true);
  });
});

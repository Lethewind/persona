// @vitest-environment jsdom
// The fix of a model error comes in a chunk of its own (lib/turn-error-help.ts). Until it is in, the card shows the error
// and offers nothing in the fix's place: a Retry that turns into "Fix it" under the pointer would be pressed by mistake.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { parseAPIError } from "../../lib/api-errors";
import type { RecoveryExhaustedView } from "../../lib/model-fallback";
import type { ChatLine } from "../../lib/turns";
import type { Item } from "../../lib/types";

const gate = vi.hoisted(() => {
  const g = { asked: 0, open: () => {} };
  const opened = new Promise<void>((resolve) => { g.open = resolve; });
  return { g, opened };
});
vi.mock("../../lib/turn-error-help", async (importOriginal) => {
  gate.g.asked += 1;
  const actual = await importOriginal<typeof import("../../lib/turn-error-help")>();
  await gate.opened;
  return actual;
});

import { APIErrorDetails, ChatLineView, ErrorBanner } from "./Lines";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type ErrorLine = Extract<ChatLine, { kind: "apiError" }>;
const line = (text: string): ErrorLine => ({ kind: "apiError", id: "err-e1", item: { id: "e1", seq: 1, role: "assistant", kind: "text", text } as Item, info: parseAPIError(text)!, count: 1 });
const passing = "API Error: 529 overloaded";
// i18n-ignore: a gateway's words; the fix of this one is a Retry, in words of its own
const refused = "API Error: 400 request is not representable on this edge: ToolSearch is not supported on this endpoint (defer_loading:true, tool_search_*, tool_reference); resend with all tools loaded";
const exhausted = { tried: ["model-a"] } as unknown as RecoveryExhaustedView;

let host: HTMLDivElement;
let root: Root;
beforeAll(async () => { await APIErrorDetails.preload(); });
beforeEach(() => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});
const buttons = () => [...host.querySelectorAll("button")].map((b) => b.textContent);

it("asks for no fix where there is none to offer: another error, or an Agent's own chat", async () => {
  await act(async () => root.render(<ErrorBanner line={line(passing)} assistant onRetry={() => {}} onDismiss={() => {}} />));
  expect(buttons()).toContain("重试");
  await act(async () => root.render(<ErrorBanner line={line(refused)} onRetry={() => {}} onDismiss={() => {}} />));
  expect(gate.g.asked).toBe(0);
});

it("shows the error without Retry while the fix is on its way, then the fix with its buttons", async () => {
  await act(async () => root.render(
    <>
      <ErrorBanner line={line(refused)} assistant onRetry={() => {}} onDismiss={() => {}} exhausted={exhausted} />
      <ErrorBanner line={line(passing)} assistant turnErrorCode="upstream_invalid_argument" onRetry={() => {}} onDismiss={() => {}} />
      <ChatLineView line={line("Invalid API key · Fix external API key")} mid="m" sid="s" expandFold={async () => {}} assistant />
    </>,
  ));
  await vi.waitFor(() => expect(gate.g.asked).toBe(1));
  expect(host.querySelectorAll("[data-error-banner]")).toHaveLength(2);
  expect(buttons()).not.toContain("重试");
  expect(buttons()).not.toContain("修复");

  gate.g.open();
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((r) => setTimeout(r, 5)); });
    expect(buttons()).toEqual(expect.arrayContaining(["重试", "修复"]));
  });
  expect(host.textContent).toContain("该网关不支持按需加载工具");
});

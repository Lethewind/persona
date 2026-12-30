// @vitest-environment jsdom
// Send now on a message that background work holds back (#32474): an Antigravity request its background commands
// keep open, which the message cannot join. The panel says why and asks: Stop and send posts stop_background, Cancel
// keeps it queued. Any other Send now failure reads "Send now failed", and the queue is not called paused meanwhile.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { api, ApiError, errorText } from "../../lib/api";
import { getSession, reset as resetStore, upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { QueuePanel } from "../shell/chat/QueuePanel";

const mocks = vi.hoisted(() => ({
  ask: vi.fn<(request: { title: string; message?: string; confirmLabel: string }) => Promise<boolean>>(),
}));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));
vi.mock("../../ui/confirm", () => ({ askConfirm: mocks.ask }));
const calls = () => vi.mocked(api).mock.calls.map(([path, init]) => [path, (init as { json?: unknown } | undefined)?.json]);

const text = "Use the other model next.";
const agy = {
  machine_id: "m", session_id: "s", agent: "agy", source_kind: "runtime", state: "unread", status: "done", cwd: "/tmp/x",
  capabilities: { queue_edit: true, queue_send_now: true }, queued: [text],
  background: [{ id: "task-1", kind: "shell", command: "make check", started_at: "2026-12-15T09:00:00Z" }],
} as unknown as Session;
const reason = "This message can't join the work in progress, and 1 background task is still running (make check). Your message will be sent once it ends. Nothing was sent.";
const refused = () => new ApiError(409, reason, {
  code: "busy", delivered: "none", retryable: true, reason: "background_tasks", error: reason,
  background_tasks: [{ description: "make check" }], background_tasks_count: 1,
});

let host: HTMLDivElement;
let root: Root;
const notify = vi.fn<(message: string, tone?: "ok" | "error") => void>();
const draw = (session: Session) => act(() => root.render(<QueuePanel session={session} draftKey="qp-bg" canEdit onNotify={notify} />));
const sendNow = () => act(() => host.querySelector("[data-send-now]")!.dispatchEvent(new MouseEvent("click", { bubbles: true })));
const settle = () => act(() => new Promise((r) => setTimeout(r, 0)));
const rowTexts = () => [...host.querySelectorAll("[data-queue-row-body]")].map((r) => r.textContent);

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  vi.mocked(api).mockReset();
  mocks.ask.mockReset();
  notify.mockReset();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetStore();
});

describe("Send now behind background work", () => {
  it("says which background task holds it and stops it only once the owner agrees", async () => {
    vi.mocked(api).mockRejectedValueOnce(refused()).mockResolvedValue({});
    mocks.ask.mockResolvedValue(true);
    await draw(agy);
    await sendNow();
    await settle();
    expect(mocks.ask).toHaveBeenCalledTimes(1);
    expect(mocks.ask.mock.calls[0][0]).toEqual({
      title: t("chat-queuepanel.stop_background_title"),
      message: t("chat-queuepanel.stop_background_body", { reason: errorText(refused()) }),
      confirmLabel: t("chat-queuepanel.stop_background_confirm"),
    });
    expect(mocks.ask.mock.calls[0][0].message).toContain("make check");
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}], ["/sessions/m/s/queue/send-now", { stop_background: true }]]);
    expect(notify.mock.calls.filter(([, tone]) => tone === "error")).toEqual([]);
  });

  it("pins both requests to the displayed revision when the head changes during confirmation", async () => {
    let confirm!: (ok: boolean) => void;
    vi.mocked(api).mockRejectedValueOnce(refused()).mockResolvedValue({});
    mocks.ask.mockImplementationOnce(() => new Promise<boolean>((resolve) => { confirm = resolve; }));
    const row = (revision: string) => ({ ...agy, agent: "codex", assistant: true, capabilities: { ...agy.capabilities, queue_revision: revision } } as Session);
    await draw(row("first"));
    await sendNow();
    await settle();
    await draw(row("replacement"));
    await act(async () => confirm(true));
    expect(calls()).toEqual([
      ["/sessions/m/s/queue/send-now", { expected_queue_revision: "first" }],
      ["/sessions/m/s/queue/send-now", { expected_queue_revision: "first", stop_background: true }],
    ]);
  });

  it("keeps the message queued when the owner declines", async () => {
    vi.mocked(api).mockRejectedValueOnce(refused());
    mocks.ask.mockResolvedValue(false);
    await draw(agy);
    await sendNow();
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    expect(rowTexts()).toEqual([text]);
    expect(notify).not.toHaveBeenCalled();
  });

  it("words any other failure as a failed Send now, not a failed update", async () => {
    const other = new ApiError(409, "The conversation is being rewound", { code: "busy", error: "The conversation is being rewound" });
    vi.mocked(api).mockRejectedValueOnce(other);
    await draw(agy);
    await sendNow();
    await settle();
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledWith(t("chat-queuepanel.send_now_failed", { error: errorText(other) }), "error");
    expect(t("chat-queuepanel.send_now_failed", { error: "x" })).not.toBe(t("chat-queuepanel.failed", { error: "x" }));
  });

  it("does not call the queue paused while background tasks hold it", async () => {
    await draw(agy);
    expect(host.querySelector("[data-queue-paused-hint]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.textContent).not.toContain(t("chat-queuepanel.status_paused"));
    await draw({ ...agy, background: undefined } as Session);
    expect(host.querySelector("[data-queue-paused-hint]")).not.toBeNull();
  });

  it("refreshes authoritative session detail on nothing_queued so phantom queue and background rows clear (#33727)", async () => {
    upsertSession(agy);
    const nothingQueued = new ApiError(409, "Nothing is queued for the agent any more.", {
      code: "nothing_queued", error: "Nothing is queued for the agent any more.",
    });
    const fresh: Session = {
      ...agy,
      state: "idle",
      status: "idle",
      queued: undefined,
      background: undefined,
      background_working: undefined,
    };
    vi.mocked(api)
      .mockRejectedValueOnce(nothingQueued)
      .mockResolvedValueOnce({ sessions: [fresh], remove: [], total: 1, has_more: false, revision: "r-fresh" });

    await draw(agy);
    await sendNow();
    await settle();

    expect(vi.mocked(api).mock.calls[0]?.[0]).toBe("/sessions/m/s/queue/send-now");
    expect(vi.mocked(api).mock.calls[1]?.[0]).toContain("/sessions?summary=0&limit=50&machine_id=m&session_id=s");
    expect(getSession("m", "s")?.queued).toBeUndefined();
    expect(getSession("m", "s")?.background).toBeUndefined();
    expect(getSession("m", "s")?.state).toBe("idle");
    expect(notify).toHaveBeenCalledWith(t("chat-queuepanel.send_now_failed", { error: errorText(nothingQueued) }), "error");
  });

  it("falls back to /sessions on nothing_queued when exact lookup is unsupported and keeps local state untouched on refresh failure (#33727)", async () => {
    upsertSession(agy);
    const nothingQueued = new ApiError(409, "Nothing is queued for the agent any more.", {
      code: "nothing_queued", error: "Nothing is queued for the agent any more.",
    });
    const unsupported = new ApiError(404, "not found", { code: "unsupported" });
    const fresh: Session = { ...agy, state: "idle", status: "idle", queued: undefined, background: undefined };
    vi.mocked(api)
      .mockRejectedValueOnce(nothingQueued)
      .mockRejectedValueOnce(unsupported)
      .mockResolvedValueOnce({ sessions: [fresh] });

    await draw(agy);
    await sendNow();
    await settle();

    expect(vi.mocked(api).mock.calls.map(([p]) => p)).toEqual([
      "/sessions/m/s/queue/send-now",
      "/sessions?summary=0&limit=50&machine_id=m&session_id=s",
      "/sessions",
    ]);
    expect(getSession("m", "s")?.queued).toBeUndefined();

    // When the authoritative refresh itself fails, retain the existing row and still surface nothing_queued.
    vi.mocked(api).mockReset();
    notify.mockReset();
    upsertSession(agy);
    vi.mocked(api)
      .mockRejectedValueOnce(nothingQueued)
      .mockRejectedValueOnce(new ApiError(503, "offline", { code: "offline" }));

    await draw(agy);
    await sendNow();
    await settle();

    expect(getSession("m", "s")?.queued).toEqual([text]);
    expect(notify).toHaveBeenCalledWith(t("chat-queuepanel.send_now_failed", { error: errorText(nothingQueued) }), "error");
  });
});

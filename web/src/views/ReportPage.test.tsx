// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ReportPage } from "./ReportPage";
import { ApiError } from "../lib/api";
import type { Route } from "../lib/router";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const blobMock = vi.fn();
const navigateMock = vi.fn();

vi.mock("../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/api")>();
  return {
    ...actual,
    apiBlob: (...args: unknown[]) => blobMock(...args),
  };
});

vi.mock("../lib/router", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/router")>();
  return { ...actual, navigate: (...args: unknown[]) => navigateMock(...args) };
});

type ReportRoute = Extract<Route, { name: "report" }>;

function mount(route: ReportRoute) {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = createRoot(host);
  act(() => {
    root.render(<ReportPage route={route} />);
  });
  return { host, root };
}

async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

function jsonBlob(text: string, type = "text/markdown; charset=utf-8"): Blob {
  // jsdom's Blob lacks text() in this setup; provide the minimal Blob surface ReportPage uses.
  return { type, text: async () => text } as unknown as Blob;
}

beforeEach(() => {
  blobMock.mockReset();
  navigateMock.mockReset();
});

afterEach(() => {
  vi.restoreAllMocks();
  document.body.innerHTML = "";
});

describe("ReportPage manager scope (#33237)", () => {
  it("reads the canonical /tasks report path with no manager header and skips implicit selection when the URL has no manager", async () => {
    blobMock.mockResolvedValue(jsonBlob("# Report"));
    mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(1);
    const [path, init] = blobMock.mock.calls[0];
    expect(path).toBe("/tasks/t1/reports/r1");
    expect(init.headers?.["X-Persona-Manager"]).toBeUndefined();
    expect(init.skipManagerSelection).toBe(true);
  });

  it("sends the explicit URL manager header on the /tasks path and does not skip selection", async () => {
    blobMock.mockResolvedValue(jsonBlob("# Report"));
    mount({ name: "report", todoId: "t1", reportId: "r1", manager: "team-mgr" });
    await flush();
    const [path, init] = blobMock.mock.calls[0];
    expect(path).toBe("/tasks/t1/reports/r1");
    expect(init.headers?.["X-Persona-Manager"]).toBe("team-mgr");
    expect(init.skipManagerSelection).toBeUndefined();
  });
});

describe("ReportPage route twin fallback (W2-S5a)", () => {
  it("falls back once to /todos when /tasks is pre-handler absent (hub jsonRouteErrors 404)", async () => {
    const absent = new ApiError(404, "Not Found", { code: "not_found", error: "Not Found" });
    blobMock.mockRejectedValueOnce(absent).mockResolvedValueOnce(jsonBlob("# Report from legacy"));
    const { host } = mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(2);
    expect(blobMock.mock.calls[0][0]).toBe("/tasks/t1/reports/r1");
    expect(blobMock.mock.calls[1][0]).toBe("/todos/t1/reports/r1");
    expect(host.textContent).toContain("Report from legacy");
  });

  it("falls back on a non-JSON 405 (ServeMux method mismatch) but keeps the same manager scope", async () => {
    const absent = new ApiError(405, "Method Not Allowed", {}, false);
    blobMock.mockRejectedValueOnce(absent).mockResolvedValueOnce(jsonBlob("# Report"));
    mount({ name: "report", todoId: "t1", reportId: "r1", manager: "team-mgr" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(2);
    expect(blobMock.mock.calls[0][0]).toBe("/tasks/t1/reports/r1");
    expect(blobMock.mock.calls[1][0]).toBe("/todos/t1/reports/r1");
    expect(blobMock.mock.calls[1][1].headers?.["X-Persona-Manager"]).toBe("team-mgr");
  });

  it("never replays after a handler-level 404 (task_not_found)", async () => {
    const handlerMissing = new ApiError(404, "task not found", { code: "task_not_found", error: "task not found" });
    blobMock.mockRejectedValue(handlerMissing);
    const { host } = mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(1);
    expect(blobMock.mock.calls[0][0]).toBe("/tasks/t1/reports/r1");
    expect(host.querySelector('[role="alert"]')).not.toBeNull();
  });

  it("never replays after a transport/timeout error", async () => {
    blobMock.mockRejectedValue(new Error("network down"));
    mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(1);
  });
});

describe("ReportPage request lifecycle (#33237)", () => {
  function pendingBlob(signals: AbortSignal[]) {
    blobMock.mockImplementation((_path: string, init?: { signal?: AbortSignal }) =>
      new Promise<Blob>((_resolve, reject) => {
        if (init?.signal) {
          signals.push(init.signal);
          init.signal.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")));
        }
      }),
    );
  }

  it("aborts the previous request when the report route changes", async () => {
    const signals: AbortSignal[] = [];
    pendingBlob(signals);
    const first = mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(1);
    expect(signals[0]?.aborted).toBe(false);

    act(() => {
      first.root.render(<ReportPage route={{ name: "report", todoId: "t1", reportId: "r2" }} />);
    });
    await flush();
    expect(blobMock).toHaveBeenCalledTimes(2);
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);
  });

  it("aborts on unmount", () => {
    const signals: AbortSignal[] = [];
    pendingBlob(signals);
    const { root } = mount({ name: "report", todoId: "t1", reportId: "r1" });
    act(() => root.unmount());
    expect(signals[0]?.aborted).toBe(true);
  });

  it("renders the resolved markdown", async () => {
    blobMock.mockResolvedValue(jsonBlob("# Hello report"));
    const { host } = mount({ name: "report", todoId: "t1", reportId: "r1" });
    await flush();
    expect(host.textContent).toContain("Hello report");
    expect(host.querySelector("article")).not.toBeNull();
  });
});

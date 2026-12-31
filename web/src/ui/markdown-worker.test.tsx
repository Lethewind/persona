// @vitest-environment jsdom
// The page side of the lazy Markdown worker: it spawns only when a finished block (or highlight) needs it, compiles
// off the main thread, keeps the compiled tree and preprocessing answer in markdown-cache.ts so a remount draws at
// once, and falls back to the main-thread compiler when the Worker fails. Tests without a worker (the rest of the
// suite) take the synchronous fallback in Markdown.test.ts and markdown-stream.test.tsx.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Components } from "react-markdown";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HighlightPriority } from "../lib/markdown-highlight";
import { createPrng } from "../test/mbt-engine";
import { Markdown } from "./Markdown";
import { forgetMarkdown } from "./markdown-cache";
import { compileMarkdownSync } from "./markdown-compile";
import { MarkdownFileLinks, MarkdownOverride } from "./markdown-context";
import { compileInWorker, markdownWorkerSupported, requestHighlight, resetMarkdownWorkerForTests, warmupMarkdownWorker } from "./markdown-worker";
import { forgetShown } from "./stream/wordFade";
import type { MarkdownWorkerReply, MarkdownWorkerRequest } from "./markdown-worker-protocol";

const api = vi.hoisted(() => vi.fn(async (url: string) => {
  const paths = new URL(url, "http://x").searchParams.get("paths") ?? "";
  return { stats: paths.split("\n").filter(Boolean).map((path) => ({ path, kind: "file" as const })) };
}));
vi.mock("../lib/api", async (orig) => ({ ...(await orig<typeof import("../lib/api")>()), api: (url: string) => api(url) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeWorker {
  static instances: FakeWorker[] = [];
  static handler: ((worker: FakeWorker, message: MarkdownWorkerRequest) => void) | null = null;
  onmessage: ((event: MessageEvent<MarkdownWorkerReply>) => void) | null = null;
  onerror: ((event: ErrorEvent) => void) | null = null;
  onmessageerror: (() => void) | null = null;
  posted: MarkdownWorkerRequest[] = [];
  terminated = false;
  constructor(readonly url: URL, readonly options?: WorkerOptions) {
    FakeWorker.instances.push(this);
  }
  postMessage(message: MarkdownWorkerRequest) {
    this.posted.push(message);
    FakeWorker.handler?.(this, message);
  }
  terminate() {
    this.terminated = true;
  }
  reply(reply: MarkdownWorkerReply) {
    if (!this.terminated) this.onmessage?.({ data: reply } as MessageEvent<MarkdownWorkerReply>);
  }
  fail() {
    this.onerror?.({ preventDefault() {} } as ErrorEvent);
  }
}

const compileRequests = (worker: FakeWorker) =>
  worker.posted.filter((message): message is Extract<MarkdownWorkerRequest, { kind: "compile" }> => message.kind === "compile");

const compileInProcess = () => {
  FakeWorker.handler = (worker, message) => {
    if (message.kind !== "compile") return;
    queueMicrotask(() => {
      if (worker.terminated) return;
      worker.reply({ kind: "compile-result", id: message.id, result: compileMarkdownSync(message.request) });
    });
  };
};

function mount() {
  const host = document.createElement("div");
  document.body.append(host);
  const root: Root = createRoot(host);
  return { host, root, unmount: () => { act(() => root.unmount()); host.remove(); } };
}

beforeEach(() => {
  vi.stubGlobal("Worker", FakeWorker);
  FakeWorker.instances = [];
  FakeWorker.handler = null;
  compileInProcess();
  resetMarkdownWorkerForTests();
  forgetMarkdown();
  forgetShown();
});

afterEach(() => {
  resetMarkdownWorkerForTests();
  forgetMarkdown();
  forgetShown();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("the lazy Markdown worker", () => {
  it("is not spawned until a finished block or highlight needs it; streaming stays synchronous", async () => {
    expect(FakeWorker.instances).toHaveLength(0);
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text="**hi**" streaming />));
    expect(FakeWorker.instances).toHaveLength(0);
    expect(host.querySelector("strong")?.textContent).toBe("hi");
    unmount();
  });

  it("compiles a finished block in the worker, shows readable text meanwhile, then redraws from cache on remount without flicker", async () => {
    FakeWorker.handler = null; // hold the reply until the test releases it
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text={"## Title\n\n**bold**"} />));
    expect(FakeWorker.instances).toHaveLength(1);
    const worker = FakeWorker.instances[0];
    expect(worker.options).toMatchObject({ type: "module", name: "persona-markdown" });
    const [compile] = compileRequests(worker);
    expect(compile.request).toMatchObject({
      source: "## Title\n\n**bold**",
      lineBreaks: false,
      sharePreview: false,
      katex: true,
      highlight: false,
      images: "",
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });
    // while the worker compiles, the block shows readable text, not blank
    expect(host.querySelector("h2")).toBeNull();
    expect(host.textContent).toContain("Title");
    await act(async () => {
      worker.reply({ kind: "compile-result", id: compile.id, result: compileMarkdownSync(compile.request) });
    });
    expect(host.querySelector("h2")?.textContent).toBe("Title");
    expect(host.querySelector("strong")?.textContent).toBe("bold");
    expect(host.textContent).not.toContain("## Title");
    unmount();

    // remount: the prepared answer and compiled tree are in markdown-cache.ts, so the first render is already rich
    const again = mount();
    act(() => again.root.render(<Markdown text={"## Title\n\n**bold**"} />));
    expect(again.host.querySelector("h2")?.textContent).toBe("Title");
    expect(again.host.querySelector("strong")?.textContent).toBe("bold");
    expect(again.host.querySelector(".whitespace-pre-wrap")).toBeNull();
    expect(compileRequests(worker)).toHaveLength(1);
    expect(FakeWorker.instances).toHaveLength(1);
    again.unmount();
  });

  it("feeds path presence into the worker compile and recompiles when the path-link set arrives", async () => {
    const { resetPathPresence } = await import("../lib/path-presence");
    resetPathPresence();
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text={"见 src/a.ts:12 和 **加粗**"} mid="mac" cwd="/repo" />));
    const worker = FakeWorker.instances[0];
    expect(compileRequests(worker)).toHaveLength(1);
    expect(compileRequests(worker)[0].request.linkable).toEqual([]);
    await act(async () => { await Promise.resolve(); });
    expect(host.querySelector("strong")?.textContent).toBe("加粗");
    expect(host.querySelector("a")).toBeNull();
    // the path lookup answers; the next compile carries the linkable path and draws the link
    await vi.waitFor(() => {
      expect(compileRequests(worker).length).toBeGreaterThanOrEqual(2);
    }, { timeout: 2000 });
    const latest = compileRequests(worker).at(-1)!;
    expect(latest.request.linkable).toEqual(["src/a.ts"]);
    expect(latest.request.shorten).toEqual(["src/a.ts"]);
    await act(async () => { await Promise.resolve(); });
    await vi.waitFor(() => {
      expect(host.querySelector("a")?.getAttribute("href")).toContain("path=%2Frepo%2Fsrc%2Fa.ts");
    }, { timeout: 2000 });
    resetPathPresence();
    unmount();
  });

  it("keeps the rendered rich tree while a path-link compile-key change recompiles in the worker", async () => {
    const { resetPathPresence } = await import("../lib/path-presence");
    resetPathPresence();
    FakeWorker.handler = null;
    const text = "见 src/a.ts:12 和 **加粗**";
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text={text} mid="mac" cwd="/repo" />));
    const worker = FakeWorker.instances[0];
    const first = compileRequests(worker)[0];
    expect(first.request.linkable).toEqual([]);
    await act(async () => {
      worker.reply({ kind: "compile-result", id: first.id, result: compileMarkdownSync(first.request) });
    });
    expect(host.querySelector("strong")?.textContent).toBe("加粗");
    expect(host.querySelector(".whitespace-pre-wrap")).toBeNull();
    // The path lookup answers: the compile key changes and the second worker request goes out, unanswered for now.
    await vi.waitFor(() => {
      expect(compileRequests(worker).length).toBeGreaterThanOrEqual(2);
    }, { timeout: 2000 });
    const second = compileRequests(worker).at(-1)!;
    expect(second.request.linkable).toEqual(["src/a.ts"]);
    expect(host.querySelector("strong")?.textContent).toBe("加粗");
    expect(host.querySelector(".whitespace-pre-wrap")).toBeNull();
    expect(host.textContent).not.toContain("**加粗**");
    await act(async () => {
      worker.reply({ kind: "compile-result", id: second.id, result: compileMarkdownSync(second.request) });
    });
    await vi.waitFor(() => {
      expect(host.querySelector("a")?.getAttribute("href")).toContain("path=%2Frepo%2Fsrc%2Fa.ts");
    }, { timeout: 2000 });
    expect(host.querySelector("strong")?.textContent).toBe("加粗");
    resetPathPresence();
    unmount();
  });

  it("draws a finished reply again only when its tree, components or URL filter change", async () => {
    const { resetPathPresence } = await import("../lib/path-presence");
    resetPathPresence();
    FakeWorker.handler = null;
    const text = "**bold** in src/a.ts, see [notes](file:///tmp/notes.txt)";
    const { host, root, unmount } = mount();
    let draws = 0;
    const strong = (mark: string): Components => ({ strong: ({ children }) => { draws++; return <strong>{mark}{children}</strong>; } });
    const override = (components: Components) => ({ source: text, text, rehype: [], components, key: "marks" });
    const plain = override(strong(""));
    const marked = override(strong("* "));
    const draw = (over: typeof plain, openFile: (() => void) | null = null, mid?: string) => act(async () => root.render(
      <MarkdownFileLinks.Provider value={openFile}>
        <MarkdownOverride.Provider value={over}><Markdown text={text} mid={mid} cwd="/repo" /></MarkdownOverride.Provider>
      </MarkdownFileLinks.Provider>,
    ));
    const answer = async (index: number) => {
      await vi.waitFor(() => expect(compileRequests(worker).length).toBeGreaterThan(index), { timeout: 2000 });
      const { id, request } = compileRequests(worker)[index];
      await act(async () => worker.reply({ kind: "compile-result", id, result: compileMarkdownSync(request) }));
    };
    await draw(plain, null, "mac");
    const worker = FakeWorker.instances[0];
    await answer(0);
    expect(draws).toBe(1);

    // The path answer asks for another tree. Until it is there, the one on screen is left alone.
    await act(() => vi.waitFor(() => expect(compileRequests(worker)).toHaveLength(2), { timeout: 2000 }));
    expect(draws).toBe(1);
    await answer(1);
    expect(draws).toBe(2);
    expect([...host.querySelectorAll("a")].map((a) => a.textContent)).toEqual(["a.ts", "notes"]);

    await draw(marked, null, "mac");
    expect(compileRequests(worker)).toHaveLength(2); // the same tree
    expect(host.querySelector("strong")?.textContent).toBe("* bold");

    // Without a computer a file: link opens only where the page around it opens files.
    await draw(marked);
    await answer(2);
    expect(host.querySelector("a[role=link]")).toBeNull();
    await draw(marked, () => {});
    expect(compileRequests(worker)).toHaveLength(4); // not answered: still the tree from before
    expect(host.querySelector("a[role=link]")?.textContent).toBe("notes");
    resetPathPresence();
    unmount();
  });

  it("does not flash raw Markdown when a whole-block fade hands off to the compiled block", async () => {
    FakeWorker.handler = null;
    const text = "**整块淡入** 到达";
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text={text} fade />));
    expect(host.querySelector("strong")?.textContent).toBe("整块淡入");
    await vi.waitFor(() => {
      expect(FakeWorker.instances[0] && compileRequests(FakeWorker.instances[0]).length).toBe(1);
    }, { timeout: 3000 });
    await act(async () => {});
    const worker = FakeWorker.instances[0];
    const compile = compileRequests(worker)[0];
    // The fade has ended and FinishedMarkdown waits for the worker: the rich text stays, with no raw placeholder.
    expect(host.querySelector("strong")?.textContent).toBe("整块淡入");
    expect(host.querySelector(".whitespace-pre-wrap")).toBeNull();
    expect(host.textContent).not.toContain("**整块淡入**");
    await act(async () => {
      worker.reply({ kind: "compile-result", id: compile.id, result: compileMarkdownSync(compile.request) });
    });
    expect(host.querySelector("strong")?.textContent).toBe("整块淡入");
    expect(host.querySelector(".whitespace-pre-wrap")).toBeNull();
    expect(host.textContent).not.toContain("**整块淡入**");
    unmount();
    // The compiled tree is cached: a remount is rich at once without another worker compile.
    const again = mount();
    act(() => again.root.render(<Markdown text={text} fade />));
    expect(again.host.querySelector("strong")?.textContent).toBe("整块淡入");
    expect(again.host.querySelector(".whitespace-pre-wrap")).toBeNull();
    expect(compileRequests(worker)).toHaveLength(1);
    expect(FakeWorker.instances).toHaveLength(1);
    again.unmount();
  });

  it("falls back to the main-thread compiler when the worker errors, without leaving the block plain", async () => {
    FakeWorker.handler = (worker, message) => {
      if (message.kind === "compile") queueMicrotask(() => worker.fail());
    };
    const { host, root, unmount } = mount();
    await act(async () => root.render(<Markdown text={"### Fallback\n\n**works**"} />));
    await act(async () => {
      await vi.waitFor(() => expect(host.querySelector("h3")?.textContent).toBe("Fallback"), { timeout: 2000 });
    });
    expect(host.querySelector("strong")?.textContent).toBe("works");
    expect(markdownWorkerSupported()).toBe(false);
    unmount();
  });

  it("falls back cleanly when worker.postMessage throws synchronously", async () => {
    FakeWorker.handler = () => {
      throw new Error("worker postMessage failed");
    };
    const result = await compileInWorker({
      source: "**fallback**",
      lineBreaks: false,
      sharePreview: false,
      katex: false,
      highlight: false,
      images: "",
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });
    expect(result.tree.children.length).toBeGreaterThan(0);
    expect(markdownWorkerSupported()).toBe(false);
    await expect(warmupMarkdownWorker()).resolves.toBeUndefined();
  });

  it("preserves omitted children for unknown languages during main-thread highlight fallback", async () => {
    FakeWorker.handler = (worker, message) => {
      if (message.kind === "highlight") queueMicrotask(() => worker.fail());
    };
    const progress: Array<{ className: string; children?: unknown[] }> = [];
    const handle = requestHighlight({
      className: "language-nosuchlang",
      text: "keep visible",
      priority: "visible",
      onProgress: (partial) => progress.push(partial),
    });
    const done = await handle.done;
    expect(done).toEqual({ className: "hljs language-nosuchlang" });
    expect(progress).toEqual([{ className: "hljs language-nosuchlang" }]);
  }, 20_000);

  it("rejects with AbortError without sending a spurious cancel when onProgress aborts on the final chunk", async () => {
    FakeWorker.handler = () => {};
    const controller = new AbortController();
    const handle = requestHighlight({
      className: "language-ts",
      text: "const a = 1",
      priority: "visible",
      signal: controller.signal,
      onProgress: () => controller.abort(),
    });
    const worker = FakeWorker.instances[0];
    const req = worker.posted.find((m): m is Extract<MarkdownWorkerRequest, { kind: "highlight" }> => m.kind === "highlight")!;
    worker.reply({ kind: "highlight-chunk", id: req.id, index: 0, total: 1, className: "hljs language-ts", tokens: ["const a = 1"] });
    await expect(handle.done).rejects.toMatchObject({ name: "AbortError" });
    expect(worker.posted.filter((m) => m.kind === "cancel")).toEqual([]);
  });

  it("recovers from transient runtime worker crashes up to bounded restarts, then permanently falls back", async () => {
    const req = (source: string) => ({
      source,
      lineBreaks: false,
      sharePreview: false,
      katex: false,
      highlight: false,
      images: "" as const,
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });
    // First compile succeeds so worker is proven ready (workerEverReady = true)
    compileInProcess();
    const ok = await compileInWorker(req("hello world"));
    expect(ok).toBeTruthy();
    expect(FakeWorker.instances).toHaveLength(1);
    expect(markdownWorkerSupported()).toBe(true);

    // Runtime crash #1 and #2: pending request falls back to main thread, worker stays supported and restarts
    for (let crashNum = 1; crashNum <= 2; crashNum++) {
      FakeWorker.handler = (worker) => { queueMicrotask(() => worker.fail()); };
      const fallback = await compileInWorker(req(`crash ${crashNum}`));
      expect(fallback).toBeTruthy();
      expect(FakeWorker.instances[crashNum - 1].terminated).toBe(true);
      expect(markdownWorkerSupported()).toBe(true);
    }

    // Runtime crash #3 exceeds MAX_WORKER_RESTARTS (2): permanently disables worker
    FakeWorker.handler = (worker) => { queueMicrotask(() => worker.fail()); };
    const finalFallback = await compileInWorker(req("crash 3"));
    expect(finalFallback).toBeTruthy();
    expect(markdownWorkerSupported()).toBe(false);
    expect(FakeWorker.instances).toHaveLength(3);
  });

  it("ignores stale error/message events from a terminated worker after a restart", async () => {
    const req = (source: string) => ({
      source,
      lineBreaks: false,
      sharePreview: false,
      katex: false,
      highlight: false,
      images: "" as const,
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });
    compileInProcess();
    await compileInWorker(req("first ok"));
    const firstWorker = FakeWorker.instances[0];
    const savedOnError = firstWorker.onerror;

    // Crash worker #1 once
    FakeWorker.handler = (worker) => { queueMicrotask(() => worker.fail()); };
    await compileInWorker(req("trigger crash"));
    expect(firstWorker.terminated).toBe(true);
    expect(firstWorker.onerror).toBeNull();
    expect(firstWorker.onmessage).toBeNull();
    expect(firstWorker.onmessageerror).toBeNull();

    // Restart worker #2 and verify stale callback from worker #1 cannot kill worker #2
    compileInProcess();
    const secondPromise = compileInWorker(req("second ok"));
    const secondWorker = FakeWorker.instances[1];
    expect(secondWorker).toBeTruthy();
    savedOnError?.({ preventDefault() {} } as ErrorEvent);
    expect(secondWorker.terminated).toBe(false);
    expect(markdownWorkerSupported()).toBe(true);
    expect(await secondPromise).toBeTruthy();
  });

  it("does not double-count restarts when postMessage synchronously triggers onerror and throws", async () => {
    const req = (source: string) => ({
      source,
      lineBreaks: false,
      sharePreview: false,
      katex: false,
      highlight: false,
      images: "" as const,
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });
    compileInProcess();
    await compileInWorker(req("warm"));
    expect(FakeWorker.instances).toHaveLength(1);

    // Crash #1: postMessage triggers onerror AND throws synchronously -> must consume only 1 restart, not 2.
    FakeWorker.handler = (worker) => {
      worker.fail();
      throw new Error("DataCloneError");
    };
    await expect(compileInWorker(req("sync crash 1"))).resolves.toBeTruthy();
    expect(markdownWorkerSupported()).toBe(true);

    // Crash #2: still allowed (2nd of 2 restarts).
    FakeWorker.handler = (worker) => {
      worker.fail();
      throw new Error("DataCloneError");
    };
    await expect(compileInWorker(req("sync crash 2"))).resolves.toBeTruthy();
    expect(markdownWorkerSupported()).toBe(true);

    // Crash #3: exceeds MAX_WORKER_RESTARTS (2) -> now permanently disabled.
    FakeWorker.handler = (worker) => {
      worker.fail();
      throw new Error("DataCloneError");
    };
    await expect(compileInWorker(req("sync crash 3"))).resolves.toBeTruthy();
    expect(markdownWorkerSupported()).toBe(false);
    expect(FakeWorker.instances).toHaveLength(3);
  });

  it("preserves readiness-gated restart and disable FSM invariants across deterministic seeded interleavings", async () => {
    const SEEDS = 64;
    const STEPS = 48;
    const MAX_RESTARTS = 2;

    const makeReq = (source: string) => ({
      source,
      lineBreaks: false,
      sharePreview: false,
      katex: false,
      highlight: false,
      images: "" as const,
      agentEmbeds: false,
      linkable: [],
      shorten: [],
    });

    for (let seed = 1; seed <= SEEDS; seed++) {
      resetMarkdownWorkerForTests();
      FakeWorker.instances = [];
      const rng = createPrng(seed * 104729);

      // Shadow FSM model for readiness-gated restart & permanent-disable transitions.
      const fsm: {
        everReady: boolean;
        restarts: number;
        failed: boolean;
        activeWorker: FakeWorker | null;
      } = {
        everReady: false,
        restarts: 0,
        failed: false,
        activeWorker: null,
      };

      type SavedWorker = {
        worker: FakeWorker;
        savedOnMessage: FakeWorker["onmessage"];
        savedOnError: FakeWorker["onerror"];
        savedOnMessageError: FakeWorker["onmessageerror"];
        requests: MarkdownWorkerRequest[];
      };
      const savedWorkers: SavedWorker[] = [];

      const modelFail = (target: FakeWorker) => {
        if (fsm.activeWorker !== target) return;
        fsm.activeWorker = null;
        if (!fsm.everReady || fsm.restarts >= MAX_RESTARTS) {
          fsm.failed = true;
        } else {
          fsm.restarts++;
        }
      };

      type PendingCall = {
        kind: "compile" | "warmup" | "highlight";
        controller?: AbortController;
        setPriority?: (p: HighlightPriority) => void;
        promise: Promise<unknown>;
        aborted: boolean;
        explicitWorkerError: boolean;
        settled: boolean;
        outcome?: "resolved" | "rejected";
        error?: unknown;
      };
      const calls: PendingCall[] = [];

      let postFault: "none" | "throw" | "sync-fail-and-throw" = "none";
      FakeWorker.handler = (worker, message) => {
        let entry = savedWorkers.find((s) => s.worker === worker);
        if (!entry) {
          entry = {
            worker,
            savedOnMessage: worker.onmessage,
            savedOnError: worker.onerror,
            savedOnMessageError: worker.onmessageerror,
            requests: [],
          };
          savedWorkers.push(entry);
          fsm.activeWorker = worker;
        }
        entry.requests.push(message);
        if (message.kind === "cancel" || message.kind === "priority") return;
        const fault = postFault;
        postFault = "none";
        if (fault === "sync-fail-and-throw") {
          worker.fail();
          modelFail(worker);
          throw new Error("sync postMessage throw after onerror");
        }
        if (fault === "throw") {
          modelFail(worker);
          throw new Error("postMessage throw");
        }
      };

      const track = (call: PendingCall) => {
        call.promise.then(
          () => {
            call.settled = true;
            call.outcome = "resolved";
          },
          (err) => {
            call.settled = true;
            call.outcome = "rejected";
            call.error = err;
          },
        );
        calls.push(call);
      };

      for (let step = 0; step < STEPS; step++) {
        const op = rng.int(11);
        const beforeCount = FakeWorker.instances.length;

        if (op <= 3) {
          const wasFailedBefore = fsm.failed;
          const reqKind = rng.int(3);
          const faultRoll = rng.next();
          if (!wasFailedBefore) {
            if (faultRoll < 0.06) postFault = "throw";
            else if (faultRoll < 0.11) postFault = "sync-fail-and-throw";
          }
          if (reqKind === 0) {
            const controller = new AbortController();
            const preAborted = rng.next() < 0.12;
            if (preAborted) controller.abort();
            track({
              kind: "compile",
              controller,
              promise: compileInWorker(makeReq(`seed ${seed} step ${step}`), controller.signal),
              aborted: preAborted,
              explicitWorkerError: false,
              settled: false,
            });
          } else if (reqKind === 1) {
            track({
              kind: "warmup",
              promise: warmupMarkdownWorker(),
              aborted: false,
              explicitWorkerError: false,
              settled: false,
            });
          } else {
            const controller = new AbortController();
            const preAborted = rng.next() < 0.12;
            if (preAborted) controller.abort();
            const abortOnProgress = rng.next() < 0.25;
            const call: PendingCall = {
              kind: "highlight",
              controller,
              promise: Promise.resolve(),
              aborted: preAborted,
              explicitWorkerError: false,
              settled: false,
            };
            const handle = requestHighlight({
              className: "language-ts",
              text: `const x_${step} = ${seed};`,
              priority: "visible",
              signal: controller.signal,
              onProgress: () => {
                if (abortOnProgress && !controller.signal.aborted) {
                  call.aborted = true;
                  controller.abort();
                }
              },
            });
            call.promise = handle.done;
            call.setPriority = handle.setPriority;
            track(call);
          }
          postFault = "none";
          if (wasFailedBefore) {
            expect(FakeWorker.instances.length).toBe(beforeCount);
          }
        } else if (op === 4 && fsm.activeWorker && !fsm.activeWorker.terminated) {
          const live = fsm.activeWorker;
          const saved = savedWorkers.find((s) => s.worker === live);
          const workReqs = saved?.requests.filter((r) => r.kind === "compile" || r.kind === "warmup" || r.kind === "highlight") ?? [];
          if (workReqs.length > 0) {
            const req = workReqs[rng.int(workReqs.length)]!;
            fsm.everReady = true;
            if (req.kind === "compile") {
              if (rng.next() < 0.85) {
                live.reply({ kind: "compile-result", id: req.id, result: compileMarkdownSync(req.request) });
              } else {
                live.reply({ kind: "compile-error", id: req.id, message: "bad md" });
                for (const c of calls) {
                  if (c.kind === "compile" && !c.settled) c.explicitWorkerError = true;
                }
              }
            } else if (req.kind === "warmup") {
              live.reply({ kind: "warmup-done", id: req.id });
            } else if (req.kind === "highlight") {
              const mode = rng.int(3);
              if (mode === 0) {
                live.reply({ kind: "highlight-result", id: req.id, result: { className: "hljs language-ts", children: ["ok"] } });
              } else if (mode === 1) {
                live.reply({
                  kind: "highlight-chunk",
                  id: req.id,
                  index: 0,
                  total: 1,
                  className: "hljs language-ts",
                  tokens: ["tok"],
                });
              } else {
                live.reply({ kind: "highlight-error", id: req.id, message: "hl err" });
                for (const c of calls) {
                  if (c.kind === "highlight" && !c.settled) c.explicitWorkerError = true;
                }
              }
            }
          }
        } else if (op === 5 && fsm.activeWorker && !fsm.activeWorker.terminated) {
          const victim = fsm.activeWorker;
          if (rng.next() < 0.5) victim.fail();
          else victim.onmessageerror?.();
          modelFail(victim);
          expect(victim.terminated).toBe(true);
        } else if (op === 6) {
          const cancellable = calls.filter((c) => !c.settled && c.controller && !c.controller.signal.aborted);
          if (cancellable.length > 0) {
            const pick = cancellable[rng.int(cancellable.length)]!;
            pick.aborted = true;
            pick.controller!.abort();
          }
        } else if (op === 7) {
          const hl = calls.filter((c) => c.setPriority);
          if (hl.length > 0) {
            const pick = hl[rng.int(hl.length)]!;
            pick.setPriority?.(rng.next() < 0.5 ? "near" : "offscreen");
          }
        } else if (op >= 8) {
          const dead = savedWorkers.find((s) => s.worker.terminated);
          if (dead) {
            const liveBefore = fsm.activeWorker;
            const kind = rng.int(3);
            if (kind === 0) dead.savedOnError?.({ preventDefault() {} } as ErrorEvent);
            else if (kind === 1) dead.savedOnMessageError?.();
            else dead.savedOnMessage?.({ data: { kind: "warmup-done", id: 999_999 } } as MessageEvent<MarkdownWorkerReply>);
            if (liveBefore) {
              expect(liveBefore.terminated).toBe(false);
            }
          }
        }

        // Core FSM invariants after every step
        expect(markdownWorkerSupported()).toBe(!fsm.failed);
        const maxAllowedWorkers = fsm.everReady ? 1 + MAX_RESTARTS : 1;
        expect(FakeWorker.instances.length).toBeLessThanOrEqual(maxAllowedWorkers);
      }

      // Trigger final drain: fail any remaining live worker so all pending requests fall back cleanly to main thread.
      if (fsm.activeWorker && !fsm.activeWorker.terminated) {
        const victim = fsm.activeWorker;
        victim.fail();
        modelFail(victim);
      }
      await Promise.allSettled(calls.map((c) => c.promise));

      for (const call of calls) {
        expect(call.settled).toBe(true);
        if (call.aborted) {
          if (call.outcome === "rejected" && !call.explicitWorkerError) {
            expect((call.error as { name?: string })?.name).toBe("AbortError");
          }
        } else if (call.outcome === "rejected") {
          expect(call.explicitWorkerError).toBe(true);
        }
      }
    }
  }, 20_000);
});

// @vitest-environment jsdom
// Path answers that arrive while a reply streams: which chunks are parsed again, and that none is left as it was.
import { act } from "react";
import type { Root as Tree } from "hast";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

// What the machine has, by working directory and path; anything else is missing. It answers when the test says so.
const machine = vi.hoisted(() => ({ kinds: new Map<string, string>(), asked: [] as (() => void)[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve) => {
    const query = new URL(url, "http://x").searchParams;
    machine.asked.push(() => resolve({ stats: query.get("paths")!.split("\n").map((path) => ({ path, kind: machine.kinds.get(`${query.get("cwd")} ${path}`) ?? "missing" })) }));
  }),
}));

const parses = vi.hoisted(() => ({ texts: [] as string[] }));
vi.mock("react-markdown", async (orig) => {
  const real = await orig<typeof import("react-markdown")>();
  return {
    ...real,
    default: (options: Parameters<typeof real.default>[0]) => {
      parses.texts.push((options.children ?? "").trim());
      return real.default(options);
    },
  };
});

// Those who listen for the hub's hello, to say it to them.
const hello = vi.hoisted(() => [] as ((msg: Record<string, unknown>) => void)[]);
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return { ...real, onHubEvent: (type: string, listener: (typeof hello)[number]) => { if (type === "hello") hello.push(listener); return real.onHubEvent(type, listener as never); } };
});

import { askPaths, resetPathPresence } from "../../lib/path-presence";
import { createPrng } from "../../test/mbt-engine";
import { Markdown } from "../Markdown";
import { rehypeChunkPathLinks, samePathLinks, type ChunkPathLinks } from "./chunk-path-links";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const HOUR = 60 * 60e3; // every answer has expired by then
const A = "The cause is in /repo/src/a.ts:12.";
const B = "The notes in /repo/docs/b.txt say so.";
const C = "Nothing to open here.";
const D = "The folder /repo/src/ stays.";
const END = "That is all.";
const reply = (...parts: string[]) => parts.join("\n\n");

let host: HTMLDivElement;
let root: Root;

const has = (path: string, kind: string, cwd = "/repo") => machine.kinds.set(`${cwd} ${path}`, kind);
/** Longer than the pace of streamed text, and than the wait for more paths to ask about. */
const moment = () => act(async () => { await vi.advanceTimersByTimeAsync(200); });
const draw = async (text: string, props: Partial<Parameters<typeof Markdown>[0]> = {}) => {
  await act(async () => root.render(<Markdown text={text} mid="mac" cwd="/repo" streaming {...props} />));
  await moment();
};
/** The machine answers what it was asked. */
const answer = () => act(async () => machine.asked.splice(0).forEach((tell) => tell()));
/** Asks again about a path whose answer has expired. */
const askAgain = async (path: string, cwd = "/repo") => {
  vi.setSystemTime(Date.now() + HOUR);
  askPaths("mac", cwd, [path]);
  await moment();
  await answer();
};
/** The page without the link icons, which follow the answers on their own. */
const markup = (page: HTMLElement) => {
  const copy = page.cloneNode(true) as HTMLElement;
  copy.querySelectorAll("svg").forEach((icon) => icon.remove());
  return copy.innerHTML;
};
const links = () => [...host.querySelectorAll("a")].map((a) => a.textContent);

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date", "performance"] });
  resetPathPresence();
  machine.kinds.clear();
  machine.asked.length = 0;
  has("/repo/src/a.ts", "file");
  has("/repo/docs/b.txt", "file");
  has("/repo/src/", "dir");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPathPresence();
  vi.useRealTimers();
});

describe("path answers in a streaming reply", () => {
  it("parses again only the chunks that name the answered path", async () => {
    await draw(reply(A, C, END));
    await answer();
    expect(links()).toEqual(["/repo/src/a.ts:12"]);

    await draw(reply(A, C, B, END));
    parses.texts.length = 0;
    await answer();
    expect(parses.texts).toEqual([B]);
    expect(links()).toEqual(["/repo/src/a.ts:12", "/repo/docs/b.txt"]);
  });

  it("shortens the file labels of every chunk when the reply settles", async () => {
    const text = reply(A, C, B, D, END);
    await draw(text);
    await answer();
    expect(links()).toEqual(["/repo/src/a.ts:12", "/repo/docs/b.txt", "/repo/src/"]);

    parses.texts.length = 0;
    await draw(text, { streaming: false });
    expect(links()).toEqual(["a.ts:12", "b.txt", "/repo/src/"]);
    expect(parses.texts).toEqual([A, B, END]);
  });

  it("follows a path that appears or goes away, also after answers its chunk had no part in", async () => {
    machine.kinds.delete("/repo /repo/src/a.ts");
    has("/repo/c.txt", "file");
    await draw(reply(A, D, END));
    await answer();
    await draw(reply(A, D, B, END));
    await answer();
    await draw(reply(A, D, B, "See /repo/c.txt too.", END));
    await answer();
    expect(links()).toEqual(["/repo/src/", "/repo/docs/b.txt", "/repo/c.txt"]);

    has("/repo/src/a.ts", "file");
    parses.texts.length = 0;
    await askAgain("/repo/src/a.ts");
    expect(parses.texts).toEqual([A]);
    expect(links()).toEqual(["/repo/src/a.ts:12", "/repo/src/", "/repo/docs/b.txt", "/repo/c.txt"]);

    machine.kinds.delete("/repo /repo/docs/b.txt");
    await askAgain("/repo/docs/b.txt");
    machine.kinds.delete("/repo /repo/src/a.ts");
    parses.texts.length = 0;
    await askAgain("/repo/src/a.ts");
    expect(parses.texts).toEqual([A]);
    expect(links()).toEqual(["/repo/src/", "/repo/c.txt"]);
  });

  it("follows a file that turns into a folder once its label is short", async () => {
    const text = reply(A, B, END);
    await draw(text);
    await answer();
    await draw(text, { streaming: false });
    expect(links()).toEqual(["a.ts:12", "b.txt"]);

    has("/repo/docs/b.txt", "dir");
    parses.texts.length = 0;
    await askAgain("/repo/docs/b.txt");
    expect(parses.texts).toEqual([B]);
    expect(links()).toEqual(["a.ts:12", "/repo/docs/b.txt"]);
  });

  it("follows the answers of the working directory it is given, when both directories had the same ones", async () => {
    for (const cwd of ["/repo", "/copy"]) {
      has("src/a.ts", "file", cwd);
      has("docs/b.txt", "file", cwd);
      askPaths("mac", cwd, ["src/a.ts", "docs/b.txt"]);
    }
    await moment();
    await answer();
    const text = reply("See src/a.ts first.", "Then docs/b.txt.", END);
    await draw(text);
    await draw(text, { cwd: "/copy" });
    expect(host.querySelector("a")?.getAttribute("href")).toContain(encodeURIComponent("/copy/src/a.ts"));

    // Only the directory left behind changes: the labels still go by the other one.
    has("src/a.ts", "dir");
    await askAgain("src/a.ts");
    await draw(text, { cwd: "/copy", streaming: false });
    expect(links()).toEqual(["a.ts", "b.txt"]);
    await draw(text, { cwd: "/copy", streaming: false, readOnly: true });
    expect(links()).toEqual(["a.ts", "b.txt"]);

    has("src/a.ts", "dir", "/copy");
    await askAgain("src/a.ts", "/copy");
    expect(links()).toEqual(["src/a.ts", "b.txt"]);
  });

  it("draws what a fresh mount draws, whatever order text and answers come in", async () => {
    const paths = ["/repo/a.ts", "/repo/b.ts", "/repo/lib/a.ts", "docs/c.txt", "/repo/lib/"];
    const kinds = ["file", "dir", "missing"];
    for (let seed = 1; seed <= 6; seed++) {
      const random = createPrng(seed * 7919);
      let text = "";
      for (let step = 0; step < 16; step++) {
        if (random.int(3)) text += `${random.pick(["See", "- item", "**Bold**", "`code`"])} ${random.pick(paths)} and \`${random.pick(paths)}\` here.${random.pick([" ", "\n", "\n\n", "\n\n"])}`;
        const path = random.pick(paths);
        has(path, random.pick(kinds));
        const settled = step === 15;
        await draw(text, { streaming: !settled, skipFade: true });
        if (random.int(2)) await askAgain(path);
        else await answer();

        const other = document.createElement("div");
        const fresh = createRoot(other);
        const again = (streaming: boolean) => act(async () => fresh.render(<Markdown text={text} mid="mac" cwd="/repo" streaming={streaming} skipFade />));
        await again(true);
        if (settled) await again(false);
        expect(markup(host), `seed ${seed}, step ${step}`).toBe(markup(other));
        act(() => fresh.unmount());
      }
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
});

describe("links to the hub's own pages, whose address comes with its hello", () => {
  const TASK = "See [the task](https://hub.example/todos?id=todo_1).";
  const href = () => host.querySelector("a")?.getAttribute("href");
  const say = (public_url: string) => act(async () => hello.forEach((tell) => tell({ type: "hello", public_url, endpoints: [] })));
  afterEach(() => say(""));

  it("are drawn again in a finished reply when the answer leaves its tree as it was", async () => {
    await draw(`${TASK} It was in /repo/gone.ts.`, { streaming: false });
    expect(href()).toBe("https://hub.example/todos?id=todo_1");
    await say("https://hub.example");
    await answer();
    expect(href()).toBe("/todos?id=todo_1");
  });

  it("are drawn again in a sealed chunk when another chunk's path is answered", async () => {
    await draw(reply(TASK, A, END));
    await answer();
    await draw(reply(TASK, A, B, END));
    expect(href()).toBe("https://hub.example/todos?id=todo_1");
    await say("https://hub.example");
    await answer();
    expect(href()).toBe("/todos?id=todo_1");
  });
});

describe("samePathLinks", () => {
  const known = (...paths: string[]): ChunkPathLinks => ({ linkable: (path) => paths.includes(path), files: new Set(), asked: new Map() });
  const plugin = (answers: ChunkPathLinks) => (rehypeChunkPathLinks(answers, 0, A) as () => (tree: Tree) => void)();
  const parse = (answers: ChunkPathLinks) => plugin(answers)({ type: "root", children: [{ type: "text", value: A }] });

  it("takes a chunk for changed unless it knows what the chunk looked up", () => {
    const first = known("/repo/src/a.ts");
    expect(samePathLinks(first, known("/repo/src/a.ts"), 0, A)).toBe(false);
    parse(first);
    expect(samePathLinks(first, known("/repo/src/a.ts", "/repo/docs/b.txt"), 0, A)).toBe(true);
    expect(samePathLinks(first, known("/repo/docs/b.txt"), 0, A)).toBe(false);
    expect(samePathLinks(first, known("/repo/src/a.ts"), 0, `${A} More.`)).toBe(false);
    expect(samePathLinks(first, known("/repo/src/a.ts"), 9, A)).toBe(false);
    expect(samePathLinks(first, null, 0, A)).toBe(false);
    expect(samePathLinks(null, first, 0, A)).toBe(false);
  });

  it("keeps what a chunk looked up when a later render is thrown away before it parses", () => {
    const first = known("/repo/src/a.ts");
    parse(first);
    plugin(first);
    expect(samePathLinks(first, known(), 0, A)).toBe(false);
  });
});

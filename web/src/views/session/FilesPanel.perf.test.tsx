// @vitest-environment jsdom
// What the Files panel's tree draws again beside a running chat: only the rows that differ. What a row reads from outside
// its props (the version in a thumbnail's address, the table of file icons) still follows each render of the panel.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
const seen = vi.hoisted(() => ({ rows: [] as string[], offline: false, asked: 0 }));
vi.mock("../../lib/use-fs-live", () => ({ useFsLive: () => {} }));
vi.mock("../../lib/on-demand", async (original) => {
  const real = await original<typeof import("../../lib/on-demand")>();
  const fileKinds = <M,>(load: () => Promise<M>) => () => { seen.asked++; return seen.offline ? Promise.reject(new Error("offline")) : load(); };
  return { ...real, onDemand: <M,>(load: () => Promise<M>) => real.onDemand(String(load).includes("file-kinds") ? fileKinds(load) : load) };
});
vi.mock("./files/file-glyph", async (original) => {
  const real = await original<typeof import("./files/file-glyph")>();
  return { ...real, FileGlyph: (props: Parameters<typeof real.FileGlyph>[0]) => { seen.rows.push(props.name); return <real.FileGlyph {...props} />; } };
});
import { setToken } from "../../lib/api";
import { applyMachine, getState } from "../../lib/store";
import type { Item } from "../../lib/types";
import { mockUrlSignResponse } from "../../test/url-sign-fixture";
import { publishTranscript, unpublishTranscript } from "../chat/transcript-share";
import type { Transcript } from "../chat/useTranscript";
import { FilesPanel } from "./FilesPanel";
import { FilesTree } from "./files/FilesTree";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
const owner = {};
const file = (name: string) => ({ name, dir: false, size: 1 });
const LISTINGS: Record<string, unknown[]> = {
  "/work": [{ name: "app", dir: true, size: 0 }, file("z.ts")],
  "/work/app": [{ name: "src", dir: true, size: 0 }, file("a.ts"), file("b.ts"), { ...file("p.png"), mtime: "2026-12-01" }],
  "/work/app/src": [file("c.ts")],
  "/work/folders": [{ name: "src", dir: true, size: 0 }],
};
const GIT = { is_repo: true, root: "/work/app", files: [{ path: "src/c.ts", index: ".", worktree: "M", added: 1, deleted: 0 }], commits: [] };
const read = (seq: number, path: string) => ({ id: `i${seq}#0`, seq, role: "assistant", kind: "tool_use", tool_name: "Read", tool_use_id: `t${seq}`, tool_input: { file_path: path } }) as Item;
const publish = (items: Item[], streaming = "") => publishTranscript(owner, "m1", "s1", { items, streaming } as Transcript);
const button = (path: string) => host.querySelector<HTMLButtonElement>(`[role="treeitem"] button[title^="${path}"]`)!;
/** The rows `run` draws. */
const draws = async (run: () => unknown) => {
  seen.rows = [];
  await act(async () => { run(); });
  return seen.rows;
};
const mount = async () => {
  publish([read(1, "/work/app/a.ts")]);
  await act(async () => root.render(<FilesPanel mid="m1" sid="s1" cwd="/work/app" onClose={() => {}} />));
  await vi.waitFor(() => expect(button("/work/app/src").querySelector('[role="img"]')).not.toBeNull()); // its Git mark
  await act(async () => { await vi.dynamicImportSettled(); });
};

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("persona.files.view", "tree");
  setToken("synthetic-A");
  seen.offline = false;
  Object.assign(getState(), { features: [], machines: [] });
  vi.stubGlobal("matchMedia", (media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const u = new URL(String(input), "http://local.invalid"), path = u.searchParams.get("path") ?? "";
    if (u.pathname.endsWith("/url-sign")) return Response.json(mockUrlSignResponse(init));
    return Response.json(u.pathname.endsWith("/fs") ? { path, entries: LISTINGS[path] ?? [], truncated: false } : GIT);
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  unpublishTranscript(owner, "m1", "s1");
  host.remove();
  setToken("");
  vi.unstubAllGlobals();
});

it("asks for no table of file icons while only folders show", async () => {
  await act(async () => root.render(<FilesPanel mid="m1" sid="s1" cwd="/work/folders" onClose={() => {}} />));
  await vi.waitFor(() => expect(button("/work/folders/src")).not.toBeNull());
  expect(seen.asked).toBe(0);
});

it("asks again for the table of icons that failed to load, and draws no row for a reply's words", async () => {
  seen.offline = true;
  await mount();
  const items = [read(1, "/work/app/a.ts")];
  await act(async () => publish(items));
  seen.offline = false;
  seen.asked = 0;
  expect(await draws(() => publish(items, "The"))).toEqual([]);
  expect(seen.asked).toBe(1);
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(await draws(() => publish(items, "The reply so far"))).toEqual([]);
  expect(seen.asked).toBe(1);
});

it("draws the row whose file an item touched", async () => {
  await mount();
  expect(await draws(() => publish([read(1, "/work/app/a.ts"), read(2, "/work/app/b.ts")]))).toEqual(["b.ts"]);
  expect(button("/work/app/b.ts").dataset.activity).toBe("read");
});

it("draws the folder that opens and what is in it", async () => {
  await mount();
  expect(await draws(() => button("/work/app/src").click())).toEqual(["src", "c.ts"]);
  expect(await draws(() => button("/work/app/src").click())).toEqual(["src"]);
});

it("draws every row once they can be picked, and for each pick", async () => {
  await mount();
  const pick = (path: string) => draws(() => button(path).dispatchEvent(new MouseEvent("click", { bubbles: true, ctrlKey: true })));
  const picked = () => host.querySelectorAll('[role="treeitem"] input:checked').length;
  expect(await pick("/work/app/a.ts")).toEqual(["src", "a.ts", "b.ts", "p.png"]);
  expect(picked()).toBe(1);
  await pick("/work/app/b.ts");
  expect(picked()).toBe(2);
  await pick("/work/app/a.ts");
  expect(picked()).toBe(1);
});

it("opens a row's menu in the folder gone to", async () => {
  await mount();
  await act(async () => host.querySelector<HTMLButtonElement>('button[title="/work"]')!.click());
  await vi.waitFor(() => expect(button("/work/z.ts")).not.toBeNull());
  await act(async () => { button("/work/z.ts").dispatchEvent(new MouseEvent("contextmenu", { bubbles: true })); });
  expect(document.querySelector('[role="menu"]')).not.toBeNull();
});

it("draws the two rows whose highlight moves when another file is opened", async () => {
  const same = { onOpenFile: () => {}, onShowHidden: () => {} };
  const show = (activePath: string) => root.render(<FilesTree mid="m1" sid="s1" cwd="/work/app" root="/work/app" reveal={["/work/app"]} activePath={activePath} showHidden={false} git={null} reloads={0} {...same} />);
  await act(async () => show("/work/app/a.ts"));
  await vi.waitFor(() => expect(button("/work/app/b.ts")).not.toBeNull());
  expect(await draws(() => show("/work/app/b.ts"))).toEqual(["a.ts", "b.ts"]);
});

it("asks for a thumbnail anew when the computer's node was upgraded", async () => {
  localStorage.setItem("persona.thumbNodeVersions", JSON.stringify({ m1: "1.0" }));
  Object.assign(getState(), { features: ["file_thumb", "url_sign"], machines: [{ id: "m1", name: "Work computer", online: true, home: "/work" }] });
  await mount();
  const thumb = () => host.querySelector<HTMLElement>("[data-file-thumb]")!;
  await vi.waitFor(() => expect(thumb().querySelector("img")?.src).toContain("v2-1.0&v=1-2026-12-01"));
  await act(async () => { thumb().querySelector("img")!.dispatchEvent(new Event("error")); });
  expect(thumb().dataset.fileThumb).toBe("failed");
  await act(async () => applyMachine({ ...getState().machines[0], node_version: "2.0" }));
  await vi.waitFor(() => expect(thumb().querySelector("img")?.src).toContain("v2-2.0"));
});

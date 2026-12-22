import { EntryPreferences } from "../src/entry-preferences.js";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { chmod, mkdir, mkdtemp, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import type { BrowserWindow, MenuItemConstructorOptions } from "electron";
import { fileMenuTarget, installFileMenu, localFile } from "../src/file-menu.js";
import { parseHubAddress } from "../src/urls.js";

const hub = parseHubAddress("https://hub.example/base");
const pageURL = hub.url.href + "s/example";
const link = { mediaType: "none", linkURL: hub.url.href + "file?machine=mac&path=%2Ftmp%2Fclip+%2520%23.MP4&inline=1", srcURL: "" } as const;
const video = { mediaType: "video", linkURL: "", srcURL: hub.url.href + "api/v1/machines/mac/file/download?path=%2Ftmp%2Fclip%20%2520%23.MP4&sig=secret&token=private&cwd=%2Ftmp" } as const;
const target = { machine: "mac", path: "/tmp/clip %20#.MP4", video: true, browser: link.linkURL };

test("file links and signed video sources give the browser the same clean subpath route", () => {
  assert.deepEqual(fileMenuTarget(hub, video), target);
  assert.deepEqual(fileMenuTarget(hub, link), target);
  for (const url of [
    "file:///tmp/clip.mp4", "https://other.example/base/file?machine=mac&path=/tmp/a.mp4",
    "https://hub.example/file?machine=mac&path=/tmp/a.mp4", link.linkURL + "&path=/tmp/b.mp4",
    link.linkURL + "&machine=other", link.linkURL + "&target=other", link.linkURL.replace("clip", "%00"),
  ]) assert.equal(fileMenuTarget(hub, { ...link, linkURL: url }), undefined);
  for (const srcURL of [link.linkURL, video.srcURL.replace("download", "thumb"), video.srcURL.replace("MP4", "app")]) {
    assert.equal(fileMenuTarget(hub, { ...video, srcURL }), undefined);
  }
});

// The local-file contract is POSIX-only: chat file targets are produced by a
// Mac node and localFile deliberately rejects backslash/non-"/" paths. The
// filesystem/symlink/mode assertions therefore run only on POSIX runners; on
// Windows the dedicated guard test below covers the platform rejection.
const posixOnly = process.platform === "win32" ? { skip: "POSIX-only local path contract" } : {};

test("local actions require the installed node and a regular file without symlinks", posixOnly, async t => {
  const dir = await mkdtemp(join(await realpath(tmpdir()), "persona-menu-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const file = { ...target, path: join(dir, "sample.mp4") };
  const here = async () => "mac";
  assert.equal(await localFile(file, here), false);
  await writeFile(file.path, "sample", { mode: 0o600 });
  assert.equal(await localFile(file, here), true);
  assert.equal(await localFile(file, async () => "remote"), false);
  assert.equal(await localFile(file, async () => { throw new Error("offline"); }), false);
  await symlink(file.path, join(dir, "alias.mp4"));
  await mkdir(join(dir, "package.mp4"));
  for (const path of [dir + "/../sample.mp4", "sample.mp4", join(dir, "alias.mp4"), join(dir, "package.mp4")]) {
    assert.equal(await localFile({ ...file, path }, here), false);
  }
  await chmod(file.path, 0o700);
  assert.equal(await localFile(file, here), false);
});

test("localFile accepts macOS /var -> /private/var system symlink paths while still rejecting symlinks inside /var", posixOnly, async t => {
  const root = process.platform === "darwin" && !tmpdir().startsWith("/var/") ? "/var/tmp" : tmpdir();
  const dir = await mkdtemp(join(root, "persona-menu-var-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const file = { ...target, path: join(dir, "clip.mp4") };
  const here = async () => "mac";
  await writeFile(file.path, "sample", { mode: 0o600 });
  if (process.platform === "darwin") {
    assert.ok(file.path.startsWith("/var/"), `expected /var/ path on darwin, got ${file.path}`);
    assert.equal(await realpath(file.path), "/private" + file.path);
  }
  assert.equal(await localFile(file, here), true, "regular file under /var must be recognized as local");
  const alias = join(dir, "alias.mp4");
  await symlink(file.path, alias);
  assert.equal(await localFile({ ...file, path: alias }, here), false, "symlink inside /var must still be rejected");
});

// The path guard is platform-independent even though the filesystem
// fixture above is POSIX-only: Windows-style and relative paths are always
// rejected, regardless of the reported node identity.
test("localFile rejects non-POSIX and non-normalized paths on every platform", async () => {
  const here = async () => "mac";
  for (const path of [
    "D:\\a\\persona-menu\\sample.mp4",
    "C:/tmp/sample.mp4",
    "relative/sample.mp4",
    "/tmp/../etc/sample.mp4",
    "/tmp/./sample.mp4",
  ]) {
    assert.equal(await localFile({ ...target, path }, here), false, path);
  }
});

const turn = () => new Promise<void>(resolve => setImmediate(resolve));
function fixture(enabled = true) {
  const entries = new EntryPreferences("darwin", { update: async () => {} }, { fileMenu: enabled });
  let probes = 0;
  let intercepted = 0;
  const frame = {};
  const contents = Object.assign(new EventEmitter(), { mainFrame: frame, getURL: () => pageURL, isDestroyed: () => false });
  const window = { webContents: contents, isDestroyed: () => false } as unknown as BrowserWindow;
  const actions: string[] = [];
  let local = true;
  let items: MenuItemConstructorOptions[] = [];
  const native = {
    Menu: { buildFromTemplate: (template: MenuItemConstructorOptions[]) => ({ popup: () => { items = template; } }) },
    shell: {
      openPath: async (path: string) => { actions.push("play " + path); return ""; },
      openExternal: async (url: string) => { actions.push("browser " + url); },
      showItemInFolder: (path: string) => actions.push("reveal " + path),
    },
    dialog: { showMessageBox: () => actions.push("error") },
  };
  installFileMenu(window, () => hub, { file_play_browser: "Browser", file_play_default: "Player", file_show_finder: "Finder" },
    native as unknown as Parameters<typeof installFileMenu>[3], entries, async () => { probes++; return local; });
  return {
    entries, probes: () => probes, intercepted: () => intercepted,
    actions, contents, setRemote: () => { local = false; },
    async show(source: object) {
      items = [];
      contents.emit("context-menu", { preventDefault() { intercepted++; } }, { pageURL, frame, ...source });
      await turn();
      return items.filter(i => i.click).map(i => i.label);
    },
    async choose(label: string) {
      const item = items.find(i => i.label === label);
      assert.ok(item?.click);
      Reflect.apply(item.click, undefined, []);
      await turn();
    },
  };
}

test("only a menu selection opens a file, with Finder also available for non-video files", async () => {
  const f = fixture();
  for (const source of [link, video]) assert.deepEqual(await f.show(source), ["Browser", "Player", "Finder"]);
  assert.deepEqual(f.actions, []);
  for (const label of ["Browser", "Player", "Finder"]) await f.choose(label);
  assert.deepEqual(f.actions, ["browser " + link.linkURL, "play " + target.path, "reveal " + target.path]);
  assert.deepEqual(await f.show({ ...link, linkURL: link.linkURL.replace("MP4", "zip") }), ["Finder"]);
  f.setRemote();
  assert.deepEqual(await f.show(video), ["Browser"]);
});

test("subframes, changed documents and a changed local identity cannot dispatch local actions", async () => {
  const f = fixture();
  assert.deepEqual(await f.show({ ...link, frame: {} }), []);
  assert.deepEqual(await f.show({ ...link, pageURL: "https://other.example/" }), []);
  await f.show(link);
  f.setRemote();
  await f.choose("Player");
  assert.deepEqual(f.actions, ["error"]);
  f.contents.mainFrame = {};
  await f.choose("Finder");
  await f.choose("Browser");
  assert.deepEqual(f.actions, ["error"]);
});

test("the Mac file menu leaves right-click alone until enabled and does not dispatch after opt-out", async () => {
  const f = fixture(false);
  assert.deepEqual(await f.show(link), []);
  assert.equal(f.probes(), 0);
  assert.equal(f.intercepted(), 0);
  await f.entries.setShortcut("fileMenu", true);
  assert.deepEqual(await f.show(video), ["Browser", "Player", "Finder"]);
  await f.entries.setShortcut("fileMenu", false);
  await f.choose("Player");
  await f.choose("Browser");
  assert.deepEqual(f.actions, []);
  assert.deepEqual(await f.show(video), []);
  assert.equal(f.probes(), 1);
  assert.equal(f.intercepted(), 1);
});

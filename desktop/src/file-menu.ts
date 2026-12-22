import type { EntryPreferences } from "./entry-preferences.js";
import { lstat, realpath } from "node:fs/promises";
import { basename, posix } from "node:path";
import type { BrowserWindow, ContextMenuParams, MenuItemConstructorOptions } from "electron";
import { FILE } from "./shell-actions.js";
import type { DesktopStrings } from "./strings.js";
import { localNodeMachineId } from "./terminal-local.js";
import { connectPersonaNode } from "./terminal-node-path.js";
import { inHub } from "./urls.js";
import type { HubAddress } from "./urls.js";

type Source = Pick<ContextMenuParams, "mediaType" | "linkURL" | "srcURL">;
type FileTarget = { machine: string; path: string; browser?: string; video: boolean };

// Only accept the two routes used by MachinePathLink and MediaPlayer. A video source
// can carry a short-lived signature. The browser signs its own request after sign-in.
export function fileMenuTarget(hub: HubAddress, source: Source): FileTarget | undefined {
  const player = source.mediaType === "video";
  const raw = player ? source.srcURL : source.linkURL;
  if (!raw || !inHub(hub, raw)) return;
  const url = new URL(raw);
  const route = url.pathname.slice(hub.url.pathname.length);
  const params = url.searchParams;
  let machine: string;
  if (player) {
    const match = /^api\/v1\/machines\/([^/]+)\/file\/download$/.exec(route);
    if (!match || params.has("machine")) return;
    try { machine = decodeURIComponent(match[1]!); } catch { return; }
  } else {
    if (route !== "file" || params.getAll("machine").length !== 1 || params.has("target")) return;
    machine = params.get("machine")!;
  }
  const path = params.get("path");
  if (!machine || /[\p{Cc}\p{Z}/\\]/u.test(machine) || !path || params.getAll("path").length !== 1 ||
      path.length > 4096 || /[\p{Cc}\p{Cf}\uFFFD]/u.test(path)) return;
  const video = /\.(mp4|m4v|mov|webm|ogv|mkv|avi)$/i.test(path);
  if (player && !video) return;
  const target: FileTarget = { machine, path, video };
  if (video && !/\.(mkv|avi)$/i.test(path)) {
    const page = new URL("file", hub.url);
    page.search = new URLSearchParams({ machine, path, inline: "1" }).toString();
    target.browser = page.href;
  }
  return target;
}

// Never infer locality from the Hub address, filename, or existence of a matching path.
export async function localFile(target: FileTarget, identify = () =>
  localNodeMachineId(connectPersonaNode, AbortSignal.timeout(500))): Promise<boolean> {
  const { path } = target;
  if (!path.startsWith("/") || path.includes("\\") || posix.normalize(path) !== path) return false;
  try {
    if (await identify() !== target.machine) return false;
    const canonical = await realpath(path);
    if (canonical !== path && !((path.startsWith("/tmp/") || path.startsWith("/var/")) && canonical === "/private" + path)) return false;
    const stat = await lstat(path);
    return stat.isFile() && (!target.video || !(stat.mode & 0o111));
  } catch {
    return false;
  }
}

type Native = Pick<typeof import("electron"), "Menu" | "shell" | "dialog">;

export function installFileMenu(
  window: BrowserWindow,
  currentHub: () => HubAddress | undefined,
  strings: DesktopStrings,
  { Menu, shell, dialog }: Native,
  entries: EntryPreferences,
  isLocal = localFile,
): void {
  const contents = window.webContents;
  contents.on("context-menu", (event, params) => {
    if (!entries.enabled("fileMenu")) return;
    const hub = currentHub();
    const frame = params.frame;
    if (!hub || !frame || frame !== contents.mainFrame || !inHub(hub, params.pageURL) || contents.getURL() !== params.pageURL) return;
    const target = fileMenuTarget(hub, params);
    if (!target) return;
    event.preventDefault();
    const current = () => entries.enabled("fileMenu") && !window.isDestroyed() && !contents.isDestroyed() && currentHub() === hub &&
      contents.mainFrame === frame && contents.getURL() === params.pageURL;
    const failed = () => {
      if (current()) void dialog.showMessageBox(window, { type: "error", message: strings.file_open_failed!, detail: basename(target.path) });
    };
    void isLocal(target).then(local => {
      if (!current()) return;
      const items: MenuItemConstructorOptions[] = [];
      const browser = target.browser;
      if (browser) items.push({ label: strings[FILE.browser]!, click: () => {
        if (current()) void shell.openExternal(browser).catch(failed);
      } });
      if (local) {
        const open = async (play: boolean) => {
          if (!current()) return;
          if (!await isLocal(target)) return failed();
          if (!current()) return;
          if (!play) shell.showItemInFolder(target.path);
          else if (await shell.openPath(target.path)) failed();
        };
        if (target.video) items.push({ label: strings[FILE.player]!, click: () => { void open(true).catch(failed); } });
        items.push({ label: strings[FILE.reveal]!, click: () => { void open(false).catch(failed); } });
      }
      if (!items.length) return;
      items.unshift({ label: basename(target.path), enabled: false }, { type: "separator" });
      Menu.buildFromTemplate(items).popup({ window, x: params.x, y: params.y });
    }).catch(failed);
  });
}

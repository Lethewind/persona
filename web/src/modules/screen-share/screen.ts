// The live screen's page, /screen/<machine id> (docs/extensions/computer-use.md "Live view"): which machine, and which token.
// The app opens it in its web view with its own device token in the fragment (#token=…&embed=1): that one stays in
// this page's memory, is never stored and never traded for a browser token (the web's sign-in link would mint one per
// open). A signed-in browser uses its own.

import { BASE, stripBase } from "../../lib/base";
import { decodeURIComponentSafe } from "../../lib/uri";
import { getToken } from "../../lib/api";
import { t } from "../../i18n";
import { DEFAULT_VNC_PORT } from "../../lib/desktop";

/** `name`: the machine as the app calls it (Mac Studio), shown until the hub says; else its id. `keep`: the app that
 * opened it remembers the Mac's sign-in (#1322: "phone" | "mac"), "" in a browser. `panel`: drawn in the web app's side
 * panel beside a chat (#panel=1), whose header names the computer and closes it: no Back, no name of its own. `retry`:
 * there, under the panel's workspace tabs (#30419, &retry=1), a dropped connection is tried again by itself. */
export type ScreenTarget = { mid: string; token: string; embedded: boolean; name: string; keep: "" | "phone" | "mac"; unlock: boolean; panel?: boolean; retry?: boolean };

const SCREEN_HASH_KEYS = new Set(["token", "embed", "name", "keep", "unlock", "panel", "retry"]);

/** /screen/<mid> → mid; anything else is not the live screen. */
export function screenMachine(pathname: string): string | null {
  const p = pathname.split("/").filter(Boolean);
  if (p.length !== 2 || p[0] !== "screen" || !p[1]) return null;
  const decoded = decodeURIComponentSafe(p[1]);
  return decoded.trim() && !decoded.includes("/") ? decoded : null;
}

/** The page's machine and token, the fragment's token taken out of the address bar's text (returned as rest). */
export function screenTarget(href: string, stored: () => string = getToken): { target: ScreenTarget | null; rest: string } {
  const u = new URL(href);
  const mid = screenMachine(stripBase(u.pathname));
  const rawHash = u.hash.replace(/^#/, "");
  const hash = new URLSearchParams(rawHash);
  const token = hash.get("token")?.trim() ?? "";
  const embedded = hash.get("embed") === "1";
  const name = hash.get("name")?.trim() || "";
  const kept = hash.get("keep");
  const keep = embedded && (kept === "phone" || kept === "mac") ? kept : "";
  const unlock = keep !== "" && hash.get("unlock") === "1"; // one-tap unlock (#1507 a-2): only where the app keeps the sign-in
  const panel = !embedded && hash.get("panel") === "1";
  const retry = panel && hash.get("retry") === "1";
  const restParts = rawHash
    ? rawHash.split("&").filter((part) => {
        const eq = part.indexOf("=");
        const key = decodeURIComponentSafe((eq < 0 ? part : part.slice(0, eq)).replace(/\+/g, " "));
        return !SCREEN_HASH_KEYS.has(key);
      })
    : [];
  const restHash = restParts.join("&");
  const rest = u.pathname + u.search + (restHash ? "#" + restHash : "");
  if (!mid) return { target: null, rest };
  return { target: { mid, token: token || stored(), embedded, name: name || mid, keep, unlock, ...(panel ? { panel } : {}), ...(retry ? { retry } : {}) }, rest };
}

/** The tokenless WebSocket URL that carries the screen's VNC through the hub's port relay (docs/operations/ports.md):
 *  a Mac's Screen Sharing on 5900, or a Linux or Windows desktop's VNC on the port its node reported (lib/desktop.ts
 *  desktopVNCPort). Callers sign via `signSocketURL` before opening the socket. */
export function screenSocket(location: { protocol: string; host: string }, mid: string, port: number = DEFAULT_VNC_PORT, pair?: string): string {
  const scheme = location.protocol === "https:" ? "wss" : "ws";
  const query = pair ? `?pair=${encodeURIComponent(pair)}` : "";
  return `${scheme}://${location.host}${BASE}/api/v1/machines/${encodeURIComponent(mid)}/ports/${port}/connect${query}`;
}

/** The account's short name, from its home directory (/Users/<name> on a Mac, /home/<name> on Linux, #18142): what
 *  the sign-in asks for. */
export function accountOf(home: string | undefined): string {
  const m = /^\/(?:Users|home)\/([^/]+)\/?$/.exec(home ?? "");
  return m ? m[1] : "";
}

/** The sign-in's "Remember" box: where the app keeps the account and password. */
export function keepLabel(keep: ScreenTarget["keep"]): string {
  return keep === "mac" ? t("screen-share-screen.keep_mac") : t("screen-share-screen.keep_phone");
}

/** What the page tells the app that opened it: the Apple apps' WKScriptMessageHandler "screen", or the Android
 * headset app's JavaScript interface "personaScreenAndroid" (it takes strings only, so the message goes as JSON);
 * nothing in a browser. */
export function toApp(message: Record<string, unknown>): void {
  const w = window as unknown as {
    webkit?: { messageHandlers?: { screen?: { postMessage(m: unknown): void } } };
    personaScreenAndroid?: { postMessage(json: string): void };
  };
  w.webkit?.messageHandlers?.screen?.postMessage(message);
  w.personaScreenAndroid?.postMessage(JSON.stringify(message));
}

/** The keysyms that type text on a Mac's lock screen (one-tap unlock): printable Latin-1 as itself, anything else as X11's
 * Unicode keysym (0x01000000 + its code point), then Return. */
export function keysymsOf(text: string): number[] {
  const out: number[] = [];
  for (const ch of text) {
    const cp = ch.codePointAt(0) ?? 0;
    out.push((cp >= 0x20 && cp <= 0x7e) || (cp >= 0xa0 && cp <= 0xff) ? cp : 0x01000000 + cp);
  }
  out.push(0xff0d);
  return out;
}

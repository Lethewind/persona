// The half of lib/links.ts that only a click, the reader panel and the message views run: following and prefetching a
// link, whether a picture is the hub's own (the tap-to-load gate), the context labels and the hand-off of picked text
// to the composer being written in. lib/links.ts keeps where a link opens and the hub's addresses, which the first
// screen reads; this loads with the views that use it.

import { t } from "../i18n";
import { BASE } from "./base";
import { contextXML } from "./context-xml";
import { safeWebURL } from "./format";
import {
  composers, CTRL, currentHubAddresses, isApiPath, linkRoute, matchHubPage, openLink, opensInApp, parse, safeSystemHref,
  waiting, WHOLE, type ComposerHandle, type ContextRef,
} from "./links";
import type { PortLink } from "./port-links";

/** Whether an image URL is this page's or an advertised hub's own (its attachments and extension images), so it loads
 *  inline. Relative and non-http(s) URLs are the hub's too; every other host stays behind the tap-to-load gate. */
export function isOwnImageURL(src: string): boolean {
  // Resolve protocol-relative URLs (//host/x) against the page origin: without a base they fail to parse and would be
  // mistaken for the hub's own, letting a third-party image load past the gate (#8162).
  const u = parse(src.trim(), typeof location !== "undefined" ? location.href : undefined);
  if (!u || (u.protocol !== "http:" && u.protocol !== "https:")) return true;
  return currentHubAddresses().some((a) => a.origin === u.origin);
}

/** Resolves an http(s) URL pointing at this hub (including hello.public_url and same-port loopback aliases) to its
 *  app-relative path, pathname, search and hash; null for external URLs or non-app paths. */
export function hubLinkTarget(url: string, base = BASE): { pathname: string; search: string; hash: string; path: string } | null {
  const safe = safeWebURL(url.trim());
  const su = safe ? parse(safe) : null;
  const hit = su ? matchHubPage(su, currentHubAddresses(base)) : null;
  return hit ? { pathname: hit.pathname, search: hit.search, hash: hit.hash, path: hit.path } : null;
}

// A link relative to the page it is on, as a Markdown file links its own sections and the files beside it: a
// fragment (#heading) or a path from the page's folder (./other.md). No backslash, control character or `..` segment,
// so it names no other site or scheme and no page above that folder. A bare relative path (api/v1/…) stays refused.
function isRelativeLink(raw: string): boolean {
  if (!/^(?:#|\.\/)/.test(raw) || CTRL.test(raw) || raw.includes("\\")) return false;
  const p = raw.split(/[?#]/, 1)[0];
  return !/%(?:25)*5c/i.test(p) && !/(?:^|\/|%2f)(?:\.|%(?:25)*2e){2}(?:$|\/|%2f)/i.test(p);
}

/** Whether a port link of an agent's computer is one of this hub's own pages (the hub runs on that computer and the
 *  answer links its /s/…, /todos or /persona/… page; iOS isHubPage, #2696): it is no dev server, so it gets no chip. */
export function isHubPortLink(l: PortLink, hostnames: readonly string[]): boolean {
  const scheme = l.secure ? "https" : "http";
  const addrs = currentHubAddresses(BASE);
  return ["127.0.0.1", "localhost", ...hostnames].some((host) => {
    const u = parse(`${scheme}://${host}:${l.port}${l.path}`);
    return !!u && !!matchHubPage(u, addrs);
  });
}

/** The href to put on an <a>: persona://session links and links to this hub's own pages become in-app relative paths
 *  under BASE, so ⌘-click and long-press "Open in New Tab" stay on the current browser origin (never a loopback
 *  public_url when browsing remotely); disallowed schemes and unsafe URLs resolve to undefined. */
export function linkHref(url: string): string | undefined {
  const raw = url.trim();
  const r = linkRoute(raw);
  if (r.kind === "session") return `${BASE}/s/${encodeURIComponent(r.mid)}/${encodeURIComponent(r.sid)}`;
  if (r.kind === "app") return r.url;
  if (r.kind === "system") return safeSystemHref(raw);
  if (r.kind === "none") return isApiPath(raw) || isRelativeLink(raw) ? raw : undefined;
  if (r.kind === "page" && raw.startsWith("/")) return `${BASE}${r.path}`;
  if (r.kind === "agent" || r.kind === "task" || r.kind === "conversation" || r.kind === "page") {
    if (raw.startsWith("/")) {
      if (r.kind === "agent") return `${BASE}/s/${encodeURIComponent(r.mid)}/${encodeURIComponent(r.sid)}`;
      if (r.kind === "task") return `${BASE}/todos?id=${encodeURIComponent(r.id)}`;
      if (r.kind === "conversation") {
        const u = parse(raw, "https://hub.invalid");
        return `${BASE}/persona/${encodeURIComponent(r.sid)}${u?.search ?? ""}`;
      }
    }
    const safe = safeWebURL(raw);
    const su = safe ? parse(safe) : null;
    const hit = su ? matchHubPage(su, currentHubAddresses(BASE)) : null;
    if (su && hit) {
      const sameOrigin = typeof location !== "undefined" && Boolean(location.origin) && location.origin !== "null"
        && su.origin === location.origin && (!BASE || su.pathname === BASE || su.pathname.startsWith(BASE + "/"));
      return sameOrigin ? safe! : `${BASE}${hit.path}`;
    }
  }
  return safeWebURL(raw);
}

/**
 * onClick for an <a href={linkHref(url)}>: a plain click on a link that opens in the page opens it there; ⌘ / Ctrl /
 * Shift / middle clicks and links that belong in a tab keep the browser's own behavior.
 */
export function clickLink(e: React.MouseEvent, url: string | undefined, title?: string, manager?: string) {
  if (!url || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
  if (!opensInApp(url)) return;
  e.preventDefault();
  openLink(url, title, manager);
}

// ── preloading (CLAUDE.md: opening speed first) ──────────

let prefetcher: ((url: string, manager?: string) => void) | null = null;

/** The reader registers how to warm a document (views/link/feishu-doc.ts). */
export function setLinkPrefetcher(fn: (url: string, manager?: string) => void) {
  prefetcher = fn;
}

/** A link the pointer rests on: start reading it (as manager, as openLink would) so the panel opens on a finished page. */
export function prefetchLink(url: string | undefined, manager?: string) {
  if (url && opensInApp(url) && linkRoute(url).kind === "doc") prefetcher?.(url, manager);
}

/** Localized display label for a context reference's text, translating the cross-client WHOLE wire marker. */
export function contextTextLabel(text: string): string {
  return text === WHOLE ? t("lib-links.whole_document") : text;
}

/** "AI edit": the picked text and what to do with it, sent at once (LinkSheet.swift sendEdit). */
export function editMessage(r: Pick<ContextRef, "title" | "url" | "text" | "attrs">, ask: string): string {
  const a = ask.trim();
  return `${contextXML({ ...r, kind: "edit" })}\n\n${a ? t("lib-links.edit_with_ask", { ask: a }) : t("lib-links.edit_plain")}`;
}

export function activeComposer(): ComposerHandle | undefined {
  return composers[composers.length - 1];
}

/** The active composer if it can send now. */
export function usableComposer(): ComposerHandle | undefined {
  const c = activeComposer();
  return c && (c.ready?.() ?? true) ? c : undefined;
}

/** Runs `run` with the composer for `key` once it mounts (now, if it is mounted); after `ms` gives up (`expired`). */
export function whenComposer(key: string | undefined, run: (c: ComposerHandle) => void, expired?: () => void, ms = 8000) {
  const now = key === undefined ? activeComposer() : composers.find((c) => c.key === key);
  if (now) {
    run(now);
    return;
  }
  const w = { key, run };
  waiting.push(w);
  setTimeout(() => {
    const i = waiting.indexOf(w);
    if (i < 0) return;
    waiting.splice(i, 1);
    expired?.();
  }, ms);
}

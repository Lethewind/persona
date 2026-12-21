import { conversationKeyDeleted, onConversationDeleted } from "./conversation-deleted";
import { APP_SCHEMES, assistantPath } from "./compatibility";
// Where a link opens (CLAUDE.md "Links open inside the app", docs/web/web.md "Links"). In a browser the browser is the app:
// ordinary pages open in a new tab (most sites refuse to be framed and the page cannot tell it was refused, so a
// framed panel would just be blank), Feishu documents and Moments posts open in the side panel's reader (the same links
// the phone reads natively, FeishuLinks.route) when the hub reads Feishu (feature `lark`; otherwise they are ordinary
// pages), and persona://session links move to that conversation. This hub's own agent and task pages (/s/<machine>/
// <session>, /todos?id=…, the links the assistant writes) open where the browser's setting says (lib/agent-open.ts,
// #5424): in the side panel next to where they were clicked, the default, or as pages of their own (#5096); on a narrow
// screen, which has no room beside the page, as pages either way. Its conversations (/persona/<id>) are pages. The
// hub's own pages are those of this page's origin and of every address the hub advertises (hello's endpoints, its
// public_url first: the address the assistant writes, which may not be the one this page was opened at).
//
// Also the hand-off between the reader and the composers: text picked in the panel goes to the composer the user is
// writing in, as <persona-context> tags in the next message (docs/protocol/protocol.md "Tags in messages").
//
// What only a click, the reader panel and the message views run (following and prefetching a link, the image gate for
// the hub's own pictures, the context labels and the hand-off to a composer) is in lib/link-more.ts and loads with
// them; this module keeps where a link opens and the hub's addresses.
import { t } from "../i18n";
import { useSyncExternalStore } from "react";
import { safeWebURL, uuid } from "./format";
import { openPanel } from "./panel";
import { agentOpenMode } from "./agent-open";
import { openLinkPage, taskRoute } from "./handoff";
import { navigate, parse as parseRoute } from "./router";
import { BASE, stripBase } from "./base";
import { otherManager } from "./manager-choice";
import { localhostLink, PREVIEW_FEATURE } from "./preview-link";
import { getSession, getState, hubHas, larkOn, onHubEvent } from "./store";
import { mediaMatches, NARROW } from "./viewport";

/** An Agent's or a task's link opens in the side panel: Agents open there (lib/agent-open.ts) and there is room. */
const beside = () => agentOpenMode() === "panel" && !mediaMatches(NARROW);

/** What a Feishu document link points at, from the link alone (FeishuDocsKind.from). A wiki link does not say. */
export type DocKind = "doc" | "sheet" | "bitable" | "mindnote" | "file" | "slides" | "wiki" | "page" | "whiteboard" | "other";

export type LinkRoute =
  | { kind: "doc"; doc: DocKind } // a Feishu cloud document: the panel's reader
  | { kind: "moments"; id: string } // a Moments post: the panel
  | { kind: "session"; mid: string; sid: string } // persona://session/<machine>/<session>: that conversation
  | { kind: "agent"; mid: string; sid: string } // this hub's /s/<machine>/<session>: that agent's page
  | { kind: "task"; id: string; manager?: string } // this hub's /todos?id=<todo>: explicit URL manager wins over the chat's context
  | { kind: "conversation"; sid: string; mid?: string; manager?: string } // this hub's /persona/<id>: that assistant conversation, in place (with the computer and manager its address names)
  | { kind: "page"; path: string } // any other page of this hub's app (the Inbox, settings…, or one message: ?at=): in place (docs/protocol/deep-links.md)
  | { kind: "app"; url: string } // an app link to a page (persona://open<path>, persona://task|kb|settings|extension/…): read when opened (lib/deep-links.ts)
  | { kind: "web" } // any other http(s) page: a new tab
  | { kind: "system" } // mailto: / tel:: the browser hands it to the system
  | { kind: "none" }; // anything else (javascript:, other apps' schemes, not a URL): not followed

const FEISHU_HOSTS = ["larkoffice.com", "feishu.cn", "larksuite.com"];
// First path segments the reader opens (FeishuLinks.isDoc).
const DOC_PATHS = ["docx", "wiki", "docs", "sheets", "base", "mindnotes", "file", "slides"];

function parse(url: string, base?: string | URL): URL | null {
  try {
    return new URL(url, base);
  } catch {
    return null;
  }
}

function isFeishuHost(host: string) {
  const h = host.toLowerCase();
  return FEISHU_HOSTS.some((d) => h === d || h.endsWith(`.${d}`));
}

// First path segments whose kind is another word; any other kind is its own segment (DOC_LABEL's keys).
const DOC_SEGMENT: Partial<Record<string, DocKind>> = { docx: "doc", docs: "doc", sheets: "sheet", base: "bitable", mindnotes: "mindnote", board: "whiteboard" };

export function docKind(url: string): DocKind {
  const first = (parse(url)?.pathname ?? "").split("/").filter(Boolean)[0] ?? "";
  return Object.hasOwn(DOC_SEGMENT, first) ? DOC_SEGMENT[first]! : Object.hasOwn(DOC_LABEL, first) ? (first as DocKind) : "other";
}

export const DOC_LABEL: Record<DocKind, string> = {
  doc: t("lib-links.doc"),
  sheet: t("lib-links.sheet"),
  bitable: t("lib-links.bitable"),
  mindnote: t("lib-links.mindnote"),
  file: t("lib-links.file"),
  slides: t("lib-links.slides"),
  wiki: t("lib-links.wiki"),
  page: t("lib-links.page"),
  whiteboard: t("lib-links.whiteboard"),
  other: t("lib-links.doc"),
};

/** A Moments share link's post id (LarkMoments.postID). */
function momentsPostID(u: URL): string | null {
  if (!u.pathname.endsWith("/moments/detail")) return null;
  const id = u.searchParams.get("postId") ?? "";
  return /^\d+$/.test(id) ? id : null;
}

interface HubAddress {
  origin: string;
  base: string;
}

const LOOPBACK_HOSTS = new Set(["127.0.0.1", "localhost", "[::1]", "::1"]);

function isLoopbackHost(hostname: string): boolean {
  const h = hostname.toLowerCase();
  return LOOPBACK_HOSTS.has(h) || /^127\.\d+\.\d+\.\d+$/.test(h);
}

function hubAddressOf(raw: unknown): HubAddress | null {
  if (typeof raw !== "string") return null;
  const u = parse(raw.trim());
  if (!u || (u.protocol !== "http:" && u.protocol !== "https:")) return null;
  return { origin: u.origin, base: u.pathname.replace(/\/+$/, "") };
}

function endpointAddresses(endpoints: unknown): HubAddress[] {
  if (!Array.isArray(endpoints)) return [];
  const out: HubAddress[] = [];
  for (const e of endpoints) {
    const a = typeof e === "object" && e ? hubAddressOf((e as { url?: unknown }).url) : null;
    if (a) out.push(a);
  }
  return out;
}

function selfMeshAddresses(mesh: unknown): HubAddress[] {
  const hubs = typeof mesh === "object" && mesh ? (mesh as { hubs?: unknown }).hubs : undefined;
  if (!Array.isArray(hubs)) return [];
  const out: HubAddress[] = [];
  for (const h of hubs) {
    if (!h || typeof h !== "object" || !(h as { self?: unknown }).self) continue;
    const rec = h as { endpoints?: unknown; plain_endpoints?: unknown };
    for (const list of [rec.endpoints, rec.plain_endpoints]) {
      if (!Array.isArray(list)) continue;
      for (const raw of list) {
        const a = hubAddressOf(raw);
        if (a) out.push(a);
      }
    }
  }
  return out;
}

// The hub's own addresses from hello (`public_url`, `endpoints`, and this hub's mesh endpoints) and `endpoints` updates.
// `public_url` is kept alongside `endpoints` because dialable `endpoints` intentionally omit loopback IPs such as
// `http://127.0.0.1:<port>`, while assistant and task links are still built from `public_url`.
let advertisedPublic: HubAddress | null = null;
let advertisedEndpoints: HubAddress[] = [];
let advertisedMesh: HubAddress[] = [];

onHubEvent("hello", (msg) => {
  advertisedPublic = hubAddressOf(msg.public_url);
  advertisedEndpoints = endpointAddresses(msg.endpoints);
  advertisedMesh = selfMeshAddresses(msg.mesh);
});

onHubEvent("endpoints", (msg) => {
  advertisedEndpoints = endpointAddresses(msg.endpoints);
});

/** The origins of a hello's `public_url` and `endpoints` ({url}[]); anything else in the list is skipped. */
export function hubOrigins(endpoints: unknown, publicUrl?: unknown): string[] {
  const out: string[] = [];
  const add = (a: HubAddress | null) => {
    if (a && !out.includes(a.origin)) out.push(a.origin);
  };
  add(hubAddressOf(publicUrl));
  for (const a of endpointAddresses(endpoints)) add(a);
  return out;
}

function currentHubAddresses(base = BASE): HubAddress[] {
  const out: HubAddress[] = [];
  const add = (a: HubAddress | null) => {
    if (a && !out.some((x) => x.origin === a.origin && x.base === a.base)) out.push(a);
  };
  if (typeof location !== "undefined" && location.origin && location.origin !== "null") {
    add({ origin: location.origin, base });
  }
  add(advertisedPublic);
  for (const a of advertisedEndpoints) add(a);
  for (const a of advertisedMesh) add(a);
  return out;
}

function toHubAddresses(origin: string | string[] | undefined, base: string): HubAddress[] {
  if (origin === undefined) return currentHubAddresses(base);
  const list = (Array.isArray(origin) ? origin : [origin]).filter(Boolean);
  const out: HubAddress[] = [];
  for (const raw of list) {
    const a = hubAddressOf(raw);
    if (!a) continue;
    const entry = { origin: a.origin, base: a.base || base };
    if (!out.some((x) => x.origin === entry.origin && x.base === entry.base)) out.push(entry);
  }
  return out;
}

interface MatchedHubPage {
  route: LinkRoute;
  pathname: string;
  search: string;
  hash: string;
  path: string;
}

function parseHubPath(u: URL, base: string, allowRoot: boolean): MatchedHubPage | null {
  if (base && u.pathname !== base && !u.pathname.startsWith(base + "/")) return null;
  let p: string[];
  try {
    p = stripBase(u.pathname, base).split("/").filter(Boolean).map(decodeURIComponent);
  } catch {
    return null;
  }
  const pathname = stripBase(u.pathname, base);
  const path = pathname + u.search + u.hash;
  if (u.searchParams.has("at")) p = []; // one message: its page, which lands there
  if (p[0] === "s" && p[1] && p[2] && p.length === 3) {
    return { route: { kind: "agent", mid: p[1], sid: p[2] }, pathname, search: u.search, hash: u.hash, path };
  }
  if (assistantPath(p[0]) && p[1] && p[1] !== "new" && p.length === 2) {
    const mid = u.searchParams.get("machine");
    const manager = u.searchParams.get("manager");
    return { route: { kind: "conversation", sid: p[1], ...(mid ? { mid } : {}), ...(manager ? { manager } : {}) }, pathname, search: u.search, hash: u.hash, path };
  }
  if (p[0] === "todos" && p.length <= 2) {
    const id = p[1] || u.searchParams.get("id");
    const manager = u.searchParams.get("manager");
    if (id) return { route: { kind: "task", id, ...(manager ? { manager } : {}) }, pathname, search: u.search, hash: u.hash, path };
  }
  if (!allowRoot && pathname === "/") return null;
  return parseRoute(pathname, u.search).name === "not-found" ? null : { route: { kind: "page", path }, pathname, search: u.search, hash: u.hash, path };
}

/** A page of the hub this page is served by (router.ts's paths, under the sub-path the page is served at; the route table,
 * docs/protocol/deep-links.md), or null. An agent (/s/…), a task (/todos…) and a conversation (/persona/…) open as they
 * always did; one message of them (?at=) and any other page of this app (the Inbox, settings, knowledge…) in place. An
 * address that is no page of it (/admin, /share/…), and a link with a user name or password, stays a web page. */
function matchHubPage(u: URL, addrs: readonly HubAddress[]): MatchedHubPage | null {
  if (u.username || u.password || !addrs.length) return null;
  for (const a of addrs) {
    if (a.origin !== u.origin) continue;
    const hit = parseHubPath(u, a.base, true);
    if (hit) return hit;
  }
  if (isLoopbackHost(u.hostname)) {
    const uPort = u.port || (u.protocol === "https:" ? "443" : "80");
    for (const a of addrs) {
      const au = parse(a.origin);
      if (!au || au.protocol !== u.protocol) continue;
      const aPort = au.port || (au.protocol === "https:" ? "443" : "80");
      if (aPort !== uPort) continue;
      if (isLoopbackHost(au.hostname)) {
        const hit = parseHubPath(u, a.base, true);
        if (hit) return hit;
      } else if (u.protocol === "http:" && u.port !== "" && u.port !== "80") {
        const hit = parseHubPath(u, a.base, false);
        if (hit) return hit;
      }
    }
  }
  return null;
}

const CTRL = /[\u0000-\u001f\u007f]/;

function safeSystemHref(raw: string): string | undefined {
  if (!raw || CTRL.test(raw)) return undefined;
  const u = parse(raw);
  if (!u) return undefined;
  const scheme = u.protocol.toLowerCase();
  if (scheme !== "mailto:" && scheme !== "tel:") return undefined;
  if (u.username || u.password) return undefined;
  const rest = raw.slice(scheme.length);
  if (!rest || rest.startsWith("//") || !(u.pathname || u.search)) return undefined;
  return raw;
}

function isApiPath(raw: string): boolean {
  if (!raw.startsWith("/") || CTRL.test(raw) || raw.includes("\\") || raw.includes("#")) return false;
  const p = raw.split("?", 1)[0];
  if (p.includes("//") || /%(?:25)*5c/i.test(p) || /(?:^|\/|%2f)(?:\.|%(?:25)*2e){1,2}(?:$|\/|%2f)/i.test(p)) return false;
  const u = parse(raw, "https://hub.invalid");
  return !!u && u.origin === "https://hub.invalid" && (u.pathname.startsWith("/api/") || (!!BASE && u.pathname.startsWith(`${BASE}/api/`)));
}

function safeRootAppURL(raw: string, base: string, localOrigin: string): URL | null {
  if (!raw.startsWith("/") || raw.startsWith("//") || CTRL.test(raw) || raw.includes("\\")) return null;
  const p = raw.split(/[?#]/, 1)[0];
  if (p.includes("//") || /%(?:25)*5c/i.test(p) || /(?:^|\/|%2f)(?:\.|%(?:25)*2e){1,2}(?:$|\/|%2f)/i.test(p)) return null;
  if (isApiPath(raw)) return null;
  const u = parse(raw, localOrigin);
  if (!u || u.origin !== localOrigin) return null;
  if (!base) return u;
  if (u.pathname === base || u.pathname.startsWith(`${base}/`)) return u;
  return parse(`${base}${u.pathname}${u.search}${u.hash}`, localOrigin);
}

/**
 * Where `url` opens. `lark`: whether the hub reads Feishu (store.larkOn); without it Feishu links are web pages.
 * `origin`: this page's and the hub's advertised ones, for telling the hub's own pages from other sites.
 */
export function linkRoute(url: string, lark = larkOn(), origin?: string | string[], base = BASE): LinkRoute {
  const raw = url.trim();
  if (!raw || CTRL.test(raw)) return { kind: "none" };
  if (raw.startsWith("/")) {
    const localOrigin = typeof location !== "undefined" ? location.origin : "https://hub.invalid";
    const rel = safeRootAppURL(raw, base, localOrigin);
    if (!rel) return { kind: "none" };
    return matchHubPage(rel, [{ origin: localOrigin, base }])?.route ?? { kind: "none" };
  }
  const u = parse(raw);
  if (!u) return { kind: "none" };
  const scheme = u.protocol.toLowerCase();
  if (APP_SCHEMES.has(scheme.slice(0, -1))) {
    if (u.username || u.password) return { kind: "none" };
    // persona://session/<mid>/<sid>: the host is "session"
    try {
      const parts = `${u.host}${u.pathname}`.split("/").filter(Boolean).map(decodeURIComponent);
      if (parts[0] === "session" && parts[1] && parts[2] && !u.search) return { kind: "session", mid: parts[1], sid: parts[2] };
    } catch {
      // A malformed percent escape in model output must not crash the transcript render.
      return { kind: "none" };
    }
    // the route table's other forms (docs/protocol/deep-links.md): read when opened, off the first screen
    return /^(open|session|task|kb|settings|extension)$/.test(u.host) ? { kind: "app", url: raw } : { kind: "none" };
  }
  if (scheme === "mailto:" || scheme === "tel:") return safeSystemHref(raw) ? { kind: "system" } : { kind: "none" };
  if (scheme !== "http:" && scheme !== "https:") return { kind: "none" };
  const safe = safeWebURL(raw);
  if (!safe) return { kind: "none" };
  const su = parse(safe)!;
  const own = matchHubPage(su, toHubAddresses(origin, base));
  if (own) return own.route;
  if (lark && isFeishuHost(su.hostname)) {
    const first = su.pathname.split("/").filter(Boolean)[0] ?? "";
    if (DOC_PATHS.includes(first)) return { kind: "doc", doc: docKind(safe) };
    const post = momentsPostID(su);
    if (post) return { kind: "moments", id: post };
  }
  return { kind: "web" };
}

/**
 * Whether a link opens inside the page (panel or route) rather than in a new tab. A Base never does: the reader can't
 * show one (the phone says so and offers Feishu), so the tab is one click shorter.
 */
export function opensInApp(url: string): boolean {
  if (previewTarget(url)) return true;
  const r = linkRoute(url);
  return (r.kind === "doc" && r.doc !== "bitable") || r.kind === "moments" || r.kind === "session" || r.kind === "agent" || r.kind === "task" || r.kind === "conversation" || r.kind === "page" || r.kind === "app";
}

/**
 * A localhost link on an agent's page (`http://localhost:5173/x`, as a dev server prints it): that port of the
 * agent's computer, shown in the preview panel (docs/web/preview.md) instead of a tab on this one's localhost. Null
 * elsewhere, and on a hub without previews.
 */
export function previewTarget(url: string): { mid: string; sid: string; cwd: string; port: number; path: string } | null {
  if (typeof location === "undefined" || !hubHas(getState().features, PREVIEW_FEATURE)) return null;
  const r = parseRoute(stripBase(location.pathname), location.search.replace(/^\?/, ""));
  if (r.name !== "session" && r.name !== "tab") return null;
  const mid = r.mid;
  const at = localhostLink(url, machineHostnames(mid));
  if (!at) return null;
  // This hub's own pages (a hub on the agent's computer, this page opened at localhost or remotely) open as hub pages, not in a preview.
  const u = parse(url);
  if (u && matchHubPage(u, currentHubAddresses(BASE))) return null;
  const sid = r.name === "session" ? r.sid : r.sid ?? "";
  const s = sid ? getSession(mid, sid) : undefined;
  if (!s?.cwd) return null;
  return { mid, sid, cwd: s.cwd, ...at };
}

/** The names a computer goes by in links to its ports: its host name, when the hub knows it. */
export function machineHostnames(mid: string): string[] {
  const h = getState().machines.find((m) => m.id === mid)?.hostname;
  return h ? [h] : [];
}

/** Opens a link where it belongs (see the top of this file). `title` names it in the panel until the page says;
 *  `manager`: the one whose chat it is in (useLinkManager), which reads the document or post it opens in the panel. */
export function openLink(url: string, title?: string, manager?: string) {
  const preview = previewTarget(url);
  if (preview) {
    openPanel({ kind: "preview", ...preview });
    return;
  }
  const r = linkRoute(url);
  switch (r.kind) {
    case "session":
      navigate({ name: "session", mid: r.mid, sid: r.sid });
      return;
    // the side panel on a wide screen while Agents open there (#5424), else a page of its own (#5096, cindy's session
    // links), the chat keeping its place and, from a Persona conversation, the page naming it (#13164)
    case "agent":
      if (beside()) openPanel({ kind: "agent", mid: r.mid, sid: r.sid });
      else openLinkPage({ name: "session", mid: r.mid, sid: r.sid });
      return;
    case "task": {
      const owner = r.manager ?? manager;
      if (beside()) openPanel({ kind: "task", todo: r.id, ...(owner ? { manager: owner } : {}) });
      else openLinkPage(taskRoute(r.id, owner));
      return;
    }
    case "conversation":
      navigate({ name: "persona", sid: r.sid, ...(r.mid ? { mid: r.mid } : {}), ...(r.manager ? { manager: r.manager } : {}) });
      return;
    case "page":
      navigate(r.path);
      return;
    case "app":
      void import("./deep-links").then(({ appPath }) => {
        const to = appPath(r.url);
        if (to) openLink(location.origin + BASE + to, title, manager); // as the link to that page of this hub opens
      });
      return;
    case "doc":
    case "moments": {
      const safe = safeWebURL(url);
      if (!safe) return;
      if (opensInApp(safe)) {
        openPanel({ kind: "link", url: safe, title: title || undefined, manager: otherManager(manager) });
        return;
      }
      window.open(safe, "_blank", "noopener,noreferrer");
      return;
    }
    case "web": {
      const safe = safeWebURL(url);
      if (safe) window.open(safe, "_blank", "noopener,noreferrer");
      return;
    }
    case "system": {
      const safe = safeSystemHref(url.trim());
      if (safe) location.href = safe;
      return;
    }
    case "none":
      return;
  }
}

// ── <persona-context> ─────────────────────────────────────

/** A piece of a page the user picked (LinkSheet.swift ContextRef). `text` is "(whole document)" in Chinese for a whole document. */
export interface ContextRef {
  id: string;
  /** "workspace": a folder on a computer picked in the @ menu, carrying `machine` and `cwd` (docs/protocol/protocol.md "Tags in messages").
   *  "repository": an assistant-bound repository reference picked in the @ menu, carrying `repo_id`, `provider` and `path`.
   *  "forward": a message forwarded from another chat (lib/forward.ts, docs/protocol/protocol.md "Forwarded messages"). */
  kind: "context" | "edit" | "workspace" | "repository" | "forward" | "skill" | "file";
  title: string;
  url: string;
  text: string;
  /** Extra attributes written on the tag after kind / title / url (a workspace's `machine` and `cwd`, a forward's `msg` and metadata). */
  attrs?: Record<string, string>;
  /** A forward's line under its card over the box: which computer it comes from and where it goes. Shown, never sent. */
  route?: string;
}

// i18n-ignore: a marker inside <persona-context>, the app (QuoteViews.swift) matches it
export const WHOLE = "（整篇）";

// writing the tags: lib/context-xml.ts (no store, no router: New agent and the tests take it alone)
export { contextXML, withContexts } from "./context-xml";

export function newContext(kind: ContextRef["kind"], title: string, url: string, text: string): ContextRef {
  return { id: uuid(), kind, title, url, text: text.trim() || WHOLE };
}

// ── contexts waiting in a composer (memory only, per draft key) ──

const pending = new Map<string, ContextRef[]>();
const ctxListeners = new Set<() => void>();
const NONE: ContextRef[] = [];

function emitContexts() {
  ctxListeners.forEach((l) => l());
}

export function getContexts(key: string): ContextRef[] {
  return pending.get(key) ?? NONE;
}

export function addContext(key: string, ref: ContextRef) {
  if (conversationKeyDeleted(key)) return;
  const cur = getContexts(key);
  // the same passage of the same page once
  if (cur.some((c) => ref.kind === "skill" ? c.kind === "skill" && c.attrs?.ref === ref.attrs?.ref :
    c.url === ref.url && c.text === ref.text && c.kind === ref.kind &&
    c.attrs?.block_id === ref.attrs?.block_id && c.attrs?.revision === ref.attrs?.revision)) return;
  pending.set(key, [...cur, ref]);
  emitContexts();
}

export function removeContext(key: string, id: string) {
  const next = getContexts(key).filter((c) => c.id !== id);
  if (next.length) pending.set(key, next);
  else pending.delete(key);
  emitContexts();
}

export function moveContexts(from: string, to: string) {
  if (from === to || conversationKeyDeleted(to)) return;
  const source = getContexts(from);
  if (!source.length) return;
  pending.delete(from);
  for (const ref of source) addContext(to, ref);
  emitContexts();
}

export function useContexts(key: string): ContextRef[] {
  // The third argument is the server snapshot: the composer is drawn with renderToStaticMarkup in ChatView's tests.
  return useSyncExternalStore(
    (l) => {
      ctxListeners.add(l);
      return () => ctxListeners.delete(l);
    },
    () => getContexts(key),
    () => getContexts(key),
  );
}

// ── the composer being written in ────────────────────────

/** What a mounted composer lets the panel do: its draft key, and sending a message now ("AI edit"). */
export interface ComposerHandle {
  key: string;
  send: (text: string) => Promise<boolean>;
  focus: () => void;
  /** False while it can't send (a read-only source): picked text then goes elsewhere. */
  ready?: () => boolean;
}

let composers: ComposerHandle[] = []; // most recently mounted / focused last
const waiting: { key?: string; run: (c: ComposerHandle) => void }[] = [];

/** A composer mounts: it becomes the active one. Returns the unregister for its cleanup. */
export function registerComposer(h: ComposerHandle): () => void {
  composers = [...composers.filter((c) => c !== h), h];
  for (let i = 0; i < waiting.length; i++) {
    const w = waiting[i];
    if (w.key !== undefined && w.key !== h.key) continue;
    waiting.splice(i--, 1);
    w.run(h);
  }
  return () => {
    composers = composers.filter((c) => c !== h);
  };
}

/** The user went back to a composer (focus): it is the active one again. */
export function activateComposer(h: ComposerHandle) {
  if (composers.includes(h)) composers = [...composers.filter((c) => c !== h), h];
}

onConversationDeleted((mid, sid) => {
  pending.delete(`${mid}/${sid}`);
  emitContexts();
});

// For lib/link-more.ts only: the half of this module that clicks and the panel load.
export { parse, currentHubAddresses, matchHubPage, CTRL, safeSystemHref, isApiPath, composers, waiting };

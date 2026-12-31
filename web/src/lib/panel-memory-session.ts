// First-screen session panel memory split out of panel-memory.ts so Files tree, Preview, and FileView persistence stay
// in lazy side-panel chunks.
import { useEffect, useRef } from "react";
import { agentOpenMode } from "./agent-open";
import { BASE } from "./base";
import { clearPanelHistory, closePanel, directoryPanelKey, getPanel, openPanel, panelOwner, subscribePanel, type Panel } from "./panel";

/** The panels that belong to the session the page shows (the ones App closes when the page moves on). */
export type SessionPanel = Extract<Panel, { kind: "files" | "git" | "review" | "changes" | "file" | "preview" | "background" | "message" | "sides" }>;

/** Where a Files panel is: the folder it shows and the file open in it (FilesPanel tells, `notePlace`). */
export interface Place {
  path?: string;
  file?: string;
}

/** The dev server preview a session showed last (views/session/PreviewPanel.tsx). */
export interface KeptPreview {
  port: number;
  path: string;
  /** Drawn at the phone's size. */
  phone?: boolean;
}

/** Where a view of a file was scrolled: code by its first line on screen, rendered Markdown by the block at the top and
 *  how far into it. */
export interface Spot {
  line?: number;
  block?: number;
  offset?: number;
}

/** What is kept of a session (or a Persona chat). */
export interface KeptSession {
  /** When it last changed: the oldest go first. */
  at: number;
  panel?: Panel;
  /** The Files tree's open folders (views/session/files/FilesTree.tsx). */
  open?: string[];
  preview?: KeptPreview;
}

/** What is kept of a file's view (views/session/files/FileView.tsx). */
export interface KeptFile {
  at: number;
  /** Source rather than the rendered view (Markdown, HTML, JSON, a notebook, a sheet, an SVG). */
  source?: boolean;
  /** Where each view was scrolled. */
  spots?: { rendered?: Spot; source?: Spot };
}

export interface PanelMemoryStore {
  s: Record<string, KeptSession>;
  f: Record<string, KeptFile>;
}

/** How many sessions are kept, how many files, and for how long. */
export const KEPT = 50;
export const KEPT_FILES = 200;
export const KEPT_DAYS = 30;
const DAY = 86_400_000;

/** One per hub sub-path of this origin. */
export const STORE = BASE ? `persona.panels.${BASE}` : "persona.panels";
/** Where #5150 kept the panels, per tab (moved into STORE once). */
const OLD_STORE = "persona.panel.back";

/** The session a pane is, as the memory keys it. */
export function sessionKey(pane: { mid: string; sid: string }): string {
  return `${pane.mid}/${pane.sid}`;
}

/** A Persona chat, as the memory keys it (its sid; "" for /persona with none). */
export function chatKey(sid: string): string {
  return `persona:${sid}`;
}

/** The newest `max` entries, none older than KEPT_DAYS. */
export function bounded<T extends { at: number }>(m: Record<string, T>, max: number, now: number): Record<string, T> {
  const live = Object.entries(m).filter(([, e]) => e && typeof e === "object" && typeof e.at === "number" && now - e.at < KEPT_DAYS * DAY);
  live.sort((a, b) => b[1].at - a[1].at);
  return Object.fromEntries(live.slice(0, max));
}

const record = (v: unknown) => (v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, never>) : {});

let text: string | null | undefined;
let store: PanelMemoryStore = { s: {}, f: {} };

export function readPanelStore(): PanelMemoryStore {
  let now: string | null;
  try {
    now = localStorage.getItem(STORE);
  } catch {
    return store;
  }
  if (now === text) return store;
  text = now;
  try {
    const v = record(JSON.parse(now ?? "null"));
    store = { s: record(v.s), f: record(v.f) };
  } catch {
    store = { s: {}, f: {} };
  }
  return store;
}

/** Writes the store, bounded; false when the browser refused (it is then kept for this page only). */
export function writePanelStore(next: PanelMemoryStore): boolean {
  const now = Date.now();
  store = { s: bounded(next.s, KEPT, now), f: bounded(next.f, KEPT_FILES, now) };
  const out = Object.keys(store.s).length || Object.keys(store.f).length ? JSON.stringify(store) : null;
  try {
    if (out === null) localStorage.removeItem(STORE);
    else localStorage.setItem(STORE, out);
    text = out;
    return true;
  } catch {
    return false;
  }
}

export const samePanelValue = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/** Changes what is kept of session `key` (an entry left with nothing goes). */
export function keepSession(key: string, change: (e: Omit<KeptSession, "at">) => Omit<KeptSession, "at">): boolean {
  const m = readPanelStore();
  const { at: _, ...was } = m.s[key] ?? { at: 0 };
  const next = change(was);
  if (samePanelValue(was, next)) return true;
  const s = { ...m.s };
  if (next.panel || next.open?.length || next.preview) s[key] = { ...next, at: Date.now() };
  else delete s[key];
  return writePanelStore({ ...m, s });
}

/** Unsent side-question drafts remembered for this browser tab only (draft tabs never survive a reload). */
const ephemeralSides = new Map<string, Extract<Panel, { kind: "sides" }>>();

const isDraftSide = (p: Panel | null | undefined): p is Extract<Panel, { kind: "sides" }> =>
  p?.kind === "sides" && !!p.side?.startsWith("draft:");

/** Forgets everything kept (signing out: the folders and files are of computers this browser no longer reaches). */
export function forgetPanels() {
  ephemeralSides.clear();
  writePanelStore({ s: {}, f: {} });
}

const SESSION_KINDS = new Set<Panel["kind"]>(["files", "git", "review", "changes", "preview", "background", "message", "overview", "sides"]);

/** Whether `p` is a panel of the session `pane` that the page closes on leaving it (App's rule). */
export function belongsTo(p: Panel | null, pane: { mid: string; sid: string } | null | undefined): p is SessionPanel {
  if (!p || !pane) return false;
  if (p.kind === "file") return true;
  if (!SESSION_KINDS.has(p.kind) || !("mid" in p) || !("sid" in p)) return false;
  const owner = panelOwner(p);
  if (owner) return owner.mid === pane.mid && owner.sid === pane.sid;
  return p.mid === pane.mid && p.sid === pane.sid;
}

const OWNERLESS = new Set<Panel["kind"]>(["link", "usage", "inbox-chat", "screen", "card-details", "extension-conversation", "extension"]);

/** The panel open now that is the page's own: a session's panels for a session, anything but an ownerless one for a
 *  Persona chat (`pane` null). */
export function ownPanel(p: Panel | null, pane: { mid: string; sid: string } | null): Panel | null {
  return pane ? (belongsTo(p, pane) ? p : null) : p && !OWNERLESS.has(p.kind) ? p : null;
}

/** The panel as kept: a Files panel where it is now (no mark to flash again), the Background tasks panel at its list,
 *  not at the run it showed (#5421). */
export function keptPanel(panel: Panel, place?: Place): Panel {
  if (panel.kind === "files") {
    const { highlight: _, ...rest } = panel;
    return { ...rest, path: place ? place.path : panel.path, file: place ? place.file : panel.file, kept: true };
  }
  if (panel.kind === "sides") {
    const { at: _, ...rest } = panel;
    return { ...rest, kept: true };
  }
  return panel.kind === "background" ? { kind: "background", mid: panel.mid, sid: panel.sid } : panel;
}

const KINDS = new Set<Panel["kind"]>(["files", "git", "review", "changes", "file", "link", "preview", "background", "task", "agent", "sides"]);

/** The panel session `key` comes back with, if any and none is open. */
export function panelBack(key: string, open: Panel | null): Panel | null {
  if (open) return null;
  const draft = ephemeralSides.get(key);
  if (draft) return draft;
  const p = readPanelStore().s[key]?.panel;
  if (!p || typeof p !== "object" || !KINDS.has(p.kind)) return null;
  if (p.kind === "sides" && (p.side === "empty" || isDraftSide(p))) return null;
  if (agentOpenMode() === "page" && (p.kind === "task" || p.kind === "agent")) return null;
  return p;
}

/** Keeps `panel` as session `key`'s (null: forgets it). */
export function keepPanel(key: string, panel: Panel | null) {
  ephemeralSides.delete(key);
  if (isDraftSide(panel)) {
    ephemeralSides.set(key, panel);
    if (ephemeralSides.size > KEPT) ephemeralSides.delete(ephemeralSides.keys().next().value!);
    panel = null;
  }
  keepSession(key, (e) => ({ ...e, panel: panel ?? undefined }));
}

function moveOld() {
  try {
    const old = record(JSON.parse(sessionStorage.getItem(OLD_STORE) ?? "null"));
    sessionStorage.removeItem(OLD_STORE);
    for (const [key, panel] of Object.entries(old)) if (panel && !readPanelStore().s[key]?.panel) keepPanel(key, panel);
  } catch {
    // nothing kept, or no storage
  }
}

const places = new Map<string, Place>();
let viewed: { mid: string; opened: string; file: string } | null = null;

/** A Files panel says where it is now (its folder, the file open in it), so that is kept. `opened`: the file it was
 *  opened at; a "file" panel is the same workbench, so the file picked in its tree since is the one it comes back at. */
export function notePlace(panel: { mid: string; sid: string; cwd: string }, place: Place, opened?: string) {
  places.set(directoryPanelKey(panel), place);
  viewed = opened && place.file ? { mid: panel.mid, opened, file: place.file } : null;
  keepHere();
}

let here: { key: string; pane: { mid: string; sid: string } | null } | null = null;
let moving = false;
let returns = 0;

/** How many times a conversation brought its panel back. Part of a "file" panel's React key: the panel it replaces may
 *  show the same file, and the file picked in that one's tree is not this conversation's (#41361). */
export const panelReturns = () => returns;
/** The link open now that was opened elsewhere: in the conversation `key`, or on a page that is none (null). It stays
 *  open where there is no other panel to show, and is never kept as that page's. */
let carried: { key: string | null; panel: Panel } | null = null;

function kept(p: Panel): Panel {
  if (p.kind === "file" && viewed?.mid === p.mid && viewed.opened === p.path && viewed.file !== p.path) {
    // the line, the heading and the click asked for were in the file it opened at
    const { line: _l, to: _t, markdown: _m, navigationId: _n, ...rest } = p;
    return { ...rest, path: viewed.file };
  }
  return keptPanel(p, p.kind === "files" ? places.get(directoryPanelKey(p)) : undefined);
}

/** What a conversation keeps of the open panel: its own, or the link opened in it. */
function toKeep(p: Panel | null, pane: { mid: string; sid: string } | null): Panel | null {
  const own = p?.kind === "link" ? p : ownPanel(p, pane);
  if (!own || !KINDS.has(own.kind)) return null;
  if (own.kind === "sides" && own.side === "empty") return null;
  return kept(own);
}

function keepHere() {
  if (moving) return;
  const p = getPanel();
  if (carried) {
    if (p === carried.panel) return;
    // closed, not replaced: the conversation it was opened in forgets it too
    if (!p && carried.key) keepPanel(carried.key, null);
    carried = null;
  }
  if (here) keepPanel(here.key, toKeep(p, here.pane));
}

/** On each page: leaving a session or a Persona chat closes its panel, coming back opens what it kept. A link stays open
 *  on the way, until a conversation with a panel of its own; it comes back with the one it was opened in (#41275). */
export function useSessionPanels(at: string, pane: { mid: string; sid: string } | null | undefined, chat?: string) {
  const was = useRef<{ at: string; key: string | null; pane: { mid: string; sid: string } | null } | null>(null);
  useEffect(() => {
    moveOld();
    const off = subscribePanel(keepHere);
    return () => {
      off();
      here = null;
      carried = null;
    };
  }, []);
  useEffect(() => {
    const p = getPanel();
    const left = was.current;
    const key = pane ? sessionKey(pane) : chat !== undefined ? chatKey(chat) : null;
    const own = left && left.at !== at && left.key && left.key !== key ? ownPanel(p, left.pane) : null;
    was.current = { at, key, pane: pane ? { mid: pane.mid, sid: pane.sid } : null };
    moving = true;
    try {
      if (left && left.at !== at) {
        clearPanelHistory();
        if (left.key !== key) {
          if (!carried || carried.panel !== p) {
            if (left.key) keepPanel(left.key, toKeep(p, left.pane));
            carried = p?.kind === "link" ? { key: left.key, panel: p } : null;
          } else if (carried.key === key) carried = null; // back where it was opened
          viewed = null; // the next conversation may open the same file, and has picked none in it yet (#41361)
        }
      }
      if (p && !OWNERLESS.has(p.kind) && (own || (p.kind !== "task" && p.kind !== "agent" && !(p.kind === "file" && pane && p.mid === pane.mid && p.sid === pane.sid)))) closePanel();
      if (key) {
        const back = panelBack(key, carried?.key ? null : getPanel());
        if (back) {
          returns += 1;
          openPanel(back, { push: false });
          carried = null;
        }
      }
    } finally {
      moving = false;
    }
    here = key ? { key, pane: was.current.pane } : null;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [at]);
}

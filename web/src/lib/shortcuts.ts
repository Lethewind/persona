// The keyboard shortcuts of the web client (docs/web/web.md "Keyboard shortcuts"): the registry of commands (id, label, default chord,
// scope), chord parsing / formatting per platform, the user's rebindings (localStorage), the reserved chords, and the
// dispatcher that App.tsx's keydown listener and the terminal's key handler call.
//
// Every chord carries Mod (⌘ on a Mac, Ctrl elsewhere): a bare key is never a shortcut, so typing and the terminal's own
// keys are never swallowed. Pure apart from the small store of rebindings, so it is tested without a DOM.
import { useSyncExternalStore } from "react";
import type { IconName } from "../ui/icons";
import { herdrOwnsKey, inFullSurface } from "./terminal-conflicts";

// ── platform ─────────────────────────────────────────────

import { currentPlatform, currentWindowKind, type Platform, type WindowKind } from "./platform";
export { currentPlatform, currentWindowKind, modName, platformOf, windowKindOf, type Platform, type WindowKind } from "./platform";

// ── chords ───────────────────────────────────────────────

/**
 * A chord is written platform-independently, modifiers in a fixed order and then the key: "Mod+Alt+Shift+Up".
 * Mod is required. A key is a letter, a digit, one of `,./;'[]\-=\``, Up / Down / Left / Right, Enter, Space, Home / End /
 * PageUp / PageDown or F1–F12. "1-9" stands for the digits 1 to 9 together (the one command that takes a number).
 */
export interface Chord {
  alt: boolean;
  shift: boolean;
  key: string;
}

export const DIGITS = "1-9";

const PUNCTUATION = ",./;'[]\\-=`";
const NAMED = ["Up", "Down", "Left", "Right", "Enter", "Space", "Home", "End", "PageUp", "PageDown"];

function normalKey(raw: string): string | null {
  if (raw === DIGITS) return DIGITS;
  if (raw.length === 1) {
    if (/[a-z]/i.test(raw)) return raw.toUpperCase();
    if (/[0-9]/.test(raw) || PUNCTUATION.includes(raw)) return raw;
    return null;
  }
  const named = NAMED.find((n) => n.toLowerCase() === raw.toLowerCase());
  if (named) return named;
  const f = raw.match(/^f([1-9]|1[0-2])$/i);
  return f ? `F${f[1]}` : null;
}

/** "Mod+Shift+P" → its parts; null when it is not a chord (no Mod, no key, an unknown key or modifier). */
export function parseChord(text: string): Chord | null {
  const parts = text.split("+").map((s) => s.trim());
  const key = normalKey(parts.pop() ?? "");
  if (!key || !parts.length) return null;
  let mod = false;
  const c: Chord = { alt: false, shift: false, key };
  for (const p of parts) {
    const m = p.toLowerCase();
    if (m === "mod" || m === "ctrl" || m === "control" || m === "cmd" || m === "command" || m === "meta") mod = true;
    else if (m === "alt" || m === "option" || m === "opt") c.alt = true;
    else if (m === "shift") c.shift = true;
    else return null;
  }
  return mod ? c : null;
}

export const chordText = (c: Chord) => ["Mod", c.alt && "Alt", c.shift && "Shift", c.key].filter(Boolean).join("+");

/** The one spelling of a chord ("ctrl+shift+p" → "Mod+Shift+P"); null when it is not one. */
export function canonChord(text: string): string | null {
  const c = parseChord(text);
  return c ? chordText(c) : null;
}

/** The chords a binding stands for: itself, or the nine of "Mod+1-9". */
export function expandChord(text: string): string[] {
  const c = parseChord(text);
  if (!c) return [];
  return c.key === DIGITS ? Array.from({ length: 9 }, (_, i) => chordText({ ...c, key: String(i + 1) })) : [chordText(c)];
}

const ARROWS: Record<string, string> = { Up: "↑", Down: "↓", Left: "←", Right: "→" };

/** A chord as the keycaps it is drawn with: ["Ctrl", "Alt", "B"] on Windows / Linux, ["⌥", "⌘", "B"] on a Mac. */
export function chordParts(text: string, platform: Platform = currentPlatform()): string[] {
  const c = parseChord(text);
  if (!c) return [];
  const key = c.key === DIGITS ? "1–9" : (ARROWS[c.key] ?? c.key);
  return platform === "mac" ? [c.alt && "⌥", c.shift && "⇧", "⌘", key].filter((s): s is string => Boolean(s)) : ["Ctrl", c.alt && "Alt", c.shift && "Shift", key].filter((s): s is string => Boolean(s));
}

/** One line of text for a chord: "⌥⌘B" or "Ctrl+Alt+B". */
export function formatChord(text: string, platform: Platform = currentPlatform()): string {
  return chordParts(text, platform).join(platform === "mac" ? "" : "+");
}

const ARIA_KEYS: Record<string, string> = { Up: "ArrowUp", Down: "ArrowDown", Left: "ArrowLeft", Right: "ArrowRight", Space: "Space" };

/** A chord as `aria-keyshortcuts` writes it ("Meta+Alt+P" on a Mac, "Control+Alt+P" elsewhere); "" for none or 1–9. */
export function ariaKeyshortcuts(text: string, platform: Platform = currentPlatform()): string {
  const c = parseChord(text);
  if (!c || c.key === DIGITS) return "";
  return [platform === "mac" ? "Meta" : "Control", c.alt && "Alt", c.shift && "Shift", ARIA_KEYS[c.key] ?? c.key].filter(Boolean).join("+");
}

// ── keyboard events → chords ─────────────────────────────

/** The parts of a KeyboardEvent the shortcuts read (so they are tested with plain objects). */
export interface KeyEventLike {
  type?: string;
  key: string;
  code?: string;
  keyCode?: number;
  isComposing?: boolean;
  repeat?: boolean;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  getModifierState?: (key: string) => boolean;
}

// event.key spellings of the keys chords use (when there is no code to go by)
const KEY_NAMES: Record<string, string> = { ArrowUp: "Up", ArrowDown: "Down", ArrowLeft: "Left", ArrowRight: "Right", " ": "Space" };

const CODE_KEYS: Record<string, string> = {
  Comma: ",", Period: ".", Slash: "/", Semicolon: ";", Quote: "'", BracketLeft: "[", BracketRight: "]", Backslash: "\\", Minus: "-", Equal: "=", Backquote: "`",
  ArrowUp: "Up", ArrowDown: "Down", ArrowLeft: "Left", ArrowRight: "Right", Enter: "Enter", NumpadEnter: "Enter", Space: "Space",
  Home: "Home", End: "End", PageUp: "PageUp", PageDown: "PageDown",
};

/** The key an event is for, in the chord's spelling; null for a modifier on its own or a key chords do not use (Esc, Tab…). */
export function eventKey(e: Pick<KeyEventLike, "key" | "code">): string | null {
  const code = e.code ?? "";
  // digits and punctuation by position: Shift (or a layout) changes what they type, not which key they are
  const digit = code.match(/^(?:Digit|Numpad)([0-9])$/);
  if (digit) return digit[1]!;
  // a letter by what it types (a Dvorak or AZERTY keyboard follows its labels), or by its key when Option / Alt composed
  // it into another character (⌥B types ∫)
  if (e.key.length === 1 && /[a-z]/i.test(e.key)) return e.key.toUpperCase();
  const letter = code.match(/^Key([A-Z])$/);
  if (letter) return letter[1]!;
  if (CODE_KEYS[code]) return CODE_KEYS[code]!;
  return normalKey(KEY_NAMES[e.key] ?? e.key);
}

/**
 * The chord an event presses, with whatever modifiers it holds: `mod` says whether Mod (and nothing that stands in for
 * it: Ctrl on a Mac is the terminal's, the Windows key is the system's) is down. null while only modifiers are down.
 */
export function eventChord(e: KeyEventLike, platform: Platform = currentPlatform()): (Chord & { mod: boolean }) | null {
  const key = eventKey(e);
  if (!key) return null;
  // AltGr (Ctrl+Alt on some Windows layouts) types characters: it is not Mod+Alt
  if (e.getModifierState?.("AltGraph")) return { alt: e.altKey, shift: e.shiftKey, key, mod: false };
  const mod = platform === "mac" ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
  return { alt: e.altKey, shift: e.shiftKey, key, mod };
}

/** The canonical chord of a keydown that has Mod; null for anything else (a bare key is never a shortcut). */
export function chordOfEvent(e: KeyEventLike, platform: Platform = currentPlatform()): string | null {
  const c = eventChord(e, platform);
  return c?.mod ? chordText(c) : null;
}

// ── the reserved chords ──────────────────────────────────

export type ReservedReason = "browser" | "editing" | "terminal" | "system" | "find" | "dialog_submit";

export interface Reserved {
  chord: string;
  /** Why it is not for rebinding; shortcut-catalog.ts translates this in the lazy settings UI. */
  why: ReservedReason;
  /** Only on this platform. */
  only?: Platform;
}

const mod = (keys: string[], why: ReservedReason, only?: Platform): Reserved[] => keys.map((k) => ({ chord: `Mod+${k}`, why, only }));

/**
 * Chords that cannot be bound, and that no default uses: the ones the browser keeps for itself (a page cannot take them,
 * or should not), the editing keys of any text field, the dialogs' Mod+Enter, and the control keys of a terminal on
 * Windows / Linux, where Mod is the terminal's Ctrl. The browser's Mod+1–9 ("go to tab N") is not here, as a user may
 * choose it; no default takes it in a browser tab (machineChord).
 */
export const RESERVED: readonly Reserved[] = [
  ...mod(["T", "W", "N", "R", "L", "D", "P", "S", "O", "U", "F", "G", "H", "0", "=", "-", "[", "]", "Shift+T", "Shift+N", "Shift+W", "Shift+R", "Shift+G", "Shift+I", "Shift+J", "Shift+C", "Shift+B"], "browser"),
  ...mod(["Q", "M", "Alt+I"], "browser", "mac"),
  ...mod(["A", "C", "V", "X", "Z", "Y", "Shift+Z", "Shift+V", "Up", "Down", "Left", "Right", "Home", "End", "Shift+Left", "Shift+Right", "Shift+Up", "Shift+Down"], "editing"),
  ...mod(["Enter"], "dialog_submit"),
  ...mod(["Space"], "system"),
  ...mod(["W", "R", "L", "U", "D", "Z"], "terminal", "other"),
  // the terminal's find bar takes Ctrl+Shift+F off the Mac (⌘F on a Mac is reserved above, with the browser's)
  ...mod(["Shift+F"], "find", "other"),
];

/** Why a chord cannot be bound on this platform; null when it can. */
export function reservedWhy(chord: string, platform: Platform = currentPlatform()): ReservedReason | null {
  const keys = new Set(expandChord(chord));
  return RESERVED.find((r) => (!r.only || r.only === platform) && keys.has(r.chord))?.why ?? null;
}

// ── the commands ─────────────────────────────────────────

/** Where a command works: everywhere, on a conversation / terminal page, or on the sidebar. */
export type ShortcutScope = "global" | "session" | "sidebar";

export interface ShortcutDef {
  id: string;
  /** The default chord (platform-independent, see Chord); "" for none. */
  chord: string;
  /** Takes a number: its chord is a "…+1-9" one, and the digit pressed says which (the computers). */
  digits?: boolean;
  /**
   * Its default depends on the window (machineChord). What the user stored for it is kept even when it matches this
   * window's default: a browser tab and an installed window of one browser share the stored bindings.
   */
  byWindow?: boolean;
  scope: ShortcutScope;
  /** Still works with a dialog or the palette open (they are the ones that open those). */
  overlay?: boolean;
  /** Fires again while held (walking the sidebar's rows). */
  repeat?: boolean;
  icon?: IconName;
}

/** A command with its localized name, supplied by shortcut-labels.ts to the lazy UI. */
export type LabeledShortcutDef = ShortcutDef & { label: string };

/**
 * The default chord of "Switch to computer N" (#23189). ⌘/Ctrl+1–9 is "go to tab N" in every browser, and a chord the
 * browser keeps for itself is one no default uses (RESERVED): in a browser tab the command has no key until the user
 * gives it one in Settings › Shortcuts, while ⌘K and the sidebar still reach every computer. The desktop app and an
 * installed window have no browser tabs and keep Mod+1–9. Not Mod+Alt+1–9, the Labs workspace tabs' (#30419), nor
 * Mod+Shift+1–9 (⌘⇧3 / 4 / 5 are macOS's screenshots).
 */
export const machineChord = (kind: WindowKind): string => (kind === "tab" ? "" : `Mod+${DIGITS}`);

/**
 * Moshi's keymap, each mapped to the closest Persona action (docs/web/web.md "Keyboard shortcuts"):
 *   Mod+K go to · Mod+Shift+P command palette · Mod+J terminal ⇄ chat · Mod+B right panel · Mod+Alt+B sidebar · Mod+E sidebar groups ·
 *   Mod+Shift+Enter maximize the center area · Mod+I input · Mod+Alt+Shift+↑/↓ collapse / expand · Mod+Alt+↑/↓ previous / next row · Mod+, settings ·
 *   Mod+1–9 computers (in the desktop app and an installed window; no key in a browser tab, machineChord) ·
 *   Mod+Alt+←/→ previous / next tab on this machine. Persona's own: Mod+Alt+P opens Persona, Mod+Alt+` the Terminal page.
 * Not taken over: Moshi's Mod+Alt+1–3 (choose the right panel's tab), which Persona has no single place for.
 */
export const SHORTCUTS: readonly ShortcutDef[] = [
  { id: "jump", chord: "Mod+K", scope: "global", overlay: true, icon: "search" },
  { id: "commands", chord: "Mod+Shift+P", scope: "global", overlay: true, icon: "run" },
  { id: "help", chord: "Mod+/", scope: "global", overlay: true, icon: "keyboard" },
  { id: "settings", chord: "Mod+,", scope: "global", icon: "gear" },
  // the sidebar's first row, Persona's main conversation (#5581); not in Moshi's keymap. Mod+Alt+P: P for Persona, free in
  // Chrome / Safari / Firefox and not a terminal's control key (Mod+Shift+P is the palette, Mod+P the browser's print)
  { id: "persona", chord: "Mod+Alt+P", scope: "global", icon: "chat" },
  // the Terminal page (/shell, docs/web/web.md "Terminal"), a shell on your computer where you left it; not in Moshi's
  // keymap. Mod+Alt+`: ⌘` alone is macOS's switch between a program's windows, ⌥⌘T is Safari's show / hide toolbar,
  // Ctrl+Alt+T opens GNOME's own terminal, and Ctrl is never Mod on a Mac (it is the terminal's); the key goes by its
  // position (Backquote), so ⌥ composing a dead key on a Mac still presses it
  { id: "open-terminal", chord: "Mod+Alt+`", scope: "global", icon: "terminal" },
  { id: "machine", chord: machineChord(currentWindowKind()), digits: true, byWindow: true, scope: "global", icon: "machine" },
  { id: "left-sidebar", chord: "Mod+Alt+B", scope: "global", icon: "sidebar" },
  { id: "maximize", chord: "Mod+Shift+Enter", scope: "global", icon: "layers" },
  { id: "terminal-chat", chord: "Mod+J", scope: "session", icon: "terminal" },
  { id: "terminal-mode", chord: "Mod+Alt+F", scope: "session", icon: "sidebar" },
  { id: "right-panel", chord: "Mod+B", scope: "session", icon: "sidebar" },
  { id: "focus-input", chord: "Mod+I", scope: "session", icon: "keyboard" },
  // Persona's own: the first waiting card answers from the keyboard while it has focus (lib/card-keys.ts). Mod+Alt+Enter
  // is free — Mod+Enter is the dialogs' (reserved above), Mod+Shift+Enter maximizes, and ⌘⌥⏎ / Ctrl+Alt+Enter is no
  // browser or system key
  { id: "focus-card", chord: "Mod+Alt+Enter", scope: "session", icon: "enter" },
  { id: "prev-tab", chord: "Mod+Alt+Left", scope: "session", icon: "arrowLeft" },
  { id: "next-tab", chord: "Mod+Alt+Right", scope: "session", icon: "arrowRight" },
  { id: "sidebar-grouping", chord: "Mod+E", scope: "sidebar", icon: "filter" },
  { id: "locate-in-sidebar", chord: "Mod+Alt+L", scope: "sidebar", icon: "locate" },
  { id: "prev-row", chord: "Mod+Alt+Up", scope: "sidebar", repeat: true, icon: "up" },
  { id: "next-row", chord: "Mod+Alt+Down", scope: "sidebar", repeat: true, icon: "arrowDown" },
  { id: "collapse-tree", chord: "Mod+Alt+Shift+Up", scope: "sidebar", icon: "chevron" },
  { id: "expand-tree", chord: "Mod+Alt+Shift+Down", scope: "sidebar", icon: "chevron" },
];

export const shortcutDef = (id: string) => SHORTCUTS.find((s) => s.id === id);

/**
 * Keys a component handles itself, where it is the one that knows if they apply (the terminal's find bar defers to the
 * browser's own find when nothing is being driven). They are not in the registry, so they are not rebound and the
 * dispatcher never sees them; they are reserved (so no command is bound to them) and listed in the help and the settings.
 */
export interface LocalShortcut {
  id: string;
  /** The chord on each platform. */
  chord: Record<Platform, string>;
}

/** A terminal-fixed shortcut with its localized name and note, for the lazy help and settings UI. */
export type LabeledLocalShortcut = LocalShortcut & { label: string; note?: string };

// ── the user's bindings ──────────────────────────────────

/** Only what differs from the defaults: command id → chord, "" for a command whose chord was cleared (no key, no default). */
export type Overrides = Record<string, string>;
/** Command id → chord; "" when it has none (cleared, or, for the active bindings, turned off). */
export type Bindings = Record<string, string>;

/** What the user set: the chords, the commands turned off one by one (they keep their chord), and the switch for all. */
export interface ShortcutPrefs {
  overrides: Overrides;
  disabled: string[];
  /** Every shortcut is off. */
  off: boolean;
}

export const EMPTY_PREFS: ShortcutPrefs = { overrides: {}, disabled: [], off: false };

export const STORAGE_KEY = "persona.shortcuts";

/** The chord of every command as set: the default unless the user rebound or cleared it. */
export function bindingsOf(overrides: Overrides): Bindings {
  const out: Bindings = {};
  for (const s of SHORTCUTS) out[s.id] = overrides[s.id] ?? s.chord;
  return out;
}

/** The chords that fire: as set, minus the commands turned off and everything while the switch for all is off. */
export function activeBindings(prefs: ShortcutPrefs): Bindings {
  const out = bindingsOf(prefs.overrides);
  for (const id of Object.keys(out)) if (prefs.off || prefs.disabled.includes(id)) out[id] = "";
  return out;
}

/** On a conflict, `with` is the command that has the chord and `chord` the chord pressed (the settings offer "Replace"). */
export type Check = { ok: true; chord: string } | { ok: false; reason: "mod" | "key" | "reserved" | "conflict" | "digits"; message: string; with?: string; chord?: string };

/** What localStorage held, kept to what still makes sense: known commands, valid chords that are not reserved, or "". */
export function sanitizeOverrides(raw: unknown, platform: Platform = currentPlatform()): Overrides {
  const out: Overrides = {};
  if (!raw || typeof raw !== "object") return out;
  for (const [id, v] of Object.entries(raw as Record<string, unknown>)) {
    const def = shortcutDef(id);
    if (!def || typeof v !== "string") continue;
    if (v === "") {
      out[id] = "";
      continue;
    }
    const chord = canonChord(v);
    if (!chord || (chord === canonChord(def.chord) && !def.byWindow) || reservedWhy(chord, platform)) continue;
    out[id] = chord;
  }
  // two commands on one chord: a chord the user chose wins over a default (a command added or a default moved since
  // takes none, #5581); between two chosen ones the first keeps it and the other goes back to its default (or, when that
  // is taken too, to none)
  const seen = new Set<string>();
  const taken = (chords: string[]) => chords.some((c) => seen.has(c));
  for (const s of SHORTCUTS) {
    if (!out[s.id]) continue;
    const chords = expandChord(out[s.id]);
    if (taken(chords)) delete out[s.id];
    else for (const c of chords) seen.add(c);
  }
  for (const s of SHORTCUTS) {
    if (s.id in out) continue;
    const chords = expandChord(s.chord);
    if (taken(chords)) out[s.id] = "";
    else for (const c of chords) seen.add(c);
  }
  return out;
}

/**
 * What localStorage held, as prefs. The first version stored the overrides on their own ({"jump": "Mod+Shift+O"}); it is
 * read as such.
 */
export function sanitizePrefs(raw: unknown, platform: Platform = currentPlatform()): ShortcutPrefs {
  if (!raw || typeof raw !== "object") return { ...EMPTY_PREFS };
  const r = raw as Record<string, unknown>;
  if (!("overrides" in r || "disabled" in r || "off" in r)) return { ...EMPTY_PREFS, overrides: sanitizeOverrides(r, platform) };
  const disabled = Array.isArray(r.disabled) ? r.disabled.filter((id): id is string => typeof id === "string" && Boolean(shortcutDef(id))) : [];
  return { overrides: sanitizeOverrides(r.overrides, platform), disabled: [...new Set(disabled)], off: r.off === true };
}

export const savedShortcutPrefs = () => localStorage.getItem(STORAGE_KEY);

function load(): ShortcutPrefs {
  try {
    return sanitizePrefs(JSON.parse(savedShortcutPrefs() ?? "null"));
  } catch {
    return { ...EMPTY_PREFS };
  }
}

export const isEmptyShortcutPrefs = (p: ShortcutPrefs) => !Object.keys(p.overrides).length && !p.disabled.length && !p.off;

let prefs: ShortcutPrefs = load();
let configured: Bindings = bindingsOf(prefs.overrides);
let snapshot: Bindings = activeBindings(prefs);
const subscribers = new Set<() => void>();

export function commitShortcutPrefs(next: ShortcutPrefs, save = true) {
  prefs = next;
  configured = bindingsOf(next.overrides);
  snapshot = activeBindings(next);
  if (save) {
    try {
      if (isEmptyShortcutPrefs(next)) localStorage.removeItem(STORAGE_KEY);
      else localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
    } catch {
      // storage full or blocked: the bindings last until the page is closed
    }
  }
  subscribers.forEach((f) => f());
}

/** The chords that fire now (cleared and turned-off commands have ""). */
export const getBindings = (): Bindings => snapshot;
/** The chords as set, whether on or off: what the settings show and check conflicts against. */
export const getConfigured = (): Bindings => configured;
export const getShortcutPrefs = (): ShortcutPrefs => prefs;

export function subscribeShortcuts(f: () => void) {
  subscribers.add(f);
  return () => void subscribers.delete(f);
}

// another tab rebinding
if (typeof addEventListener !== "undefined") {
  addEventListener("storage", (e) => {
    if (e.key === STORAGE_KEY || e.key === null) commitShortcutPrefs(load(), false);
  });
}

/** The chords that fire, live. */
export function useBindings(): Bindings {
  return useSyncExternalStore(subscribeShortcuts, getBindings, getBindings);
}

/** The hint on the sidebar's search box: the ⌘K it has always shown while "Go to" has its default chord, else the chord it has now. */
export function jumpHint(bindings: Bindings, platform: Platform = currentPlatform()): string {
  const def = shortcutDef("jump")!;
  if (!bindings.jump) return "";
  return bindings.jump === def.chord ? "⌘K" : formatChord(bindings.jump, platform);
}

// ── handlers and the dispatcher ──────────────────────────

/** Where the key was pressed: in a terminal (xterm's helper textarea), in a text field, or on the page. */
export type FocusKind = "terminal" | "input" | "page";

/** Elements that type; whoever reads them (the dispatcher's focusKind, a card's own keys) needs the same list. */
export const EDITABLE = "input, textarea, select, [contenteditable=''], [contenteditable='true']";

interface ElementLike {
  closest?: (selector: string) => unknown;
  tagName?: string;
  isContentEditable?: boolean;
}

export function focusKind(target: unknown): FocusKind {
  const el = target as ElementLike | null;
  if (!el || typeof el.closest !== "function") return "page";
  if (el.closest(".xterm")) return "terminal";
  if (el.closest(EDITABLE) || el.isContentEditable) return "input";
  return "page";
}

export interface ShortcutCall {
  /** Where the key was pressed. */
  focus: FocusKind;
  /** The digit of the chord, for the command that takes 1–9. */
  digit?: number;
  /** Set when the key started it; undefined when the command palette runs it. */
  event?: KeyEventLike;
}

/** Returns false when the command does not apply here (no conversation on the page…): the key is then left alone. */
export type ShortcutHandler = (call: ShortcutCall) => boolean | void;

const handlers = new Map<string, ShortcutHandler>();

/** Registers what a command does (the shell does, while it is mounted); returns the way to take it back. */
export function registerShortcut(id: string, run: ShortcutHandler): () => void {
  handlers.set(id, run);
  return () => {
    if (handlers.get(id) === run) handlers.delete(id);
  };
}

export const handlerOf = (id: string): ShortcutHandler | undefined => handlers.get(id);

/** Runs a command by its id (the command palette): false when it has no handler here or the handler says it does not apply. */
export function runShortcut(id: string, call: Partial<ShortcutCall> = {}): boolean {
  const run = handlers.get(id);
  if (!run) return false;
  return run({ focus: "page", ...call }) !== false;
}

/** Keys being recorded in the settings: the dispatcher stands aside. */
let recording = 0;
export function holdShortcuts(): () => void {
  recording++;
  let released = false;
  return () => {
    if (!released) recording--;
    released = true;
  };
}

/** True while a shortcut recorder is active and global key listeners should stand aside. */
export function isShortcutsHeld(): boolean {
  return recording > 0;
}

/** The command a key press is for: the one bound to its chord, and the digit for 1–9. */
export function matchShortcut(e: KeyEventLike, bindings: Bindings = snapshot, platform: Platform = currentPlatform()): { def: ShortcutDef; digit?: number } | undefined {
  if (e.isComposing || e.keyCode === 229) return undefined;
  const chord = chordOfEvent(e, platform);
  if (!chord) return undefined;
  for (const def of SHORTCUTS) {
    const bound = bindings[def.id] ?? def.chord;
    if (!expandChord(bound).includes(chord)) continue;
    const digit = parseChord(bound)?.key === DIGITS ? Number(chord.split("+").pop()) : undefined;
    return { def, digit };
  }
  return undefined;
}

/**
 * The terminal's key handler asks this first: true when the key is one of the app's shortcuts (the app takes it, xterm
 * must not send it to the program). One call is all the terminal needs: `if (passesToApp(e)) return false`.
 */
export function passesToApp(e: KeyEventLike, bindings: Bindings = snapshot, platform: Platform = currentPlatform()): boolean {
  if (recording > 0) return false;
  const hit = matchShortcut(e, bindings, platform);
  return Boolean(hit && handlers.has(hit.def.id));
}

export interface Dispatchable extends KeyEventLike {
  target?: unknown;
  defaultPrevented?: boolean;
  preventDefault(): void;
  stopPropagation(): void;
}

export interface DispatchEnv {
  platform?: Platform;
  bindings?: Bindings;
  /** A dialog or the palette is open: only the commands that work over them run. */
  overlay?: boolean;
}

/** Runs the command a keydown is for. true: it did, and the event is consumed (no browser action, no one else sees it). */
export function dispatchKey(e: Dispatchable, env: DispatchEnv = {}): boolean {
  if (recording > 0 || e.defaultPrevented) return false;
  // herdr's own key in its full surface (Ctrl+B, its prefix, where Mod is Ctrl) is not a shortcut there (lib/terminal-conflicts.ts)
  if (herdrOwnsKey(e) && inFullSurface(e.target)) return false;
  const hit = matchShortcut(e, env.bindings, env.platform);
  if (!hit) return false;
  if (env.overlay && !hit.def.overlay) return false;
  const run = handlers.get(hit.def.id);
  if (!run) return false;
  // held down: one toggle, not a flicker (the browser's own action for the chord is still held off)
  if (e.repeat && !hit.def.repeat) {
    e.preventDefault();
    e.stopPropagation();
    return true;
  }
  if (run({ focus: focusKind(e.target), digit: hit.digit, event: e }) === false) return false;
  e.preventDefault();
  e.stopPropagation();
  return true;
}

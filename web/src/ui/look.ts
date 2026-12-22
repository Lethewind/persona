// Settings › General › Appearance's "Theme color" and "Text size" (the app's Settings › Appearance › Theme color and Interface style › Text size, apple/Shared/Design/ColorSpec.swift and
// TextSize.swift; docs/web/web.md "Theme color and text size"). Both live in this browser only. The defaults add nothing to the page: no attribute,
// no style element, so the page is what it was before these existed. An extension theme (ExtensionThemePicker) still
// lays its colors over whichever theme color is chosen: its tokens are inline on <html>, above any stylesheet.
import { useSyncExternalStore } from "react";
import {
  ACCENT_KEY, DEFAULT_ACCENT, DEFAULT_SURFACE_STYLE, DEFAULT_TEXT_SIZE, DEFAULT_UI_PRESET,
  parseTheme, savedAppearanceChoice, SURFACE_STYLE_KEY, TEXT_SIZE_KEY, THEME_KEY, UI_PRESET_KEY,
} from "../lib/settings/appearance-prefs";
import { isSafeUiMode } from "../lib/settings/safe-ui";
import { SCHEME_ATTR } from "../lib/terminal-scheme-attr";
import { meetContrast, MIN_ROLE_CONTRAST, MIN_TEXT_CONTRAST } from "./extension-theme";
import { TONES, type Tone } from "./tone";

export { SURFACE_STYLE_KEY, TEXT_SIZE_KEY, UI_PRESET_KEY };

type Scheme = "light" | "dark";
export interface Pair { light: string; dark: string }

/**
 * The fixed colors: the app's five (ColorSpec.blue, .coral …, each the accent of the style it came from) with the web's
 * own indigo, rose and green between them, so the row runs through the hues; Lark blue stays a choice of its own.
 */
export const ACCENT_PRESETS = ["blue", "indigo", "lavender", "rose", "coral", "green", "teal", "lark"] as const;
export type AccentPreset = (typeof ACCENT_PRESETS)[number];
/** "Default" is the page's own blue (the web has one style, so the app's "Follow interface style" is this); "Match avatar" the persona's accent. */
export type AccentChoice = "default" | "persona" | AccentPreset;
/** Markdown highlighting is independent of the interface accent. Auto follows the active light/dark palette. */
export type ReplyHighlight = "off" | "auto";

/**
 * The app's values. Only the light-text bubbles keep their own ("System blue"'s is the page's default bubble, "Lark blue"'s Lark's):
 * the page's own bubble has dark words, so the others get a pale bubble of their accent instead of the app's colored one.
 */
export const PRESET_COLORS: Record<AccentPreset, { accent: Pair; bubble?: Pair }> = {
  blue: { accent: { light: "#007aff", dark: "#0a84ff" }, bubble: { light: "#dceaff", dark: "#1d3557" } },
  coral: { accent: { light: "#d4683f", dark: "#cd6e45" } },
  indigo: { accent: { light: "#4f52d6", dark: "#6e72e8" } },
  lavender: { accent: { light: "#7a5af8", dark: "#8979eb" } },
  rose: { accent: { light: "#d23f7c", dark: "#d4558b" } },
  green: { accent: { light: "#1d8549", dark: "#2f9a5c" } },
  teal: { accent: { light: "#27747f", dark: "#2a9798" } },
  lark: { accent: { light: "#3370ff", dark: "#4c88ff" }, bubble: { light: "#d1e3ff", dark: "#133063" } },
};

const TINT = { light: 10, dark: 16 };
const BUBBLE = { light: 14, dark: 24 };

/**
 * The page tokens an accent sets: the accent itself (moved until it reads as a control on every background, as the
 * app's PersonaPalette.meeting does), the darker or lighter one for words, the tint of selected things, and my bubble.
 * `tone`: the palette of each scheme it is checked against (src/ui/tone.ts); the light and the dark tone are chosen apart.
 */
export function accentTokens(accent: Pair, bubble?: Pair, tone?: Partial<Record<Scheme, Tone>>): Record<Scheme, Record<string, string>> {
  const one = (scheme: Scheme) => {
    const a = meetContrast(accent[scheme], scheme, MIN_ROLE_CONTRAST, tone?.[scheme]);
    return {
      "--accent": a,
      "--accent-ink": meetContrast(a, scheme, MIN_TEXT_CONTRAST, tone?.[scheme]),
      "--accent-tint": `color-mix(in srgb, ${a} ${TINT[scheme]}%, var(--surface))`,
      "--user-bubble": bubble?.[scheme] ?? `color-mix(in srgb, ${a} ${BUBBLE[scheme]}%, var(--surface))`,
    };
  };
  return { light: one("light"), dark: one("dark") };
}

const HEX = /^#[0-9a-f]{6}$/i;

/** A persona package's accent (manifest.colors, docs/apple/persona.md "Color scheme"), a scheme it leaves out taken from the other; null without one. */
export function personaAccent(colors: { light?: Record<string, string>; dark?: Record<string, string> } | undefined): Pair | null {
  const light = colors?.light?.accent, dark = colors?.dark?.accent;
  const l = light && HEX.test(light) ? light : undefined, d = dark && HEX.test(dark) ? dark : undefined;
  if (!l && !d) return null;
  return { light: (l ?? d)!.toLowerCase(), dark: (d ?? l)!.toLowerCase() };
}

/**
 * The stylesheet for a choice; empty for "Default", and for "Match avatar" while the persona brings no colors (then it is "Default").
 * Under an extension theme (`extension`) my bubble is left out: the extension owns the accent, so the bubble must not
 * carry the theme color's tint (on the app the extension theme is a theme color of its own, ColorSpec(extensionTheme:over:)).
 * Each scheme's tokens also go on its terminal scope (SCHEME_ATTR), which a terminal of the other scheme reads.
 */
export function accentCSS(choice: AccentChoice, persona: Pair | null, extension = false): string {
  if (choice === "default") return "";
  const pair = choice === "persona" ? persona : PRESET_COLORS[choice].accent;
  if (!pair) return "";
  const bubble = choice === "persona" ? undefined : PRESET_COLORS[choice].bubble;
  const t = accentTokens(pair, bubble);
  if (extension) for (const scheme of ["light", "dark"] as const) delete t[scheme]["--user-bubble"];
  const block = (sel: string, tokens: Record<string, string>) => `${sel} { ${Object.entries(tokens).map(([k, v]) => `${k}: ${v};`).join(" ")} }`;
  const scoped = (scheme: Scheme) => `[data-accent] [${SCHEME_ATTR}="${scheme}"]`;
  const rules = [block(":root[data-accent]", t.light), block(":root.dark[data-accent]", t.dark), block(scoped("light"), t.light), block(scoped("dark"), t.dark)];
  for (const tone of TONES) {
    if (tone === "default") continue;
    const { light, dark } = accentTokens(pair, bubble, { light: tone, dark: tone });
    if (extension) for (const tokens of [light, dark]) delete tokens["--user-bubble"];
    rules.push(block(`:root[data-accent][data-light-theme="${tone}"]:not(.dark)`, light), block(`:root.dark[data-accent][data-dark-theme="${tone}"]`, dark));
  }
  return rules.join("\n");
}

// ── Chat width ────────────────────────────────────────────

/** How wide a conversation reads on a computer: "focus" narrows it, "comfort" is the default, "wide" broadens it. */
export const CHAT_WIDTHS = ["focus", "comfort", "wide"] as const;
export type ChatWidth = (typeof CHAT_WIDTHS)[number];
export const CHAT_WIDTH_KEY = "persona.chat-width";
/** "match" (the default) keeps the message box at the transcript's width; "wide" overhangs it by 64 px. */
export const CHAT_COMPOSER_WIDTHS = ["match", "wide"] as const;
export type ChatComposerWidth = (typeof CHAT_COMPOSER_WIDTHS)[number];
export const CHAT_COMPOSER_WIDTH_KEY = "persona.chat-composer-width";

/** The saved pair in one read, for applyLook and the Settings: [transcript width, message box width]. */
export function chatWidths(): [ChatWidth, ChatComposerWidth] {
  const value = read(CHAT_WIDTH_KEY);
  return [
    value === "focus" || value === "wide" ? value : "comfort",
    read(CHAT_COMPOSER_WIDTH_KEY) === "wide" ? "wide" : "match",
  ];
}

// ── Text size ─────────────────────────────────────────────

/** "Small" / "Standard" / "Large": every font size in the page times --text-scale (styles.css, vite.config.ts's textScale). */
export const TEXT_SIZES = ["small", "standard", "large"] as const;
export type TextSize = (typeof TEXT_SIZES)[number];
export const TRAY_HEIGHTS = ["50", "60", "70", "80", "90"] as const;
export type TrayHeight = (typeof TRAY_HEIGHTS)[number];
export const TRAY_HEIGHT_KEY = "persona.tray-height";
const DEFAULT_TRAY_HEIGHT: TrayHeight = "70";

export function trayHeight(): TrayHeight {
  const value = read(TRAY_HEIGHT_KEY);
  const saved = TRAY_HEIGHTS.find((height) => height === value);
  return saved ?? DEFAULT_TRAY_HEIGHT;
}

/** Window material style (#16607): "default" keeps the opaque surface intact; "liquid-glass" is opt-in under Appearance. */
export const SURFACE_STYLES = ["default", "liquid-glass"] as const;
export type SurfaceStyle = (typeof SURFACE_STYLES)[number];
export const DEFAULT_GLASS_TRANSLUCENCY = 75;

/** Static Settings v2 design-token presets (#23352): radius overrides restored at cold start unless ?safe_ui=1 is active. */
export type UiPreset = "default" | "compact" | "editorial" | "high-contrast";
const UI_PRESET_TOKENS: Record<Exclude<UiPreset, "default">, readonly [string, string]> = {
  compact: ["8px", "6px"],
  editorial: ["16px", "10px"],
  "high-contrast": ["10px", "6px"],
};

// ── the saved choices ─────────────────────────────────────

const PERSONA_ACCENT_KEY = "persona.accent.persona";
export const REPLY_HIGHLIGHT_KEY = "persona.reply-highlight";
/** index.html reads this one before the first paint. */
export const GLASS_TRANSLUCENCY_KEY = "persona.glass-translucency";

const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());
export const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => void listeners.delete(l);
};

function read(key: string): string | null {
  try {
    return savedAppearanceChoice(key);
  } catch {
    return null;
  }
}
function write(key: string, value: string | null) {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    // not kept: the next page starts with the default
  }
}

/** Writes one saved choice (null removes it), then puts the choices on the page and tells the Settings. */
export function saveLook(key: string, value: string | null) {
  write(key, value);
  applyLook();
  notify();
}

export function accentChoice(): AccentChoice {
  const v = read(ACCENT_KEY);
  return v === "persona" || (ACCENT_PRESETS as readonly string[]).includes(v ?? "") ? (v as AccentChoice) : DEFAULT_ACCENT;
}

/** Read the independent Markdown preference; migrate only the old accent-only opt-in once. */
export function replyHighlight(): ReplyHighlight {
  const saved = read(REPLY_HIGHLIGHT_KEY);
  if (saved === "off" || saved === "auto") return saved;
  if (saved !== null) return "off";
  if (read(ACCENT_KEY) !== "reply-highlight") return "off";
  // The old value was a valid accent in the previous draft. Replace it with a real accent state and persist the migration.
  write(REPLY_HIGHLIGHT_KEY, "auto");
  write(ACCENT_KEY, null);
  return "auto";
}

/** The chosen persona's accent as last seen, so "Match avatar" paints before the hub's list comes. */
export function savedPersonaAccent(): Pair | null {
  try {
    const v = JSON.parse(read(PERSONA_ACCENT_KEY) ?? "null") as Pair | null;
    return v && HEX.test(v.light) && HEX.test(v.dark) ? v : null;
  } catch {
    return null;
  }
}

export function textSize(): TextSize {
  const v = read(TEXT_SIZE_KEY);
  return (TEXT_SIZES as readonly string[]).includes(v ?? "") ? (v as TextSize) : DEFAULT_TEXT_SIZE;
}

export function surfaceStyle(): SurfaceStyle {
  const v = read(SURFACE_STYLE_KEY);
  return v === "liquid-glass" ? "liquid-glass" : DEFAULT_SURFACE_STYLE;
}

export function uiPreset(): UiPreset {
  const v = read(UI_PRESET_KEY);
  return v && v in UI_PRESET_TOKENS ? (v as UiPreset) : DEFAULT_UI_PRESET;
}

/** Applies or clears the static UI preset tokens on `<html>`; always bypassed in Safe UI (`?safe_ui=1`). */
export function applyUiPreset(id: UiPreset, doc: Document = document, safeMode?: boolean) {
  const root = doc.documentElement;
  const search = doc === document ? (typeof location !== "undefined" ? location.search : "") : (doc.defaultView?.location.search ?? "");
  const safe = safeMode ?? isSafeUiMode(search);
  const tokens = !safe && id !== DEFAULT_UI_PRESET ? UI_PRESET_TOKENS[id] : undefined;
  if (!tokens) {
    root.style.removeProperty("--radius-card");
    root.style.removeProperty("--radius-control");
    root.removeAttribute("data-ui-preset");
    return;
  }
  root.style.setProperty("--radius-card", tokens[0]);
  root.style.setProperty("--radius-control", tokens[1]);
  root.setAttribute("data-ui-preset", id);
}

function clampTranslucency(v: number): number {
  return Math.round(Math.min(100, Math.max(0, v)));
}

export function glassTranslucency(): number {
  const raw = read(GLASS_TRANSLUCENCY_KEY);
  if (raw === null || raw.trim() === "") return DEFAULT_GLASS_TRANSLUCENCY;
  const parsed = Number(raw);
  return Number.isFinite(parsed) ? clampTranslucency(parsed) : DEFAULT_GLASS_TRANSLUCENCY;
}

const STYLE_ID = "persona-accent";
let extensionActive = false;

/** ExtensionThemeProvider says when an extension theme paints over the page (then the theme color leaves my bubble alone). */
export function setExtensionThemeActive(on: boolean) {
  if (extensionActive === on) return;
  extensionActive = on;
  applyLook();
}

/** Puts the saved choices on the page (main.tsx, before the first render; again after each change). */
export function applyLook(doc: Document = document) {
  const root = doc.documentElement;
  const choice = accentChoice();
  const css = accentCSS(choice, savedPersonaAccent(), extensionActive);
  let el = doc.getElementById(STYLE_ID);
  if (css) {
    if (!el) {
      el = doc.createElement("style");
      el.id = STYLE_ID;
      doc.head.appendChild(el);
    }
    el.textContent = css;
  } else el?.remove();
  if (css) root.dataset.accent = choice;
  else delete root.dataset.accent;
  const highlight = replyHighlight() === "auto" && !isSafeUiMode(doc.defaultView?.location.search ?? "");
  if (highlight) root.dataset.replyHighlight = "auto";
  else delete root.dataset.replyHighlight;
  const size = textSize();
  if (size === DEFAULT_TEXT_SIZE) delete root.dataset.textSize;
  else root.dataset.textSize = size;
  const [width, composer] = chatWidths();
  if (width === "comfort") delete root.dataset.chatWidth;
  else root.dataset.chatWidth = width;
  if (composer === "match") delete root.dataset.chatComposer;
  else root.dataset.chatComposer = composer;
  root.style.setProperty("--assistant-dock-ratio", String(Number(trayHeight()) / 100));
  const style = surfaceStyle();
  if (style === DEFAULT_SURFACE_STYLE) {
    delete root.dataset.surfaceStyle;
    delete root.dataset.desktopGlass;
    root.style.removeProperty("--glass-t");
  } else {
    root.dataset.surfaceStyle = style;
    root.style.setProperty("--glass-t", (glassTranslucency() / 100).toFixed(2));
    const desktopGlass =
      typeof window !== "undefined" &&
      doc === document &&
      window.personaDesktop?.platform === "darwin" &&
      typeof window.personaDesktop.setSurfaceStyle === "function";
    if (desktopGlass) root.dataset.desktopGlass = "1";
    else delete root.dataset.desktopGlass;
  }
  applyUiPreset(uiPreset(), doc);
  if (typeof window !== "undefined" && doc === document) {
    const theme = parseTheme(read(THEME_KEY));
    window.personaDesktop?.setThemeSource?.(theme);
    window.personaDesktop?.setSurfaceStyle?.(style);
  }
}

// Another tab of this browser changed one (or its storage was cleared): this one follows at once, as with the appearance
// (views/theme.ts), and its Settings show the choice it shows.
if (typeof window !== "undefined")
  addEventListener("storage", (e) => {
    if (e.key !== null && e.key !== ACCENT_KEY && e.key !== REPLY_HIGHLIGHT_KEY && e.key !== PERSONA_ACCENT_KEY && e.key !== TEXT_SIZE_KEY && e.key !== SURFACE_STYLE_KEY && e.key !== GLASS_TRANSLUCENCY_KEY && e.key !== UI_PRESET_KEY && e.key !== TRAY_HEIGHT_KEY && e.key !== CHAT_WIDTH_KEY && e.key !== CHAT_COMPOSER_WIDTH_KEY) return;
    applyLook();
    notify();
  });

export function setReplyHighlight(value: ReplyHighlight) {
  saveLook(REPLY_HIGHLIGHT_KEY, value === "off" ? "off" : "auto");
}

/** The chosen persona's accent (Persona.tsx, each time the hub's list or the choice changes); null: it brings none. */
export function setPersonaAccent(p: Pair | null) {
  const before = read(PERSONA_ACCENT_KEY);
  const next = p ? JSON.stringify(p) : null;
  if (before === next) return;
  saveLook(PERSONA_ACCENT_KEY, next);
}

export function setSurfaceStyle(s: SurfaceStyle) {
  saveLook(SURFACE_STYLE_KEY, s === DEFAULT_SURFACE_STYLE ? null : s);
}

export function setGlassTranslucency(value: number) {
  const clamped = clampTranslucency(value);
  saveLook(GLASS_TRANSLUCENCY_KEY, clamped === DEFAULT_GLASS_TRANSLUCENCY ? null : String(clamped));
}

export function setUiPreset(id: UiPreset) {
  saveLook(UI_PRESET_KEY, id === DEFAULT_UI_PRESET ? null : id);
}

export function setAccentChoice(c: AccentChoice) {
  saveLook(ACCENT_KEY, c === DEFAULT_ACCENT ? null : c);
}

export function setTextSize(s: TextSize) {
  saveLook(TEXT_SIZE_KEY, s === DEFAULT_TEXT_SIZE ? null : s);
}

export const useAccentChoice = () => useSyncExternalStore(subscribe, accentChoice);
export const useReplyHighlight = () => useSyncExternalStore(subscribe, replyHighlight);
export const useTextSize = () => useSyncExternalStore(subscribe, textSize);
export const useTrayHeight = () => useSyncExternalStore(subscribe, trayHeight);

export function setTrayHeight(height: TrayHeight) {
  saveLook(TRAY_HEIGHT_KEY, height === DEFAULT_TRAY_HEIGHT ? null : height);
}

export const useSurfaceStyle = () => useSyncExternalStore(subscribe, surfaceStyle);
export const useGlassTranslucency = () => useSyncExternalStore(subscribe, glassTranslucency);
export const useUiPreset = () => useSyncExternalStore(subscribe, uiPreset);
/** Serialized so useSyncExternalStore sees the same value until it changes. */
const personaAccentRaw = () => read(PERSONA_ACCENT_KEY);
export function usePersonaAccent(): Pair | null {
  useSyncExternalStore(subscribe, personaAccentRaw);
  return savedPersonaAccent();
}

// Settings › Appearance › Tone (#19395): the neutral palette of each scheme, chosen separately for light and dark, as the
// browser keeps one for each. Both are applied all the time (data-light-theme / data-dark-theme on <html>), so switching
// Light, Dark or System, or the system changing scheme, never waits for this module. index.html applies the saved ones
// before the first paint. "dimmed" and "warm" keep the ids the dark-only picker saved (#19382), so earlier choices stay.
import { useSyncExternalStore } from "react";
import { pageBackground } from "./extension-theme";

export type Scheme = "light" | "dark";
export const TONES = ["default", "graphite", "dimmed", "warm", "midnight", "oled", "forest", "lavender", "paper"] as const;
export type Tone = (typeof TONES)[number];

/** index.html reads these before the first paint. */
export const TONE_KEYS: Record<Scheme, string> = { light: "persona.lightTheme", dark: "persona.darkTheme" };
const ATTR: Record<Scheme, "lightTheme" | "darkTheme"> = { light: "lightTheme", dark: "darkTheme" };

const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

// A choice storage refused (blocked or full): kept for this page until another tab saves one.
const unsaved: Partial<Record<Scheme, Tone>> = {};

export function tone(scheme: Scheme): Tone {
  if (unsaved[scheme]) return unsaved[scheme];
  try {
    const value = localStorage.getItem(TONE_KEYS[scheme]);
    return TONES.find((t) => t === value) ?? "default";
  } catch {
    // Storage may be unavailable in a restricted browser context.
  }
  return "default";
}

function applyTones() {
  const root = document.documentElement;
  for (const scheme of ["light", "dark"] as const) {
    const t = tone(scheme);
    if (t === "default") delete root.dataset[ATTR[scheme]];
    else root.dataset[ATTR[scheme]] = t;
    const meta = document.querySelector<HTMLMetaElement>(`meta[name="theme-color"][data-scheme="${scheme}"]`);
    if (meta) meta.content = pageBackground("canvas", scheme, t);
  }
  listeners.forEach((listener) => listener());
}

export function setTone(scheme: Scheme, t: Tone) {
  try {
    if (t === "default") localStorage.removeItem(TONE_KEYS[scheme]);
    else localStorage.setItem(TONE_KEYS[scheme], t);
    delete unsaved[scheme];
  } catch {
    unsaved[scheme] = t;
  }
  applyTones();
}

if (typeof window !== "undefined") {
  applyTones();
  window.addEventListener("storage", (event) => {
    if (event.key !== null && event.key !== TONE_KEYS.light && event.key !== TONE_KEYS.dark) return;
    for (const scheme of ["light", "dark"] as const) if (event.key === null || event.key === TONE_KEYS[scheme]) delete unsaved[scheme];
    applyTones();
  });
}

const lightTone = () => tone("light");
const darkTone = () => tone("dark");
export const useTone = (scheme: Scheme) => useSyncExternalStore(subscribe, scheme === "light" ? lightTone : darkTone);

import tokens from "../styles.css?page-backgrounds";
import { BACKGROUNDS, type Background } from "./page-backgrounds";
import type { ThemeIdentity } from "./extension-theme-choice";
import type { Tone } from "./tone";

export interface ExtensionTheme extends ThemeIdentity {
  light: Record<string, string>;
  dark: Record<string, string>;
  problems?: string[];
}
export const MIN_ROLE_CONTRAST = 3;
export const MIN_TEXT_CONTRAST = 4.5;

/** A page background's hex color in a scheme, in one of its tones (src/ui/tone.ts). Other roles: page-token.ts. */
export function pageBackground(role: Background, scheme: "light" | "dark", tone: Tone = "default"): string {
  return (tone === "default" ? undefined : tokens.tones[scheme][tone]?.[role]) ?? tokens[scheme][role] ?? "";
}
export function backgroundColors(scheme: "light" | "dark", tone?: Tone): string[] {
  return BACKGROUNDS.map((role) => pageBackground(role, scheme, tone));
}
function rgb(hex: string): number[] {
  const s = hex.length === 4 ? hex.slice(1).split("").map((x) => x + x).join("") : hex.slice(1);
  return [0, 2, 4].map((i) => parseInt(s.slice(i, i + 2), 16));
}
function luminance(hex: string): number {
  return rgb(hex).map((c) => c / 255).map((v) => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
    .reduce((n, c, i) => n + c * [0.2126, 0.7152, 0.0722][i], 0);
}
export function contrast(a: string, b: string): number {
  const x = luminance(a), y = luminance(b);
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}
/** The color moved toward black (light) or white (dark) until it reads at `min`:1 on every page background. */
export function meetContrast(color: string, scheme: "light" | "dark", min: number, tone?: Tone): string {
  const backgrounds = backgroundColors(scheme, tone);
  const base = rgb(color), end = scheme === "light" ? 0 : 255;
  for (let step = 0; step <= 100; step++) {
    const hex = "#" + base.map((c) => Math.round(c + (end - c) * step / 100).toString(16).padStart(2, "0")).join("");
    if (backgrounds.every((b) => contrast(hex, b) >= min)) return hex;
  }
  return color;
}

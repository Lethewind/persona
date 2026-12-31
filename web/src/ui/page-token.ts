// Every page color token, for pages loaded on demand. The first screen reads the backgrounds alone
// (src/ui/extension-theme.ts pageBackground), so a static import from its code would put the whole table back on it.
import tokens from "../styles.css?page-tokens";
import type { Tone } from "./tone";

/** A hex color from the page palette of a scheme, in one of its tones (its own, else the scheme's default). */
export function pageToken(role: string, scheme: "light" | "dark", tone: Tone = "default"): string {
  return (tone === "default" ? undefined : tokens.tones[scheme][tone]?.[role]) ?? tokens[scheme][role] ?? "";
}

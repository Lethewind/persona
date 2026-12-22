import { SCHEME_ATTR } from "../lib/terminal-scheme-attr";
import { backgroundColors, contrast, meetContrast, MIN_ROLE_CONTRAST, MIN_TEXT_CONTRAST, type ExtensionTheme } from "./extension-theme";
import { themeKey } from "./extension-theme-choice";
import { setExtensionThemeActive } from "./look";
import { tone, type Tone } from "./tone";

const ROLES = { accent: "accent", positive: "green", caution: "orange", danger: "red", ai: "ai" } as const;
const TINT = { light: 10, dark: 16 };

export function allowedTheme(t: ExtensionTheme): boolean {
  if (!t || Object.hasOwn(t, "tokens") || t.problems?.length) return false;
  return (["light", "dark"] as const).every((scheme) => {
    const colors = t[scheme], backgrounds = backgroundColors(scheme);
    return !!colors?.accent && Object.entries(colors).every(([role, color]) =>
      role in ROLES && /^#[0-9a-f]{6}$/i.test(color) && backgrounds.every((b) => /^#[0-9a-f]{3,6}$/i.test(b) && contrast(color, b) >= (role === "accent" ? MIN_ROLE_CONTRAST : MIN_TEXT_CONTRAST)));
  });
}

export function extensionThemeTokens(t: ExtensionTheme, scheme: "light" | "dark", tone: Tone = "default"): Record<string, string> {
  if (!allowedTheme(t)) return {};
  const out: Record<string, string> = {};
  for (const [role, declared] of Object.entries(t[scheme])) {
    const token = ROLES[role as keyof typeof ROLES];
    const min = role === "accent" ? MIN_ROLE_CONTRAST : MIN_TEXT_CONTRAST;
    const color = tone !== "default" ? meetContrast(declared, scheme, min, tone) : declared;
    out[`--${token}`] = color;
    // Success, caution and AI use pale role fills.
    out[`--${token}-tint`] = role === "accent" ? "var(--hover-2)" : role === "danger" ? "var(--inset)" : `color-mix(in srgb, ${color} ${TINT[scheme]}%, var(--surface))`;
    if (role === "accent") out["--accent-ink"] = meetContrast(color, scheme, MIN_TEXT_CONTRAST, tone);
    if (role === "ai") out["--thinking-ink"] = color;
  }
  return out;
}

/** Terminals read the extension tokens for their own light or dark scheme. */
export function scopedThemeCSS(byScheme: Record<"light" | "dark", Record<string, string>>): string {
  return (["light", "dark"] as const)
    .filter((scheme) => Object.keys(byScheme[scheme]).length)
    .map((scheme) => `:root[data-extension-theme] [${SCHEME_ATTR}="${scheme}"] { ${Object.entries(byScheme[scheme]).map(([k, v]) => `${k}: ${v};`).join(" ")} }`)
    .join("\n");
}

/** Applies the selected extension theme and returns its cleanup. Loaded only for a selected theme. */
export function applyExtensionTheme(current: ExtensionTheme): () => void {
  const root = document.documentElement;
  const tokens = { light: extensionThemeTokens(current, "light"), dark: extensionThemeTokens(current, "dark") };
  const keys = new Set([...Object.keys(tokens.light), ...Object.keys(tokens.dark)]);
  const before = [...keys].map((key) => ({ key, value: root.style.getPropertyValue(key), priority: root.style.getPropertyPriority(key) }));
  const restore = () => before.forEach(({ key, value, priority }) => value ? root.style.setProperty(key, value, priority) : root.style.removeProperty(key));
  const apply = () => {
    restore();
    const scheme = root.classList.contains("dark") ? "dark" : "light";
    const page = extensionThemeTokens(current, scheme, tone(scheme));
    Object.entries(page).forEach(([key, value]) => root.style.setProperty(key, value));
    root.dataset.extensionTheme = themeKey(current);
  };
  apply();
  // Terminals can read the theme's colors for a different scheme than the page's.
  const scoped = document.createElement("style");
  scoped.dataset.extensionThemeScoped = ""; // the app's own (lib/rum/sheet-bisect.ts tells it from what else is on the page)
  scoped.textContent = scopedThemeCSS(tokens);
  document.head.appendChild(scoped);
  setExtensionThemeActive(true);
  const observer = new MutationObserver(apply);
  observer.observe(root, { attributes: true, attributeFilter: ["class", "data-light-theme", "data-dark-theme"] });
  return () => {
    observer.disconnect();
    restore();
    scoped.remove();
    delete root.dataset.extensionTheme;
    setExtensionThemeActive(false);
  };
}

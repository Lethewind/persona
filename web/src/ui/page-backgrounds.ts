// The page's background roles: what text and accents are held to a contrast against (src/ui/extension-theme.ts), and the
// only page tokens the first screen has. page-tokens.ts cuts `?page-backgrounds` with this list at build time.
export const BACKGROUNDS = ["page", "canvas", "surface", "inset", "hover", "hover-2", "field"] as const;
export type Background = (typeof BACKGROUNDS)[number];

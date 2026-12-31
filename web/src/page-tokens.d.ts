// A stylesheet's page color tokens, built by page-tokens.ts (the Vite plugin beside vite.config.ts).
declare module "*.css?page-tokens" {
  const tokens: import("../page-tokens").PageTokens;
  export default tokens;
}
// The same, with the background roles alone (src/ui/page-backgrounds.ts).
declare module "*.css?page-backgrounds" {
  const tokens: import("../page-tokens").PageTokens;
  export default tokens;
}

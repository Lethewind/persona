/**
 * Whether the Web UI is currently running inside the Persona Desktop (Electron) shell.
 * Always reads `window.personaDesktop` live so tests stubbing or deleting the bridge take effect immediately.
 */
export function isDesktopApp(): boolean {
  return typeof window !== "undefined" && Boolean(window.personaDesktop);
}

// A Linux or Windows computer's own desktop over VNC (docs/extensions/computer-use.md "Linux and Windows desktops"):
// what the machine page and the live screen decide from the hub's `Machine.desktop`. No words here (lib/computer.ts
// re-exports it), so the live screen's first code (modules/screen-share) does not pull a catalog into the startup preload.

/** Where a VNC server listens by default (display :0): a desktop that reports no port, and a Mac's Screen Sharing.
 *  A Linux or Windows desktop's own port comes from its node (desktopVNCPort; PERSONA_DESKTOP_VNC_PORT there). */
export const DEFAULT_VNC_PORT = 5900;

/**
 * A Linux or Windows computer's own desktop over VNC (docs/extensions/computer-use.md "Linux and Windows desktops"),
 * as the hub reports it in `Machine.desktop` while the screen-share module is on: what the node read of the RFB
 * handshake on its loopback (never a sign-in), and the port it greeted on (configurable on the computer, 5900 by
 * default).
 */
export interface MachineDesktop {
  vnc: boolean;
  port?: number;
  version?: string;
  security_types?: number[];
  checked?: string;
  /** The live-screen hardware video channel this computer's node advertises (a Windows node with Persona Screen). */
  screen_video?: { version?: number; codecs?: string[]; permission?: string; asked?: boolean } | unknown;
}

/** The port the live screen's relay opens for a desktop (…/ports/{port}/connect): the reported one when it is a port. */
export function desktopVNCPort(d: Pick<MachineDesktop, "port"> | undefined): number {
  const p = d?.port;
  return typeof p === "number" && Number.isInteger(p) && p >= 1 && p <= 65535 ? p : DEFAULT_VNC_PORT;
}

/** The RFB security types noVNC 1.7 picks from (`_isSupportedSecurityType`): it takes the first of these in the
 *  server's order. */
const NOVNC_TYPES: ReadonlySet<number> = new Set([1, 2, 6, 16, 19, 22, 30, 113]);

/** The RFB security types the web's viewer can complete a sign-in with: None, VNC Authentication, RA2ne, Tight,
 *  VeNCrypt, Apple Remote Desktop, MS-Logon II. Not XVP (22): noVNC also wants a `target` for it, which the sign-in
 *  form does not ask for, so it would ask again and again. */
export const WEB_SIGN_IN_TYPES: ReadonlySet<number> = new Set([1, 2, 6, 16, 19, 30, 113]);

/** Whether the viewer can sign in with what the server offers, in the server's order: noVNC takes the first type it
 *  knows, so a server that lists XVP before VNC Authentication still lands on XVP. None read: the viewer explains it. */
export function signInWorks(types: readonly number[] | undefined): boolean {
  if (!types || types.length === 0) return true;
  const picked = types.find((x) => NOVNC_TYPES.has(x));
  return picked !== undefined && WEB_SIGN_IN_TYPES.has(picked);
}

/** What a machine's page offers of its Linux or Windows desktop: nothing, how to set a server up, why it can't sign in, or VNC. */
export type DesktopEntry = "hidden" | "noServer" | "unsupported" | "vnc";

/**
 * The web's visibility decision for a Linux or Windows desktop, the iOS app's rules (DesktopSection.entry): VNC only for an online
 * computer whose VNC answered while the live screen (the screen-share module) is on, and which offered a sign-in this
 * viewer can do (none read: the viewer explains it). Offline, the module off, or no `desktop`: nothing.
 */
export function desktopEntry(m: { online: boolean; desktop?: MachineDesktop }, screenModule: boolean): DesktopEntry {
  const d = m.desktop;
  if (!screenModule || !m.online || !d) return "hidden";
  if (!d.vnc) return "noServer";
  if (!signInWorks(d.security_types)) return "unsupported";
  return "vnc";
}

/** The machine's Linux or Windows desktop can be opened now (desktopEntry is vnc; the page asks about the module itself). */
export function showsDesktop(m: { online: boolean; desktop?: MachineDesktop }): boolean {
  return desktopEntry(m, true) === "vnc";
}

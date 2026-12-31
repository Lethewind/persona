// Hub-backed execution for links routed to another machine. This is the only remote open path; the optional Electron
// bridge is for opening a validated URL on the local desktop shell.
import { api, ApiError, enc } from "./api";
import { getState } from "./store";
import { openPanel } from "./panel";
import { toast } from "../ui/atoms";
import { t } from "../i18n";
import type { DesktopBridge } from "./desktop-types";
import { openInLocalBrowser } from "./desktop-external";
import { linkRoutingBrowserID, linkRoutingProfileID, linkRoutingRequestID, type BrowserInfo, type BrowsersListReply, type OpenURLRequest } from "./link-routing-wire";

export interface RemoteOpenArgs {
  machineId: string;
  url: string;
  requestId?: string;
  browserId?: string;
  profileId?: string;
  allowPrivateNetwork?: boolean;
}

export function makeRequestId(): string {
  const bytes = new Uint8Array(12);
  if (typeof crypto !== "undefined" && crypto.getRandomValues) crypto.getRandomValues(bytes);
  else for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function fetchMachineBrowsers(machineId: string): Promise<BrowserInfo[]> {
  const reply = await api<BrowsersListReply>(`/machines/${enc(machineId)}/browsers`);
  return reply.browsers ?? [];
}

function machineName(machineId: string): string {
  return getState().machines.find((machine) => machine.id === machineId)?.name || machineId;
}

function errorMessage(error: unknown, name: string): string {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "forbidden":
        return t("link-routing.forbidden");
      case "rate_limited":
        return t("link-routing.rate_limited");
      case "link_url_invalid":
        return t("link-routing.invalid_url");
      case "link_metadata_blocked":
        return t("link-routing.metadata_blocked");
      case "link_private_network_blocked":
        return t("link-routing.private_blocked");
      case "browser_unknown":
        return t("link-routing.browser_unknown");
      case "browser_unavailable":
        return t("link-routing.browser_unavailable");
      case "browser_failed":
        return t("link-routing.browser_failed");
      case "node_outdated":
        return t("link-routing.node_outdated", { machine: name });
      default:
        break;
    }
  }
  return t("link-routing.open_failed", { machine: name });
}

export interface InAppOpenArgs {
  /** Target machine whose Persona-managed browser renders the page. */
  machineId: string;
  /** Source machine and session whose chat receives element comments (never attached to the target machine id). */
  sourceMachineId?: string;
  sourceSessionId?: string;
  url: string;
  allowPrivateNetwork?: boolean;
}

/** Open a link in the governed PreviewPanel's remote URL mode on the target machine's Persona-managed browser. */
export function openLinkInAppBrowser(args: InAppOpenArgs): void {
  // A session id belongs to one machine. Only carry it with its source machine; never pair sourceSessionId with the
  // target machineId, which would build an unknown mid/sid comment key. The panel memory uses sourceMid/sourceSid
  // as the owning conversation while the page itself renders on the target machine.
  const sourceMid = args.sourceMachineId;
  const sourceSid = sourceMid ? args.sourceSessionId : undefined;
  openPanel({
    kind: "preview",
    mid: args.machineId,
    sid: "",
    cwd: "",
    url: args.url,
    ...(args.allowPrivateNetwork ? { allowPrivateNetwork: true } : {}),
    ...(sourceMid ? { sourceMid } : {}),
    ...(sourceSid ? { sourceSid } : {}),
  });
}

function desktopTunnelBridge(): { readonly portTunnel: NonNullable<DesktopBridge["portTunnel"]> } | undefined {
  const bridge = typeof window === "undefined" ? undefined : window.personaDesktop;
  if (!bridge?.portTunnel?.open || !bridge.openExternalURL) return undefined;
  return { portTunnel: bridge.portTunnel };
}

/** Whether this shell can open a routed in-app link through a local loopback port tunnel. */
export function desktopPortTunnelAvailable(): boolean {
  return desktopTunnelBridge() !== undefined;
}

/**
 * The TCP port on the target machine a Desktop loopback tunnel can surface: only plain HTTP loopback URLs with an
 * explicit port (localhost, 127.0.0.0/8, [::1]/::1, *.localhost). Every other URL, including public or private hosts
 * with explicit ports and HTTPS loopback targets, returns undefined so it keeps the existing URL policy, private
 * confirmation and in-app remote preview instead of being rewritten to a local loopback origin.
 */
export function tunnelPortForURL(url: string): number | undefined {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "http:") return undefined;
  if (parsed.username || parsed.password) return undefined;
  const host = parsed.hostname.toLowerCase();
  const loopback = host === "localhost" || host === "[::1]" || host === "::1" || host.endsWith(".localhost")
    || /^127\.\d+\.\d+\.\d+$/.test(host);
  if (!loopback) return undefined;
  // The WHATWG URL parser drops the default port; read the raw authority to require an explicit port.
  const authority = /^[a-z][a-z0-9+.-]*:\/\/([^/?#]*)/i.exec(url.trim())?.[1] ?? "";
  let rawPort: string | undefined;
  if (authority.startsWith("[")) {
    const end = authority.indexOf("]");
    if (end >= 0 && authority[end + 1] === ":") rawPort = authority.slice(end + 2);
  } else {
    const colon = authority.lastIndexOf(":");
    if (colon >= 0) rawPort = authority.slice(colon + 1);
  }
  if (!rawPort || !/^\d{1,5}$/.test(rawPort)) return undefined;
  const port = Number(rawPort);
  return Number.isSafeInteger(port) && port >= 1 && port <= 65535 ? port : undefined;
}

function loopbackTunnelURL(url: string, localPort: number): string | undefined {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return undefined;
  }
  if (parsed.protocol !== "http:" || parsed.username || parsed.password) return undefined;
  return `${parsed.protocol}//127.0.0.1:${String(localPort)}${parsed.pathname}${parsed.search}${parsed.hash}`;
}

/**
 * Release a listener after a failed browser launch only when this call exclusively created it and the shell offers the
 * conditional close. An absent `reused` (older shell) or a reused/active listener may be shared with other tabs, so it
 * is left to idle reclamation instead of being destroyed.
 */
async function releaseExclusiveTunnel(
  tunnel: NonNullable<DesktopBridge["portTunnel"]>,
  request: { readonly machineId: string; readonly port: number },
  reused: boolean | undefined,
): Promise<void> {
  if (reused !== false || !tunnel.closeIfUnused) return;
  await tunnel.closeIfUnused(request).catch(() => undefined);
}

/**
 * Open an in-app routed link with interaction convergence: on the Desktop shell, a URL with a tunnelable port first
 * opens through a 127.0.0.1 loopback tunnel in the local browser; pure Web, older shells without the bridge, and
 * any tunnel refusal or failure fall back to the in-app remote browser preview without losing the link.
 */
export async function openLinkInAppOrTunnel(args: InAppOpenArgs): Promise<"tunnel" | "in_app"> {
  const port = tunnelPortForURL(args.url);
  const bridge = desktopTunnelBridge();
  if (port !== undefined && bridge) {
    try {
      const request = { machineId: args.machineId, port };
      const opened = await bridge.portTunnel.open(request);
      if (opened.ok) {
        const local = loopbackTunnelURL(args.url, opened.localPort);
        if (local && (await openInLocalBrowser(local)).ok) return "tunnel";
        await releaseExclusiveTunnel(bridge.portTunnel, request, opened.reused);
      }
    } catch {
      // Fall back to the remote browser preview below; the bridge must never block opening the link.
    }
  }
  openLinkInAppBrowser(args);
  return "in_app";
}

/** Config-write failures run after the app has booted; keeping these strings out of the first-screen catalog. */
export function notifyRoutingConfigConflict(): void {
  toast(t("link-routing.conflict"), "error");
}

export function notifyRoutingConfigSaveFailed(): void {
  toast(t("link-routing.save_failed"), "error");
}

/** POST the validated URL to the target node and show an immediate receipt. */
export async function openRemoteLink(args: RemoteOpenArgs): Promise<boolean> {
  return (await openRemoteLinkDetailed(args)).ok;
}

export interface RemoteOpenResult {
  ok: boolean;
  /** Stable server error code when the call failed (e.g. link_private_network_blocked). */
  code?: string;
}

/** Same as openRemoteLink but returns the failure code so the picker can offer a one-shot retry. */
export async function openRemoteLinkDetailed(args: RemoteOpenArgs): Promise<RemoteOpenResult> {
  const name = machineName(args.machineId);
  const request: OpenURLRequest = {
    url: args.url,
    request_id: linkRoutingRequestID(args.requestId ?? makeRequestId()),
    ...(args.browserId ? { browser_id: linkRoutingBrowserID(args.browserId) } : {}),
    ...(args.profileId ? { profile_id: linkRoutingProfileID(args.profileId) } : {}),
    ...(args.allowPrivateNetwork ? { allow_private_network: true } : {}),
  };

  toast(t("link-routing.opening", { machine: name }), "info");
  try {
    const reply = await api<{ opened?: boolean }>(`/machines/${enc(args.machineId)}/open-url`, {
      method: "POST",
      json: request,
    });
    if (reply.opened === false) throw new Error("open-url was not accepted");
    return { ok: true };
  } catch (error) {
    // The picker overlay offers the explicit "allow private/link-local once" opt-in before calling, so no
    // action-bearing toast is rendered here (keeps this helper a pure API/feedback module).
    toast(errorMessage(error, name), "error");
    return { ok: false, code: error instanceof ApiError ? error.code : undefined };
  }
}

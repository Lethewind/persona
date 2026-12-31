import { decideLinkRouting, type LinkRoutingContext } from "./link-routing-engine";
import { toast } from "../ui/atoms";
import { t } from "../i18n";
import { getLinkRoutingConfig, loadLinkRoutingConfig } from "./link-routing-store";
import { getState } from "./store";
import { canShowLinkRoutingPicker, openLinkRoutingRequest } from "./link-routing-picker-state";

export interface LinkRoutingClickRequest {
  url: string;
  context: LinkRoutingContext;
  /** Opens the ordinary in-app/browser flow when routing is local or unavailable. */
  openLocal: () => void;
  /** Blank tab opened synchronously in the click gesture; closed when remote routing claims the click. */
  gesturePopup?: Window | null;
}

/**
 * Decide where a click opens. The owner config is loaded once before the decision so a click before the background
 * read finished still sees rules and mounts the link_routing.changed subscription. Resolves true when routing claimed
 * the click.
 */
export async function handleLinkRoutingClick(request: LinkRoutingClickRequest): Promise<boolean> {
  if (getState().readOnlySession) return false;
  if (!getLinkRoutingConfig()) await loadLinkRoutingConfig();
  const sourceMachineId = request.context.sourceMachineId || request.context.originMachineId;
  const sourceMachine = sourceMachineId
    ? getState().machines.find((machine) => machine.id === sourceMachineId)
    : undefined;
  const context: LinkRoutingContext = {
    ...request.context,
    ...(sourceMachineId ? { sourceMachineId } : {}),
    sourceKnown: sourceMachineId ? Boolean(sourceMachine) : false,
    sourceOnline: sourceMachine?.online ?? false,
  };
  const decision = decideLinkRouting(request.url, getLinkRoutingConfig(), context);
  if (decision.kind === "machine" && decision.targetMachineId) {
    request.gesturePopup?.close();
    void import("./link-routing-execution").then((m) =>
      m.openRemoteLink({
        machineId: decision.targetMachineId!,
        url: request.url,
        browserId: decision.browserId,
        profileId: decision.profileId,
        allowPrivateNetwork: decision.allowPrivateNetwork,
      }),
    );
    return true;
  }
  if (decision.kind === "app" && decision.targetMachineId) {
    request.gesturePopup?.close();
    const target = getState().machines.find((machine) => machine.id === decision.targetMachineId);
    if (target?.online && target.preview_url) {
      void import("./link-routing-execution").then((m) =>
        m.openLinkInAppOrTunnel({
          machineId: decision.targetMachineId!,
          sourceMachineId: context.sourceMachineId,
          sourceSessionId: context.sessionId,
          url: request.url,
          allowPrivateNetwork: decision.allowPrivateNetwork,
        }),
      );
      return true;
    }
    // Degrade with a visible hint: an older node (no preview_url_v1) or an offline target keeps the link reachable
    // through the native open path on that machine.
    toast(t(target?.online ? "link-routing.open_in_app_unavailable" : "link-routing.node_offline", { machine: target?.name || decision.targetMachineId }), "error");
    if (target?.online) {
      void import("./link-routing-execution").then((m) =>
        m.openRemoteLink({
          machineId: decision.targetMachineId!,
          url: request.url,
          allowPrivateNetwork: decision.allowPrivateNetwork,
        }),
      );
    }
    return true;
  }
  if (decision.kind === "ask") {
    openLinkRoutingPicker({
      url: request.url,
      context,
      openLocal: request.openLocal,
      gesturePopup: request.gesturePopup,
    });
    return true;
  }
  return false;
}

export function openLinkRoutingPicker(request: {
  url: string;
  context: LinkRoutingContext;
  title?: string;
  manager?: string;
  openLocal?: () => void;
  gesturePopup?: Window | null;
}): void {
  // Without a visible host, keep the ordinary local open; the caller's openLocal reuses the synchronous placeholder.
  if (!canShowLinkRoutingPicker()) {
    request.openLocal?.();
    return;
  }
  // The picker itself owns the next interaction. Discard the transient about:blank placeholder instead of leaving a
  // blank tab or stealing focus: the in-dialog "open here" click is a fresh user gesture and opens normally, so the
  // published request carries neither the popup nor a wrapped openLocal.
  if (request.gesturePopup && !request.gesturePopup.closed) {
    request.gesturePopup.close();
  }
  const { gesturePopup: _gesturePopup, ...pickerRequest } = request;
  void _gesturePopup;
  openLinkRoutingRequest(pickerRequest);
}

/**
 * Publish a context-menu request. The caller has already decided the host is visible and owns
 * preventDefault; when no host is visible this stays silent so the browser keeps its native menu.
 */
export function openLinkRoutingContextMenu(request: {
  url: string;
  context: LinkRoutingContext;
  title?: string;
  manager?: string;
  openLocal?: () => void;
}): void {
  if (!canShowLinkRoutingPicker()) return;
  openLinkRoutingRequest(request);
}

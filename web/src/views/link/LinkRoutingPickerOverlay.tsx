// Governed global overlay for cross-machine link routing. Business hosts (ChatView and TerminalPanel) mount one
// host; click paths publish a request through link-routing-picker-state. All optional controls are credited through
// the hidden-by-default placement projection in link-routing-placements.ts.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactElement } from "react";
import { Dialog, toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { getState, useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { linkRoutingBrowserID, linkRoutingProfileID, type BrowserInfo } from "../../lib/link-routing-wire";
import { desktopPortTunnelAvailable, fetchMachineBrowsers, openLinkInAppOrTunnel, openRemoteLinkDetailed, tunnelPortForURL } from "../../lib/link-routing-execution";
import { rememberLinkRoutingRule } from "../../lib/link-routing-store";
import { classifyLinkURL, defaultTargetSelection, isLoopbackLinkURL, type LinkRoutingContext } from "../../lib/link-routing-engine";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import {
  LINK_ROUTING_CHOOSE_MACHINE,
  LINK_ROUTING_REMEMBER_RULE,
  projectLinkRouting,
} from "./link-routing-placements";
import {
  closeLinkRoutingRequest,
  getActiveLinkRoutingHost,
  getLinkRoutingHostVersion,
  getLinkRoutingRequest,
  registerLinkRoutingHost,
  setLinkRoutingHostProjection,
  subscribeLinkRoutingRequest,
} from "../../lib/link-routing-picker-state";

function scopeFields(url: string, context: LinkRoutingContext): {
  fields: Record<string, unknown>;
  label: string;
} | null {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return null;
  }
  if (isLoopbackLinkURL(url)) {
    if (!context.sourceMachineId) return null;
    const port = Number(parsed.port || (parsed.protocol === "https:" ? 443 : 80));
    return { fields: { sourceMachineId: context.sourceMachineId, port }, label: t("link-routing.scope_loopback", { port: String(port) }) };
  }
  return { fields: { hostPattern: `^${parsed.hostname.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$` }, label: t("link-routing.scope_host") };
}

function hostOf(url: string): string {
  try {
    return new URL(url).hostname;
  } catch {
    return "";
  }
}

interface TargetRow {
  browser: BrowserInfo;
  profile: BrowserInfo["profiles"][number];
}

function targetRowsForMachine(machine: Machine, browsers: BrowserInfo[]): TargetRow[] {
  if (!browsers.length) {
    const browser: BrowserInfo = { id: linkRoutingBrowserID(""), name: machine.name, vendor: "other", profiles: [] };
    return [{ browser, profile: { id: linkRoutingProfileID(""), name: t("link-routing.default_browser"), is_default: true } }];
  }
  return browsers.flatMap((browser) => {
    const profiles = browser.profiles.length
      ? browser.profiles
      : [{ id: linkRoutingProfileID(""), name: browser.name, is_default: true }];
    return profiles.map((profile) => ({ browser, profile }));
  });
}

export function LinkRoutingPickerHost(
  _props: { "data-ui-placement"?: string; formFactor?: UIPlacementFormFactor; onClose?: () => void } = {},
): ReactElement | null {
  const formFactor = _props.formFactor ?? "regular";
  const request = useSyncExternalStore(subscribeLinkRoutingRequest, getLinkRoutingRequest, getLinkRoutingRequest);
  const hostVersion = useSyncExternalStore(
    subscribeLinkRoutingRequest,
    getLinkRoutingHostVersion,
    getLinkRoutingHostVersion,
  );
  const [hostId] = useState(() => Symbol("link-routing-host"));
  useEffect(() => registerLinkRoutingHost(hostId), [hostId]);
  const active = hostVersion >= 0 && getActiveLinkRoutingHost() === hostId;
  const machines = useStore((s) => s.machines) as Machine[];
  const placements = usePublicUIPlacements();
  const projection = useMemo(() => projectLinkRouting(placements, formFactor), [placements, formFactor]);

  // Publish visibility synchronously to the request store so click paths can verify the entry before opening.
  useEffect(() => {
    setLinkRoutingHostProjection(hostId, {
      chooseMachine: projection.showChooseMachine,
      rememberRule: projection.showRememberRule,
    });
  }, [hostId, projection.showChooseMachine, projection.showRememberRule]);

  const [browsers, setBrowsers] = useState<Record<string, BrowserInfo[]>>({});
  const [selected, setSelected] = useState("");
  const [remember, setRemember] = useState(false);
  const [inApp, setInApp] = useState(false);
  const [privateConfirmed, setPrivateConfirmed] = useState(false);
  const [scopeLabel, setScopeLabel] = useState("");
  // Synchronous fence for double-click / repeated activations: the ref closes the gap before React re-renders,
  // while `opening` disables the button for the duration of the request.
  const openingRef = useRef(false);
  const [opening, setOpening] = useState(false);

  // Depend on the request identity only: a machines refresh must not reset the chosen machine/browser/profile.
  useEffect(() => {
    if (!request) return;
    openingRef.current = false;
    setOpening(false);
    setRemember(false);
    setInApp(false);
    setPrivateConfirmed(false);
    setSelected("");
    setScopeLabel(scopeFields(request.url, request.context)?.label ?? "");
    const online = getState().machines.filter((machine) => machine.online);
    let cancelled = false;
    void Promise.all(
      online.map(async (machine) => {
        try {
          const list = await fetchMachineBrowsers(machine.id);
          return [machine.id, list] as const;
        } catch {
          return [machine.id, []] as const;
        }
      }),
    ).then((entries) => {
      if (cancelled) return;
      setBrowsers(Object.fromEntries(entries));
      setSelected(defaultTargetSelection(online, entries));
    });
    return () => {
      cancelled = true;
    };
  }, [request]);

  if (!active || !request) return null;
  const classification = classifyLinkURL(request.url);
  const targetHost = hostOf(request.url);
  const loopback = isLoopbackLinkURL(request.url);
  const blocked = classification === "metadata" || classification === "invalid";
  const onlineMachines = machines.filter((machine) => machine.online);
  const [machineId, browserId, profileId] = selected.split("::");
  const selectedMachine = onlineMachines.find((machine) => machine.id === machineId);
  const selectedMachineOnline = Boolean(selectedMachine);
  const inAppSupported = selectedMachine?.preview_url === true;
  const tunnelHint = desktopPortTunnelAvailable() && tunnelPortForURL(request.url) !== undefined;
  const canOpen = Boolean(machineId) && selectedMachineOnline && !blocked && onlineMachines.length > 0 && (!inApp || inAppSupported);

  const open = async () => {
    if (!canOpen || openingRef.current) return;
    openingRef.current = true;
    setOpening(true);
    try {
      const target = {
        machineId,
        browserId: browserId || undefined,
        profileId: profileId || undefined,
      };
      // The Open gesture is the explicit one-shot confirmation; private/link-local targets and a DNS name the hub
      // resolves to a private address carry the allowance after the owner confirms the warning in this dialog.
      const allowPrivate = classification === "private" || privateConfirmed;
      if (inApp) {
        if (!inAppSupported) return;
        await openLinkInAppOrTunnel({
          machineId: target.machineId,
          sourceMachineId: request.context.sourceMachineId || request.context.originMachineId,
          sourceSessionId: request.context.sessionId,
          url: request.url,
          ...(allowPrivate ? { allowPrivateNetwork: true } : {}),
        });
      } else {
        const result = await openRemoteLinkDetailed({
          machineId: target.machineId,
          url: request.url,
          browserId: target.browserId,
          profileId: target.profileId,
          ...(allowPrivate ? { allowPrivateNetwork: true } : {}),
        });
        if (!result.ok) {
          // A public-looking DNS name can resolve privately server-side. Keep the dialog open and surface the same
          // one-shot confirmation; the next explicit click carries the allowance.
          if (result.code === "link_private_network_blocked") setPrivateConfirmed(true);
          return;
        }
      }
      if (remember && !loopback) {
        const scope = scopeFields(request.url, request.context);
        if (scope) {
          const saved = await rememberLinkRoutingRule({
            ...scope.fields,
            ...(inApp ? { openMode: "in_app" as const } : {}),
            targetMachineId: target.machineId,
            ...(!inApp && target.browserId ? { browserId: target.browserId } : {}),
            ...(!inApp && target.profileId ? { profileId: target.profileId } : {}),
            ...(allowPrivate ? { allowPrivateNetwork: true } : {}),
          });
          if (saved.saved) toast(t("link-routing.remembered"), "ok");
        }
      }
      closeLinkRoutingRequest();
    } finally {
      openingRef.current = false;
      setOpening(false);
    }
  };

  const targetSelect = projection.showChooseMachine && (
    <select
      data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
      aria-label={t("link-routing.open_elsewhere")}
      value={selected}
      onChange={(event) => setSelected(event.target.value)}
      className="w-full rounded-md border border-hairline bg-surface px-2 py-2 text-sm text-ink"
    >
      {onlineMachines.map((machine) => (
        <optgroup key={machine.id} label={machine.name}>
          {targetRowsForMachine(machine, browsers[machine.id] ?? []).map(({ browser, profile }) => (
            <option
              key={`${machine.id}:${browser.id}:${profile.id}`}
              value={`${machine.id}::${browser.id}::${profile.id}`}
            >
              {machine.name} · {browser.name} · {profile.name}
            </option>
          ))}
        </optgroup>
      ))}
    </select>
  );

  return (
    <Dialog open={Boolean(request)} onClose={closeLinkRoutingRequest} title={t("link-routing.choose")} width={420}>
      <div className="flex flex-col gap-3">
        {targetHost ? <p className="break-all text-meta text-ink-2">{t("link-routing.address", { host: targetHost })}</p> : null}
        {scopeLabel ? <p className="text-meta text-ink-3">{scopeLabel}</p> : null}
        {classification === "private" || privateConfirmed ? (
          <p className="rounded-md bg-orange/10 px-2.5 py-2 text-meta text-orange">{t("link-routing.private_warning")}</p>
        ) : null}
        {classification === "metadata" ? (
          <p className="rounded-md bg-red-tint px-2.5 py-2 text-meta text-red">{t("link-routing.metadata_blocked")}</p>
        ) : null}
        {classification === "invalid" ? (
          <p className="rounded-md bg-red-tint px-2.5 py-2 text-meta text-red">{t("link-routing.invalid_url")}</p>
        ) : null}
        {onlineMachines.length === 0 ? (
          <p className="text-meta text-ink-3">{t("link-routing.no_machines")}</p>
        ) : null}
        {targetSelect}
        {projection.showChooseMachine && (
          <div className="flex flex-col gap-1">
            <label className="flex items-center gap-2 text-sm text-ink">
              <input
                type="checkbox"
                data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
                checked={inApp}
                disabled={!machineId}
                onChange={(event) => setInApp(event.target.checked)}
              />
              {t("link-routing.open_in_app")}
            </label>
            {inApp && selectedMachine && !inAppSupported ? (
              <p className="text-xs text-orange">{t("link-routing.open_in_app_unavailable", { machine: selectedMachine.name })}</p>
            ) : inApp ? (
              <p className="text-xs text-ink-3">
                {t(tunnelHint ? "link-routing.open_in_app_tunnel_hint" : "link-routing.open_in_app_hint", { machine: selectedMachine?.name ?? "" })}
              </p>
            ) : null}
          </div>
        )}
        {projection.showRememberRule && (
          <div className="flex flex-col gap-1">
            <label
              className={`flex items-center gap-2 text-sm text-ink ${loopback ? "opacity-60" : ""}`}
              title={loopback ? t("link-routing.remember_loopback_unavailable") : undefined}
            >
              <input
                type="checkbox"
                data-ui-placement={LINK_ROUTING_REMEMBER_RULE}
                checked={remember && !loopback}
                disabled={loopback}
                onChange={(event) => setRemember(event.target.checked)}
              />
              {t("link-routing.remember")}
            </label>
            {loopback ? (
              <p className="text-xs text-ink-3">{t("link-routing.remember_loopback_unavailable")}</p>
            ) : null}
          </div>
        )}
        {projection.showChooseMachine && (
          <div className="flex justify-end gap-2">
            <button
              type="button"
              data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
              disabled={!request.openLocal}
              onClick={() => {
                request.openLocal?.();
                closeLinkRoutingRequest();
              }}
              className="rounded-md border border-hairline bg-surface px-4 py-2 text-sm text-ink disabled:opacity-50"
            >
              {t("link-routing.open_here")}
            </button>
            <button
              type="button"
              data-ui-placement={LINK_ROUTING_CHOOSE_MACHINE}
              onClick={() => void open()}
              disabled={!canOpen || opening}
              aria-busy={opening}
              className="rounded-md bg-accent px-4 py-2 text-sm text-white disabled:opacity-50"
            >
              {t("link-routing.open_elsewhere")}
            </button>
          </div>
        )}
      </div>
    </Dialog>
  );
}

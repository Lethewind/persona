import { Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { isDesktopApp } from "../../lib/desktop-runtime";
import { groupDevices, type DeviceGroupKey } from "../../lib/devices";
import { ago } from "../../lib/format";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, cx, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { DEVICES_PAIRED_DEVICES, projectDevicesActions } from "../machines/devices-actions-placements";
import { Group, Pill, RowConfirm } from "./SettingsParts";
import { ConnectDevice } from "./ConnectDevice";
import { isBrowserExtensionToken } from "./browser-extension-credentials";
import { lazyPage } from "../../lib/lazy-page";
import { t } from "../../i18n";

interface DeviceToken {
  id: string;
  name: string;
  kind: string;
  role: string;
  scopes?: string[];
  created_at?: string;
  last_seen?: string;
  /** Set once revoked: the hub keeps listing it (lib/devices.ts). */
  revoked_at?: string;
}

const BrowserExtensionCard = lazyPage(() => import("./BrowserExtensionCard").then((m) => m.BrowserExtensionCard), { listed: false });

export function Devices() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [data, setData] = useState<{ tokens: DeviceToken[]; current?: string; online: Set<string> } | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [confirm, setConfirm] = useState<string | null>(null);
  const [revokingId, setRevokingId] = useState<string | null>(null);
  const [revokingOthers, setRevokingOthers] = useState(false);
  const [connecting, setConnecting] = useState(false);

  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const activeOwnerRef = useRef(owner);
  const loadSeqRef = useRef(0);
  const getCtrlRef = useRef<AbortController | null>(null);
  const mutatingRef = useRef(false);

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setData(null);
    setError("");
    setLoading(false);
    setConfirm(null);
    setRevokingId(null);
    setRevokingOthers(false);
    setConnecting(false);
  }

  useLayoutEffect(() => {
    if (activeOwnerRef.current !== owner) {
      activeOwnerRef.current = owner;
      scopeEpochRef.current += 1;
      loadSeqRef.current += 1;
      mutatingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    }
  }, [owner]);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      loadSeqRef.current += 1;
      mutatingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const pairedVis = useMemo(
    () => projectDevicesActions(publicPlacements, narrow ? "compact" : "regular").visibility[DEVICES_PAIRED_DEVICES],
    [publicPlacements, narrow],
  );
  const connectMoreMenu = useMenu();

  const load = useCallback(() => {
    if (!mountedRef.current) return Promise.resolve();
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    const seq = ++loadSeqRef.current;
    getCtrlRef.current?.abort();
    const ctrl = new AbortController();
    getCtrlRef.current = ctrl;
    setLoading(true);
    const isCurrent = () =>
      mountedRef.current &&
      !ctrl.signal.aborted &&
      scopeEpochRef.current === epoch &&
      loadSeqRef.current === seq &&
      credentialOwner() === targetOwner;
    return api<{ tokens: DeviceToken[]; current?: string; online?: string[] }>("/auth/tokens", { signal: ctrl.signal })
      .then((r) => {
        if (!isCurrent()) return;
        setData({ tokens: r.tokens ?? [], current: r.current, online: new Set(r.online ?? []) });
        setError("");
      })
      .catch((e) => {
        if (isCurrent() && !isAbort(e)) setError(errorText(e));
      })
      .finally(() => {
        if (getCtrlRef.current === ctrl) getCtrlRef.current = null;
        if (mountedRef.current && scopeEpochRef.current === epoch && loadSeqRef.current === seq) {
          setLoading(false);
        }
      });
  }, [owner]);

  useEffect(() => {
    void load();
  }, [load]);

  const revoke = async (id: string) => {
    if (!mountedRef.current || mutatingRef.current) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    mutatingRef.current = true;
    setRevokingId(id);
    loadSeqRef.current += 1;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    const isCurrent = () =>
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    try {
      await api(`/auth/tokens/${enc(id)}`, { method: "DELETE" });
      if (!isCurrent()) return;
      toast(t("settings.revoked_toast"), "ok");
      setConfirm(null);
      void load();
    } catch (e) {
      if (isCurrent()) toast(errorText(e), "error");
    } finally {
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        mutatingRef.current = false;
        setRevokingId(null);
      }
    }
  };
  const { groups: grouped, revoked } = groupDevices(data?.tokens ?? [], data?.current, data?.online);
  // Give active extension credentials one home. Their placement does not change the scope of bulk browser revocation.
  const extensions = grouped.flatMap(({ items }) => items.filter(isBrowserExtensionToken));
  const groups = grouped.map(({ key, items }) => ({ key, items: items.filter((tok) => !isBrowserExtensionToken(tok)) }))
    .filter(({ items }) => items.length > 0);
  const otherBrowsers = (grouped.find((g) => g.key === "browsers")?.items ?? []).filter((tok) => tok.id !== data?.current);
  const hasBrowsersGroup = groups.some(({ key }) => key === "browsers");
  const revokeOtherBrowsers = async () => {
    if (!mountedRef.current || mutatingRef.current || otherBrowsers.length === 0) return;
    const epoch = scopeEpochRef.current;
    const targetOwner = owner;
    const targets = [...otherBrowsers];
    mutatingRef.current = true;
    setRevokingOthers(true);
    loadSeqRef.current += 1;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    const isCurrent = () =>
      mountedRef.current &&
      scopeEpochRef.current === epoch &&
      credentialOwner() === targetOwner;
    let ok = 0;
    let firstError = "";
    try {
      for (const tok of targets) {
        if (!isCurrent()) return;
        try {
          await api(`/auth/tokens/${enc(tok.id)}`, { method: "DELETE" });
          if (!isCurrent()) return;
          ok++;
        } catch (e) {
          if (!isCurrent()) return;
          if (!firstError) firstError = errorText(e);
        }
      }
      if (!isCurrent()) return;
      setConfirm(null);
      if (ok > 0) toast(t("settings.revoked_other_browsers_toast", { count: ok }), "ok");
      if (firstError) toast(firstError, "error");
      void load();
    } finally {
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        mutatingRef.current = false;
        setRevokingOthers(false);
      }
    }
  };

  const kind: Record<string, string> = {
    phone: t("settings.kind_phone"),
    watch: t("settings.kind_watch"),
    other: t("settings.kind_cli"),
    web: t("settings.kind_web"),
    link: t("settings.kind_link"),
  };
  const roles: Record<string, string> = { answer: t("settings.role_answer"), scoped: t("settings.role_scoped") };
  const groupTitle = (key: DeviceGroupKey, count: number): string => {
    if (key === "devices") return t("settings.devices_title", { count });
    if (key === "browsers") return t("settings.devices_group_browsers", { count });
    if (key === "links") return t("settings.devices_group_links", { count });
    return t("settings.devices_group_integrations", { count });
  };
  const iconFor = (tok: DeviceToken) =>
    tok.kind === "phone" ? "phone" : tok.kind === "watch" ? "watch" : tok.kind === "web" ? "web" : tok.kind === "link" ? "link" : "key";

  // A revoked credential is shown greyed, with when it was revoked and no "Revoke" (iOS DeviceCredentials.swift).
  const row = (tok: DeviceToken, gone: boolean, extension = false) => (
    <div key={tok.id} className="flex items-center gap-3 px-4 py-2.5">
      <Icon name={iconFor(tok)} size={15} className="shrink-0 text-ink-3" />
      <div className="min-w-0 flex-1">
        <div className={cx("flex items-center gap-2", extension && "flex-wrap")}>
          <span className={cx("truncate text-[13px]", gone ? "text-ink-3" : "text-ink")}>{tok.name || tok.id}</span>
          {extension && <Pill>{t("settings-browser-extension.paired_status")}</Pill>}
          {tok.id === data?.current && <Pill tone="green">{t(isDesktopApp() ? "settings.this_app" : "settings.this_browser")}</Pill>}
          {!gone && tok.id !== data?.current && data?.online.has(tok.id) && <Pill tone="green">{t("settings.device_online")}</Pill>}
          {tok.role !== "full" && <Pill>{roles[tok.role] ?? tok.role}</Pill>}
        </div>
        <div className={cx("mt-0.5 text-[11.5px] text-ink-3", extension ? "break-words" : "truncate")}>
          {kind[tok.kind] ?? tok.kind}
          {gone && tok.revoked_at ? ` · ${t("settings.revoked_ago", { time: ago(tok.revoked_at) })}` : ""}
          {!gone && tok.last_seen ? ` · ${t("settings.used_ago", { time: ago(tok.last_seen) })}` : ""}
          {tok.created_at ? ` · ${t("settings.added_ago", { time: ago(tok.created_at) })}` : ""}
        </div>
        {tok.scopes?.length ? (
          <div className="mt-0.5 break-words text-xs text-ink-3">{tok.scopes.join(" · ")}</div>
        ) : null}
        {extension && confirm === tok.id && (
          <p role="status" className="mt-0.5 break-words text-meta text-ink-2">{t("settings-browser-extension.revoke_effect")}</p>
        )}
      </div>
      {!gone && tok.id !== data?.current && (
        <RowConfirm
          open={confirm === tok.id}
          confirm={t("settings.confirm_revoke")}
          busy={revokingId === tok.id}
          onCancel={() => { if (!mutatingRef.current) setConfirm(null); }}
          onConfirm={() => void revoke(tok.id)}
          trigger={
            /* revokes an individual paired device token */
            <Button tone="quiet" disabled={revokingId !== null || revokingOthers} onClick={() => setConfirm(tok.id)} className="whitespace-nowrap text-red enabled:hover:text-red">
              {t("settings.revoke")}
            </Button>
          }
        />
      )}
    </div>
  );

  const connectButton = pairedVis === "pinned" ? (
    <span data-ui-placement={DEVICES_PAIRED_DEVICES} className="inline-flex">
      {/* projected paired-devices connect action */}
      <Button tone="quiet" icon="plus" onClick={() => setConnecting(true)} className="whitespace-nowrap">
        {t("settings-connectdevice.add")}
      </Button>
    </span>
  ) : pairedVis === "more" ? (
    <span data-ui-placement={DEVICES_PAIRED_DEVICES} className="inline-flex">
      {/* overflow menu trigger for tucked paired-devices connect action */}
      <IconButton icon="more" label={t("settings-connectdevice.add")} active={Boolean(connectMoreMenu.anchor)} onClick={connectMoreMenu.open} />
      {connectMoreMenu.anchor && (
        /* overflow menu for projected paired-devices connect action */
        <Menu
          anchor={connectMoreMenu.anchor}
          onClose={connectMoreMenu.close}
          align="right"
          items={[
            // overflow row for projected paired-devices connect action
            { key: "connect-device", label: t("settings-connectdevice.add"), icon: "plus", onSelect: () => setConnecting(true) },
          ]}
        />
      )}
    </span>
  ) : null;
  const revokeOthersControl = otherBrowsers.length > 0 ? (
    <RowConfirm
      open={confirm === "__other_browsers__"}
      confirm={t("settings.confirm_revoke_other_browsers")}
      busy={revokingOthers}
      onCancel={() => { if (!mutatingRef.current) setConfirm(null); }}
      onConfirm={() => void revokeOtherBrowsers()}
      trigger={
        /* revokes other browser sessions from the paired devices list */
        <Button
          tone="quiet"
          busy={revokingOthers}
          disabled={revokingId !== null}
          onClick={() => setConfirm("__other_browsers__")}
          className="whitespace-nowrap text-red enabled:hover:text-red"
        >
          {t("settings.revoke_other_browsers")}
        </Button>
      }
    />
  ) : null;

  return (
    <>
      <Suspense fallback={null}>
        <BrowserExtensionCard>
          {data && (
            <div className="divide-y divide-line">
              <h3 className="px-4 py-2.5 text-meta font-medium text-ink">{t("settings-browser-extension.paired")}</h3>
              {extensions.length > 0
                ? extensions.map((tok) => row(tok, false, true))
                : <p className="px-4 py-3 text-meta text-ink-2">{t("settings-browser-extension.none")}</p>}
            </div>
          )}
        </BrowserExtensionCard>
      </Suspense>
      {!data && !error && <Loading />}
      {error && <div className="mb-4 flex items-center gap-3">
        <p role="alert" className="min-w-0 flex-1 text-[13px] break-words text-red">{error}</p>
        {/* retries failed paired-devices list load */}
        <Button icon="retry" onClick={() => void load()} busy={loading}>{t("settings.retry")}</Button>
      </div>}
      {pairedVis !== "hidden" && data && groups.length === 0 && (
        <Group
          anchor="devices"
          title={t("settings.devices_title", { count: 0 })}
          footer={t("settings.devices_footer")}
          right={revokeOthersControl ? <div className="flex flex-wrap items-center gap-2">{revokeOthersControl}{connectButton}</div> : connectButton}
        >
          <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings.no_devices")}</p>
        </Group>
      )}
      {pairedVis !== "hidden" && data && groups.map((group, idx) => {
        const isFirst = idx === 0;
        const isLast = idx === groups.length - 1;
        const right = isFirst && (group.key === "browsers" || !hasBrowsersGroup) && revokeOthersControl
          ? <div className="flex flex-wrap items-center gap-2">{revokeOthersControl}{connectButton}</div>
          : isFirst
            ? connectButton
            : group.key === "browsers"
              ? revokeOthersControl
              : undefined;
        return (
          <Group
            key={group.key}
            anchor={isFirst ? "devices" : undefined}
            title={groupTitle(group.key, group.items.length)}
            footer={isLast ? t("settings.devices_footer") : undefined}
            right={right}
          >
            {group.items.map((tok) => row(tok, false))}
          </Group>
        );
      })}
      {pairedVis !== "hidden" && data && revoked.length > 0 && <Group title={t("settings.revoked_title", { count: revoked.length })} anchor="revoked-devices" collapsible>{revoked.map((tok) => row(tok, true))}</Group>}
      <ConnectDevice open={connecting} onClose={() => setConnecting(false)} onPaired={() => void load()} />
    </>
  );
}

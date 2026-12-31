// Settings › Models › Channels (docs/web/web.md "Four dimensions in the Web"): the managed channels a model is reached through
// — a gateway or an API, its Base URL, key and headers (write-only: a view says only whether there are any), the
// protocols it serves (every engine that speaks one runs on it), how it
// treats a model it does not list, which computers may use it — and the last ten changes, each one a
// point to go back to. GET / PUT / DELETE /execution/channels carry the catalog's revision: a change made on an older
// one is refused (409) and the card reads the catalog again. Nothing here stops a running session: new sessions and
// each running one's next turn use the change. A launcher that is a channel's alias is edited here, not in Providers.
import { useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import {
  CHANNEL_PROXY_PRESERVE_FEATURE, channelLabel, deleteExecutionChannel, detachExecutionChannelExtension, executionChannels, executionHealth, isRevisionConflict, rollbackExecutionChannels,
  refreshExecutionChannelModels, saveExecutionChannel, syncExecutionChannelExtension,
  type ChannelCatalogView, type ChannelConfig, type ChannelEndpoint, type ChannelRevision, type ExecutionCatalog, type ModelPolicyMode,
} from "../../lib/execution";
import { launcherFailing, launcherHealthStale, launcherModelLimited, launcherNotLoggedIn, type LauncherHealthRecord } from "../../lib/machine-alerts";
import { ago } from "../../lib/format";
import { BUILTIN_MANAGER, useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { Button, Dialog, Loading, Pill, SECRET_INPUT, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { hostOf } from "../../lib/providers";
import { protocolLabel } from "./RuntimesCard";
import { Disclosure, Group, SettingsHint } from "./SettingsParts";
import { SettingsSelect } from "./SettingsSelect";
import {
  resolveExtensionDetailJump,
  useInstalledExtensionsForManager,
  type OpenIntegrationHandler,
} from "./extension-detail-jump";
import { discoveryOutcome, hasDiscoveryRules, parsePatterns, patternsText, withDiscoveryRules } from "../../lib/channel-discovery";
import { modelsChanged, runtimeFormProblem, runtimeForms, runtimeSettingsPatch, slotKey, type RuntimeForm } from "../../lib/channel-runtime";
import { ChannelModelsSection, ClaudeCodeSection } from "./ChannelEditorSections";
import { EFFORT_LEVELS } from "../../lib/providers";
import { effortLabel } from "../../lib/routines";

// ── opening one from elsewhere (a read-only launcher alias in Providers) ─────

const openers = new Set<(name: string) => void>();
let waiting: string | null = null;

/** Opens channel `name`'s editor (scrolling it into view); held until a host subscribes. */
export function openExecutionChannel(name: string) {
  if (openers.size === 0) {
    waiting = name;
    return;
  }
  for (const o of openers) o(name);
}

/** Subscribes a host (ModelProviders or ExecutionChannelsCard) to openExecutionChannel calls. */
export function subscribeExecutionChannelOpener(open: (name: string) => void): () => void {
  openers.add(open);
  if (waiting) {
    const w = waiting;
    waiting = null;
    open(w);
  }
  return () => {
    openers.delete(open);
  };
}

/** Holds an opener target until the channel catalog finishes loading, or consumes a held target. */
export function holdExecutionChannelOpen(name: string) {
  waiting = name;
}

export function takeWaitingExecutionChannel(): string | null {
  const w = waiting;
  waiting = null;
  return w;
}

export const CHANNEL_PROTOCOLS = ["anthropic_messages", "openai_responses", "openai_chat", "gemini_native"] as const;
const NAME_RE = /^[A-Za-z0-9_-]{1,40}$/;
const field = "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

const emptyChannel = (): ChannelConfig => ({ name: "", base_url: "", share: "all", endpoints: [{ protocol: "anthropic_messages" }], model_policy: { mode: "passthrough" } });
/** Protocols a direct API call of the hub's own can use. */
const API_PROTOCOLS = new Set(["anthropic_messages", "openai_responses", "openai_chat"]);
/** The mode a channel runs under: its own, else passthrough with no models listed and fixed with some. */
const policyOf = (c: ChannelConfig): ModelPolicyMode => c.model_policy?.mode ?? ((c.models?.length ?? 0) === 0 ? "passthrough" : "fixed");
/** Whether a channel has non-default computer scope isolation (`selected` or `none`). */
const hasCustomChannelScope = (c: ChannelConfig | null): boolean => Boolean(c?.share && c.share !== "all");

export function degradedReasonText(reason?: string): string {
  switch (reason) {
    case "extension_stopped":
      return t("execution.ext_reason_stopped");
    case "extension_disabled":
      return t("execution.ext_reason_disabled");
    case "extension_crashed":
      return t("execution.ext_reason_crashed");
    case "upgrade_failed":
      return t("execution.ext_reason_upgrade_failed");
    case "rpc_timeout":
      return t("execution.ext_reason_rpc_timeout");
    case "invalid_spec":
      return t("execution.ext_reason_invalid_spec");
    case "unconfigured":
      return t("execution.ext_reason_unconfigured");
    case "extension_removed":
      return t("execution.ext_reason_removed");
    default:
      return t("execution.ext_reason_unknown");
  }
}

export function actionText(p: ChannelRevision): string {
  const name = p.channel || p.channels.join(", ");
  return p.action === "delete" ? t("execution.point_delete", { channel: name })
    : p.action === "rollback" ? t("execution.point_rollback")
      : p.action === "adopt" ? t("execution.point_adopt", { channel: name })
        : p.action === "sync" ? t("execution.point_sync", { channel: name })
          : p.action === "detach" ? t("execution.point_detach", { channel: name })
            : t("execution.point_save", { channel: name });
}

export function healthPillProps(r: LauncherHealthRecord): { tone: "green" | "red" | "orange" | undefined; text: string; title?: string } {
  if (r.state === "ok") {
    const epNote = r.endpoints?.length ? r.endpoints.map((ep) => `${ep.protocol}: ${ep.state}`).join(" · ") : undefined;
    return { tone: "green", text: t("execution.health_ok"), title: epNote };
  }
  if (launcherNotLoggedIn(r)) {
    return { tone: undefined, text: t("execution.health_not_logged_in"), title: t("execution.not_logged_in_managed_hint") };
  }
  if (launcherModelLimited(r)) {
    return { tone: "orange", text: t("execution.health_model_limited"), title: r.error };
  }
  if (r.state === "repairing") {
    return { tone: "orange", text: t("execution.health_repairing"), title: r.error };
  }
  return { tone: "red", text: t("execution.health_failing"), title: r.error };
}

export function filterVisibleChannelHealth(
  health: readonly LauncherHealthRecord[],
  machines: readonly { id: string }[],
  machinesLoaded: boolean,
  catalog?: ExecutionCatalog | null,
): LauncherHealthRecord[] {
  const filterPairedMachines = machinesLoaded || machines.length > 0;
  const pairedMachineIds = new Set(machines.map((m) => m.id));
  const readinessByMachine = new Map((catalog?.machines ?? []).map((m) => [m.machine, m]));
  return health.filter((r) => {
    if (filterPairedMachines && !pairedMachineIds.has(r.machine)) return false;
    if (launcherHealthStale(r)) return false;
    if (r.channel_kind === "native" && r.channel && r.state !== "ok") {
      const mr = readinessByMachine.get(r.machine);
      if (mr && mr.online && mr.known) {
        const nativeRuntime = r.channel.startsWith("native:") ? r.channel.slice("native:".length) : r.launcher;
        const exposes = mr.channels
          ? mr.channels.includes(r.channel)
          : (mr.runtimes?.includes(nativeRuntime) ?? true);
        if (!exposes) return false;
      }
    }
    return true;
  });
}

export function channelScopeSummary(c: ChannelConfig): string {
  return c.share === "selected"
    ? t("execution.scope_selected", { count: c.scope_machines?.length ?? 0 })
    : c.share === "none"
      ? t("execution.scope_none")
      : t("execution.scope_all");
}

export interface ChannelRowProps {
  channel: ChannelConfig;
  health: LauncherHealthRecord[];
  machineName: (id: string) => string;
  extensionJump: ReturnType<typeof resolveExtensionDetailJump>;
  onOpenIntegration?: OpenIntegrationHandler;
  busy: boolean;
  onEdit: () => void;
  onSyncExtension: () => void;
  onDetachExtension: () => void;
}

/** Unified provider-style row for a managed execution channel inside ModelProviders. */
export function ManagedChannelRow({
  channel: c,
  health: chHealth,
  machineName,
  extensionJump,
  onOpenIntegration,
  busy,
  onEdit,
  onSyncExtension,
  onDetachExtension,
}: ChannelRowProps) {
  const ext = c.extension_source;
  const isLiveExt = ext?.mode === "live";
  const isDegraded = isLiveExt && ext.health_state === "cached_degraded";
  const protocols = c.endpoints.map((ep) => protocolLabel(ep.protocol)).join(" · ");
  const hostText = hostOf(c.base_url) || c.base_url;
  const modelCount = c.models?.length ?? 0;

  return (
    <div data-channel={c.name} className="flex flex-col">
      <button
        type="button"
        data-testid={`channel-edit-${c.name}`}
        onClick={onEdit}
        className="flex w-full items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover"
      >
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="truncate text-meta font-medium text-ink">{c.display_name || c.name}</span>
            {isLiveExt && !isDegraded && (
              <Pill tone="green" size="sm">{t("execution.ext_live_badge", { extension: ext.extension_id })}</Pill>
            )}
            {isDegraded && (
              <Pill tone="orange" size="sm">{t("execution.ext_degraded_badge")}</Pill>
            )}
            {ext?.mode === "detached" && (
              <Pill size="sm">{t("execution.ext_detached_badge")}</Pill>
            )}
            {c.share && c.share !== "all" && (
              <Pill size="sm">{channelScopeSummary(c)}</Pill>
            )}
          </div>
          <div className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta text-ink-3">
            {c.display_name && <span className="shrink-0 font-mono">{c.name}</span>}
            {hostText && <span className="truncate">{hostText}</span>}
            {protocols && <span className="truncate text-ink-2">{protocols}</span>}
            {modelCount > 0 && <span className="shrink-0">{t("execution.channel_models_badge", { count: modelCount })}</span>}
            {isLiveExt && !isDegraded && (
              <span data-extension-source={ext.extension_id} className="truncate">
                {ext.snapshot_version
                  ? t("execution.ext_source_meta_ver", { extension: ext.extension_id, version: ext.snapshot_version })
                  : t("execution.ext_source_meta", { extension: ext.extension_id })}
              </span>
            )}
            {!isLiveExt && c.model_policy?.discover?.refresh === "hourly" && (
              <span className="shrink-0">{t("execution.discovery_hourly")}</span>
            )}
          </div>
          {chHealth.length > 0 && (
            <div className="mt-1.5 flex flex-wrap gap-1" data-testid={`channel-health-${c.name}`}>
              {chHealth.map((r) => {
                const p = healthPillProps(r);
                return (
                  <span key={r.machine} title={p.title} data-machine-health={r.machine} data-state={r.state} className="inline-flex">
                    <Pill tone={p.tone} size="sm">{machineName(r.machine)} · {p.text}</Pill>
                  </span>
                );
              })}
            </div>
          )}
          {discoveryOutcome(c.model_policy?.last_discovery) === "over" && (
            <p data-testid={`channel-over-limit-${c.name}`} className="mt-1 text-submeta text-ink-3">
              {t("execution.discovery_over_limit_note", {
                kept: c.model_policy?.last_discovery?.kept ?? 0,
                listed: c.model_policy?.last_discovery?.listed ?? 0,
                limit: c.model_policy?.last_discovery?.limit ?? 0,
              })}
            </p>
          )}
        </div>
        <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
      </button>
      {isDegraded && (
        <div
          role="status"
          data-extension-degraded={c.name}
          className="mx-4 mb-2.5 flex flex-col gap-1.5 rounded-control bg-orange-tint/40 px-3 py-2"
        >
          <div className="text-submeta text-ink">
            {t("execution.ext_degraded_detail", {
              extension: ext.extension_id,
              reason: degradedReasonText(ext.degraded_reason),
            })}
            {ext.last_error ? ` · ${ext.last_error}` : ""}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {extensionJump && onOpenIntegration && (
              <Button
                size="sm"
                tone="quiet"
                icon="plug"
                disabled={busy}
                testId={`channel-ext-open-${c.name}`}
                data-extension-jump-manager={extensionJump.managerId}
                data-extension-jump-id={extensionJump.extensionId}
                onClick={() => onOpenIntegration(extensionJump.route)}
              >
                {t("execution.ext_manage_in_extension")}
              </Button>
            )}
            <Button size="sm" disabled={busy} testId={`channel-ext-sync-${c.name}`} onClick={onSyncExtension}>
              {t("execution.ext_retry_sync")}
            </Button>
            <Button size="sm" tone="quiet" disabled={busy} testId={`channel-ext-detach-${c.name}`} onClick={onDetachExtension}>
              {t("execution.ext_detach")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}

/** Native sign-in channel health group shared by ModelProviders and ExecutionChannelsCard. */
export function NativeChannelsHealthGroup({
  nativeChannels,
  healthByChannel,
  machineName,
}: {
  nativeChannels: readonly string[];
  healthByChannel: (ch: string) => LauncherHealthRecord[];
  machineName: (id: string) => string;
}) {
  if (nativeChannels.length === 0) return null;
  return (
    <Group title={t("execution.native_channels_title")} footer={t("execution.native_channels_footer")} anchor="native-channels">
      {nativeChannels.map((ch) => {
        const recs = healthByChannel(ch);
        return (
          <div key={ch} data-native-channel={ch} className="flex flex-col gap-1.5 px-4 py-3">
            <div className="flex flex-wrap items-center gap-2">
              <span className="min-w-0 truncate text-meta font-medium text-ink">{channelLabel(undefined, ch)}</span>
              <span className="font-mono text-submeta text-ink-3">{ch}</span>
            </div>
            <div className="flex flex-wrap gap-1" data-testid={`channel-health-${ch}`}>
              {recs.map((r) => {
                const p = healthPillProps(r);
                return (
                  <span key={r.machine} title={p.title} data-machine-health={r.machine} data-state={r.state} className="inline-flex">
                    <Pill tone={p.tone} size="sm">{machineName(r.machine)} · {p.text}</Pill>
                  </span>
                );
              })}
            </div>
            {recs.some((r) => launcherNotLoggedIn(r)) && (
              <p className="text-submeta text-ink-3">{t("execution.not_logged_in_managed_hint")}</p>
            )}
            {recs.some((r) => launcherFailing(r)) && (
              <p className="text-submeta text-red">{recs.find((r) => launcherFailing(r))?.error}</p>
            )}
            {!recs.some((r) => launcherFailing(r)) && recs.some((r) => launcherModelLimited(r)) && (
              <p className="text-submeta text-ink-3" data-testid="model-quota-note">
                {recs.find((r) => launcherModelLimited(r))?.error}
              </p>
            )}
          </div>
        );
      })}
    </Group>
  );
}

/** Lightweight collapsible rollback history used inside ModelProviders when channel history exists. */
export function ChannelHistoryDisclosure({
  rollbacks,
  busy,
  onRollback,
}: {
  rollbacks: readonly ChannelRevision[];
  busy: boolean;
  onRollback: (revision?: number) => void;
}) {
  const [open, setOpen] = useState(false);
  if (rollbacks.length === 0) return null;
  return (
    <div className="mb-6" data-testid="channel-history-disclosure">
      <Disclosure
        title={t("execution.history_title", { count: rollbacks.length })}
        open={open}
        onToggle={() => setOpen((o) => !o)}
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-submeta text-ink-3">{t("execution.history_footer")}</p>
          <Button size="sm" tone="secondary" icon="undo" disabled={busy} testId="channel-undo" onClick={() => onRollback()}>
            {t("execution.undo_last")}
          </Button>
        </div>
        <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-hairline">
          {rollbacks.slice(0, 10).map((p) => (
            <div key={p.revision} data-rollback={p.revision} className="flex items-center gap-3 px-4 py-2.5">
              <div className="min-w-0 flex-1">
                <div className="truncate text-meta text-ink">{actionText(p)}</div>
                <div className="text-submeta text-ink-3">{t("execution.point_meta", { revision: p.revision, when: ago(p.at) })}</div>
              </div>
              <Button size="sm" disabled={busy} testId={`channel-rollback-${p.revision}`} onClick={() => onRollback(p.revision)}>
                {t("execution.rollback")}
              </Button>
            </div>
          ))}
        </div>
      </Disclosure>
    </div>
  );
}

export interface ExecutionChannelsCardProps {
  catalog?: ExecutionCatalog | null;
  manager?: string;
  onOpenIntegration?: OpenIntegrationHandler;
}

export function ExecutionChannelsCard({ catalog, manager, onOpenIntegration }: ExecutionChannelsCardProps = {}) {
  const pickedManager = useChosenManager();
  const knownDefault = useKnownDefault();
  // Without an explicit manager prop, wait for the roster default before resolving jumps so a cold Models deep link
  // never queries the placeholder "assistant" catalog while headerless channel reads target another default manager.
  const activeManager =
    manager?.trim() ||
    (pickedManager && (knownDefault || pickedManager !== BUILTIN_MANAGER) ? pickedManager : knownDefault);
  const machines = useStore((s) => s.machines);
  const machinesLoaded = useStore((s) => s.loaded);
  const [view, setView] = useState<ChannelCatalogView | null>(null);
  const [health, setHealth] = useState<LauncherHealthRecord[]>([]);
  const [error, setError] = useState("");
  const [missing, setMissing] = useState(false);
  const [editing, setEditing] = useState<ChannelConfig | "new" | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [round, setRound] = useState(0);
  const reload = () => setRound((n) => n + 1);
  const shown = useRef<ChannelCatalogView | null>(null);
  shown.current = view;
  const hasLiveExtensionChannels = Boolean(
    onOpenIntegration &&
      view?.channels.some(
        (c) =>
          c.extension_source?.mode === "live" &&
          Boolean(c.extension_source.extension_id?.trim()) &&
          c.extension_source.degraded_reason !== "extension_disabled" &&
          c.extension_source.degraded_reason !== "extension_removed",
      ),
  );
  const installedExtensions = useInstalledExtensionsForManager(activeManager, hasLiveExtensionChannels, round);

  useEffect(() => {
    let live = true;
    executionChannels()
      .then((v) => live && (setView({ revision: v.revision ?? 0, channels: v.channels ?? [], rollbacks: v.rollbacks ?? [] }), setError("")))
      .catch((e) => {
        if (!live) return;
        if (e instanceof ApiError && e.status === 404) setMissing(true);
        else setError(errorText(e));
      });
    return () => {
      live = false;
    };
  }, [round]);

  useEffect(() => {
    let live = true;
    executionHealth()
      .then((r) => live && setHealth(r.records ?? []))
      .catch(() => live && setHealth([]));
    return () => {
      live = false;
    };
  }, [round]);

  // a read-only alias's "Edit in Channels" lands here
  useEffect(() => subscribeExecutionChannelOpener((name) => {
    document.getElementById("settings-execution-channels")?.scrollIntoView?.({ block: "start" });
    const c = shown.current?.channels.find((x) => x.name === name);
    if (c) setEditing(c);
    else holdExecutionChannelOpen(name);
  }), []);
  useEffect(() => {
    if (!view) return;
    const w = takeWaitingExecutionChannel();
    if (!w) return;
    const c = view.channels.find((x) => x.name === w);
    if (c) setEditing(c);
  }, [view]);

  const mountedRef = useRef(true);
  const busyRef = useRef(false);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      busyRef.current = false;
    };
  }, []);

  const failed = (e: unknown) => {
    if (!mountedRef.current) return;
    if (isRevisionConflict(e)) {
      toast(t("execution.conflict"), "error");
      reload();
    } else toast(errorText(e), "error");
  };
  const remove = async (name: string) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      await deleteExecutionChannel(name, view?.revision);
      if (!mountedRef.current) return;
      toast(t("execution.channel_deleted", { channel: name }), "ok");
      setRemoving(null);
      reload();
    } catch (e) {
      failed(e);
    } finally {
      if (mountedRef.current) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };
  const refresh = async (name: string) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      const res = await refreshExecutionChannelModels(name, view?.revision);
      if (!mountedRef.current) return;
      const r = res?.discovery;
      if (r && discoveryOutcome(r) === "over") {
        // Not a failure: the hub kept what fits. Say how many it left out and where to choose which.
        toast(t("execution.models_refreshed_over_limit", { kept: r.kept, listed: r.listed, left: r.over_limit ?? 0, limit: r.limit }), "info");
      } else if (r?.filtered) {
        toast(t("execution.models_refreshed_filtered", { kept: r.kept, skipped: r.filtered }), "ok");
      } else toast(t("execution.models_refreshed"), "ok");
      reload();
    } catch (e) { failed(e); }
    finally {
      if (mountedRef.current) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };
  const syncExtension = async (name: string) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      const res = await syncExecutionChannelExtension(name, view?.revision);
      if (!mountedRef.current) return;
      toast(
        res.health_state === "cached_degraded" ? t("execution.ext_sync_still_degraded") : t("execution.ext_synced"),
        res.health_state === "cached_degraded" ? "error" : "ok",
      );
      reload();
    } catch (e) {
      failed(e);
    } finally {
      if (mountedRef.current) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };
  const detachExtension = async (name: string) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      await detachExecutionChannelExtension(name, view?.revision);
      if (!mountedRef.current) return;
      toast(t("execution.ext_detached", { channel: name }), "ok");
      reload();
    } catch (e) {
      failed(e);
    } finally {
      if (mountedRef.current) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };
  const rollback = async (revision?: number) => {
    if (busyRef.current) return;
    busyRef.current = true;
    setBusy(true);
    try {
      await rollbackExecutionChannels(revision);
      if (!mountedRef.current) return;
      toast(t("execution.rolled_back"), "ok");
      reload();
    } catch (e) {
      failed(e);
    } finally {
      if (mountedRef.current) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };

  const machineName = (id: string) => machines.find((m) => m.id === id)?.name || id;
  const visibleHealth = filterVisibleChannelHealth(health, machines, machinesLoaded, catalog);
  const healthByChannel = (ch: string) => visibleHealth.filter((r) => (r.channel || r.launcher) === ch);
  const nativeChannels = [...new Map(
    visibleHealth
      .filter((r) => r.channel_kind === "native" && r.channel)
      .map((r) => [r.channel!, r.channel!]),
  ).keys()].sort();

  if (missing) return null;
  return (
    <>
      <Group
        title={t("execution.channels_title")}
        anchor="execution-channels"
        footer={t("execution.channels_footer")}
        right={view && <Button tone="accent" size="sm" icon="plus" testId="channel-add" onClick={() => setEditing("new")}>{t("execution.channel_add")}</Button>}
      >
        {!view && !error && <Loading />}
        {error && <SettingsHint alert>{error}</SettingsHint>}
        {view && view.channels.length === 0 && <SettingsHint>{t("execution.channels_empty")}</SettingsHint>}
        {view?.channels.map((c) => {
          const ext = c.extension_source;
          const isLiveExt = ext?.mode === "live";
          const isDegraded = isLiveExt && ext.health_state === "cached_degraded";
          const extJumpBlocked = ext?.degraded_reason === "extension_disabled" || ext?.degraded_reason === "extension_removed";
          const extensionJump =
            isLiveExt && !extJumpBlocked && onOpenIntegration
              ? resolveExtensionDetailJump(activeManager, ext.extension_id, installedExtensions?.extensions, {
                  catalogManagerId: installedExtensions?.managerId,
                })
              : null;
          const chHealth = healthByChannel(c.name);
          return (
            <div key={c.name} data-channel={c.name} className="flex flex-col gap-1.5 px-4 py-3">
              <div className="flex flex-wrap items-center gap-2">
                <span className="min-w-0 truncate text-meta font-medium text-ink">{c.display_name || c.name}</span>
                {c.display_name && <span className="font-mono text-submeta text-ink-3">{c.name}</span>}
                {isLiveExt && !isDegraded && (
                  <Pill tone="green" size="sm">{t("execution.ext_live_badge", { extension: ext.extension_id })}</Pill>
                )}
                {isDegraded && (
                  <Pill tone="orange" size="sm">{t("execution.ext_degraded_badge")}</Pill>
                )}
                {ext?.mode === "detached" && (
                  <Pill size="sm">{t("execution.ext_detached_badge")}</Pill>
                )}
                <span className="flex-1" />
                <Pill tone={c.has_key ? "green" : undefined} size="sm">{c.has_key ? t("execution.key_saved") : t("execution.key_none")}</Pill>
                {c.has_headers && <Pill size="sm">{t("execution.headers_saved")}</Pill>}
              </div>
              <div className="truncate font-mono text-submeta text-ink-3">{c.base_url}</div>
              {chHealth.length > 0 && (
                <div className="flex flex-wrap gap-1" data-testid={`channel-health-${c.name}`}>
                  {chHealth.map((r) => {
                    const p = healthPillProps(r);
                    return (
                      <span key={r.machine} title={p.title} data-machine-health={r.machine} data-state={r.state} className="inline-flex">
                        <Pill tone={p.tone} size="sm">{machineName(r.machine)} · {p.text}</Pill>
                      </span>
                    );
                  })}
                </div>
              )}
              {isLiveExt && !isDegraded && (
                <div data-extension-source={ext.extension_id} className="truncate text-submeta text-ink-3">
                  {ext.snapshot_version
                    ? t("execution.ext_source_meta_ver", { extension: ext.extension_id, version: ext.snapshot_version })
                    : t("execution.ext_source_meta", { extension: ext.extension_id })}
                </div>
              )}
              {isDegraded && (
                <div
                  role="status"
                  data-extension-degraded={c.name}
                  className="flex flex-col gap-1.5 rounded-control bg-orange-tint/40 px-3 py-2"
                >
                  <div className="text-submeta text-ink">
                    {t("execution.ext_degraded_detail", {
                      extension: ext.extension_id,
                      reason: degradedReasonText(ext.degraded_reason),
                    })}
                    {ext.last_error ? ` · ${ext.last_error}` : ""}
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    {extensionJump && onOpenIntegration && (
                      <Button
                        size="sm"
                        tone="quiet"
                        icon="plug"
                        disabled={busy}
                        testId={`channel-ext-open-${c.name}`}
                        data-extension-jump-manager={extensionJump.managerId}
                        data-extension-jump-id={extensionJump.extensionId}
                        onClick={() => onOpenIntegration(extensionJump.route)}
                      >
                        {t("execution.ext_manage_in_extension")}
                      </Button>
                    )}
                    <Button size="sm" disabled={busy} testId={`channel-ext-sync-${c.name}`} onClick={() => void syncExtension(c.name)}>
                      {t("execution.ext_retry_sync")}
                    </Button>
                    <Button size="sm" tone="quiet" disabled={busy} testId={`channel-ext-detach-${c.name}`} onClick={() => void detachExtension(c.name)}>
                      {t("execution.ext_detach")}
                    </Button>
                  </div>
                </div>
              )}
              {!isLiveExt && c.model_policy?.discover?.refresh === "hourly" && (
                <p className="text-submeta text-ink-3">{t("execution.discovery_hourly")}</p>
              )}
              {discoveryOutcome(c.model_policy?.last_discovery) === "over" && (
                <p data-testid={`channel-over-limit-${c.name}`} className="text-submeta text-ink-3">
                  {t("execution.discovery_over_limit_note", { kept: c.model_policy?.last_discovery?.kept ?? 0, listed: c.model_policy?.last_discovery?.listed ?? 0, limit: c.model_policy?.last_discovery?.limit ?? 0 })}
                </p>
              )}
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-submeta text-ink-3">{c.share === "selected" ? t("execution.scope_selected", { count: c.scope_machines?.length ?? 0 }) : c.share === "none" ? t("execution.scope_none") : t("execution.scope_all")}</span>
                <span className="flex-1" />
                {removing === c.name ? (
                  <>
                    <Button size="sm" tone="quiet" disabled={busy} onClick={() => setRemoving(null)}>{t("common.cancel")}</Button>
                    <Button size="sm" tone="danger" busy={busy} testId={`channel-delete-confirm-${c.name}`} onClick={() => void remove(c.name)}>{t("execution.channel_delete_confirm")}</Button>
                  </>
                ) : (
                  <>
                    {isLiveExt && !isDegraded && extensionJump && onOpenIntegration && (
                      <Button
                        size="sm"
                        tone="quiet"
                        icon="plug"
                        disabled={busy}
                        testId={`channel-ext-open-${c.name}`}
                        data-extension-jump-manager={extensionJump.managerId}
                        data-extension-jump-id={extensionJump.extensionId}
                        onClick={() => onOpenIntegration(extensionJump.route)}
                      >
                        {t("execution.ext_manage_in_extension")}
                      </Button>
                    )}
                    {isLiveExt && !isDegraded && (
                      <Button size="sm" disabled={busy} testId={`channel-ext-sync-${c.name}`} onClick={() => void syncExtension(c.name)}>{t("execution.ext_sync")}</Button>
                    )}
                    <Button size="sm" disabled={busy} testId={`channel-refresh-${c.name}`} onClick={() => void refresh(c.name)}>{t("execution.refresh_models")}</Button>
                    <Button size="sm" tone="quiet" disabled={busy} testId={`channel-delete-${c.name}`} onClick={() => setRemoving(c.name)}>{t("execution.channel_delete")}</Button>
                    <Button size="sm" disabled={busy} testId={`channel-edit-${c.name}`} onClick={() => setEditing(c)}>{t("execution.channel_edit")}</Button>
                  </>
                )}
              </div>
            </div>
          );
        })}
      </Group>
      <NativeChannelsHealthGroup
        nativeChannels={nativeChannels}
        healthByChannel={healthByChannel}
        machineName={machineName}
      />
      {view && view.rollbacks.length > 0 && (
        <Group
          title={t("execution.history_title", { count: view.rollbacks.length })}
          footer={t("execution.history_footer")}
          right={<Button size="sm" tone="secondary" icon="undo" disabled={busy} testId="channel-undo" onClick={() => void rollback()}>{t("execution.undo_last")}</Button>}
        >
          {view.rollbacks.slice(0, 10).map((p) => (
            <div key={p.revision} data-rollback={p.revision} className="flex items-center gap-3 px-4 py-2.5">
              <div className="min-w-0 flex-1">
                <div className="truncate text-meta text-ink">{actionText(p)}</div>
                <div className="text-submeta text-ink-3">{t("execution.point_meta", { revision: p.revision, when: ago(p.at) })}</div>
              </div>
              <Button size="sm" disabled={busy} testId={`channel-rollback-${p.revision}`} onClick={() => void rollback(p.revision)}>{t("execution.rollback")}</Button>
            </div>
          ))}
        </Group>
      )}
      {editing && view && (
        <ChannelEditor
          channel={editing === "new" ? null : editing}
          revision={view.revision}
          onClose={() => setEditing(null)}
          onSaved={() => (setEditing(null), reload())}
          onConflict={reload}
        />
      )}
    </>
  );
}

export function ChannelEditor({
  channel,
  revision,
  onClose,
  onSaved,
  onConflict,
  onDelete,
  onRefreshModels,
  onSyncExtension,
  onDetachExtension,
  extensionJump,
  onOpenIntegration,
  actionsBusy = false,
}: {
  channel: ChannelConfig | null;
  revision: number;
  onClose: () => void;
  onSaved: () => void;
  /** Another change came first (409): the card reads the catalog again. */
  onConflict: () => void;
  /** Optional channel-level management actions when opened directly from a unified provider row. */
  onDelete?: (name: string) => void | Promise<void>;
  onRefreshModels?: (name: string) => void | Promise<void>;
  onSyncExtension?: (name: string) => void | Promise<void>;
  onDetachExtension?: (name: string) => void | Promise<void>;
  extensionJump?: ReturnType<typeof resolveExtensionDetailJump>;
  onOpenIntegration?: OpenIntegrationHandler;
  actionsBusy?: boolean;
}) {
  const machines = useStore((s) => s.machines);
  const hubFeatures = useStore((s) => s.features);
  const ids = useId();
  const initialDraft = (c: ChannelConfig | null): ChannelConfig => (c
    ? { ...c, api_key: "", headers: "", endpoints: c.endpoints.map((e) => ({ ...e })), model_policy: { ...c.model_policy, mode: policyOf(c) } }
    : emptyChannel());
  const channelKey = channel ? channel.name : "__new__";
  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const busyRef = useRef(false);
  const prevChannelKeyRef = useRef(channelKey);
  const [draft, setDraft] = useState<ChannelConfig>(() => initialDraft(channel));
  const [proxyTouched, setProxyTouched] = useState(false);
  const [busy, setBusy] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [problem, setProblem] = useState("");
  const [conflict, setConflict] = useState(false);
  const discover0 = channel?.model_policy?.discover;
  const refreshMode = draft.model_policy?.discover?.refresh || "manual";
  const [rulesOpen, setRulesOpen] = useState(false);
  const [scopeOpen, setScopeOpen] = useState(() => hasCustomChannelScope(channel));
  const [includeText, setIncludeText] = useState(() => patternsText(discover0?.include));
  const [excludeText, setExcludeText] = useState(() => patternsText(discover0?.exclude));
  const [defaultEfforts, setDefaultEfforts] = useState<string[]>(() => discover0?.efforts ?? []);
  const [defaultEffort, setDefaultEffort] = useState(() => discover0?.default_effort ?? "");
  const rulesChanged = includeText !== patternsText(discover0?.include) || excludeText !== patternsText(discover0?.exclude) ||
    defaultEfforts.join() !== (discover0?.efforts ?? []).join() || defaultEffort !== (discover0?.default_effort ?? "");
  const toggleDefaultEffort = (e: string) => {
    const next = defaultEfforts.includes(e) ? defaultEfforts.filter((x) => x !== e) : EFFORT_LEVELS.filter((x) => x === e || defaultEfforts.includes(x));
    setDefaultEfforts(next);
    if (!next.includes(defaultEffort)) setDefaultEffort("");
  };
  const set = (patch: Partial<ChannelConfig>) => setDraft((d) => ({ ...d, ...patch }));
  const setEndpoint = (p: string, patch: Partial<ChannelEndpoint>) => set({ endpoints: draft.endpoints.map((e) => (e.protocol === p ? { ...e, ...patch } : e)) });
  const isNew = channel === null;
  const disabled = busy || actionsBusy;
  const ext = channel?.extension_source;
  const isLiveExt = ext?.mode === "live";
  const isDegraded = isLiveExt && ext.health_state === "cached_degraded";
  // Each runtime's launch settings as the hub listed them, and as edited: a save sends only what changed.
  const [runtimes0, setRuntimes0] = useState<RuntimeForm[]>(() => runtimeForms(channel));
  const [runtimes, setRuntimes] = useState<RuntimeForm[]>(runtimes0);
  const claude = runtimes.find((r) => r.runtime === "claude");
  // Shown only while Claude Code runs on the channel: the hub lists its slot, and the draft still serves Messages.
  const claudeShown = !!claude && draft.endpoints.some((e) => e.protocol === "anthropic_messages");
  const setRuntime = (next: RuntimeForm) => setRuntimes((list) => list.map((r) => (slotKey(r) === slotKey(next) ? next : r)));
  const runtimeProblem = claude && claudeShown ? runtimeFormProblem(claude) : null;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
      busyRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (prevChannelKeyRef.current === channelKey) return;
    prevChannelKeyRef.current = channelKey;
    epochRef.current += 1;
    busyRef.current = false;
    const nextDiscover = channel?.model_policy?.discover;
    const nextRuntimes = runtimeForms(channel);
    setDraft(initialDraft(channel));
    setProxyTouched(false);
    setBusy(false);
    setConfirmDelete(false);
    setProblem("");
    setConflict(false);
    setRulesOpen(false);
    setScopeOpen(hasCustomChannelScope(channel));
    setIncludeText(patternsText(nextDiscover?.include));
    setExcludeText(patternsText(nextDiscover?.exclude));
    setDefaultEfforts(nextDiscover?.efforts ?? []);
    setDefaultEffort(nextDiscover?.default_effort ?? "");
    setRuntimes0(nextRuntimes);
    setRuntimes(nextRuntimes);
  }, [channelKey, channel]);

  const check = (): string => {
    if (!NAME_RE.test(draft.name.trim())) return t("execution.err_name");
    if (!draft.base_url.trim()) return t("execution.err_base_url");
    if (draft.endpoints.length === 0) return t("execution.err_endpoints");
    if (policyOf(draft) === "fixed" && !draft.models?.length && refreshMode !== "save" && refreshMode !== "hourly") return t("execution.err_fixed_needs_models");
    if (runtimeProblem === "window") return t("execution.err_runtime_window");
    if (runtimeProblem === "args") return t("execution.err_runtime_args");
    // N-1 hubs have no proxy_changed preservation. They accept the view's masked/host-only value and would replace
    // a stored credentialed proxy, so block an unrelated save whenever a proxy is present and the field was untouched.
    if (!isNew && channel?.proxy && !proxyTouched && !hubFeatures.includes(CHANNEL_PROXY_PRESERVE_FEATURE)) {
      return t("execution.channel_proxy_upgrade_required");
    }
    return "";
  };
  const save = async () => {
    if (busyRef.current || conflict) return;
    const p = check();
    setProblem(p);
    if (p) return;
    const epoch = epochRef.current;
    busyRef.current = true;
    setBusy(true);
    setConflict(false);
    try {
      // The rules are sent only when changed, so a channel whose discovery no one configured saves as before.
      const policy = rulesChanged && draft.model_policy
        ? { ...draft.model_policy, discover: withDiscoveryRules(draft.model_policy.discover, { include: parsePatterns(includeText), exclude: parsePatterns(excludeText), efforts: defaultEfforts, default_effort: defaultEffort }) }
        : draft.model_policy;
      // The model list goes as edited (the hub keeps what it read for any field left as it was); a slot's runtime settings
      // only when one of its fields changed, and only those fields, so an older hub or a field no one touched keeps its value.
      const models = modelsChanged(channel?.models, draft.models ?? []) ? draft.models ?? [] : channel?.models;
      const runtime_settings = runtimeSettingsPatch(runtimes0, runtimes);
      await saveExecutionChannel({ ...draft, models, runtime_settings, model_policy: policy, name: draft.name.trim() }, revision, proxyTouched);
      if (!mountedRef.current || epochRef.current !== epoch) return;
      toast(t("execution.channel_saved", { channel: draft.name.trim() }), "ok");
      onSaved();
    } catch (e) {
      if (!mountedRef.current || epochRef.current !== epoch) return;
      if (isRevisionConflict(e)) {
        setConflict(true);
        setProblem(t("execution.conflict"));
        onConflict();
      } else setProblem(errorText(e));
    } finally {
      if (mountedRef.current && epochRef.current === epoch) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };
  const endpointOf = (p: string) => draft.endpoints.find((e) => e.protocol === p);
  const toggleEndpoint = (p: string, on: boolean) => set({ endpoints: on ? (endpointOf(p) ? draft.endpoints : [...draft.endpoints, { protocol: p }]) : draft.endpoints.filter((e) => e.protocol !== p) });
  const toggleMachine = (id: string, on: boolean) => {
    const now = draft.scope_machines ?? [];
    set({ scope_machines: on ? [...new Set([...now, id])] : now.filter((x) => x !== id) });
  };
  const label = (key: string, text: string) => <span id={`${ids}-${key}`} className="mb-1 block text-label font-medium text-ink-2">{text}</span>;

  return (
    <Dialog
      open
      onClose={onClose}
      width={560}
      title={channel ? t("execution.channel_edit_title", { channel: channel.display_name || channel.name }) : t("execution.channel_new_title")}
      footer={
        <>
          {channel && onDelete && (
            confirmDelete ? (
              <>
                <Button size="sm" tone="quiet" disabled={disabled} onClick={() => setConfirmDelete(false)}>{t("common.cancel")}</Button>
                <Button size="sm" tone="danger" busy={actionsBusy} disabled={disabled} testId={`channel-delete-confirm-${channel.name}`} onClick={() => void onDelete(channel.name)}>{t("execution.channel_delete_confirm")}</Button>
              </>
            ) : (
              <Button tone="quiet" icon="x" disabled={disabled} testId={`channel-delete-${channel.name}`} onClick={() => setConfirmDelete(true)} className="text-red enabled:hover:text-red">{t("execution.channel_delete")}</Button>
            )
          )}
          <span className="flex-1" />
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          <Button tone="primary" busy={busy} disabled={disabled || conflict} testId="channel-save" onClick={() => void save()}>{t("execution.channel_save")}</Button>
        </>
      }
    >
      <div data-channel-editor="" className="flex max-h-[64vh] flex-col gap-3 overflow-y-auto pr-1">
        <p className="text-submeta text-ink-3">{t("execution.channels_live_note")}</p>
        {channel && (onRefreshModels || (isLiveExt && (onSyncExtension || onDetachExtension || (extensionJump && onOpenIntegration)))) && (
          <div className="flex flex-wrap items-center gap-2 rounded-control bg-inset px-3 py-2 shadow-hairline">
            {isLiveExt && extensionJump && onOpenIntegration && (
              <Button
                size="sm"
                tone="quiet"
                icon="plug"
                disabled={disabled}
                testId={`channel-editor-ext-open-${channel.name}`}
                data-extension-jump-manager={extensionJump.managerId}
                data-extension-jump-id={extensionJump.extensionId}
                onClick={() => { onClose(); onOpenIntegration(extensionJump.route); }}
              >
                {t("execution.ext_manage_in_extension")}
              </Button>
            )}
            {isLiveExt && onSyncExtension && (
              <Button size="sm" tone="secondary" disabled={disabled} testId={`channel-editor-ext-sync-${channel.name}`} onClick={() => void onSyncExtension(channel.name)}>
                {isDegraded ? t("execution.ext_retry_sync") : t("execution.ext_sync")}
              </Button>
            )}
            {isLiveExt && onDetachExtension && (
              <Button size="sm" tone="quiet" disabled={disabled} testId={`channel-editor-ext-detach-${channel.name}`} onClick={() => void onDetachExtension(channel.name)}>
                {t("execution.ext_detach")}
              </Button>
            )}
            {onRefreshModels && (
              <Button size="sm" tone="secondary" icon="retry" disabled={disabled} testId={`channel-refresh-${channel.name}`} onClick={() => void onRefreshModels(channel.name)}>
                {t("execution.refresh_models")}
              </Button>
            )}
          </div>
        )}
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <label className="block">
            {label("name", t("execution.channel_name"))}
            <input data-testid="channel-name" className={field} value={draft.name} disabled={!isNew || disabled} onChange={(e) => set({ name: e.target.value })} spellCheck={false} />
          </label>
          <label className="block">
            {label("display", t("execution.channel_display_name"))}
            <input data-testid="channel-display" className={field} value={draft.display_name ?? ""} disabled={disabled} onChange={(e) => set({ display_name: e.target.value })} />
          </label>
        </div>
        <label className="block">
          {label("url", t("execution.channel_base_url"))}
          <input data-testid="channel-base-url" className={field} value={draft.base_url} disabled={disabled} onChange={(e) => set({ base_url: e.target.value })} spellCheck={false} inputMode="url" />
        </label>
        <label className="block">
          {label("key", t("execution.channel_key"))}
          <input {...SECRET_INPUT} autoComplete="off" type="password" data-testid="channel-key" className={field} value={draft.api_key ?? ""} disabled={disabled}
            placeholder={channel?.has_key ? t("execution.secret_kept") : ""} onChange={(e) => set({ api_key: e.target.value })} />
        </label>
        <label className="block">
          {label("headers", t("execution.channel_headers"))}
          <textarea {...SECRET_INPUT} data-testid="channel-headers" rows={2} className={`${field} h-auto py-2 font-mono`} value={draft.headers ?? ""} disabled={disabled}
            placeholder={channel?.has_headers ? t("execution.secret_kept") : t("execution.headers_placeholder")} onChange={(e) => set({ headers: e.target.value })} />
        </label>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div className="block">
            {label("auth", t("execution.channel_auth"))}
            <SettingsSelect
              testId="channel-auth"
              ariaLabel={t("execution.channel_auth")}
              ariaLabelledBy={`${ids}-auth`}
              value={draft.auth ?? ""}
              disabled={disabled}
              fullWidth
              align="left"
              className="h-9 px-3"
              onChange={(value) => set({ auth: value })}
              options={[
                { value: "", label: t("execution.automatic") },
                { value: "api_key", label: "x-api-key" },
                { value: "bearer", label: "Bearer" },
              ]}
            />
          </div>
          <label className="block">
            {label("proxy", t("execution.channel_proxy"))}
            <input data-testid="channel-proxy" className={field} value={draft.proxy ?? ""} disabled={disabled} onChange={(e) => { setProxyTouched(true); set({ proxy: e.target.value }); }} spellCheck={false} />
          </label>
        </div>
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-1 text-label font-medium text-ink-2">{t("execution.channel_endpoints")}</legend>
          <p className="text-submeta text-ink-3">{t("execution.channel_endpoints_note")}</p>
          {CHANNEL_PROTOCOLS.map((p) => {
            const e = endpointOf(p);
            return (
              <div key={p} data-endpoint={p} className="flex flex-col gap-1.5">
                <label className="flex items-center gap-1.5 text-meta text-ink">
                  <input type="checkbox" className="accent-[var(--accent)]" data-testid={`channel-endpoint-${p}`} checked={!!e} disabled={disabled} onChange={(ev) => toggleEndpoint(p, ev.target.checked)} />
                  {protocolLabel(p)}
                </label>
                {e && (
                  <div className="grid grid-cols-1 gap-2 pl-5 sm:grid-cols-[1fr_auto]">
                    <input aria-label={t("execution.endpoint_base_url")} data-testid={`endpoint-base-url-${p}`} placeholder={t("execution.endpoint_base_url")} className={field}
                      value={e.base_url ?? ""} disabled={disabled} onChange={(ev) => setEndpoint(p, { base_url: ev.target.value })} spellCheck={false} inputMode="url" />
                    {API_PROTOCOLS.has(p) && (
                      <label className="flex items-center gap-1.5 whitespace-nowrap text-meta text-ink">
                        <input type="checkbox" className="accent-[var(--accent)]" data-testid={`endpoint-api-${p}`} checked={!!e.api} disabled={disabled} onChange={(ev) => setEndpoint(p, { api: ev.target.checked })} />
                        {t("execution.endpoint_api")}
                      </label>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </fieldset>
        <div className="block">
          {label("policy", t("execution.model_policy"))}
          <SettingsSelect<ModelPolicyMode>
            testId="channel-model-policy"
            ariaLabel={t("execution.model_policy")}
            ariaLabelledBy={`${ids}-policy`}
            value={policyOf(draft)}
            disabled={disabled}
            fullWidth
            align="left"
            className="h-9 px-3"
            onChange={(value) => set({ model_policy: { ...draft.model_policy, mode: value } })}
            options={[
              { value: "passthrough", label: t("execution.model_policy_passthrough") },
              { value: "fixed", label: t("execution.model_policy_fixed") },
            ]}
          />
        </div>
        <ChannelModelsSection models={draft.models ?? []} removed={channel?.removed_models ?? []} busy={disabled}
          onChange={(models) => set({ models })}
          claudeDefault={claudeShown ? claude!.text.model : undefined}
          onClaudeDefault={claudeShown ? (id) => setRuntime({ ...claude!, text: { ...claude!.text, model: id } }) : undefined} />
        {claudeShown && <ClaudeCodeSection form={claude!} onChange={setRuntime} models={draft.models ?? []} busy={disabled} problem={runtimeProblem} />}
        <Disclosure title={t("execution.discovery_rules")} open={rulesOpen} onToggle={() => setRulesOpen((o) => !o)}
          badge={refreshMode === "hourly" ? t("execution.discovery_hourly") : hasDiscoveryRules(discover0) ? t("execution.discovery_rules_set") : undefined}>
          {draft.extension_source?.mode !== "live" && (
            <div className="block">
              {label("refresh", t("execution.discovery_refresh"))}
              <SettingsSelect
                testId="channel-discovery-refresh"
                ariaLabel={t("execution.discovery_refresh")}
                ariaLabelledBy={`${ids}-refresh`}
                ariaDescribedBy={refreshMode === "hourly" ? `${ids}-refresh-note` : undefined}
                value={refreshMode}
                disabled={disabled}
                fullWidth
                align="left"
                className="h-9 px-3"
                onChange={(value) => set({ model_policy: { ...draft.model_policy, mode: policyOf(draft),
                  discover: { path: "/v1/models", ...draft.model_policy?.discover, refresh: value } } })}
                options={[
                  { value: "manual", label: t("execution.discovery_manual") },
                  { value: "save", label: t("execution.discovery_save") },
                  { value: "hourly", label: t("execution.discovery_hourly") },
                ]}
              />
              {refreshMode === "hourly" && <span id={`${ids}-refresh-note`} className="mt-1 block text-submeta text-ink-3">{t("execution.discovery_hourly_note")}</span>}
            </div>
          )}
          <p className="text-submeta text-ink-3">{t("execution.discovery_rules_note")}</p>
          <label className="block">
            {label("include", t("execution.discovery_include"))}
            <textarea data-testid="channel-discovery-include" rows={2} className={`${field} h-auto py-2 font-mono`} value={includeText} disabled={disabled}
              placeholder={t("execution.discovery_include_placeholder")} onChange={(e) => setIncludeText(e.target.value)} spellCheck={false} />
          </label>
          <label className="block">
            {label("exclude", t("execution.discovery_exclude"))}
            <textarea data-testid="channel-discovery-exclude" rows={2} className={`${field} h-auto py-2 font-mono`} value={excludeText} disabled={disabled}
              placeholder={t("execution.discovery_exclude_placeholder")} onChange={(e) => setExcludeText(e.target.value)} spellCheck={false} />
          </label>
          <fieldset className="flex flex-col gap-1.5">
            <legend className="mb-1 text-label font-medium text-ink-2">{t("execution.discovery_default_efforts")}</legend>
            <p className="text-submeta text-ink-3">{t("execution.discovery_default_efforts_note")}</p>
            <div role="group" aria-label={t("execution.discovery_default_efforts")} className="flex flex-wrap gap-1">
              {EFFORT_LEVELS.map((e) => (
                <button key={e} type="button" data-testid={`channel-default-effort-${e}`} aria-pressed={defaultEfforts.includes(e)} disabled={disabled} onClick={() => toggleDefaultEffort(e)}
                  className={defaultEfforts.includes(e) ? "touch-hit h-6 whitespace-nowrap rounded-chip bg-accent-tint px-2 text-label font-medium text-accent" : "touch-hit h-6 whitespace-nowrap rounded-chip bg-inset px-2 text-label text-ink-3 shadow-hairline hover:text-ink-2"}>
                  {effortLabel(e)}
                </button>
              ))}
            </div>
            {defaultEfforts.length > 0 && (
              <div className="flex items-center gap-2 text-meta text-ink-2">
                <span className="whitespace-nowrap">{t("execution.discovery_default_effort")}</span>
                <SettingsSelect
                  testId="channel-default-effort"
                  ariaLabel={t("execution.discovery_default_effort")}
                  value={defaultEffort}
                  disabled={disabled}
                  fullWidth
                  align="left"
                  className="h-9 px-3"
                  onChange={(value) => setDefaultEffort(value)}
                  options={[
                    { value: "", label: t("execution.automatic") },
                    ...defaultEfforts.map((e) => ({ value: e, label: effortLabel(e) })),
                  ]}
                />
              </div>
            )}
          </fieldset>
        </Disclosure>
        <Disclosure
          title={t("execution.channel_scope")}
          open={scopeOpen}
          onToggle={() => setScopeOpen((o) => !o)}
          badge={channelScopeSummary(draft)}
        >
          <SettingsSelect
            testId="channel-scope"
            ariaLabel={t("execution.channel_scope")}
            value={draft.share || "all"}
            disabled={disabled}
            fullWidth
            align="left"
            className="h-9 px-3"
            onChange={(value) => set({ share: value })}
            options={[
              { value: "all", label: t("execution.scope_all") },
              { value: "selected", label: t("execution.scope_pick") },
              { value: "none", label: t("execution.scope_none") },
            ]}
          />
          {draft.share === "selected" && (
            <div className="flex flex-wrap gap-x-4 gap-y-1 pt-1">
              {machines.map((m) => (
                <label key={m.id} className="flex items-center gap-1.5 text-meta text-ink">
                  <input type="checkbox" className="accent-[var(--accent)]" checked={(draft.scope_machines ?? []).includes(m.id)} disabled={disabled} onChange={(e) => toggleMachine(m.id, e.target.checked)} />
                  {m.name}
                </label>
              ))}
            </div>
          )}
        </Disclosure>
        {problem && <p role="alert" className="text-label text-red">{problem}</p>}
        {conflict && <Button size="sm" tone="secondary" className="self-start" onClick={onClose}>{t("execution.conflict_reload")}</Button>}
      </div>
    </Dialog>
  );
}

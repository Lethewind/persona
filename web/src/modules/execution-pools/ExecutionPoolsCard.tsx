// Settings › Models › Execution Pools (docs/assistant/execution-pools.md):
// Manages the pools the owner saves: cross-machine hybrid pools (mixing local CLI sign-ins and shared API gateways
// with optional late-bound runtime), undoable rollback history and a live routing test.
// Hides silently on older hubs (404).
import { useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { isRevisionConflict, runtimeLabel, type ChannelModel, type ExecutionCatalog } from "../../lib/execution";
import {
  deleteExecutionPool,
  executionPools,
  resolveExecutionPool,
  rollbackExecutionPools,
  saveExecutionPool,
  type ExecutionPoolCandidate,
  type ExecutionPoolCatalogView,
  type ExecutionPoolConfig,
  type ExecutionPoolKind,
  type ExecutionPoolMemberMode,
  type ExecutionPoolResolveResult,
  type ExecutionPoolView,
} from "./api";
import {
  ALL_MACHINES_SCOPE,
  clampPullMachineScope,
  classifyPoolModelFetchError,
  defaultPullMachineForTool,
  discoverGatewayModels,
  discoverNativeModels,
  effortsForRoute,
  findFoldedOption,
  localModelsCacheKey,
  nativeMachinesForTool,
  resolveConcreteModelForEffort,
  resolveRouteModelCatalog,
  type FoldedModelOption,
  type LiveNativeModelsEntry,
  type PoolModelFetchIssue,
} from "./discovery";
import { ago } from "../../lib/format";
import { useStore } from "../../lib/store";
import { Button, Loading, toast } from "../../ui/atoms";
import { useExecutionCatalog } from "../../views/execution/hooks";
import { slugify, unusedId } from "./ids";
import { Group, SettingsHint } from "../../views/settings/SettingsParts";

const POOL_ID_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;
const RESERVED_POOL_IDS = new Set(["slots", "rollback", "resolve"]);
const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

type AccessMode = "local" | "gateway" | "api";

let routeKeySeq = 0;
function nextRouteKey(): string {
  routeKeySeq += 1;
  return `r-${routeKeySeq}`;
}

interface RouteRow {
  key: string;
  original?: ExecutionPoolCandidate;
  mode: AccessMode;
  runtime: string;
  channel: string;
  model: string;
  effort: string;
  launcher: string;
  speed: string;
  permissionMode: string;
}

interface PoolDraft {
  id: string;
  isNew: boolean;
  name: string;
  description: string;
  kind: ExecutionPoolKind;
  memberMode: ExecutionPoolMemberMode;
  machines: string[];
  routes: RouteRow[];
  aliases: string;
  maxConcurrent: number;
}

function routeFromCandidate(c: ExecutionPoolCandidate, kind: ExecutionPoolKind): RouteRow {
  const ch = c.spec?.channel || "";
  const isNative = ch.startsWith("native:");
  const mode: AccessMode = kind === "api" ? "api" : isNative ? "local" : "gateway";
  const runtime = c.spec?.runtime || (isNative ? ch.slice("native:".length) : "");
  return {
    key: nextRouteKey(),
    original: c,
    mode,
    runtime,
    channel: isNative ? ch : ch,
    model: c.spec?.model || "",
    effort: c.spec?.effort || "",
    launcher: c.launcher || "",
    speed: c.speed || "",
    permissionMode: c.permission_mode || "",
  };
}

function candidateFromRoute(r: RouteRow, kind: ExecutionPoolKind): ExecutionPoolCandidate {
  const original = r.original;
  const speed = r.speed.trim() || undefined;
  const permission_mode = r.permissionMode.trim() || undefined;
  const launcher = r.launcher.trim() || undefined;
  if (kind === "api" || r.mode === "api") {
    return {
      ...original,
      spec: {
        ...original?.spec,
        channel: r.channel.trim() || undefined,
        model: r.model.trim() || undefined,
        effort: r.effort.trim() || undefined,
      },
      launcher,
      speed,
      permission_mode,
    };
  }
  if (r.mode === "local") {
    const rt = r.runtime.trim() || "claude";
    return {
      ...original,
      spec: {
        ...original?.spec,
        runtime: rt,
        channel: `native:${rt}`,
        model: r.model.trim() || undefined,
        effort: r.effort.trim() || undefined,
      },
      launcher,
      speed,
      permission_mode,
    };
  }
  return {
    ...original,
    spec: {
      ...original?.spec,
      runtime: r.runtime.trim() || undefined,
      channel: r.channel.trim() || undefined,
      model: r.model.trim() || undefined,
      effort: r.effort.trim() || undefined,
    },
    launcher,
    speed,
    permission_mode,
  };
}

/** After a conflict: the fields the person changed since `base` (the version they started from) stay theirs; every
 *  other field takes `latest`, so a save does not put back what another device changed meanwhile. `clash` says a
 *  field both changed, differently (the routes are one field): the person's version is kept there, and they are told. */
export function rebaseDraft(mine: PoolDraft, base: PoolDraft, latest: PoolDraft): { draft: PoolDraft; clash: boolean } {
  const same = (a: unknown, b: unknown) =>
    JSON.stringify(a, (k, v) => (k === "key" ? undefined : v)) ===
    JSON.stringify(b, (k, v) => (k === "key" ? undefined : v));
  const next = { ...latest };
  let clash = false;
  for (const key of Object.keys(mine) as (keyof PoolDraft)[]) {
    if (same(mine[key], base[key])) continue;
    (next as Record<string, unknown>)[key] = mine[key];
    if (!same(latest[key], base[key]) && !same(latest[key], mine[key])) clash = true;
  }
  return { draft: next, clash };
}

function draftFromPool(p: ExecutionPoolView): PoolDraft {
  const kind: ExecutionPoolKind = p.kind || "node";
  const rawCands: ExecutionPoolCandidate[] =
    p.candidates && p.candidates.length > 0
      ? p.candidates
      : [{ spec: p.spec, launcher: p.launcher, speed: p.speed, permission_mode: p.permission_mode }];
  return {
    id: p.id,
    isNew: false,
    name: p.name || p.id,
    description: p.description || "",
    kind,
    memberMode: p.member_mode || "auto_matching",
    machines: p.machines ?? [],
    routes: rawCands.map((c) => routeFromCandidate(c, kind)),
    aliases: (p.aliases ?? []).join(", "),
    maxConcurrent: p.max_concurrent_tasks ?? 0,
  };
}

function emptyDraft(catalog: ExecutionCatalog | null): PoolDraft {
  const firstGateway = catalog?.channels.find((c) => c.kind === "managed")?.name || "";
  return {
    id: "",
    isNew: true,
    name: "",
    description: "",
    kind: "node",
    memberMode: "auto_matching",
    machines: [],
    routes: [
      {
        key: nextRouteKey(),
        mode: firstGateway ? "gateway" : "local",
        runtime: firstGateway ? "" : "claude",
        channel: firstGateway || "native:claude",
        model: "",
        effort: "",
        launcher: "",
        speed: "",
        permissionMode: "",
      },
    ],
    aliases: "",
    maxConcurrent: 0,
  };
}

function poolSubtitle(p: ExecutionPoolView): string {
  const first = p.candidates?.[0]?.spec ?? p.spec;
  const model = first?.model || (first?.runtime ? runtimeLabel(first.runtime) : p.launcher || "-");
  if ((p.kind || "node") === "api") return `API · ${model}`;
  const count = p.ready_machines.length;
  const hostText =
    p.member_mode === "explicit"
      ? t("execution-pools.pool_short_machines", { ready: count, total: p.machines?.length ?? 0 })
      : count > 0
        ? t("execution-pools.pool_short_ready", { count })
        : t("execution-pools.pool_short_auto");
  return `${model} · ${hostText}`;
}

export function ExecutionPoolsCard({ onMissing, onConnections }: { onMissing?: () => void; onConnections?: () => void } = {}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const onMissingRef = useRef(onMissing);
  useEffect(() => {
    onMissingRef.current = onMissing;
  }, [onMissing]);
  const machines = useStore((s) => s.machines);
  const { catalog } = useExecutionCatalog(undefined, true);
  const [catalogState, setCatalogState] = useState<{
    owner: string;
    view: ExecutionPoolCatalogView | null;
    error: string;
    missing: boolean;
  }>({ owner, view: null, error: "", missing: false });
  const view = catalogState.owner === owner ? catalogState.view : null;
  const error = catalogState.owner === owner ? catalogState.error : "";
  const missing = catalogState.owner === owner ? catalogState.missing : false;
  const [selectedID, setSelectedID] = useState<string | null>(null);
  const [draft, setDraft] = useState<PoolDraft | null>(null);
  const [dirty, setDirty] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [resolveResult, setResolveResult] = useState<ExecutionPoolResolveResult | null>(null);
  const [resolving, setResolving] = useState(false);
  const [busy, setBusy] = useState(false);
  const [round, setRound] = useState(0);
  const [liveLocalModels, setLiveLocalModels] = useState<Record<string, LiveNativeModelsEntry>>({});
  const [liveGatewayModels, setLiveGatewayModels] = useState<Record<string, ChannelModel[]>>({});
  const [fetchingRoute, setFetchingRoute] = useState<Record<string, boolean>>({});
  const [fetchIssues, setFetchIssues] = useState<Record<string, PoolModelFetchIssue>>({});
  const [routeMachineScope, setRouteMachineScope] = useState<Record<string, string>>({});
  const [expandedCLIGateways, setExpandedCLIGateways] = useState<Record<string, boolean>>({});
  const mountedRef = useRef(true);
  const ownerEpochRef = useRef(0);
  const loadSeqRef = useRef(0);
  const busyEpochRef = useRef<number | null>(null);
  const resolvingRef = useRef(false);
  const draftEpochRef = useRef(0);
  const resolveSeqRef = useRef(0);
  const isOwnerCurrent = (epoch: number, expectedOwner: string) =>
    mountedRef.current && ownerEpochRef.current === epoch && credentialOwner() === expectedOwner;
  const routeFetchSeqRef = useRef<Record<string, number>>({});
  const fetchingRouteRef = useRef<Record<string, boolean>>({});
  const routeFetchControllersRef = useRef<Record<string, AbortController>>({});
  const abortRouteFetch = (routeKey: string) => {
    const ctrl = routeFetchControllersRef.current[routeKey];
    if (!ctrl) return;
    delete routeFetchControllersRef.current[routeKey];
    ctrl.abort();
  };
  const abortAllRouteFetches = () => {
    const controllers = routeFetchControllersRef.current;
    routeFetchControllersRef.current = {};
    for (const ctrl of Object.values(controllers)) ctrl.abort();
  };
  const draftRef = useRef<PoolDraft | null>(draft);
  const routeMachineScopeRef = useRef<Record<string, string>>(routeMachineScope);
  draftRef.current = draft;
  routeMachineScopeRef.current = routeMachineScope;
  const prevRouteSigsRef = useRef<Record<string, string>>({});
  const routeSig = (d: PoolDraft, row: RouteRow, scope: string | undefined) => {
    const membership =
      d.kind === "node"
        ? d.memberMode === "explicit"
          ? `explicit:${[...d.machines].sort().join(",")}`
          : d.memberMode
        : "";
    return `${d.kind}\0${membership}\0${row.mode}\0${row.runtime}\0${row.channel}\0${scope ?? ""}`;
  };
  const currentRouteSig = (routeKey: string): string | null => {
    const cur = draftRef.current;
    if (!cur) return null;
    const match = cur.routes.find((r) => r.key === routeKey);
    return match ? routeSig(cur, match, routeMachineScopeRef.current[routeKey]) : null;
  };
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      ownerEpochRef.current += 1;
      loadSeqRef.current += 1;
      draftEpochRef.current += 1;
      resolveSeqRef.current += 1;
      busyEpochRef.current = null;
      resolvingRef.current = false;
      const controllers = routeFetchControllersRef.current;
      routeFetchControllersRef.current = {};
      for (const ctrl of Object.values(controllers)) ctrl.abort();
    };
  }, []);

  useLayoutEffect(() => {
    ownerEpochRef.current += 1;
    loadSeqRef.current += 1;
    draftEpochRef.current += 1;
    resolveSeqRef.current += 1;
    busyEpochRef.current = null;
    resolvingRef.current = false;
    rebaseOnLoad.current = false;
    editBase.current = null;
    shown.current = null;
    const controllers = routeFetchControllersRef.current;
    routeFetchControllersRef.current = {};
    for (const ctrl of Object.values(controllers)) ctrl.abort();
    routeFetchSeqRef.current = {};
    fetchingRouteRef.current = {};
    setCatalogState({ owner, view: null, error: "", missing: false });
    setSelectedID(null);
    setDraft(null);
    setDirty(false);
    setShowAdvanced(false);
    setResolveResult(null);
    setResolving(false);
    setBusy(false);
    setLiveLocalModels({});
    setLiveGatewayModels({});
    setFetchingRoute({});
    setFetchIssues({});
    setRouteMachineScope({});
    setExpandedCLIGateways({});
  }, [owner]);
  const invalidateResolve = () => {
    resolveSeqRef.current += 1;
    resolvingRef.current = false;
    setResolving(false);
    setResolveResult(null);
  };
  useEffect(() => {
    const nextSigs: Record<string, string> = {};
    if (draft) {
      for (const r of draft.routes) {
        nextSigs[r.key] = routeSig(draft, r, routeMachineScope[r.key]);
      }
    }
    const prevSigs = prevRouteSigsRef.current;
    const staleKeys: string[] = [];
    for (const key of Object.keys(prevSigs)) {
      if (nextSigs[key] !== prevSigs[key]) staleKeys.push(key);
    }
    prevRouteSigsRef.current = nextSigs;
    if (staleKeys.length === 0) return;
    for (const key of staleKeys) {
      routeFetchSeqRef.current[key] = (routeFetchSeqRef.current[key] ?? 0) + 1;
      delete fetchingRouteRef.current[key];
      const ctrl = routeFetchControllersRef.current[key];
      if (ctrl) {
        delete routeFetchControllersRef.current[key];
        ctrl.abort();
      }
    }
    setFetchingRoute((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const key of staleKeys) {
        if (key in next) {
          delete next[key];
          changed = true;
        }
      }
      return changed ? next : prev;
    });
    setFetchIssues((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const key of staleKeys) {
        if (key in next) {
          delete next[key];
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [draft, routeMachineScope]);
  const resetTransientRouteState = () => {
    draftEpochRef.current += 1;
    rebaseOnLoad.current = false;
    resolveSeqRef.current += 1;
    resolvingRef.current = false;
    setResolving(false);
    abortAllRouteFetches();
    routeFetchSeqRef.current = {};
    fetchingRouteRef.current = {};
    setFetchingRoute({});
    setFetchIssues({});
    setRouteMachineScope({});
    setExpandedCLIGateways({});
  };
  // The catalog revision the draft being edited started from: a save is checked against it, not against whatever
  // revision a later reload brought, so another device's change is never overwritten
  // silently. A conflict keeps the draft and moves it onto the revision the reload brings.
  const editBase = useRef<number | null>(null);
  const rebaseOnLoad = useRef(false);
  // The server's version of the pool the draft started from: what a rebase after a conflict compares against.
  const shown = useRef<PoolDraft | null>(null);
  const showPool = (p: ExecutionPoolView) => {
    const d = draftFromPool(p);
    shown.current = d;
    setDraft(d);
    resetTransientRouteState();
  };

  const reload = () => setRound((n) => n + 1);

  useEffect(() => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    const seq = ++loadSeqRef.current;
    executionPools(round > 0 ? { dedupe: false } : undefined)
      .then((v) => {
        if (!mountedRef.current || ownerEpochRef.current !== ownerEpoch || loadSeqRef.current !== seq || credentialOwner() !== requestOwner) return;
        const normalized: ExecutionPoolCatalogView = {
          revision: v.revision ?? 0,
          pools: v.pools ?? [],
          rollbacks: v.rollbacks ?? [],
        };
        setCatalogState({ owner: requestOwner, view: normalized, error: "", missing: false });
      })
      .catch((e) => {
        if (!mountedRef.current || ownerEpochRef.current !== ownerEpoch || loadSeqRef.current !== seq || credentialOwner() !== requestOwner) return;
        if (e instanceof ApiError && e.status === 404) {
          setCatalogState({ owner: requestOwner, view: null, error: "", missing: true });
          onMissingRef.current?.();
        } else {
          setCatalogState({ owner: requestOwner, view: null, error: errorText(e), missing: false });
        }
      });
    return () => {
      if (loadSeqRef.current === seq) loadSeqRef.current += 1;
    };
  }, [round, owner]);

  useEffect(() => {
    if (!dirty) editBase.current = null;
    else if (editBase.current === null && view) editBase.current = view.revision;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dirty]);

  useEffect(() => {
    if (view && rebaseOnLoad.current) {
      rebaseOnLoad.current = false;
      editBase.current = view.revision;
      const latest = draft && !draft.isNew ? view.pools.find((p) => p.id === draft.id) : undefined;
      if (draft && latest && shown.current) {
        const next = draftFromPool(latest);
        const rebased = rebaseDraft(draft, shown.current, next);
        setDraft(rebased.draft);
        shown.current = next;
        toast(t(rebased.clash ? "execution-pools.pool_conflict_clash" : "execution-pools.pool_conflict_kept"));
      } else if (draft && !draft.isNew) {
        // deleted elsewhere: what was typed stays, and saving it is creating the pool again, as the card says
        setDraft({ ...draft, isNew: true });
        shown.current = null;
        toast(t("execution-pools.pool_deleted_elsewhere"));
      } else {
        toast(t("execution-pools.pool_conflict_kept"));
      }
    }
    if (!view || dirty) return;
    if (selectedID && view.pools.some((p) => p.id === selectedID)) {
      const found = view.pools.find((p) => p.id === selectedID);
      if (found) showPool(found);
      return;
    }
    if (view.pools.length > 0) {
      setSelectedID(view.pools[0].id);
      showPool(view.pools[0]);
    } else if (!draft?.isNew) {
      abortAllRouteFetches();
      setSelectedID(null);
      setDraft(null);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view]);

  const gatewayChannels = useMemo(
    () => (catalog?.channels ?? []).filter((c) => c.kind === "managed"),
    [catalog],
  );
  const runtimes = useMemo(
    () => (catalog?.runtimes?.length ? catalog.runtimes.map((r) => r.runtime) : ["claude", "codex", "agy"]),
    [catalog],
  );

  if (missing) return null;
  if (error) {
    return (
      <Group title={t("execution-pools.pools_title")} footer={t("execution-pools.pools_footer")} anchor="execution-pools">
        <SettingsHint>{error}</SettingsHint>
      </Group>
    );
  }
  if (!view) {
    return (
      <Group title={t("execution-pools.pools_title")} footer={t("execution-pools.pools_footer")} anchor="execution-pools">
        <div className="px-4 py-4">
          <Loading />
        </div>
      </Group>
    );
  }

  const allPools = view.pools;

  const formatFetchIssue = (issue: PoolModelFetchIssue): string => {
    switch (issue.kind) {
      case "quota_exhausted":
        return t("execution-pools.pool_fetch_err_quota", { detail: issue.detail });
      case "node_offline":
        return t("execution-pools.pool_fetch_err_offline", { detail: issue.detail });
      case "native_auth_or_empty":
        return t("execution-pools.pool_fetch_err_auth", { detail: issue.detail });
      case "gateway_error":
        return t("execution-pools.pool_fetch_err_gateway", { detail: issue.detail });
    }
  };

  const handleFetchRouteModels = async (routeKey: string, row: RouteRow) => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    if (fetchingRouteRef.current[routeKey] || !draft || !isOwnerCurrent(ownerEpoch, requestOwner)) return;
    abortRouteFetch(routeKey);
    const controller = new AbortController();
    routeFetchControllersRef.current[routeKey] = controller;
    const epoch = draftEpochRef.current;
    const expectedSig = routeSig(draft, row, routeMachineScope[routeKey]);
    const seq = (routeFetchSeqRef.current[routeKey] ?? 0) + 1;
    routeFetchSeqRef.current[routeKey] = seq;
    fetchingRouteRef.current[routeKey] = true;
    const isCurrent = () =>
      isOwnerCurrent(ownerEpoch, requestOwner) &&
      draftEpochRef.current === epoch &&
      routeFetchSeqRef.current[routeKey] === seq &&
      currentRouteSig(routeKey) === expectedSig;
    setFetchingRoute((prev) => ({ ...prev, [routeKey]: true }));
    setFetchIssues((prev) => {
      const next = { ...prev };
      delete next[routeKey];
      return next;
    });
    try {
      if (draft?.kind === "node" && row.mode === "local") {
        const rt = row.runtime.trim() || "claude";
        const explicitMachines = draft.memberMode === "explicit" ? draft.machines : undefined;
        const eligible = nativeMachinesForTool(catalog, machines, rt, explicitMachines);
        const defaultMachine = defaultPullMachineForTool(catalog, machines, rt, explicitMachines);
        const scope = clampPullMachineScope(routeMachineScope[routeKey], eligible, defaultMachine);
        const targets =
          scope !== ALL_MACHINES_SCOPE
            ? eligible.filter((m) => m.id === scope)
            : eligible;
        const res = await discoverNativeModels(rt, {
          machines: targets,
          refresh: true,
          signal: controller.signal,
        });
        if (!isCurrent()) return;
        setLiveLocalModels((prev) => ({
          ...prev,
          [localModelsCacheKey(rt, scope)]: {
            models: res.models,
            gatewayModels: res.gatewayModels,
            machines: res.machines,
            machineGroups: res.machineGroups,
          },
        }));
        if (res.code === "models_empty" && res.models.length === 0 && res.gatewayModels.length === 0) {
          setFetchIssues((prev) => ({
            ...prev,
            [routeKey]: { kind: "native_auth_or_empty", detail: res.reason || res.code || "" },
          }));
        }
      } else if (row.channel.trim()) {
        const ch = row.channel.trim();
        const models = await discoverGatewayModels(ch, { signal: controller.signal });
        if (!isCurrent()) return;
        setLiveGatewayModels((prev) => ({ ...prev, [ch]: models }));
      }
    } catch (e) {
      if (controller.signal.aborted || isAbort(e)) return;
      if (isCurrent()) {
        setFetchIssues((prev) => ({ ...prev, [routeKey]: classifyPoolModelFetchError(e) }));
      }
    } finally {
      if (routeFetchControllersRef.current[routeKey] === controller) {
        delete routeFetchControllersRef.current[routeKey];
      }
      if (isCurrent()) {
        delete fetchingRouteRef.current[routeKey];
        setFetchingRoute((prev) => ({ ...prev, [routeKey]: false }));
      }
    }
  };

  const renderModelChip = (
    idx: number,
    row: RouteRow,
    opt: FoldedModelOption,
    selectedOptId: string | undefined,
  ) => {
    const active = selectedOptId === opt.id || row.model === opt.id || opt.concreteIds.includes(row.model);
    return (
      <button
        key={opt.id}
        type="button"
        onClick={() => {
          if (!draft) return;
          const nextModel = resolveConcreteModelForEffort(opt, row.effort);
          const next = [...draft.routes];
          next[idx] = { ...row, model: nextModel };
          setDraft({ ...draft, routes: next });
          setDirty(true);
        }}
        className={`rounded-control px-2 py-0.5 font-mono text-submeta transition-colors ${
          active ? "bg-accent text-white" : "bg-surface text-ink-2 shadow-hairline hover:bg-hover"
        }`}
        title={opt.label}
      >
        {opt.label !== opt.id ? `${opt.label} (${opt.id})` : opt.id}
      </button>
    );
  };

  const handleSave = async () => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    if (busyEpochRef.current === ownerEpoch || !draft || !view || !isOwnerCurrent(ownerEpoch, requestOwner)) return;
    const id = (draft.isNew
      ? draft.id.trim() || unusedId(draft.name, "pool", new Set(view.pools.map((p) => p.id)), RESERVED_POOL_IDS)
      : draft.id).toLowerCase();
    if (!POOL_ID_RE.test(id) || (draft.isNew && RESERVED_POOL_IDS.has(id))) {
      toast(t("execution.err_name"));
      return;
    }
    if (draft.isNew && view.pools.some((p) => p.id === id)) {
      toast(t("execution-pools.pool_id_taken", { id }));
      return;
    }
    const candidates = draft.routes.map((r) => candidateFromRoute(r, draft.kind));
    const aliases = draft.aliases
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    const cfg: ExecutionPoolConfig = {
      id,
      name: draft.name.trim() || id,
      description: draft.description.trim() || undefined,
      kind: draft.kind,
      member_mode: draft.kind === "node" ? draft.memberMode : undefined,
      machines: draft.kind === "node" && draft.memberMode === "explicit" ? draft.machines : undefined,
      candidates,
      aliases: aliases.length ? aliases : undefined,
      max_concurrent_tasks: draft.maxConcurrent > 0 ? draft.maxConcurrent : undefined,
    };
    const epoch = draftEpochRef.current;
    busyEpochRef.current = ownerEpoch;
    setBusy(true);
    try {
      await saveExecutionPool(cfg, editBase.current ?? view.revision);
      if (!isOwnerCurrent(ownerEpoch, requestOwner)) return;
      if (draftEpochRef.current === epoch) {
        setDirty(false);
        setSelectedID(id);
        invalidateResolve();
      }
      toast(t("execution-pools.pool_saved", { pool: cfg.name || id }));
      reload();
    } catch (e) {
      if (!isOwnerCurrent(ownerEpoch, requestOwner)) return;
      if (isRevisionConflict(e)) {
        // what was typed stays; the reload says what changed, and the next save is checked against its revision
        if (draftEpochRef.current === epoch) {
          rebaseOnLoad.current = true;
        } else {
          toast(t("execution-pools.pool_conflict"));
        }
        reload();
      } else {
        toast(errorText(e));
      }
    } finally {
      if (busyEpochRef.current === ownerEpoch) {
        busyEpochRef.current = null;
        if (isOwnerCurrent(ownerEpoch, requestOwner)) setBusy(false);
      }
    }
  };

  const handleDelete = async () => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    if (busyEpochRef.current === ownerEpoch || !draft || !view || draft.isNew || !isOwnerCurrent(ownerEpoch, requestOwner)) return;
    const epoch = draftEpochRef.current;
    busyEpochRef.current = ownerEpoch;
    setBusy(true);
    try {
      await deleteExecutionPool(draft.id, view.revision);
      if (!isOwnerCurrent(ownerEpoch, requestOwner)) return;
      if (draftEpochRef.current === epoch) {
        setDirty(false);
        setSelectedID(null);
        invalidateResolve();
      }
      toast(t("execution-pools.pool_deleted", { pool: draft.name || draft.id }));
      reload();
    } catch (e) {
      if (isOwnerCurrent(ownerEpoch, requestOwner)) toast(errorText(e));
    } finally {
      if (busyEpochRef.current === ownerEpoch) {
        busyEpochRef.current = null;
        if (isOwnerCurrent(ownerEpoch, requestOwner)) setBusy(false);
      }
    }
  };

  const handleTestResolve = async () => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    if (resolvingRef.current || !draft || draft.isNew || !isOwnerCurrent(ownerEpoch, requestOwner)) return;
    const seq = ++resolveSeqRef.current;
    resolvingRef.current = true;
    setResolving(true);
    try {
      const res = await resolveExecutionPool({ pool: draft.id });
      if (!isOwnerCurrent(ownerEpoch, requestOwner) || seq !== resolveSeqRef.current) return;
      setResolveResult(res);
    } catch (e) {
      if (isOwnerCurrent(ownerEpoch, requestOwner) && seq === resolveSeqRef.current) toast(errorText(e));
    } finally {
      if (isOwnerCurrent(ownerEpoch, requestOwner) && seq === resolveSeqRef.current) {
        resolvingRef.current = false;
        setResolving(false);
      }
    }
  };

  const handleRollback = async (rev?: number) => {
    const requestOwner = owner;
    const ownerEpoch = ownerEpochRef.current;
    if (busyEpochRef.current === ownerEpoch || !isOwnerCurrent(ownerEpoch, requestOwner)) return;
    const epoch = draftEpochRef.current;
    busyEpochRef.current = ownerEpoch;
    setBusy(true);
    try {
      await rollbackExecutionPools(rev);
      if (!isOwnerCurrent(ownerEpoch, requestOwner)) return;
      if (draftEpochRef.current === epoch) {
        rebaseOnLoad.current = false;
        setDirty(false);
        invalidateResolve();
      }
      toast(t("execution-pools.pool_rolled_back"));
      reload();
    } catch (e) {
      if (isOwnerCurrent(ownerEpoch, requestOwner)) toast(errorText(e));
    } finally {
      if (busyEpochRef.current === ownerEpoch) {
        busyEpochRef.current = null;
        if (isOwnerCurrent(ownerEpoch, requestOwner)) setBusy(false);
      }
    }
  };

  return (
    <>
      <Group title={t("execution-pools.pools_title")} footer={t("execution-pools.pools_footer")} anchor="execution-pools">
        <div className="flex flex-col divide-y divide-line">
          {/* Two-Column Pool List & Inline Editor */}
          <div className="flex flex-col md:flex-row">
            <div className="flex flex-col border-b border-line md:shrink-0 md:border-r md:border-b-0" style={{ minWidth: 220 }}>
              <div className="flex items-center justify-between px-3 py-2.5">
                <span className="text-submeta font-medium text-ink-3">
                  {t("execution-pools.pools_title")} ({allPools.length})
                </span>
                <Button
                  size="sm"
                  tone="quiet"
                  onClick={() => {
                    setSelectedID(null);
                    setDraft(emptyDraft(catalog));
                    resetTransientRouteState();
                    setDirty(true);
                    setResolveResult(null);
                  }}
                >
                  + {t("execution-pools.pool_add")}
                </Button>
              </div>
              <div className="flex flex-col gap-1 overflow-y-auto px-2 pb-2" style={{ maxHeight: 340 }}>
                {allPools.map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    onClick={() => {
                      setSelectedID(p.id);
                      showPool(p);
                      setDirty(false);
                      setResolveResult(null);
                    }}
                    className={`flex flex-col rounded-control px-2.5 py-2 text-left transition-colors ${
                      selectedID === p.id && !draft?.isNew
                        ? "bg-surface shadow-hairline"
                        : "hover:bg-hover"
                    }`}
                  >
                    <span className="truncate text-meta font-medium text-ink">{p.name || p.id}</span>
                    <span className="truncate text-submeta text-ink-3">{poolSubtitle(p)}</span>
                  </button>
                ))}
                {allPools.length === 0 && (
                  <div className="px-2 py-6 text-center text-submeta text-ink-3">{t("execution-pools.pools_empty")}</div>
                )}
              </div>
            </div>

            <div className="flex min-w-0 flex-1 flex-col gap-3 p-4">
              {draft ? (
                <>
                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                    <label className="flex flex-col gap-1">
                      <span className="text-submeta text-ink-3">{t("execution-pools.pool_name")}</span>
                      <input
                        className={inputCls}
                        value={draft.name}
                        onChange={(e) => {
                          setDraft({ ...draft, name: e.target.value });
                          setDirty(true);
                        }}
                        placeholder="Coding Pool"
                      />
                    </label>
                    <label className="flex flex-col gap-1">
                      <span className="text-submeta text-ink-3">{t("execution-pools.pool_id")}</span>
                      <input
                        className={`${inputCls} font-mono`}
                        disabled={!draft.isNew}
                        value={draft.id}
                        onChange={(e) => {
                          setDraft({ ...draft, id: e.target.value });
                          setDirty(true);
                        }}
                        placeholder={slugify(draft.name, "pool")}
                      />
                    </label>
                  </div>

                  {/* Pool Kind */}
                  <div className="flex items-center gap-2">
                    {(["node", "api"] as const).map((k) => (
                      <Button
                        key={k}
                        size="sm"
                        tone={draft.kind === k ? "primary" : "quiet"}
                        onClick={() => {
                          setDraft({
                            ...draft,
                            kind: k,
                            routes: draft.routes.map((r) => ({
                              ...r,
                              mode: k === "api" ? "api" : r.mode === "api" ? "gateway" : r.mode,
                            })),
                          });
                          setDirty(true);
                        }}
                      >
                        {k === "node" ? t("execution-pools.pool_kind_node") : t("execution-pools.pool_kind_api")}
                      </Button>
                    ))}
                  </div>

                  {/* Ordered Candidates (supports hybrid local login + gateway + runtime-optional) */}
                  <div className="flex flex-col gap-2">
                    {draft.routes.map((row, idx) => {
                      const routeKey = row.key;
                      const explicitMachines = draft.memberMode === "explicit" ? draft.machines : undefined;
                      const nativeMachines =
                        draft.kind === "node" && row.mode === "local"
                          ? nativeMachinesForTool(catalog, machines, row.runtime || "claude", explicitMachines)
                          : [];
                      const defaultMachine =
                        nativeMachines.length > 0
                          ? defaultPullMachineForTool(catalog, machines, row.runtime || "claude", explicitMachines)
                          : "";
                      const activeScope = clampPullMachineScope(
                        routeMachineScope[routeKey],
                        nativeMachines,
                        defaultMachine,
                      );
                      const routeCatalog = resolveRouteModelCatalog(
                        { mode: draft.kind === "api" ? "api" : row.mode, runtime: row.runtime, channel: row.channel },
                        catalog,
                        liveLocalModels,
                        liveGatewayModels,
                        row.mode === "local" ? activeScope : undefined,
                      );
                      const selectedOpt = findFoldedOption(row.model, [
                        ...routeCatalog.options,
                        ...routeCatalog.gatewayOptions,
                      ]);
                      const effortOptions = effortsForRoute(row.model, routeCatalog.options, row.runtime);
                      const isFetching = Boolean(fetchingRoute[routeKey]);
                      const issue = fetchIssues[routeKey];
                      const canFetch =
                        (draft.kind === "node" && row.mode === "local") || Boolean(row.channel.trim());

                      return (
                        <div key={routeKey} className="flex flex-col gap-2 rounded-control bg-inset p-2.5 shadow-hairline">
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5">
                              <span className="font-mono text-submeta text-ink-3">#{idx + 1}</span>
                              {draft.kind === "node" && (
                                <>
                                  <Button
                                    size="sm"
                                    tone={row.mode === "local" ? "primary" : "quiet"}
                                    onClick={() => {
                                      if (row.mode === "local") return; // the mode it has: nothing of the route changes
                                      const next = [...draft.routes];
                                      const rt = row.runtime || "claude";
                                      next[idx] = { ...row, mode: "local", runtime: rt, channel: `native:${rt}`, launcher: "" };
                                      setDraft({ ...draft, routes: next });
                                      setDirty(true);
                                    }}
                                  >
                                    {t("execution-pools.pool_mode_local")}
                                  </Button>
                                  <Button
                                    size="sm"
                                    tone={row.mode === "gateway" ? "primary" : "quiet"}
                                    onClick={() => {
                                      if (row.mode === "gateway") return; // the mode it has: its channel and launcher stay
                                      const next = [...draft.routes];
                                      next[idx] = {
                                        ...row,
                                        mode: "gateway",
                                        channel: gatewayChannels[0]?.name || "",
                                        launcher: "",
                                      };
                                      setDraft({ ...draft, routes: next });
                                      setDirty(true);
                                    }}
                                  >
                                    {t("execution-pools.pool_mode_gateway")}
                                  </Button>
                                </>
                              )}
                            </div>
                            {draft.routes.length > 1 && (
                              <Button
                                size="sm"
                                tone="quiet"
                                onClick={() => {
                                  setDraft({ ...draft, routes: draft.routes.filter((r) => r.key !== routeKey) });
                                  setFetchingRoute((prev) => {
                                    const next = { ...prev };
                                    delete next[routeKey];
                                    return next;
                                  });
                                  setFetchIssues((prev) => {
                                    const next = { ...prev };
                                    delete next[routeKey];
                                    return next;
                                  });
                                  setRouteMachineScope((prev) => {
                                    const next = { ...prev };
                                    delete next[routeKey];
                                    return next;
                                  });
                                  setExpandedCLIGateways((prev) => {
                                    const next = { ...prev };
                                    delete next[routeKey];
                                    return next;
                                  });
                                  setDirty(true);
                                }}
                              >
                                {t("execution-pools.pool_remove")}
                              </Button>
                            )}
                          </div>

                          <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                            {draft.kind === "node" && (
                              <select
                                className={inputCls}
                                value={row.runtime}
                                onChange={(e) => {
                                  const rt = e.target.value;
                                  const next = [...draft.routes];
                                  next[idx] = {
                                    ...row,
                                    runtime: rt,
                                    channel: row.mode === "local" ? `native:${rt || "claude"}` : row.channel,
                                    launcher: "", // the alias of the old runtime: the hub names the new pair's on save
                                  };
                                  setDraft({ ...draft, routes: next });
                                  setDirty(true);
                                }}
                              >
                                {row.mode === "gateway" && (
                                  <option value="">{t("execution-pools.pool_runtime_auto")}</option>
                                )}
                                {runtimes.map((rt) => (
                                  <option key={rt} value={rt}>
                                    {runtimeLabel(rt)}
                                  </option>
                                ))}
                              </select>
                            )}
                            {(draft.kind === "api" || row.mode === "gateway") && (
                              <select
                                className={inputCls}
                                value={row.channel}
                                onChange={(e) => {
                                  const next = [...draft.routes];
                                  next[idx] = { ...row, channel: e.target.value, launcher: "" };
                                  setDraft({ ...draft, routes: next });
                                  setDirty(true);
                                }}
                              >
                                <option value="">{t("execution.automatic")}</option>
                                {gatewayChannels.map((ch) => (
                                  <option key={ch.name} value={ch.name}>
                                    {ch.display_name || ch.name}
                                  </option>
                                ))}
                              </select>
                            )}
                            <input
                              className={`${inputCls} font-mono`}
                              value={row.model}
                              onChange={(e) => {
                                const next = [...draft.routes];
                                next[idx] = { ...row, model: e.target.value };
                                setDraft({ ...draft, routes: next });
                                setDirty(true);
                              }}
                              placeholder={t("execution.model_default")}
                            />
                          </div>

                          {/* Effort & model discovery bar */}
                          <div className="flex flex-wrap items-center gap-2">
                            <select
                              aria-label="Thinking effort"
                              className={`${inputCls} !h-8 !w-auto min-w-[130px]`}
                              value={row.effort}
                              onChange={(e) => {
                                const nextEffort = e.target.value;
                                const nextModel = selectedOpt?.variants
                                  ? resolveConcreteModelForEffort(selectedOpt, nextEffort)
                                  : row.model;
                                const next = [...draft.routes];
                                next[idx] = { ...row, effort: nextEffort, model: nextModel };
                                setDraft({ ...draft, routes: next });
                                setDirty(true);
                              }}
                            >
                              {effortOptions.map((eff) => (
                                <option key={eff || "auto"} value={eff}>
                                  {eff ? eff : t("execution-pools.pool_effort_auto")}
                                </option>
                              ))}
                            </select>

                            {draft.kind === "node" && row.mode === "local" && nativeMachines.length > 0 && (
                              <select
                                aria-label="Pull machine"
                                className={`${inputCls} !h-8 !w-auto max-w-[200px]`}
                                value={activeScope}
                                onChange={(e) =>
                                  setRouteMachineScope((prev) => ({ ...prev, [routeKey]: e.target.value }))
                                }
                              >
                                {nativeMachines.map((m) => (
                                  <option key={m.id} value={m.id}>
                                    {m.name}
                                  </option>
                                ))}
                                {nativeMachines.length > 1 && (
                                  <option value={ALL_MACHINES_SCOPE}>
                                    {t("execution-pools.pool_pull_all_machines")}
                                  </option>
                                )}
                              </select>
                            )}

                            {canFetch && (
                              <Button
                                size="sm"
                                tone="quiet"
                                disabled={isFetching}
                                onClick={() => void handleFetchRouteModels(routeKey, row)}
                              >
                                {isFetching
                                  ? t("execution-pools.pool_fetching_models")
                                  : t("execution-pools.pool_fetch_models")}
                              </Button>
                            )}
                          </div>

                          {issue && (
                            <div className="rounded-control bg-red-tint px-2.5 py-1.5 text-submeta text-red">
                              {formatFetchIssue(issue)}
                            </div>
                          )}

                          {routeCatalog.machineGroups.length > 1 ? (
                            <div className="flex flex-col gap-1.5">
                              {routeCatalog.machineGroups.map((g) => (
                                <div key={g.machineId} className="flex flex-col gap-1">
                                  <span className="text-submeta font-medium text-ink-3">{g.machineName}</span>
                                  <div className="flex flex-wrap gap-1">
                                    {g.nativeOptions.map((opt) =>
                                      renderModelChip(idx, row, opt, selectedOpt?.id),
                                    )}
                                  </div>
                                </div>
                              ))}
                            </div>
                          ) : (
                            routeCatalog.options.length > 0 && (
                              <div className="flex flex-wrap gap-1">
                                {routeCatalog.options.map((opt) =>
                                  renderModelChip(idx, row, opt, selectedOpt?.id),
                                )}
                              </div>
                            )
                          )}

                          {routeCatalog.gatewayOptions.length > 0 && (
                            <div className="flex flex-col gap-1">
                              <button
                                type="button"
                                className="self-start text-submeta text-ink-3 hover:text-ink"
                                onClick={() =>
                                  setExpandedCLIGateways((prev) => ({ ...prev, [routeKey]: !prev[routeKey] }))
                                }
                              >
                                {expandedCLIGateways[routeKey] ? "▾ " : "▸ "}
                                {t("execution-pools.pool_cli_gateway_aliases", {
                                  count: routeCatalog.gatewayOptions.length,
                                })}
                              </button>
                              {expandedCLIGateways[routeKey] && (
                                <div className="flex flex-wrap gap-1">
                                  {routeCatalog.gatewayOptions.map((opt) =>
                                    renderModelChip(idx, row, opt, selectedOpt?.id),
                                  )}
                                </div>
                              )}
                            </div>
                          )}
                        </div>
                      );
                    })}

                    {draft.kind === "node" && (
                      <div>
                        <Button
                          size="sm"
                          tone="quiet"
                          onClick={() => {
                            setDraft({
                              ...draft,
                              routes: [
                                ...draft.routes,
                                {
                                  key: nextRouteKey(),
                                  mode: gatewayChannels.length ? "gateway" : "local",
                                  runtime: gatewayChannels.length ? "" : "codex",
                                  channel: gatewayChannels[0]?.name || "native:codex",
                                  model: "",
                                  effort: "",
                                  launcher: "",
                                  speed: "",
                                  permissionMode: "",
                                },
                              ],
                            });
                            setDirty(true);
                          }}
                        >
                          + {t("execution-pools.pool_fallback_add")}
                        </Button>
                      </div>
                    )}
                  </div>

                  {/* Machine scope & concurrency */}
                  {draft.kind === "node" && (
                    <div className="flex flex-wrap items-center gap-3">
                      <select
                        className={`${inputCls} max-w-[220px]`}
                        value={draft.memberMode}
                        onChange={(e) => {
                          setDraft({ ...draft, memberMode: e.target.value as ExecutionPoolMemberMode });
                          setDirty(true);
                        }}
                      >
                        <option value="auto_matching">{t("execution-pools.pool_machines_auto")}</option>
                        <option value="explicit">{t("execution-pools.pool_machines_explicit")}</option>
                      </select>
                      <label className="flex items-center gap-2 text-submeta text-ink-3">
                        <span>{t("execution-pools.pool_concurrency")}</span>
                        <input
                          type="number"
                          min={0}
                          max={64}
                          className={`${inputCls} w-20`}
                          value={draft.maxConcurrent}
                          onChange={(e) => {
                            setDraft({ ...draft, maxConcurrent: Math.max(0, Number(e.target.value) || 0) });
                            setDirty(true);
                          }}
                        />
                      </label>
                    </div>
                  )}

                  {draft.kind === "node" && draft.memberMode === "explicit" && machines.length > 0 && (
                    <div className="flex flex-wrap gap-2">
                      {machines.map((m) => {
                        const checked = draft.machines.includes(m.id);
                        return (
                          <label key={m.id} className="inline-flex cursor-pointer items-center gap-1.5 rounded-control bg-inset px-2.5 py-1 text-submeta">
                            <input
                              type="checkbox"
                              checked={checked}
                              onChange={(e) => {
                                const next = e.target.checked
                                  ? [...draft.machines, m.id]
                                  : draft.machines.filter((x) => x !== m.id);
                                setDraft({ ...draft, machines: next });
                                setDirty(true);
                              }}
                            />
                            <span>{m.name || m.id}</span>
                          </label>
                        );
                      })}
                    </div>
                  )}

                  {/* Actions & Live Routing Test */}
                  <div className="flex flex-wrap items-center gap-2 pt-1">
                    <Button tone="primary" size="sm" disabled={busy || (!dirty && !draft.isNew)} onClick={() => void handleSave()}>
                      {t("execution-pools.pool_save")}
                    </Button>
                    {!draft.isNew && (
                      <Button size="sm" tone="quiet" disabled={resolving} onClick={() => void handleTestResolve()}>
                        {t("execution-pools.pool_test_resolve")}
                      </Button>
                    )}
                    {!draft.isNew && (
                      <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleDelete()}>
                        {t("execution-pools.pool_delete")}
                      </Button>
                    )}
                    {view.rollbacks.length > 0 && (
                      <Button size="sm" tone="quiet" onClick={() => setShowAdvanced((v) => !v)}>
                        {t("execution.undo_last")} ({view.rollbacks.length})
                      </Button>
                    )}
                  </div>

                  {resolveResult && (
                    <div className="rounded-control bg-inset px-3 py-2 text-submeta text-ink-2">
                      {resolveResult.verdict.level === "blocked"
                        ? t("execution-pools.pool_resolve_blocked", {
                            reason: resolveResult.verdict.reasons?.[0]?.text || resolveResult.reason,
                          })
                        : t("execution-pools.pool_resolve_hit", {
                            machine: resolveResult.machine || "API",
                            model: resolveResult.spec?.model || resolveResult.launcher || "-",
                          })}
                    </div>
                  )}

                  {showAdvanced && view.rollbacks.length > 0 && (
                    <div className="flex flex-col gap-1.5 rounded-control bg-inset p-2.5">
                      {view.rollbacks.slice(0, 5).map((rb) => (
                        <div key={rb.revision} className="flex items-center justify-between gap-2 text-submeta">
                          <span className="text-ink-3">
                            {t("execution.point_meta", { revision: rb.revision, when: ago(rb.at) })} · {rb.action}
                          </span>
                          <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleRollback(rb.revision)}>
                            {t("execution.rollback")}
                          </Button>
                        </div>
                      ))}
                    </div>
                  )}
                </>
              ) : (
                <div className="flex flex-col items-center gap-3 py-6 text-center text-meta text-ink-3">
                  <span>{t("execution-pools.pools_empty")}</span>
                  {allPools.length === 0 && onConnections && (
                    <Button size="sm" tone="quiet" onClick={onConnections}>
                      {t("execution-pools.pool_empty_connections")}
                    </Button>
                  )}
                </div>
              )}
            </div>
          </div>
        </div>
      </Group>
    </>
  );
}

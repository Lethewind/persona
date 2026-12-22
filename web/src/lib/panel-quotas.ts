// Quota answers for the unified model panel's rail (SessionModelPanel, AssistantModelPanel): each provider's gateway
// quota from GET /api/v1/launchers/{name}/quota, falling back to the live local subscription window (useUsageWindows)
// for plain local `codex` / `claude` / `agy` launchers so the rail matches the sidebar's subscription bars.
import { useEffect, useMemo, useRef, useState } from "react";
import { api, enc, pastHub } from "./api";
import { isExecutionProviderId } from "./execution-id";
import { isAgyAccount } from "./agy-account-group";
import type { LauncherQuotaAnswer, QuotaPoolSummary } from "./quota";
import { useStore } from "./store";
import { canonicalUsageProvider, liveAccounts, remainingPercent, tightestRemaining, useUsageWindows, type UsageAccount, type UsageWindow } from "./usage-windows";

export interface QuotaLauncher {
  name: string;
  agent?: string;
  agent_type?: string;
  base_url?: string;
  /** Where the launcher comes from ("zshrc" | "path" | "persona" | "builtin" | "orca" | "external" | …). */
  source?: string;
  /** "api" for a Persona-managed direct API provider. */
  kind?: string;
}

/**
 * Launcher sources whose quota the core endpoint cannot infer a gateway+key for: runtime/bridge launchers (Orca's
 * orca-* synthesized by the Orca bridge), the built-in default Claude, external adapters and the desktop-app
 * launchers. The rail skips these requests and uses the local subscription-window fallback (localSubscriptionQuota).
 * A known plain `claude` entry without one of those sources is still queried: its machine snapshot or shell wrapper
 * may provide cached quota, and the manager answers 200 `{unsupported:true}` when no gateway exists. Before the
 * launcher list is available, plain `claude` is the common built-in default, so the speculative poll is skipped.
 * A launcher that advertises a base_url is always queried: it has a gateway the node can read.
 */
const GATEWAYLESS_QUOTA_SOURCES = new Set(["orca", "builtin", "external", "claude_desktop", "codex_app", "agy", "agy-profile", "agy-remote", "antigravity-desktop"]);

/** True when the panel should not poll GET /launchers/{name}/quota for this provider's known gatewayless state. */
export function quotaFetchSkipped(name: string, launcher?: QuotaLauncher | null): boolean {
  if (!name || isExecutionProviderId(name)) return true;
  if (launcher?.base_url) return false;
  if (launcher?.source && GATEWAYLESS_QUOTA_SOURCES.has(launcher.source)) return true;
  const agent = (launcher?.agent_type || launcher?.agent || "").toLowerCase();
  if (agent === "agy" || agent === "antigravity") return true;
  if (name === "claude" && !launcher) return true;
  return false;
}

/** Provider name for matching a local subscription account ("codex" | "claude" | "agy" | "antigravity"), matching unconnectedUsageProviders. */
export function localLauncherProvider(id: string, launcher?: QuotaLauncher): string {
  return (launcher?.agent_type || launcher?.agent || (id.startsWith("agy@") ? "agy" : id)).toLowerCase();
}

const WEEKLY_LABEL_RE = /^(?:7d|1w)$|week|周|週/i;

type AntigravityPoolFamily = "gemini" | "claude_gpt";

/** Maps an Antigravity model ID or per-model pool label to its quota pool family. */
export function antigravityPoolFamily(value: string | undefined): AntigravityPoolFamily | undefined {
  const s = value?.trim().toLowerCase() ?? "";
  if (!s) return undefined;
  if (s.includes("gemini")) return "gemini";
  if (/(?:claude|opus|sonnet|haiku|fable|gpt|chatgpt|openai|anthropic|third[\s_-]*party)/i.test(s) || /(?:^|[\s/_-])o[134](?:$|[\s/_-]|-mini|-pro)/i.test(s)) {
    return "claude_gpt";
  }
  return undefined;
}

function canonicalLocalProvider(provider: string): string {
  const canonical = canonicalUsageProvider(provider);
  return canonical === "antigravity-desktop" ? "antigravity" : canonical;
}

function groupModelPools(windows: readonly UsageWindow[]): Map<string, { name: string; windows: UsageWindow[] }> {
  const byModel = new Map<string, { name: string; windows: UsageWindow[] }>();
  for (const w of windows) {
    const raw = w.model?.trim();
    if (!raw) continue;
    const key = raw.toLowerCase();
    const entry = byModel.get(key);
    if (entry) entry.windows.push(w);
    else byModel.set(key, { name: raw, windows: [w] });
  }
  return byModel;
}

function selectLocalWindows(windows: readonly UsageWindow[], targetModel?: string): readonly UsageWindow[] {
  const plan = windows.filter((w) => !w.model?.trim());
  if (plan.length) return plan;
  const byModel = groupModelPools(windows);
  const query = targetModel?.trim().toLowerCase();
  if (query) {
    const exact = byModel.get(query);
    if (exact) return exact.windows;
    const family = antigravityPoolFamily(query);
    if (family) {
      for (const pool of byModel.values()) {
        if (antigravityPoolFamily(pool.name) === family) return pool.windows;
      }
    }
  }
  let bestPool: UsageWindow[] | undefined;
  let bestTight: ReturnType<typeof tightestRemaining> | undefined;
  let bestWeekly = false;
  for (const { windows: pool } of byModel.values()) {
    const tight = tightestRemaining({ windows: pool });
    const hasWeekly = pool.some((w) => WEEKLY_LABEL_RE.test(w.label.trim()));
    if (
      !bestPool ||
      tight.headroom > bestTight!.headroom ||
      (tight.headroom === bestTight!.headroom &&
        (tight.remaining > bestTight!.remaining ||
          (tight.remaining === bestTight!.remaining &&
            ((!tight.paused && bestTight!.paused) ||
              (tight.paused === bestTight!.paused && hasWeekly && !bestWeekly)))))
    ) {
      bestPool = pool;
      bestTight = tight;
      bestWeekly = hasWeekly;
    }
  }
  return bestPool ?? [];
}

function localPoolSummaries(windows: readonly UsageWindow[]): QuotaPoolSummary[] | undefined {
  if (windows.some((w) => !w.model?.trim())) return undefined;
  const byModel = groupModelPools(windows);
  if (byModel.size <= 1) return undefined;
  const summaries: QuotaPoolSummary[] = [];
  for (const { name, windows: pool } of byModel.values()) {
    let weekly: UsageWindow | undefined;
    for (const w of pool) {
      if (!WEEKLY_LABEL_RE.test(w.label.trim())) continue;
      if (!weekly || w.used_percent > weekly.used_percent) weekly = w;
    }
    if (!weekly) continue;
    summaries.push({
      name,
      remaining: Math.round(remainingPercent(weekly.used_percent)),
      label: weekly.label,
      ...(weekly.resets_at ? { resets_at: weekly.resets_at } : {}),
    });
  }
  return summaries.length > 1 ? summaries : undefined;
}

/** Bind to a single live account, preferring the hub's machine and launcher mapping. */
export function localSubscriptionAccount(
  accounts: readonly UsageAccount[],
  provider: string,
  machineName?: string,
  options?: { machineId?: string; launcherName?: string },
): UsageAccount | undefined {
  const canonical = canonicalLocalProvider(provider);
  if (canonical !== "codex" && canonical !== "claude" && canonical !== "antigravity") return undefined;
  const live = accounts.filter((a) => a.local && !a.stale && canonicalUsageProvider(a.provider) === canonical);
  const machineId = options?.machineId?.trim();
  const launcherName = options?.launcherName?.trim();
  const bound = machineId && launcherName
    ? live.filter((a) => a.machine_launchers?.[machineId]?.includes(launcherName))
    : [];
  const exactAgy = canonical === "antigravity" && (launcherName?.startsWith("agy@") ||
    launcherName === "agy" && Boolean(machineId && live.some((a) => a.machine_launchers?.[machineId]?.some((name) => name.startsWith("agy@")))));
  const matched = bound.length > 0 || exactAgy
    ? bound
    : live.filter((a) => !machineName || !a.machines?.length || a.machines.includes(machineName));
  if (matched.length !== 1) return undefined;
  return matched[0];
}

/** Converts an unambiguous live local subscription account for `provider` ("codex" | "claude" | "antigravity") on
 *  `machineName` into a `LauncherQuotaAnswer` for the model panel rail. When `options` supplies `(machineId, launcherName)`
 *  and accounts advertise server-owned `machine_launchers` bindings, prefers an unambiguous launcher binding before
 *  falling back to the single-account rule. For Antigravity per-model pools, matches `options.model` when provided
 *  and falls back to the healthiest pool for unknowns. Never guesses when multiple local accounts match. */
export function localSubscriptionQuota(
  accounts: readonly UsageAccount[],
  provider: string,
  machineName?: string,
  options?: { machineId?: string; launcherName?: string; model?: string },
): LauncherQuotaAnswer | undefined {
  const acct = localSubscriptionAccount(accounts, provider, machineName, options);
  if (!acct) return undefined;
  const canonical = canonicalLocalProvider(provider);
  const selected = selectLocalWindows(acct.windows, canonical === "antigravity" ? options?.model : undefined);
  const budget = selected.map((w) => ({
    label: w.label,
    used_ratio: Math.min(Math.max(w.used_percent, 0), 100) / 100,
    resets_at: w.resets_at,
  }));
  if (!budget.length) return undefined;
  const pool_summaries = canonical === "antigravity" ? localPoolSummaries(acct.windows) : undefined;
  return {
    checked_at: acct.sampled_at,
    quota: {
      gateway: acct.provider,
      gateway_name: acct.name,
      budget,
      ...(pool_summaries ? { pool_summaries } : {}),
    },
  };
}

export interface QuotaProviderHint {
  id: string;
  defaultModel?: string;
  models?: readonly { id: string; providerDefault?: boolean; resolved?: string; runs?: string }[] | null;
}

export interface QuotaTarget {
  provider?: string;
  model?: string;
}

export type QuotaTargets = QuotaTarget | readonly (QuotaTarget | null | undefined)[] | null | undefined;

function activeModelForProvider(provider: QuotaProviderHint, active?: QuotaTargets): string | undefined {
  const list = !active ? [] : Array.isArray(active) ? active : [active];
  for (const target of list) {
    if (!target || target.provider !== provider.id || !target.model) continue;
    if (target.model !== "default") return target.model;
    const def = provider.models?.find((m) => m.id === "default" || m.providerDefault);
    return def?.resolved || def?.runs || (def && def.id !== "default" ? def.id : undefined) || provider.defaultModel || undefined;
  }
  return undefined;
}

export function usePanelQuotas(
  mid: string,
  providers: readonly QuotaProviderHint[],
  launchers?: readonly QuotaLauncher[] | null,
  active?: QuotaTargets,
): Readonly<Record<string, LauncherQuotaAnswer>> {
  const [fetched, setFetched] = useState<Readonly<Record<string, LauncherQuotaAnswer>>>({});
  const usage = useUsageWindows();
  const machineName = useStore((s) => s.machines.find((m) => m.id === mid)?.name);
  const providerIDs = JSON.stringify(providers.map((p) => p.id));
  // The effect's identity stays on the provider ids (a launcher-list refresh must not refetch every quota); the
  // latest launcher metadata is read through the ref to decide which providers have no inferable gateway.
  const launchersRef = useRef(launchers);
  launchersRef.current = launchers;

  useEffect(() => {
    if (!mid) return;
    let dead = false;
    setFetched({});
    for (const name of JSON.parse(providerIDs) as string[]) {
      const launcher = launchersRef.current?.find((x) => x.name === name);
      if (isAgyAccount(name) || quotaFetchSkipped(name, launcher)) continue;
      // No refresh=1: the hub's one-minute answer is the cheap read; unsupported gateways simply draw no bar.
      api<LauncherQuotaAnswer>(`/launchers/${enc(name)}/quota?machine=${enc(mid)}`, { timeout: pastHub(45_000) })
        .then((answer) => {
          if (!dead) setFetched((was) => ({ ...was, [name]: answer }));
        })
        .catch(() => {});
    }
    return () => {
      dead = true;
    };
    // providerIDs stands for the launchers, not every model-list refresh.
  }, [mid, providerIDs]);

  const activeKey = JSON.stringify(
    (!active ? [] : Array.isArray(active) ? active : [active]).map((t) => (t?.provider && t?.model ? [t.provider, t.model] : null)),
  );

  return useMemo(() => {
    const live = liveAccounts(usage);
    if (!live.length) return fetched;
    const targets: QuotaTarget[] = (JSON.parse(activeKey) as ([string, string] | null)[])
      .filter((entry): entry is [string, string] => entry !== null)
      .map(([provider, model]) => ({ provider, model }));
    const out: Record<string, LauncherQuotaAnswer> = { ...fetched };
    for (const p of providers) {
      const { id } = p;
      if (!id || isAgyAccount(id) || isExecutionProviderId(id) || out[id]?.quota) continue;
      const l = launchers?.find((x) => x.name === id);
      if (l?.base_url) continue;
      const model = activeModelForProvider(p, targets);
      const local = localSubscriptionQuota(live, localLauncherProvider(id, l), machineName, {
        machineId: mid,
        launcherName: id,
        ...(model ? { model } : {}),
      });
      if (local) out[id] = local;
    }
    return out;
  }, [fetched, usage, providers, launchers, machineName, mid, activeKey]);
}

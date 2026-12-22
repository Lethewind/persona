// Fleet-wide launcher health aggregation across online computers and forward-compatible K1 health summary helpers.
// Pure: no React, no network, no startup-chunk copy.
import { stripAnsi } from "./ansi";
import { NOT_LOGGED_IN } from "./launcher-health";
import { launcherHealthStale, type LauncherHealthRecord } from "./machine-alerts";
import type { ModelProvider } from "./model-config";
import type { ModelProfile, ModelProfileTierCandidate } from "./model-profiles";
import type { Launcher, LauncherHealth, Machine } from "./types";

/** Forward-compatible per-launcher entry in a hub K1 `blocked_launchers` summary. */
export interface K1BlockedLauncherEntry {
  launcher?: string;
  name?: string;
  blocked_machines?: number;
  total_machines?: number;
  failing_machines?: number;
  healthy_machines?: number;
  kind?: string;
  error?: string;
  reason?: string;
}

/** Forward-compatible optional read-only K1 summary fields on model-config or health responses. */
export interface K1LauncherHealthSummary {
  default_agent_launcher_healthy?: boolean;
  blocked_launchers?:
    | readonly (string | K1BlockedLauncherEntry)[]
    | Record<string, K1BlockedLauncherEntry | string | boolean>;
  recommended_fallback?: string;
}

/** One computer's launcher list (e.g. GET /machines/{id}/launchers). */
export interface MachineLaunchersSnapshot {
  machineId: string;
  online?: boolean;
  launchers: readonly Pick<Launcher, "name" | "display_name" | "agent" | "health">[];
}

/** Aggregated health of one launcher across online computers. */
export interface LauncherFleetSummary {
  launcher: string;
  totalMachines: number;
  blockedMachines: number;
  failingMachines: number;
  healthyMachines: number;
  dominantKind: string;
  sampleError: string;
  k1Blocked?: boolean;
  /** True when healthyMachines came solely from provider.machines without verified health probes. */
  inferredOnly?: boolean;
}

export type DefaultLauncherHealthState = "healthy" | "partial_blocked" | "all_blocked";

export interface DefaultLauncherFleetReport {
  launcher: string;
  state: DefaultLauncherHealthState;
  summary: LauncherFleetSummary | null;
  recommendedFallback: string | null;
  recommendedFallbackSummary: LauncherFleetSummary | null;
}

export interface FleetAggregationInput {
  machines?: readonly Pick<Machine, "id" | "online" | "manager">[];
  machineLaunchers?: readonly MachineLaunchersSnapshot[];
  records?: readonly LauncherHealthRecord[];
  providers?: readonly Pick<ModelProvider, "id" | "name" | "kind" | "agent" | "machines" | "hidden">[];
  k1?: K1LauncherHealthSummary | null;
  now?: number;
}

type MachineBucket = "healthy" | "blocked" | "failing" | "neutral";

interface Observation {
  bucket: MachineBucket;
  kind: string;
  error: string;
  checkedMs: number;
  inferred?: boolean;
}

const KIND_PRIORITY: Record<string, number> = {
  timeout: 0,
  auth: 1,
  model_route: 2,
  not_in_terminal: 3,
  cli_outdated: 4,
  other: 5,
};

/** Strips optional `launcher.` or `native:` prefixes from a launcher identifier. */
export function normalizeLauncherName(raw?: string): string {
  const s = (raw ?? "").trim();
  if (!s) return "";
  if (s.startsWith("launcher.")) return s.slice("launcher.".length).trim();
  if (s.startsWith("native:")) return s.slice("native:".length).trim();
  return s;
}

/** Extracts the launcher name from a model-config provider ID (`launcher.<name>`); empty for direct API/plugin IDs. */
export function providerToLauncherName(providerId?: string): string {
  const s = (providerId ?? "").trim();
  return s.startsWith("launcher.") ? s.slice("launcher.".length).trim() : "";
}

/** Converts a bare launcher name to its model-config provider ID (`launcher.<name>`). */
export function launcherToProviderId(launcher: string): string {
  const s = launcher.trim();
  if (!s) return "";
  return s.startsWith("launcher.") ? s : `launcher.${s}`;
}

function cleanError(raw?: string): string {
  return stripAnsi(raw ?? "").trim();
}

function parseCheckedMs(checkedAt?: string): number {
  if (!checkedAt) return Number.NEGATIVE_INFINITY;
  const ms = Date.parse(checkedAt);
  return Number.isFinite(ms) ? ms : Number.NEGATIVE_INFINITY;
}

function classifyHealth(
  health: Pick<LauncherHealth, "state" | "kind" | "error" | "checked_at"> & Partial<Pick<LauncherHealthRecord, "agent" | "launcher" | "resets_at" | "limit_resets">> | undefined,
  now: number,
): Observation {
  if (!health || !health.state || health.state === "ok" || launcherHealthStale(health, now)) {
    return { bucket: "healthy", kind: "", error: "", checkedMs: parseCheckedMs(health?.checked_at) };
  }
  if (health.state === NOT_LOGGED_IN) {
    return { bucket: "neutral", kind: "", error: "", checkedMs: parseCheckedMs(health.checked_at) };
  }
  if (health.state === "blocked") {
    return {
      bucket: "blocked",
      kind: (health.kind ?? "").trim() || "other",
      error: cleanError(health.error),
      checkedMs: parseCheckedMs(health.checked_at),
    };
  }
  if (health.state === "failing" || health.state === "repairing") {
    return {
      bucket: "failing",
      kind: (health.kind ?? "").trim() || "other",
      error: cleanError(health.error),
      checkedMs: parseCheckedMs(health.checked_at),
    };
  }
  return { bucket: "healthy", kind: "", error: "", checkedMs: parseCheckedMs(health.checked_at) };
}

function pickDominantKindAndError(items: readonly Observation[]): { dominantKind: string; sampleError: string } {
  if (items.length === 0) return { dominantKind: "", sampleError: "" };
  const counts = new Map<string, number>();
  for (const item of items) {
    const kind = item.kind || "other";
    counts.set(kind, (counts.get(kind) ?? 0) + 1);
  }
  const dominantKind = [...counts.entries()]
    .sort(([ka, ca], [kb, cb]) =>
      cb - ca
      || (KIND_PRIORITY[ka] ?? 99) - (KIND_PRIORITY[kb] ?? 99)
      || ka.localeCompare(kb),
    )[0]?.[0] ?? "";

  const matching = items.filter((item) => (item.kind || "other") === dominantKind && item.error);
  const pool = matching.length > 0 ? matching : items.filter((item) => item.error);
  let best = "";
  let bestTime = Number.NEGATIVE_INFINITY;
  for (const item of pool) {
    if (!best || item.checkedMs > bestTime) {
      best = item.error;
      bestTime = item.checkedMs;
    }
  }
  return { dominantKind, sampleError: best };
}

function parseK1BlockedEntries(
  raw: K1LauncherHealthSummary["blocked_launchers"],
): { launcher: string; entry: K1BlockedLauncherEntry }[] {
  if (!raw) return [];
  const out: { launcher: string; entry: K1BlockedLauncherEntry }[] = [];
  if (Array.isArray(raw)) {
    for (const item of raw) {
      if (typeof item === "string") {
        const launcher = normalizeLauncherName(item);
        if (launcher) out.push({ launcher, entry: {} });
      } else if (item && typeof item === "object") {
        const launcher = normalizeLauncherName(item.launcher ?? item.name);
        if (launcher) out.push({ launcher, entry: item });
      }
    }
    return out;
  }
  if (typeof raw === "object") {
    for (const [key, value] of Object.entries(raw)) {
      const launcher = normalizeLauncherName(key);
      if (!launcher || value === false) continue;
      if (value === true) out.push({ launcher, entry: {} });
      else if (typeof value === "string") out.push({ launcher, entry: { kind: value } });
      else if (value && typeof value === "object") out.push({ launcher, entry: value });
    }
  }
  return out;
}

function parseMachineCount(raw?: number): number | undefined {
  if (typeof raw !== "number" || !Number.isFinite(raw) || raw < 0) return undefined;
  const count = Math.floor(raw);
  return Number.isSafeInteger(count) ? count : undefined;
}

/**
 * Aggregates launcher health across online computers from per-machine launcher snapshots,
 * hub health records, model-config provider machine lists, and optional K1 read-only summaries.
 */
export function aggregateLauncherFleetHealth(input: FleetAggregationInput): Map<string, LauncherFleetSummary> {
  const now = input.now ?? Date.now();
  const hasExplicitMachines = input.machines !== undefined;
  const onlineIds = new Set(
    (input.machines ?? []).filter((m) => m.online).map((m) => m.id),
  );
  const isOnlineMachine = (machineId: string): boolean => {
    if (!machineId) return false;
    return hasExplicitMachines ? onlineIds.has(machineId) : true;
  };

  // launcher -> machineId -> Observation
  const byLauncher = new Map<string, Map<string, Observation>>();
  const recordObservation = (launcher: string, machineId: string, obs: Observation) => {
    if (!launcher || !machineId) return;
    let perMachine = byLauncher.get(launcher);
    if (!perMachine) {
      perMachine = new Map();
      byLauncher.set(launcher, perMachine);
    }
    const existing = perMachine.get(machineId);
    if (!existing || obs.checkedMs >= existing.checkedMs) {
      perMachine.set(machineId, obs);
    }
  };

  for (const snap of input.machineLaunchers ?? []) {
    if (snap.online === false) continue;
    if (hasExplicitMachines && !onlineIds.has(snap.machineId)) continue;
    for (const item of snap.launchers) {
      const launcher = normalizeLauncherName(item.name);
      if (!launcher) continue;
      recordObservation(launcher, snap.machineId, classifyHealth(item.health, now));
    }
  }

  for (const rec of input.records ?? []) {
    if (!isOnlineMachine(rec.machine)) continue;
    const launcher = normalizeLauncherName(rec.launcher || rec.channel);
    if (!launcher) continue;
    recordObservation(launcher, rec.machine, classifyHealth(rec, now));
  }

  // Online machines listed on a launcher provider with no failure record count as inferred healthy.
  for (const provider of input.providers ?? []) {
    if (provider.kind !== "launcher") continue;
    const launcher = providerToLauncherName(provider.id);
    if (!launcher || !provider.machines?.length) continue;
    for (const mid of provider.machines) {
      if (!isOnlineMachine(mid)) continue;
      const perMachine = byLauncher.get(launcher);
      if (perMachine?.has(mid)) continue;
      recordObservation(launcher, mid, {
        bucket: "healthy",
        kind: "",
        error: "",
        checkedMs: Number.NEGATIVE_INFINITY,
        inferred: true,
      });
    }
  }

  const verifiedHealthyByLauncher = new Map<string, number>();
  const summaries = new Map<string, LauncherFleetSummary>();
  for (const [launcher, perMachine] of byLauncher) {
    let blockedMachines = 0;
    let failingMachines = 0;
    let healthyMachines = 0;
    let verifiedHealthy = 0;
    const blockedObs: Observation[] = [];
    const failingObs: Observation[] = [];

    for (const obs of perMachine.values()) {
      if (obs.bucket === "blocked") {
        blockedMachines++;
        blockedObs.push(obs);
      } else if (obs.bucket === "failing") {
        failingMachines++;
        failingObs.push(obs);
      } else if (obs.bucket === "healthy") {
        healthyMachines++;
        if (!obs.inferred) verifiedHealthy++;
      }
    }

    verifiedHealthyByLauncher.set(launcher, verifiedHealthy);
    const { dominantKind, sampleError } = pickDominantKindAndError(
      blockedObs.length > 0 ? blockedObs : failingObs,
    );
    summaries.set(launcher, {
      launcher,
      totalMachines: perMachine.size,
      blockedMachines,
      failingMachines,
      healthyMachines,
      dominantKind,
      sampleError,
      ...(healthyMachines > 0 && verifiedHealthy === 0 ? { inferredOnly: true } : {}),
    });
  }

  // Merge forward-compatible K1 blocked_launchers summary: K1 overrides unverified provider.machines inference,
  // while preserving explicit verified per-machine ok observations.
  for (const { launcher, entry } of parseK1BlockedEntries(input.k1?.blocked_launchers)) {
    const existing = summaries.get(launcher);
    const verifiedHealthy = verifiedHealthyByLauncher.get(launcher) ?? 0;
    const k1Total = parseMachineCount(entry.total_machines);
    const k1Blocked = parseMachineCount(entry.blocked_machines);
    const k1Failing = parseMachineCount(entry.failing_machines) ?? 0;
    const k1Healthy = parseMachineCount(entry.healthy_machines) ?? 0;
    const k1Kind = (entry.kind ?? "").trim();
    const k1Error = cleanError(entry.error ?? entry.reason);
    const marksAllBlocked = k1Healthy === 0 && (k1Total === undefined || k1Blocked === undefined || k1Blocked >= k1Total);

    if (existing && verifiedHealthy > 0) {
      summaries.set(launcher, {
        ...existing,
        dominantKind: existing.dominantKind || k1Kind || "other",
        sampleError: existing.sampleError || k1Error,
      });
    } else if (existing) {
      const total = k1Total ?? (existing.totalMachines || onlineIds.size);
      const mergedFailing = existing.failingMachines || k1Failing;
      const failing = marksAllBlocked && k1Blocked === undefined ? Math.min(mergedFailing, total) : mergedFailing;
      const blocked = marksAllBlocked
        ? (k1Blocked ?? total - failing)
        : (k1Blocked ?? existing.blockedMachines);
      summaries.set(launcher, {
        ...existing,
        totalMachines: total,
        blockedMachines: blocked,
        failingMachines: failing,
        healthyMachines: marksAllBlocked ? 0 : k1Healthy,
        dominantKind: existing.dominantKind || k1Kind || "other",
        sampleError: existing.sampleError || k1Error,
        ...(k1Healthy > 0 ? { inferredOnly: false } : {}),
        ...(marksAllBlocked ? { k1Blocked: true } : {}),
      });
    } else {
      const total = k1Total ?? k1Blocked ?? onlineIds.size;
      // When blocked is omitted, preserve reported health before dividing the remaining pool.
      const healthy = k1Blocked === undefined ? Math.min(k1Healthy, total) : k1Healthy;
      const failing = k1Blocked === undefined ? Math.min(k1Failing, total - healthy) : k1Failing;
      const blocked = k1Blocked ?? total - failing - healthy;
      summaries.set(launcher, {
        launcher,
        totalMachines: total,
        blockedMachines: blocked,
        failingMachines: failing,
        healthyMachines: healthy,
        dominantKind: k1Kind || "other",
        sampleError: k1Error,
        ...(marksAllBlocked ? { k1Blocked: true } : {}),
      });
    }
  }

  return summaries;
}

/** Number of online computers where the launcher is blocked, failing, or repairing. */
export function launcherUnavailableMachines(summary: Pick<LauncherFleetSummary, "blockedMachines" | "failingMachines"> | undefined): number {
  return (summary?.blockedMachines ?? 0) + (summary?.failingMachines ?? 0);
}

/** True when a launcher is unavailable across all observed online computers (or marked blocked by K1 with zero healthy computers). */
export function isLauncherAllBlocked(summary: LauncherFleetSummary | undefined): boolean {
  if (!summary) return false;
  if (summary.totalMachines > 0 && launcherUnavailableMachines(summary) >= summary.totalMachines && summary.healthyMachines === 0) {
    return true;
  }
  return Boolean(summary.k1Blocked && summary.healthyMachines === 0);
}

/** Evaluates the default coding launcher's fleet status and chooses the recommended healthy fallback launcher. */
export function evaluateDefaultLauncherHealth(opts: {
  currentLauncher?: string;
  fleet: ReadonlyMap<string, LauncherFleetSummary>;
  providers?: readonly Pick<ModelProvider, "id" | "name" | "kind" | "agent" | "hidden">[];
  allowedProviderIds?: readonly string[];
  k1?: K1LauncherHealthSummary | null;
}): DefaultLauncherFleetReport | null {
  const launcher = normalizeLauncherName(opts.currentLauncher);
  if (!launcher) return null;

  const summary = opts.fleet.get(launcher) ?? null;
  const hasVerifiedHealthy = Boolean(summary && summary.healthyMachines > 0 && !summary.inferredOnly);
  const allBlocked = isLauncherAllBlocked(summary ?? undefined)
    || (opts.k1?.default_agent_launcher_healthy === false && !hasVerifiedHealthy);
  const state: DefaultLauncherHealthState = allBlocked
    ? "all_blocked"
    : (summary && launcherUnavailableMachines(summary) > 0)
      ? "partial_blocked"
      : "healthy";

  const hiddenLaunchers = new Set(
    (opts.providers ?? [])
      .filter((p) => p.kind === "launcher" && p.hidden)
      .map((p) => providerToLauncherName(p.id))
      .filter(Boolean),
  );
  const allowedSet = opts.allowedProviderIds?.length
    ? new Set(opts.allowedProviderIds)
    : null;
  const knownProviders = (opts.providers ?? []).filter((p) => p.kind === "launcher");
  const knownProviderNames = new Set(knownProviders.map((p) => providerToLauncherName(p.id)).filter(Boolean));
  const hasProviderCatalog = opts.providers !== undefined;
  const isEligible = (name: string): boolean => {
    if (!name || name === launcher) return false;
    // A recommendation is not writable when the current catalog has no such provider.
    if (hasProviderCatalog && !knownProviderNames.has(name)) return false;
    if (hiddenLaunchers.has(name)) return false;
    const pid = launcherToProviderId(name);
    if (allowedSet && !allowedSet.has(pid)) return false;
    if (isLauncherAllBlocked(opts.fleet.get(name))) return false;
    return true;
  };

  let recommendedFallback: string | null = null;

  // 1. Prioritize hub K1 `recommended_fallback` whenever valid and eligible.
  const k1Fallback = normalizeLauncherName(opts.k1?.recommended_fallback);
  if (k1Fallback && isEligible(k1Fallback)) {
    recommendedFallback = k1Fallback;
  }

  // 2. Otherwise pick the eligible launcher with the most healthy online machines locally.
  if (!recommendedFallback) {
    const ranked = [...opts.fleet.values()]
      .filter((s) => s.healthyMachines > 0 && isEligible(s.launcher))
      .sort((a, b) =>
        b.healthyMachines - a.healthyMachines
        || launcherUnavailableMachines(a) - launcherUnavailableMachines(b)
        || b.totalMachines - a.totalMachines
        || a.launcher.localeCompare(b.launcher),
      );
    recommendedFallback = ranked[0]?.launcher ?? null;
  }

  // 3. Fallback when K1 marked default unhealthy without per-machine ok records: pick a non-blocked launcher provider.
  if (!recommendedFallback && state === "all_blocked" && knownProviders.length > 0) {
    const cleanProvider = knownProviders.find((p) => {
      const name = providerToLauncherName(p.id);
      if (!isEligible(name)) return false;
      const s = opts.fleet.get(name);
      return !s || (s.blockedMachines === 0 && s.failingMachines === 0);
    });
    if (cleanProvider) recommendedFallback = providerToLauncherName(cleanProvider.id) || null;
  }

  return {
    launcher,
    state,
    summary,
    recommendedFallback,
    recommendedFallbackSummary: recommendedFallback ? (opts.fleet.get(recommendedFallback) ?? null) : null,
  };
}

/** True when a preset/tier has at least one candidate launcher and every candidate is blocked across online computers. */
export function evaluateTierBlocked(
  candidates: readonly Pick<ModelProfileTierCandidate, "launcher" | "channel">[] | undefined,
  fallbackLauncher: string | undefined,
  fleet: ReadonlyMap<string, LauncherFleetSummary>,
): boolean {
  const launchers = (
    candidates && candidates.length > 0
      ? candidates.map((c) => normalizeLauncherName(c.launcher || c.channel))
      : [normalizeLauncherName(fallbackLauncher)]
  ).filter(Boolean);
  if (launchers.length === 0) return false;
  return launchers.every((name) => isLauncherAllBlocked(fleet.get(name)));
}

/** Evaluates whether a model profile's presets (or bound launcher purposes) have all candidate channels blocked. */
export function evaluateProfileBlocked(
  profile: Pick<ModelProfile, "tiers" | "purposes" | "purposes_resolved" | "tiers_resolved">,
  fleet: ReadonlyMap<string, LauncherFleetSummary>,
): "all_blocked" | "some_blocked" | "ok" {
  const tiers = Object.entries(profile.tiers ?? {});
  if (tiers.length > 0) {
    let withLaunchers = 0;
    let blockedTiers = 0;
    for (const [id, tier] of tiers) {
      const fallback = tier.launcher || tier.channel || providerToLauncherName(profile.tiers_resolved?.[id]?.provider);
      const hasAny = Boolean(
        (tier.candidates?.length && tier.candidates.some((c) => normalizeLauncherName(c.launcher || c.channel)))
        || normalizeLauncherName(fallback),
      );
      if (!hasAny) continue;
      withLaunchers++;
      if (evaluateTierBlocked(tier.candidates, fallback, fleet)) blockedTiers++;
    }
    if (withLaunchers === 0 || blockedTiers === 0) return "ok";
    return blockedTiers === withLaunchers ? "all_blocked" : "some_blocked";
  }

  const purposeLaunchers = Object.entries(profile.purposes ?? {})
    .map(([id, binding]) => providerToLauncherName(binding.provider || profile.purposes_resolved?.[id]?.provider))
    .filter(Boolean);
  if (purposeLaunchers.length === 0) return "ok";
  const blocked = purposeLaunchers.filter((name) => isLauncherAllBlocked(fleet.get(name))).length;
  if (blocked === 0) return "ok";
  return blocked === purposeLaunchers.length ? "all_blocked" : "some_blocked";
}

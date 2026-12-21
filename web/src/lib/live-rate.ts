// Fleet and per-machine live token throughput (GET /api/v1/machines/live-rate, #36157):
// five-second sliding-window output TPS, approximate RPM and active sessions aggregated
// in memory by the hub. Polls only while the page is visible and only when the hub
// advertises the `machines_live_rate` feature flag; older hubs and unsupported nodes
// degrade cleanly without console errors.
import { useEffect, useState } from "react";
import { api, ApiError, isAbort, isAppTooOld, onClientCompatRefusal } from "./api";
import {
  currentHeaders,
  defaultManager,
  MANAGER_HEADER,
  ownerHeaders,
  useChosenManager,
  useKnownDefault,
  useShownManager,
} from "./manager-choice";
import { useStore } from "./store";
import { formatTokens, UNKNOWN_LAUNCHER } from "./tokens";
import { documentPage, visiblePoll } from "./visible-poll";

export const LIVE_RATE_FEATURE = "machines_live_rate";
export const LIVE_RATE_WINDOWS = ["3m", "10m", "30m"] as const;
export type LiveRateWindow = (typeof LIVE_RATE_WINDOWS)[number];
export type LiveRateState = "live" | "idle";
export type LiveRateBasis = "output";

/** One machine's share of GET /api/v1/machines/live-rate (proto.LiveRateMachine). */
export interface LiveRateMachine {
  machine: string;
  name?: string;
  online: boolean;
  supported: boolean;
  state: LiveRateState;
  latest_tps: number;
  avg_tps: number;
  tpm: number;
  latest_rpm: number;
  avg_rpm: number;
  active_sessions: number;
  output: number;
  requests: number;
  last_seen_at?: number;
}

/** One model's or launcher's totals over the query window (proto.LiveRateBreakdown). */
export interface LiveRateBreakdown {
  name: string;
  output: number;
  requests: number;
  tps: number;
  rpm: number;
}

/** GET /api/v1/machines/live-rate response body (proto.LiveRateReport). */
export interface LiveRateReport {
  window_seconds: number;
  bucket_seconds: number;
  series_started_at: number;
  series_ended_at: number;
  generated_at: number;
  state: LiveRateState;
  basis: LiveRateBasis;
  latest_tps: number;
  avg_tps: number;
  tpm: number;
  latest_rpm: number;
  avg_rpm: number;
  active_sessions: number;
  points: number[];
  rpm_points: number[];
  sessions: number[];
  machines: LiveRateMachine[];
  models: LiveRateBreakdown[];
  launchers: LiveRateBreakdown[];
}

export interface LiveRateFilterOptions {
  window?: LiveRateWindow;
  machine?: string | null;
  model?: string | null;
  launcher?: string | null;
}

export interface LiveRateOptions extends LiveRateFilterOptions {
  enabled?: boolean;
  /** Poll interval in milliseconds while visible (defaults to 5 s, matching node 5 s buckets). */
  pollMs?: number;
  /** Owning manager for a machine-scoped read (undefined: default manager when `machine` is set, or the shown assistant for fleet reads). */
  manager?: string;
}

export interface LiveRateResult {
  report: LiveRateReport | null;
  /** True when the hub returned a report and at least one machine in scope supports live rate. */
  supported: boolean;
  /** True when the hub advertises `machines_live_rate`. */
  featureEnabled: boolean;
  loading: boolean;
}

/** Builds the REST path for GET /api/v1/machines/live-rate with optional window and dimension filters. */
export function liveRatePath(options: LiveRateFilterOptions = {}): string {
  const q = new URLSearchParams();
  q.set("window", options.window ?? "3m");
  if (options.machine) q.set("machine", options.machine);
  if (options.model !== null && options.model !== undefined) q.set("model", options.model);
  if (options.launcher !== null && options.launcher !== undefined) {
    q.set("launcher", options.launcher === "" ? UNKNOWN_LAUNCHER : options.launcher);
  }
  return `/machines/live-rate?${q}`;
}

/** Normalizes nullable slices returned from Go JSON encoding so callers always get arrays. */
export function normalizeLiveRateReport(raw: LiveRateReport): LiveRateReport {
  return {
    ...raw,
    points: Array.isArray(raw.points) ? raw.points : [],
    rpm_points: Array.isArray(raw.rpm_points) ? raw.rpm_points : [],
    sessions: Array.isArray(raw.sessions) ? raw.sessions : [],
    machines: Array.isArray(raw.machines) ? raw.machines : [],
    models: Array.isArray(raw.models) ? raw.models : [],
    launchers: Array.isArray(raw.launchers) ? raw.launchers : [],
  };
}

/** True when at least one machine in the report has sent live-rate telemetry. */
export function hasLiveRateSupport(report: LiveRateReport | null): boolean {
  return Boolean(report && report.machines.some((m) => m.supported));
}

/** True when a specific machine is online, supports live rate, and is currently active. */
export function isMachineLive(machine: LiveRateMachine | undefined): boolean {
  return Boolean(machine && machine.online && machine.supported && machine.state === "live");
}

/** Formats output tokens per second concisely ("0", "4.2", "142", "1.2K"). */
export function formatTps(tps: number | undefined): string {
  if (tps === undefined || !Number.isFinite(tps)) return "—";
  if (tps <= 0) return "0";
  if (tps < 10) return Number(tps.toFixed(1)).toString();
  if (tps < 1000) return String(Math.round(tps));
  return formatTokens(Math.round(tps));
}

/** Formats approximate requests per minute concisely ("0", "0.5", "3", "42", "1.2K"). */
export function formatRpm(rpm: number | undefined): string {
  if (rpm === undefined || !Number.isFinite(rpm)) return "—";
  if (rpm <= 0) return "0";
  if (rpm < 10) return Number(rpm.toFixed(1)).toString();
  if (rpm < 1000) return String(Math.round(rpm));
  return formatTokens(Math.round(rpm));
}

/** Formats a chart Y-axis tick for TPS or RPM without trailing zeros. */
export function formatRateAxis(v: number): string {
  if (!Number.isFinite(v) || v <= 0) return "0";
  if (v < 10) return String(Number(v.toFixed(2)));
  if (v < 1000) return String(Math.round(v));
  return formatTokens(Math.round(v));
}

/** Polls GET /api/v1/machines/live-rate while visible, gated on the hub's `machines_live_rate` feature flag. */
export function useLiveRate(options: LiveRateOptions = {}): LiveRateResult {
  const { window = "3m", machine = null, manager, model = null, launcher = null, enabled = true, pollMs = 5_000 } = options;
  const featureEnabled = useStore((st) => st.features.includes(LIVE_RATE_FEATURE));
  const storeMachineManager = useStore((st) => (machine ? st.machines?.find((m) => m.id === machine)?.manager : undefined));
  const shown = useShownManager();
  // Subscribe to chosen and roster-default changes so request headers stay current even if targetManager stays fixed.
  useChosenManager();
  const knownDefault = useKnownDefault();
  const defaultMgr = knownDefault || defaultManager();
  const explicitOwner = Boolean(machine || manager !== undefined);
  const resolvedOwner = manager ?? storeMachineManager;
  const targetManager = explicitOwner ? (resolvedOwner || defaultMgr) : shown;
  const headers = explicitOwner ? ownerHeaders(resolvedOwner) : currentHeaders();
  const managerHeader = headers?.[MANAGER_HEADER] ?? "";
  const active = featureEnabled && enabled;
  // Reset accepted data when target manager or machine/model/launcher scope changes, while keeping the previous
  // window's frame visible during a 3m/10m/30m switch so the chart updates smoothly without flashing blank.
  const scope = JSON.stringify([targetManager, machine, model, launcher]);
  const [accepted, setAccepted] = useState<{ scope: string; report: LiveRateReport } | null>(null);
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    if (!active) return;
    let dead = false;
    let gone = false;
    let ctrl: AbortController | null = null;
    let stopPoll: (() => void) | undefined;
    const stopNow = () => {
      gone = true;
      ctrl?.abort();
      stopPoll?.();
      stopPoll = undefined;
    };
    const path = liveRatePath({ window, machine, model, launcher });
    const reqHeaders = managerHeader ? { [MANAGER_HEADER]: managerHeader } : undefined;

    const load = async () => {
      if (dead || gone || isAppTooOld()) {
        if (isAppTooOld()) stopNow();
        return;
      }
      ctrl?.abort();
      const request = new AbortController();
      ctrl = request;
      const isCurrent = () => !dead && ctrl === request && !request.signal.aborted;
      setLoading(true);
      try {
        const res = await api<LiveRateReport>(
          path,
          reqHeaders ? { signal: request.signal, headers: reqHeaders } : { signal: request.signal },
        );
        if (!isCurrent() || !res || typeof res !== "object") return;
        setAccepted({ scope, report: normalizeLiveRateReport(res) });
      } catch (e) {
        if (!isCurrent() || isAbort(e)) return;
        if (e instanceof ApiError && e.status === 404) {
          stopNow();
          setAccepted((old) => (old?.scope === scope ? null : old));
        } else if (isAppTooOld() || (e instanceof ApiError && e.code === "app_too_old")) {
          stopNow();
        }
      } finally {
        if (isCurrent()) setLoading(false);
      }
    };

    const offCompat = onClientCompatRefusal((refusal) => {
      if (refusal.code === "app_too_old") stopNow();
    });
    if (!isAppTooOld()) stopPoll = visiblePoll(() => void load(), pollMs, documentPage);
    return () => {
      dead = true;
      ctrl?.abort();
      offCompat();
      stopPoll?.();
    };
  }, [active, window, machine, model, launcher, scope, pollMs, managerHeader]);

  const report = active && accepted?.scope === scope ? accepted.report : null;
  return {
    report,
    supported: hasLiveRateSupport(report),
    featureEnabled,
    loading: active && loading && report === null,
  };
}

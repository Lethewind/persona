// Pure view-model helpers for Direction OKR trend cards. The server owns every business judgment and measurement
// calculation; this module only selects the primary series, reconstructs the trend from ordered intervals and formats
// values for display.
import { formatNumber } from "../../../i18n";
import type {
  OkrMetricBoard,
  OkrMetricSpec,
  OkrSeriesState,
  OkrWindowSummary,
} from "../api";

export type OkrTimeWindow = "24h" | "7d" | "30d" | "all";

export const OKR_TIME_WINDOWS: readonly OkrTimeWindow[] = ["24h", "7d", "30d", "all"];

export interface OkrTrendPoint {
  id: string;
  index: number;
  label: string;
  value: number;
  /** Single-interval delta from the previous observation (zero for the starting point). */
  eventDelta: number;
  occurredAt?: string;
}

export interface OkrWindowValues {
  available: boolean;
  hasTimestamps: boolean;
  delta: number | null;
  eventCount: number | null;
}

export type OkrDataFreshness = "fresh" | "stale" | "missing" | "untrusted" | "provisional";

export interface OkrFreshnessStatus {
  state: OkrDataFreshness;
  lastMeasuredAt?: string;
}

/** Picks the primary comparable series, falling back to the first series. */
export function selectPrimarySeries(metricBoard: OkrMetricBoard): OkrSeriesState | null {
  if (!metricBoard.series.length) return null;
  if (metricBoard.primary_series_id) {
    const exact = metricBoard.series.find((s) => s.series.id === metricBoard.primary_series_id);
    if (exact) return exact;
  }
  const primary = metricBoard.series.find((s) => s.series.role === "primary");
  return primary ?? metricBoard.series[0] ?? null;
}

/** Returns true only when the series carries a real current measurement rather than an absent baseline fallback. */
export function hasOkrCurrentMeasurement(seriesState: OkrSeriesState | null): boolean {
  if (!seriesState) return false;
  if (seriesState.current == null || !Number.isFinite(seriesState.current)) return false;
  if (seriesState.measurement_trust === "missing") return false;
  if (seriesState.target_status === "no_measurement" || seriesState.target_status === "no_baseline") return false;
  if (
    (seriesState.measurement_trust === "untrusted" ||
      seriesState.measurement_trust === "definition_changed") &&
    !seriesState.current_observation_id &&
    (seriesState.recent_entries?.length ?? 0) === 0
  ) {
    return false;
  }
  return true;
}

/** Returns true when the metric or series has a usable starting value. */
export function hasOkrBaselineValue(
  metric: OkrMetricSpec,
  seriesState: OkrSeriesState | null,
): boolean {
  if (!seriesState) return metric.baseline !== undefined && Number.isFinite(metric.baseline);
  if (seriesState.target_status === "no_baseline") return false;
  if (metric.baseline !== undefined && Number.isFinite(metric.baseline)) return true;
  if (seriesState.baseline_observation_id) return true;
  return hasOkrCurrentMeasurement(seriesState);
}

/** Formats a numeric metric value with its unit. */
export function formatOkrValue(value: number | null | undefined, unit?: string): string {
  if (value == null || !Number.isFinite(value)) return "—";
  const abs = Math.abs(value);
  const maxFrac = abs >= 100 || Number.isInteger(value) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = formatNumber(value, { maximumFractionDigits: maxFrac });
  if (!unit) return formatted;
  if (unit === "%") return `${formatted}%`;
  return `${formatted} ${unit}`;
}

/** Formats a signed delta with an explicit plus/minus sign. */
export function formatOkrDelta(delta: number | null | undefined, unit?: string): string {
  if (delta == null || !Number.isFinite(delta)) return "—";
  if (Object.is(delta, -0) || Math.abs(delta) < 1e-9) {
    return unit === "%" ? "0%" : unit ? `0 ${unit}` : "0";
  }
  const sign = delta > 0 ? "+" : "−";
  const abs = Math.abs(delta);
  const maxFrac = abs >= 100 || Number.isInteger(abs) ? 0 : abs >= 10 ? 1 : 2;
  const formatted = formatNumber(abs, { maximumFractionDigits: maxFrac });
  if (!unit) return `${sign}${formatted}`;
  if (unit === "%") return `${sign}${formatted}%`;
  return `${sign}${formatted} ${unit}`;
}

/** Reconstructs ordered trend points from the server's interval ledger. */
export function buildTrendPoints(seriesState: OkrSeriesState): OkrTrendPoint[] {
  const entries = seriesState.recent_entries ?? [];
  const hasCurrent = hasOkrCurrentMeasurement(seriesState);
  if (!hasCurrent && entries.length === 0) return [];

  const entriesSum = entries.reduce((acc, entry) => acc + entry.delta, 0);
  const currentNum = seriesState.current ?? seriesState.baseline;
  const startValue = entries.length > 0 ? currentNum - entriesSum : seriesState.baseline;

  const points: OkrTrendPoint[] = [
    {
      id: seriesState.baseline_observation_id || "baseline",
      index: 0,
      label: "B0",
      value: startValue,
      eventDelta: 0,
      occurredAt: undefined,
    },
  ];

  let running = startValue;
  entries.forEach((entry, index) => {
    running += entry.delta;
    points.push({
      id: entry.to_obs_id || entry.id,
      index: index + 1,
      label: `#${index + 1}`,
      value: running,
      eventDelta: entry.delta,
      occurredAt: entry.to_measured_at || entry.from_measured_at,
    });
  });

  if (
    hasCurrent &&
    entries.length === 0 &&
    seriesState.current_observation_id &&
    seriesState.current_observation_id !== seriesState.baseline_observation_id &&
    seriesState.current != null
  ) {
    points.push({
      id: seriesState.current_observation_id,
      index: 1,
      label: "#1",
      value: seriesState.current,
      eventDelta: seriesState.net_change ?? 0,
      occurredAt: seriesState.last_measured_at,
    });
  }

  return points;
}

const WINDOW_MS: Record<Exclude<OkrTimeWindow, "all">, number> = {
  "24h": 24 * 60 * 60 * 1000,
  "7d": 7 * 24 * 60 * 60 * 1000,
  "30d": 30 * 24 * 60 * 60 * 1000,
};

/** Filters trend points by a time window and reports the window's net change. */
export function filterTrendWindow(
  points: readonly OkrTrendPoint[],
  window: OkrTimeWindow,
  nowMs: number,
): { points: OkrTrendPoint[]; summary: OkrWindowValues } {
  if (points.length === 0) {
    return {
      points: [],
      summary: { available: false, hasTimestamps: false, delta: null, eventCount: null },
    };
  }
  const eventPoints = points.slice(1);
  if (window === "all") {
    const delta = eventPoints.reduce((acc, point) => acc + point.eventDelta, 0);
    return {
      points: [...points],
      summary: {
        available: true,
        hasTimestamps: eventPoints.some((point) => Boolean(point.occurredAt)),
        delta,
        eventCount: eventPoints.length,
      },
    };
  }

  const cutoff = nowMs - WINDOW_MS[window];
  const hasCompleteTimestamps =
    eventPoints.length > 0 &&
    eventPoints.every((point) => {
      if (!point.occurredAt) return false;
      return Number.isFinite(Date.parse(point.occurredAt));
    });
  if (!hasCompleteTimestamps) {
    return {
      points: [...points],
      summary: { available: false, hasTimestamps: false, delta: null, eventCount: null },
    };
  }

  const inWindow = eventPoints.filter((point) => {
    const timestamp = Date.parse(point.occurredAt!);
    return Number.isFinite(timestamp) && timestamp >= cutoff;
  });
  const firstIndex = inWindow.length > 0 ? points.indexOf(inWindow[0]!) : -1;
  const anchor = firstIndex > 0 ? points[firstIndex - 1]! : points[points.length - 1]!;
  const slice = inWindow.length > 0 ? [anchor, ...inWindow] : [anchor];
  const delta = inWindow.reduce((acc, point) => acc + point.eventDelta, 0);
  return {
    points: slice,
    summary: { available: true, hasTimestamps: true, delta, eventCount: inWindow.length },
  };
}

function windowSummary(seriesState: OkrSeriesState, window: OkrTimeWindow): OkrWindowSummary | undefined {
  return seriesState.windows?.find((item) => item.window === window);
}

/** Resolves the server's authoritative full-ledger window summary. */
export function resolveOkrWindowValues(
  seriesState: OkrSeriesState,
  window: OkrTimeWindow,
): OkrWindowValues {
  const summary = windowSummary(seriesState, window);
  if (!hasOkrCurrentMeasurement(seriesState)) {
    return { available: false, hasTimestamps: false, delta: null, eventCount: null };
  }
  if (window === "all") {
    return {
      available: true,
      hasTimestamps: summary?.has_timestamps ?? seriesState.has_timestamps ?? false,
      delta: summary?.delta ?? seriesState.net_change ?? null,
      eventCount: summary?.event_count ?? null,
    };
  }
  if (!summary || !summary.available || !summary.has_timestamps) {
    return { available: false, hasTimestamps: false, delta: null, eventCount: null };
  }
  return {
    available: true,
    hasTimestamps: true,
    delta: summary.delta,
    eventCount: summary.event_count,
  };
}

/** True for timed windows only when the server says the full-ledger rollup is usable. */
export function isOkrTimedWindowAvailable(
  seriesState: OkrSeriesState | null,
  window: OkrTimeWindow,
): boolean {
  if (window === "all") return true;
  if (!seriesState) return false;
  return resolveOkrWindowValues(seriesState, window).available;
}

/** Derives the display freshness from the server's measured timestamp and state. */
export function deriveOkrFreshness(seriesState: OkrSeriesState | null): OkrFreshnessStatus {
  if (!seriesState) return { state: "missing" };
  const lastMeasuredAt = seriesState.last_measured_at || undefined;
  if (seriesState.measurement_trust === "untrusted" || seriesState.measurement_trust === "definition_changed") {
    return { state: "untrusted", lastMeasuredAt };
  }
  if (seriesState.freshness_state === "missing" || !lastMeasuredAt) {
    return { state: "missing", lastMeasuredAt };
  }
  if (seriesState.freshness_state === "stale") {
    return { state: "stale", lastMeasuredAt };
  }
  if (seriesState.measurement_trust === "provisional") {
    return { state: "provisional", lastMeasuredAt };
  }
  return { state: "fresh", lastMeasuredAt };
}

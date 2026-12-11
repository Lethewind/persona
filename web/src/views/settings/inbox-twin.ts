import { useEffect, useState } from "react";
import { api, ApiError } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

const path = "/settings/inbox-twin";

export const DEFAULT_AUTO_START_DELAY_MINUTES = 5;
export const MAX_AUTO_START_DELAY_MINUTES = 60;
export const DEFAULT_AUTO_START_DELAY_SECONDS = DEFAULT_AUTO_START_DELAY_MINUTES * 60;
export const MAX_AUTO_START_DELAY_SECONDS = MAX_AUTO_START_DELAY_MINUTES * 60;
export const AUTO_START_DELAY_PRESETS = [0, 3, 5, 10, 15, 30] as const;
export const AUTO_START_DELAY_SECONDS_PRESETS = [0, 30, 60, 180, 300, 600, 900, 1800] as const;
export const OFF_HOURS_DELAY_PRESETS = [0, 1, 3, 5, 10] as const;
export const DEFAULT_CONCURRENCY = 1;
export const MIN_CONCURRENCY = 1;
export const MAX_CONCURRENCY = 5;
export const CONCURRENCY_OPTIONS = [1, 2, 3, 4, 5] as const;
export const DEFAULT_GROUP_DEBOUNCE_SECONDS = 0;
export const MAX_GROUP_DEBOUNCE_SECONDS = 120;
export const GROUP_DEBOUNCE_PRESETS = [0, 15, 30, 60] as const;
export const DEFAULT_DM_DEBOUNCE_SECONDS = 0;
export const MAX_DM_DEBOUNCE_SECONDS = 120;
export const DM_DEBOUNCE_PRESETS = [0, 10, 15, 30, 60] as const;
export const DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS = 180;
export const MAX_ACTIVE_CHAT_COOLDOWN_SECONDS = 1800;
export const ACTIVE_CHAT_COOLDOWN_PRESETS = [0, 60, 180, 300, 600] as const;
export const DEFAULT_SESSION_REUSE_MINUTES = 20;
export const MAX_SESSION_REUSE_MINUTES = 60;
export const SESSION_REUSE_PRESETS = [0, 15, 20, 30] as const;

type TwinView = {
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
  auto_start_delay_seconds?: number;
  auto_start_off_hours_only?: boolean;
  auto_start_off_hours_delay_minutes?: number | null;
  concurrency?: number;
  group_debounce_seconds?: number;
  dm_debounce_seconds?: number;
  active_chat_cooldown_seconds?: number;
  session_reuse_window_minutes?: number;
  writable?: boolean;
};

export type TwinPatch = {
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
  auto_start_delay_seconds?: number;
  auto_start_off_hours_only?: boolean;
  auto_start_off_hours_delay_minutes?: number | null;
  concurrency?: number;
  group_debounce_seconds?: number;
  dm_debounce_seconds?: number;
  active_chat_cooldown_seconds?: number;
  session_reuse_window_minutes?: number;
};

export type TwinState =
  | {
      kind: "ready";
      enabled: boolean;
      autoStartAgent: boolean;
      autoStartDelayMinutes: number;
      autoStartDelaySeconds: number;
      autoStartOffHoursOnly: boolean;
      autoStartOffHoursDelayMinutes: number | null;
      concurrency: number;
      groupDebounceSeconds: number;
      dmDebounceSeconds: number;
      activeChatCooldownSeconds: number;
      sessionReuseWindowMinutes: number;
      supportsAutoStart: boolean;
      supportsAutoStartSeconds: boolean;
      supportsOffHours: boolean;
      supportsConcurrency: boolean;
      supportsGroupDebounce: boolean;
      supportsDMDebounce: boolean;
      supportsActiveChatCooldown: boolean;
      supportsSessionReuse: boolean;
      writable: boolean;
    }
  | { kind: "legacy" }
  | { kind: "unavailable" };

export function inboxTwinReadOnly(error: unknown): boolean {
  return error instanceof ApiError &&
    (error.status === 404 || error.status === 405 || error.code === "inbox_twin_read_only");
}

function normalizeDelay(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_MINUTES) {
    return DEFAULT_AUTO_START_DELAY_MINUTES;
  }
  return raw;
}

function normalizeDelaySeconds(raw: unknown, fallbackMinutes: number): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_SECONDS) {
    return fallbackMinutes * 60;
  }
  return raw;
}

function normalizeOffHoursDelay(raw: unknown): number | null {
  if (raw === null || raw === undefined) return null;
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_AUTO_START_DELAY_MINUTES) {
    return null;
  }
  return raw;
}

function normalizeConcurrency(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < MIN_CONCURRENCY || raw > MAX_CONCURRENCY) {
    return DEFAULT_CONCURRENCY;
  }
  return raw;
}

function normalizeDebounce(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_GROUP_DEBOUNCE_SECONDS) {
    return DEFAULT_GROUP_DEBOUNCE_SECONDS;
  }
  return raw;
}

function normalizeDMDebounce(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_DM_DEBOUNCE_SECONDS) {
    return DEFAULT_DM_DEBOUNCE_SECONDS;
  }
  return raw;
}

function normalizeActiveChatCooldown(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_ACTIVE_CHAT_COOLDOWN_SECONDS) {
    return DEFAULT_ACTIVE_CHAT_COOLDOWN_SECONDS;
  }
  return raw;
}

function normalizeSessionReuse(raw: unknown): number {
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 0 || raw > MAX_SESSION_REUSE_MINUTES) {
    return DEFAULT_SESSION_REUSE_MINUTES;
  }
  return raw;
}

function twinState(view: TwinView): TwinState {
  if (typeof view?.enabled !== "boolean") return { kind: "legacy" };
  const supportsAutoStart = typeof view.auto_start_agent === "boolean";
  const supportsAutoStartSeconds = typeof view.auto_start_delay_seconds === "number";
  const supportsOffHours = typeof view.auto_start_off_hours_only === "boolean";
  const supportsConcurrency = typeof view.concurrency === "number";
  const supportsGroupDebounce = typeof view.group_debounce_seconds === "number";
  const supportsDMDebounce = typeof view.dm_debounce_seconds === "number";
  const supportsActiveChatCooldown = typeof view.active_chat_cooldown_seconds === "number";
  const supportsSessionReuse = typeof view.session_reuse_window_minutes === "number";
  const autoStartDelayMinutes = normalizeDelay(view.auto_start_delay_minutes);
  const autoStartDelaySeconds = supportsAutoStartSeconds
    ? normalizeDelaySeconds(view.auto_start_delay_seconds, autoStartDelayMinutes)
    : autoStartDelayMinutes * 60;
  return {
    kind: "ready",
    enabled: view.enabled,
    autoStartAgent: supportsAutoStart ? view.auto_start_agent === true : false,
    autoStartDelayMinutes,
    autoStartDelaySeconds,
    autoStartOffHoursOnly: supportsOffHours ? view.auto_start_off_hours_only === true : false,
    autoStartOffHoursDelayMinutes: supportsOffHours ? normalizeOffHoursDelay(view.auto_start_off_hours_delay_minutes) : null,
    concurrency: normalizeConcurrency(view.concurrency),
    groupDebounceSeconds: normalizeDebounce(view.group_debounce_seconds),
    dmDebounceSeconds: normalizeDMDebounce(view.dm_debounce_seconds),
    activeChatCooldownSeconds: normalizeActiveChatCooldown(view.active_chat_cooldown_seconds),
    sessionReuseWindowMinutes: normalizeSessionReuse(view.session_reuse_window_minutes),
    supportsAutoStart,
    supportsAutoStartSeconds,
    supportsOffHours,
    supportsConcurrency,
    supportsGroupDebounce,
    supportsDMDebounce,
    supportsActiveChatCooldown,
    supportsSessionReuse,
    writable: view.writable === true,
  };
}

export function useInboxTwin(manager: string) {
  const [result, setResult] = useState<{ manager: string; state: TwinState }>();
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    if (!manager) return;
    const abort = new AbortController();
    api<TwinView>(path, { headers: { [MANAGER_HEADER]: manager }, signal: abort.signal }).then(
      (view) => { if (!abort.signal.aborted) setResult({ manager, state: twinState(view) }); },
      (error) => {
        if (!abort.signal.aborted) setResult({ manager, state: { kind: inboxTwinReadOnly(error) ? "legacy" : "unavailable" } });
      },
    );
    return () => abort.abort();
  }, [manager, revision]);
  return {
    state: result?.manager === manager ? result.state : undefined,
    retry: () => { setResult(undefined); setRevision((n) => n + 1); },
    save: async (patch: TwinPatch) => {
      const view = await api<TwinView>(path, { method: "PUT", headers: { [MANAGER_HEADER]: manager }, json: patch });
      const state = twinState(view);
      setResult({ manager, state });
    },
    readOnly: (prev: Extract<TwinState, { kind: "ready" }>) =>
      setResult({ manager, state: { ...prev, writable: false } }),
  };
}

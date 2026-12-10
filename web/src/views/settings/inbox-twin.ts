import { useEffect, useState } from "react";
import { api, ApiError } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";

const path = "/settings/inbox-twin";

export const DEFAULT_AUTO_START_DELAY_MINUTES = 5;
export const MAX_AUTO_START_DELAY_MINUTES = 60;
export const AUTO_START_DELAY_PRESETS = [0, 3, 5, 10, 15, 30] as const;

type TwinView = {
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
  writable?: boolean;
};

export type TwinPatch = {
  enabled?: boolean;
  auto_start_agent?: boolean;
  auto_start_delay_minutes?: number;
};

export type TwinState =
  | {
      kind: "ready";
      enabled: boolean;
      autoStartAgent: boolean;
      autoStartDelayMinutes: number;
      supportsAutoStart: boolean;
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

function twinState(view: TwinView): TwinState {
  if (typeof view?.enabled !== "boolean") return { kind: "legacy" };
  const supportsAutoStart = typeof view.auto_start_agent === "boolean";
  return {
    kind: "ready",
    enabled: view.enabled,
    autoStartAgent: supportsAutoStart ? view.auto_start_agent === true : false,
    autoStartDelayMinutes: normalizeDelay(view.auto_start_delay_minutes),
    supportsAutoStart,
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

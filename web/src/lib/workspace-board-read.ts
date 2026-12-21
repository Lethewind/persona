// Read-only state and subscription for Settings › General › Agent › Workflow board (#2475).
// Split from workspace-board-setting.ts so Settings write mutations stay off the cold first screen.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { defaultKnown, fromDefaultManager, onDefaultManager } from "./manager-choice";
import { onHubEvent } from "./store";

export interface WorkspaceBoardSetting {
  /** null until the hub answered: nothing shows the board (or says it is off) before that. */
  enabled: boolean | null;
  canWrite: boolean;
  error?: unknown;
}

let state: WorkspaceBoardSetting = { enabled: null, canWrite: false };
let loading: Promise<void> | null = null;
let again = false;
let rev = 0;
const listeners = new Set<() => void>();

export function setWorkspaceBoardState(next: WorkspaceBoardSetting) {
  if (next.enabled === state.enabled && next.canWrite === state.canWrite && next.error === state.error) return;
  state = next;
  listeners.forEach((l) => l());
}

export function bumpWorkspaceBoardRev(): number { return ++rev; }
export function currentWorkspaceBoardRev(): number { return rev; }

export function getWorkspaceBoardSetting(): WorkspaceBoardSetting {
  return state;
}

export function refreshWorkspaceBoardSetting(): Promise<void> {
  if (loading) {
    again = true;
    return loading;
  }
  loading = (async () => {
    try {
      do {
        again = false;
        await readSwitch();
      } while (again);
    } finally {
      loading = null;
    }
  })();
  return loading;
}

async function readSwitch(): Promise<void> {
  const mine = ++rev;
  try {
    const r = await api<{ enabled?: boolean; can_write?: boolean }>("/workspace-board/settings");
    if (mine === rev) setWorkspaceBoardState({ enabled: r.enabled === true, canWrite: r.can_write === true });
  } catch (e) {
    if (mine !== rev) return;
    if (e instanceof ApiError && e.status === 404) setWorkspaceBoardState({ enabled: true, canWrite: false, error: e });
    else if (state.enabled === null) setWorkspaceBoardState({ ...state, error: e });
  }
}

onHubEvent("hello", () => void refreshWorkspaceBoardSetting());
onHubEvent("workspace_board_settings", (e) => {
  if (typeof e.enabled !== "boolean" || !defaultKnown() || !fromDefaultManager(e)) return;
  rev++;
  setWorkspaceBoardState({ ...state, enabled: e.enabled });
  if (state.error !== undefined) void refreshWorkspaceBoardSetting();
});
onDefaultManager(() => void refreshWorkspaceBoardSetting());

const subscribe = (l: () => void) => {
  listeners.add(l);
  if (state.enabled === null) void refreshWorkspaceBoardSetting();
  return () => {
    listeners.delete(l);
  };
};

const subscribePassive = (l: () => void) => {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
};

export function useWorkspaceBoardSetting(): WorkspaceBoardSetting & { retry: () => Promise<void> } {
  return { ...useSyncExternalStore(subscribe, getWorkspaceBoardSetting, getWorkspaceBoardSetting), retry: refreshWorkspaceBoardSetting };
}

/** Side-effect-free read of the already-loaded workspace board flag (never triggers a network fetch). */
export function useLoadedWorkspaceBoardEnabled(): boolean | null {
  return useSyncExternalStore(subscribePassive, () => state.enabled, () => null);
}

/** Only for tests: back to "not answered yet". */
export function resetWorkspaceBoardSettingForTest() {
  state = { enabled: null, canWrite: false };
  loading = null;
  again = false;
  rev = 0;
}

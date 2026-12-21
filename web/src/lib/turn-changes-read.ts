// Read-only state and subscription for Settings › Agents › "Changed files after each reply" (#23287).
// Split from turn-changes-shown.ts so Settings write/retry helpers stay off the cold first screen.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import { onDefaultManager } from "./manager-choice";
import { appSocketReady, onHubEvent } from "./store";

export const TURN_CHANGES_PATH = "/agents/turn-changes/settings";
const LEGACY_KEY = "persona.turnChanges";

export interface TurnChangesAnswer { shown?: boolean; configured?: boolean; can_write?: boolean }

export interface TurnChangesSetting {
  /** null until the hub answered: the card stays off until then. */
  shown: boolean | null;
  canWrite: boolean;
  /** The hub has no such switch (an older one): the card stays off and there is nothing to turn on. */
  unsupported: boolean;
  saving: boolean;
  /** Why the last read or save failed; unset once one succeeds. */
  error?: unknown;
}

let state: TurnChangesSetting = { shown: null, canWrite: false, unsupported: false, saving: false };
let loading: Promise<void> | null = null;
let again = false;
let rev = 0;
let stale = true;
const listeners = new Set<() => void>();

export function setTurnChangesState(next: TurnChangesSetting) {
  if (next.shown === state.shown && next.canWrite === state.canWrite && next.unsupported === state.unsupported &&
    next.saving === state.saving && next.error === state.error) return;
  state = next;
  listeners.forEach((l) => l());
}

export function bumpTurnChangesRev(): number { return ++rev; }
export function currentTurnChangesRev(): number { return rev; }

function legacyOn(): boolean {
  try {
    return localStorage.getItem(LEGACY_KEY) === "1";
  } catch {
    return false;
  }
}

export function forgetLegacyTurnChanges() {
  try {
    localStorage.removeItem(LEGACY_KEY);
  } catch { /* storage unavailable: the next read tries again, and only_if_unset keeps any choice made since */ }
}

export function getTurnChangesSetting(): TurnChangesSetting {
  return state;
}

/** Whether the card shows: only once the hub said it is on. */
export function turnChangesShown(): boolean {
  return state.shown === true;
}

/** Reads the switch again (on every hello, and when the default manager becomes known or moves). */
export function refreshTurnChangesSetting(): Promise<void> {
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
    let r = await api<TurnChangesAnswer>(TURN_CHANGES_PATH);
    if (mine !== rev) return;
    stale = false;
    if (r.configured === true) forgetLegacyTurnChanges();
    else if (legacyOn() && r.can_write === true) {
      r = await api<TurnChangesAnswer>(TURN_CHANGES_PATH, { method: "PUT", json: { shown: true, only_if_unset: true } });
      forgetLegacyTurnChanges();
      if (mine !== rev) return;
    }
    setTurnChangesState({ shown: r.shown === true, canWrite: r.can_write === true, unsupported: false, saving: state.saving });
  } catch (e) {
    if (mine !== rev) return;
    if (e instanceof ApiError && e.status === 404) {
      stale = false;
      setTurnChangesState({ shown: false, canWrite: false, unsupported: true, saving: false });
    } else setTurnChangesState({ ...state, error: e });
  }
}

const changedUnderneath = () => {
  stale = true;
  if (listeners.size) void refreshTurnChangesSetting();
};
onHubEvent("hello", changedUnderneath);
onDefaultManager(changedUnderneath);
if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") changedUnderneath(); });
}

export const subscribeTurnChanges = (l: () => void) => {
  listeners.add(l);
  if (stale && !loading && appSocketReady()) void refreshTurnChangesSetting();
  return () => {
    listeners.delete(l);
  };
};

/** Whether the card shows, for the chat: off until the hub answers. */
export function useTurnChangesShown(): boolean {
  return useSyncExternalStore(subscribeTurnChanges, turnChangesShown, () => false);
}

/** Only for tests: the hub's answer, without asking it. */
export function setTurnChangesSettingForTest(shown: boolean | null) {
  rev++;
  setTurnChangesState({ shown, canWrite: shown !== null, unsupported: false, saving: false });
}

export function resetTurnChangesReadForTest() {
  state = { shown: null, canWrite: false, unsupported: false, saving: false };
  loading = null;
  again = false;
  rev = 0;
  stale = true;
}

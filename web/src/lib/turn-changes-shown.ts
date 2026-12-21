// Settings › Agents › "Changed files after each reply" write/retry helpers (#23287).
// Re-exports turn-changes-read.ts so existing callers stay unchanged while write helpers stay off the first screen.
import { useSyncExternalStore } from "react";
import { api, ApiError } from "./api";
import {
  bumpTurnChangesRev,
  currentTurnChangesRev,
  forgetLegacyTurnChanges,
  getTurnChangesSetting,
  refreshTurnChangesSetting,
  resetTurnChangesReadForTest,
  setTurnChangesState,
  subscribeTurnChanges,
  TURN_CHANGES_PATH,
  type TurnChangesAnswer,
  type TurnChangesSetting,
} from "./turn-changes-read";

export {
  getTurnChangesSetting,
  refreshTurnChangesSetting,
  setTurnChangesSettingForTest,
  turnChangesShown,
  useTurnChangesShown,
  type TurnChangesSetting,
} from "./turn-changes-read";

let failed: boolean | undefined;

/** Turns the card on or off on the hub: shown at once, put back with the error when the hub does not keep it. */
export async function setTurnChangesShown(on: boolean): Promise<void> {
  const before = getTurnChangesSetting();
  const mine = bumpTurnChangesRev();
  setTurnChangesState({ ...before, shown: on, saving: true, error: undefined });
  try {
    const r = await api<TurnChangesAnswer>(TURN_CHANGES_PATH, { method: "PUT", json: { shown: on } });
    if (mine !== currentTurnChangesRev()) return;
    failed = undefined;
    forgetLegacyTurnChanges();
    setTurnChangesState({ shown: r.shown === true, canWrite: r.can_write !== false, unsupported: false, saving: false });
  } catch (e) {
    if (mine !== currentTurnChangesRev()) return;
    if (e instanceof ApiError && e.status === 404) {
      failed = undefined;
      setTurnChangesState({ shown: false, canWrite: false, unsupported: true, saving: false });
      return;
    }
    failed = on;
    setTurnChangesState({ ...before, saving: false, error: e });
  }
}

/** Retry beside a failure: the save that failed, else a read. */
export function retryTurnChangesSetting(): Promise<void> {
  return failed === undefined ? refreshTurnChangesSetting() : setTurnChangesShown(failed);
}

/** The switch as Settings shows it. */
export function useTurnChangesSetting(): TurnChangesSetting {
  return useSyncExternalStore(subscribeTurnChanges, getTurnChangesSetting, getTurnChangesSetting);
}

/** Only for tests: back to "not answered yet". */
export function resetTurnChangesSettingForTest() {
  resetTurnChangesReadForTest();
  failed = undefined;
}

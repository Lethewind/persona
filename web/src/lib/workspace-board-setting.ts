// Settings › General › Agent › Workflow board write helper (#2475).
// Re-exports workspace-board-read.ts so existing callers stay unchanged while the PUT writer stays off the first screen.
import { api } from "./api";
import {
  bumpWorkspaceBoardRev,
  currentWorkspaceBoardRev,
  getWorkspaceBoardSetting,
  setWorkspaceBoardState,
} from "./workspace-board-read";

export {
  getWorkspaceBoardSetting,
  refreshWorkspaceBoardSetting,
  resetWorkspaceBoardSettingForTest,
  useLoadedWorkspaceBoardEnabled,
  useWorkspaceBoardSetting,
  type WorkspaceBoardSetting,
} from "./workspace-board-read";

/** Turns the board on or off for this hub; shown at once, put back (and thrown) when the hub refuses. */
export async function setWorkspaceBoardEnabled(on: boolean): Promise<void> {
  const before = getWorkspaceBoardSetting();
  const mine = bumpWorkspaceBoardRev();
  setWorkspaceBoardState({ ...before, enabled: on });
  try {
    const r = await api<{ enabled?: boolean; can_write?: boolean }>("/workspace-board/settings", { method: "PUT", json: { enabled: on } });
    if (mine === currentWorkspaceBoardRev()) setWorkspaceBoardState({ enabled: r.enabled === true, canWrite: r.can_write !== false });
  } catch (e) {
    if (mine === currentWorkspaceBoardRev()) setWorkspaceBoardState(before);
    throw e;
  }
}

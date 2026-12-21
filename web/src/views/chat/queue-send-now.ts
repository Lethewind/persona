// Send now on a queued message (#6088), and the one case it cannot go in yet: background work holds the
// conversation's current request open and the message cannot join it (an Antigravity conversation whose new message
// needs other settings, #32474). The hub's refusal names the background tasks; the owner chooses whether to stop them
// and send now (the queue stays and this message goes in as a new turn) or to keep it queued until they end.
import { t } from "../../i18n";
import { api, ApiError, errorText, sessionPath } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { exactSession, UnsupportedSessionLookup } from "../../lib/runtime-session";
import { upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { askConfirm } from "../../ui/confirm";

/** Fetches the authoritative complete session row after `nothing_queued` so phantom queued rows and stale
 *  background-wait indicators clear immediately instead of staying pinned under an error toast (#33727).
 *  Leaves local state untouched if the refresh itself fails. */
async function reconcileAfterNothingQueued(mid: string, sid: string, manager?: string): Promise<void> {
  try {
    const row = await exactSession(mid, sid, undefined, manager);
    if (row) upsertSession(row);
    return;
  } catch (err) {
    if (!(err instanceof UnsupportedSessionLookup)) return;
  }
  try {
    const res = await api<{ sessions?: Session[] }>(
      "/sessions",
      { dedupe: false, ...(manager ? { headers: { [MANAGER_HEADER]: manager } } : {}) },
    );
    const row = res?.sessions?.find((s) => s.machine_id === mid && s.session_id === sid && typeof s.waiting !== "boolean");
    if (row) upsertSession(row);
  } catch {
    // Keep the original nothing_queued error and never fabricate session state on refresh failure.
  }
}

/** Sends the queue's head now. When background work holds it back, asks whether to stop that work and send; false
 *  when the owner keeps it queued instead. On `nothing_queued`, refreshes the authoritative session row before
 *  rethrowing so stale queued entries clear immediately. Any other failure is thrown. */
export async function sendQueuedNow(mid: string, sid: string, manager?: string): Promise<boolean> {
  const path = `${sessionPath(mid, sid)}/queue/send-now`;
  try {
    await api(path, { method: "POST", json: {} });
    return true;
  } catch (e) {
    if (e instanceof ApiError && e.code === "nothing_queued") {
      await reconcileAfterNothingQueued(mid, sid, manager);
      throw e;
    }
    if (!(e instanceof ApiError) || e.body.reason !== "background_tasks") throw e;
    const ok = await askConfirm({
      title: t("chat-queuepanel.stop_background_title"),
      message: t("chat-queuepanel.stop_background_body", { reason: errorText(e) }),
      confirmLabel: t("chat-queuepanel.stop_background_confirm"),
    });
    if (ok) {
      try {
        await api(path, { method: "POST", json: { stop_background: true } });
      } catch (stopErr) {
        if (stopErr instanceof ApiError && stopErr.code === "nothing_queued") {
          await reconcileAfterNothingQueued(mid, sid, manager);
        }
        throw stopErr;
      }
    }
    return ok;
  }
}

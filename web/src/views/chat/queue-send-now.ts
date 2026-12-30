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

/** A complete queue for this exact conversation. Older hubs may only support the list route.
 * A missing or unavailable detail never means an empty queue. */
export async function readQueueSession(mid: string, sid: string, manager?: string, withdrawal?: AbortSignal): Promise<Session | undefined> {
  try {
    // A shared GET may have started before the message was accepted.
    return await exactSession(mid, sid, withdrawal, manager, withdrawal ? "delivery" : "detail");
  } catch (err) {
    if (!(err instanceof UnsupportedSessionLookup)) return undefined;
  }
  try {
    const res = await api<{ sessions?: Session[] }>(
      "/sessions",
      { signal: withdrawal, dedupe: false, ...(manager ? { headers: { [MANAGER_HEADER]: manager } } : {}) },
    );
    return res?.sessions?.find((s) => s.machine_id === mid && s.session_id === sid && typeof s.waiting !== "boolean");
  } catch {
    return undefined;
  }
}

/** Clear phantom rows after nothing_queued without masking the original error (#33727). */
async function reconcileAfterQueueChange(mid: string, sid: string, manager?: string): Promise<void> {
  const row = await readQueueSession(mid, sid, manager);
  if (row) upsertSession(row);
}

/** Sends the queue's head now. When background work holds it back, asks whether to stop that work and send; false
 *  when the owner keeps it queued instead. On `nothing_queued`, refreshes the authoritative session row before
 *  rethrowing so stale queued entries clear immediately. Any other failure is thrown. */
export async function sendQueuedNow(mid: string, sid: string, manager?: string, revision?: string): Promise<boolean> {
  // Keep the click's identity across the background-confirmation dialog.
  const expected = revision ? { expected_queue_revision: revision } : {};
  const path = `${sessionPath(mid, sid)}/queue/send-now`;
  try {
    await api(path, { method: "POST", json: expected });
    return true;
  } catch (e) {
    if (e instanceof ApiError && (e.code === "nothing_queued" || e.code === "send_now_unrecognized")) {
      await reconcileAfterQueueChange(mid, sid, manager);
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
        await api(path, { method: "POST", json: { ...expected, stop_background: true } });
      } catch (stopErr) {
        if (stopErr instanceof ApiError && (stopErr.code === "nothing_queued" || stopErr.code === "send_now_unrecognized")) {
          await reconcileAfterQueueChange(mid, sid, manager);
        }
        throw stopErr;
      }
    }
    return ok;
  }
}

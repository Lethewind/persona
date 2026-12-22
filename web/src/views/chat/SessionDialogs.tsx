// The chat's ⋯ menu dialogs: session info, rename (the agent / its space), delete, close, and the header's permission mode.
// Session info and Rename / Rename space / Delete load as chunks of their own, with their worktree cleanup beside them;
// what stays here is what the first screen uses.
import { useEffect, useRef } from "react";
import { api, errorText, HubTimeoutError, pastHub, sessionPath } from "../../lib/api";
import { BYPASS_MODE, renameUnifiedBody } from "../../lib/session-actions";
import { bypassRestarts } from "../../lib/header-mode";
import { sessionLauncher, stoppedClaudeModes } from "../../lib/model-switch";
import type { QueueStep } from "../../lib/session-panel";
import { getSession, refreshAssistant, upsertSession } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { lazyDialog } from "../LazyOverlay";

// "Session info" (iOS SessionInfoSheet, SessionInfoDialog.tsx): its own chunk, loaded on the dialog's first open, so
// its fetch and rows are not the first screen's (#8261). The same component as before for the header that draws it.
export const SessionInfoDialog = lazyDialog(() => import("./SessionInfoDialog").then((m) => m.SessionInfoDialog));

// Rename, Rename space and Delete (SessionMenuDialogs.tsx): one chunk of their own, loaded on the first open or, sooner,
// when a menu that offers one opens (preloadSessionDialogs: the chat's ⋯ menu, an Agent row's, a space's), so the click
// draws the dialog at once. Off the first screen (#10382, docs/web/web.md "First screen").
const loadMenuDialogs = () => import("./SessionMenuDialogs");
export const RenameDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.RenameDialog));
export const RenameSpaceDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.RenameSpaceDialog));
export const DeleteSessionDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.DeleteSessionDialog));
export const SideChatDialog = lazyDialog(() => loadMenuDialogs().then((m) => m.SideChatDialog));
/** Starts loading them, once (a failed load is asked again by the next menu or open). */
export function preloadSessionDialogs(): void {
  for (const d of [RenameDialog, RenameSpaceDialog, DeleteSessionDialog, SideChatDialog]) void d.preload().catch(() => {});
}

/** Saves a new name from an in-place rename (#5421, cindy's double-click on the title, which updates at once and puts
 *  the old title back if the save fails): the header's, and a sidebar row's (#36309). Like the Rename dialog (UX review
 *  G15), the one name syncs the engine tab too where the session has one; False when nothing changed or it failed (the
 *  error toasted). */
export async function renameTitle(session: Session, title: string): Promise<boolean> {
  const body = renameUnifiedBody(session, title);
  if (!body?.title) return false;
  // the header and the list show the new name at once; the hub's push confirms it. Drawn on the session as the store
  // has it, as the Rename dialog does: a sidebar row can hold a list's copy of it
  upsertSession({ ...(getSession(session.machine_id, session.session_id) ?? session), title: body.title, ...(body.tab_name ? { slot_name: body.tab_name } : {}) });
  try {
    await api(`${sessionPath(session.machine_id, session.session_id)}/rename`, { method: "POST", json: body });
    if (session.assistant) void refreshAssistant().catch(() => {});
    return true;
  } catch (e) {
    // back to the old title/tab, unless something renamed it meanwhile
    const now = getSession(session.machine_id, session.session_id);
    if (!now || now.title === body.title) upsertSession({ ...(now ?? session), title: session.title, slot_name: session.slot_name });
    toast(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/** What the title's in-place field does (#5421, cindy's SessionRenameInput), in the chat's top bar and on a sidebar row
 *  (#36309), each drawing its own field, naming it "Rename" and holding its text (`value`): it takes the focus with the
 *  title selected; Enter or leaving the field (`commit`) saves, Esc (`keys`) cancels and keeps Esc from stopping the
 *  Agent. An unchanged or empty title saves nothing. */
export function useTitleEditor(session: Session, title: string, value: string, onDone: () => void) {
  const done = useRef(false);
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    input.current?.focus();
    input.current?.select();
  }, []);
  const commit = () => {
    if (done.current) return;
    done.current = true;
    onDone();
    if (value.trim() && value.trim() !== title) void renameTitle(session, value);
  };
  const keys = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return;
    if (e.key === "Enter") {
      e.preventDefault();
      commit();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      done.current = true;
      onDone();
    }
  };
  return { input, commit, keys };
}

/** The hub gives a mode call 90 seconds. Five more lets its own refusal arrive first; a lost response still ends Apply. */
const MODE_CONFIRM_MS = pastHub(90_000);

function modeChangeError(e: unknown) {
  toast(e instanceof HubTimeoutError ? t("chat-sessiondialogs.change_unconfirmed") : t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
}

/** POST …/modes with a patch, drawn at once and put back if it is refused (the error toasted). A timeout may mean the
 *  change ran but its response was lost, so it stays drawn for the session push. `latest` is the session as it is now:
 *  a pick applies the model and then the effort, and the second must build on the session the first changed. */
export async function applyModes(latest: () => Session, patch: { permission_mode?: string; effort?: string; model?: string } | QueueStep): Promise<boolean> {
  if ("queue" in patch || "cancel_queued_model" in patch) return queueModel(latest, patch);
  const base = latest();
  const before = {
    permission_mode: base.permission_mode,
    effort: base.effort,
    model: base.model,
    requested_model: base.requested_model,
    bypass_pending: base.bypass_pending,
  };
  // Full access the agent reaches only by a restart (#6476): drawn as waiting for it, in the mode it still runs in;
  // any other mode drops a restart that waits
  const restart = patch.permission_mode === BYPASS_MODE && bypassRestarts(base);
  const drawn: Partial<Session> = restart ? { ...patch, permission_mode: base.permission_mode, bypass_pending: true } : patch.permission_mode ? { ...patch, bypass_pending: undefined } : { ...patch };
  if (patch.model !== undefined && stoppedClaudeModes(base)) {
    drawn.requested_model = patch.model === "default" ? "" : patch.model;
  }
  upsertSession({ ...base, ...drawn });
  try {
    const res = await api<{ applied?: string } | undefined>(`${sessionPath(base.machine_id, base.session_id)}/modes`, { method: "POST", json: patch, timeout: MODE_CONFIRM_MS });
    if (res?.applied === "resume") {
      const settled: Partial<Session> = { ...patch, bypass_pending: undefined };
      if (patch.model !== undefined) {
        settled.requested_model = patch.model === "default" ? "" : patch.model;
      }
      upsertSession({ ...latest(), ...settled });
      toast(t("chat-sessiondialogs.saved_next_start"));
    }
    return true;
  } catch (e) {
    if (!(e instanceof HubTimeoutError)) upsertSession({ ...latest(), ...Object.fromEntries(Object.keys(drawn).map((k) => [k, before[k as keyof typeof before]])) });
    modeChangeError(e);
    return false;
  }
}

/** A model picked while the session works, kept for after its turn, or the one that waits dropped (#38181, docs/protocol/
 *  protocol.md "Queuing a model change"): drawn as pending_model at once, put back if it is refused. A session that came
 *  to rest meanwhile takes the pick at once (no `queued` in the answer): drawn as its model then. */
async function queueModel(latest: () => Session, step: QueueStep): Promise<boolean> {
  const base = latest();
  const before = base.pending_model;
  const queued = "queue" in step ? { model: step.model, ...(step.effort ? { effort: step.effort } : {}), at: new Date().toISOString() } : undefined;
  upsertSession({ ...base, pending_model: queued });
  try {
    const res = await api<{ queued?: boolean } | undefined>(`${sessionPath(base.machine_id, base.session_id)}/modes`, { method: "POST", json: step, timeout: MODE_CONFIRM_MS });
    if (queued && !res?.queued) upsertSession({ ...latest(), pending_model: undefined, model: queued.model, ...(queued.effort ? { effort: queued.effort } : {}) });
    return true;
  } catch (e) {
    if (!(e instanceof HubTimeoutError)) upsertSession({ ...latest(), pending_model: before });
    modeChangeError(e);
    return false;
  }
}

/** applyModes for one session: the composer's permission picker and model pill, the header's mode. */
export function useModeSet(session: Session) {
  const latest = useRef(session);
  latest.current = session;
  const set = (patch: { permission_mode?: string; effort?: string; model?: string } | QueueStep): Promise<boolean> => applyModes(() => latest.current, patch);
  /** POST …/modes {launcher, from, model?, effort?} (#5035): another launcher records a switch that the user's next
   *  message carries out, the session's own drops one; `from` is the launcher the pick was made against, so one made on
   *  a session that switched meanwhile is refused (`switch_stale`). The pending switch shows at once (the pill's clock)
   *  and goes back to what it was if the hub says no, with its words. `agent`: the engine a launcher of the other engine
   *  runs (#5054), drawn as the node will record it (`pending_switch.agent`); it is not sent. */
  const switchLauncher = async (step: { launcher: string; from?: string; model?: string; effort?: string }, agent?: string): Promise<boolean> => {
    const base = latest.current;
    const before = base.pending_switch;
    const pending = { launcher: step.launcher, model: step.model, effort: step.effort, ...(agent ? { agent } : {}), at: new Date().toISOString() };
    const next: Session = { ...base, pending_switch: step.launcher === sessionLauncher(base) ? undefined : pending };
    upsertSession(next);
    latest.current = next; // a step after this one builds on it before the push draws it
    try {
      await api(`${sessionPath(base.machine_id, base.session_id)}/modes`, { method: "POST", json: step, timeout: MODE_CONFIRM_MS });
      return true;
    } catch (e) {
      if (!(e instanceof HubTimeoutError)) upsertSession({ ...latest.current, pending_switch: before });
      modeChangeError(e);
      return false;
    }
  };
  return { set, latest, switchLauncher };
}

/** POST …/modes {service_tier}: Codex's speed (the Speed submenu, the model pill). Nothing is drawn ahead of it: the
 *  session's push after the agent took it owns what is shown (DESIGN_SYSTEM.md "Codex speed controls"). */
export async function setServiceTier(s: Session, tier: string): Promise<boolean> {
  try {
    await api(`${sessionPath(s.machine_id, s.session_id)}/modes`, { method: "POST", json: { service_tier: tier }, timeout: MODE_CONFIRM_MS });
    return true;
  } catch (e) {
    modeChangeError(e);
    return false;
  }
}

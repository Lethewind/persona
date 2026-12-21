import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import { api, ApiError, HubTimeoutError, sessionHistoryNotFound, sessionPath } from "../../lib/api";
import { validUserInputIndex, type UserInputIndex } from "../../lib/user-input-index";
import { endPull, pullKey, pullStopped, resumePull, startPull } from "../../lib/pull-gate";
import { onHubEvent } from "../../lib/store";

function sameStringList(a?: string[], b?: string[]): boolean {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false;
  return true;
}

function sameUserInputIndex(a: UserInputIndex, b: UserInputIndex): boolean {
  if (a === b) return true;
  if (a.total !== b.total || a.history !== b.history || Boolean(a.highlights_pending) !== Boolean(b.highlights_pending) || a.inputs.length !== b.inputs.length) {
    return false;
  }
  for (let i = 0; i < a.inputs.length; i++) {
    const x = a.inputs[i];
    const y = b.inputs[i];
    if (
      x.id !== y.id || x.seq !== y.seq || x.preview !== y.preview || x.answer !== y.answer ||
      x.attachments !== y.attachments || x.origin !== y.origin || x.changed_files !== y.changed_files ||
      !sameStringList(x.marks, y.marks)
    ) {
      return false;
    }
  }
  return true;
}

/** The computer did not read the index in its time: the hub's timeout, or the hub not answering in the page's. */
function timedOut(e: unknown): boolean {
  return e instanceof HubTimeoutError || (e instanceof ApiError && (e.code === "timeout" || e.status === 504 || e.status === 408));
}

/** Separate lightweight metadata from transcript loading; never fetch older bodies for a hover or a scroll frame. */
export function useUserInputs(mid: string, sid: string, history: string | undefined, newestInput: string | undefined, enabled: boolean, reload?: () => void, replaceEpoch?: number, highlights = false, includeBeforeClear = false) {
  // Hard scope resets clear stale indexes/previews on conversation or history rewrites.
  // Soft refreshes (timeline_highlights, assistant_starred, pending-card resolution) keep scope and
  // current index intact while revalidating so NavRail never unmounts or flashes.
  const [resetEpoch, resetScope] = useReducer((n: number) => n + 1, 0);
  const [refreshSeq, refresh] = useReducer((n: number) => n + 1, 0);
  const scope = JSON.stringify([mid, sid, history, replaceEpoch, resetEpoch, highlights, includeBeforeClear]);
  const scopeNow = useRef<string | null>(null);
  scopeNow.current = enabled ? scope : null;
  const reloadNow = useRef(reload);
  reloadNow.current = reload;
  const reloadedFor = useRef(""); // the disagreement (chat's history, index's) a read last reloaded the chat for
  const requestRefresh = useRef<(() => void) | undefined>(undefined);
  const historyChanged = useCallback(() => {
    resetScope();
    reloadNow.current?.();
  }, []);
  const [state, setState] = useState<{ scope: string; index: UserInputIndex | null } | null>(null);
  useEffect(() => {
    if (!enabled || !highlights) return;
    const offStarred = onHubEvent("assistant_starred", () => refresh());
    const offJudged = onHubEvent("timeline_highlights", (msg) => {
      if (typeof msg.conversation === "string" && msg.conversation === sid) refresh();
    });
    return () => { offStarred(); offJudged(); };
  }, [enabled, highlights, sid]);
  // Observe freshness before setting up a new scope. Its initial read already covers that render's changes.
  useEffect(() => {
    requestRefresh.current?.();
  }, [newestInput, refreshSeq]);
  // Opening the chat (or another) is a person asking: an index stopped after timeouts in a row is read again.
  useEffect(() => resumePull(pullKey("inputs", mid, sid)), [mid, sid]);
  useEffect(() => {
    if (!enabled) return;
    let alive = true;
    const ctl = new AbortController();
    let timer: number | undefined;
    let trailing = false;
    // One read of the index at a time across this tab's views of the session, and after a failure the next waits
    // longer, up to five minutes (lib/pull-gate.ts, #13677): it reads the whole transcript on the computer.
    const key = pullKey("inputs", mid, sid);
    let holding = false; // this view's read is out: it ends the gate's turn, at the latest when the view goes away
    const finish = (outcome: "ok" | "failed" | "timeout" | "aborted") => {
      if (!holding) return;
      holding = false;
      endPull(key, outcome, Date.now());
    };
    const load = async () => {
      if (!alive || scopeNow.current !== scope) return;
      window.clearTimeout(timer);
      // Stopped after timeouts in a row (lib/pull-gate.ts, #28382): no retry and no refresh until the chat is opened again.
      if (pullStopped(key)) return;
      const wait = startPull(key, Date.now());
      if (wait > 0) {
        timer = window.setTimeout(load, wait);
        return;
      }
      holding = true;
      trailing = false;
      const url = highlights
        ? `${sessionPath(mid, sid)}/items?user_inputs=1&meta_only=1&highlights=1`
        : `${sessionPath(mid, sid)}/items?user_inputs=1&meta_only=1`;
      let retry = false;
      let timeout = false;
      try {
        const index = await api<unknown>(url + (includeBeforeClear ? "&include_before_clear=1" : ""), { signal: ctl.signal });
        if (!alive) return;
        if (!validUserInputIndex(index)) throw new Error("incomplete user input index");
        if (scopeNow.current === scope) {
          if (history && index.history && index.history !== history) {
            // A complete scan can discover a historical rewrite outside the tail. Refresh bodies before accepting it,
            // once for each disagreement: when the chat still has its history after that, reading it again would only
            // repeat, and every refresh (a new input, a highlight) would reload the chat in front of its reader.
            setState({ scope, index: null });
            const pair = JSON.stringify([mid, sid, history, index.history]);
            if (reloadedFor.current !== pair) {
              reloadedFor.current = pair;
              reloadNow.current?.();
            }
          } else {
            setState((prev) => (prev && prev.scope === scope && prev.index && sameUserInputIndex(prev.index, index) ? prev : { scope, index }));
          }
        }
      } catch (e: unknown) {
        if (!alive) return;
        // A history 404 with a reason stops automatic retries. A detail-only answer may recover (#11470).
        retry = !sessionHistoryNotFound(e) || typeof e.body.reason !== "string";
        timeout = timedOut(e);
      }
      finish(timeout ? "timeout" : retry ? "failed" : "ok");
      // On failure the gate delays this read. The retry also covers any queued refresh.
      if (retry || trailing) void load();
    };
    requestRefresh.current = () => {
      if (holding) trailing = true;
      else void load();
    };
    void load();
    return () => {
      alive = false;
      requestRefresh.current = undefined;
      trailing = false;
      finish("aborted");
      ctl.abort();
      window.clearTimeout(timer);
    };
  }, [mid, sid, history, enabled, scope, highlights, includeBeforeClear]);
  return {
    scope,
    index: enabled && state?.scope === scope ? state.index : null,
    invalidated: enabled && state?.scope === scope && state.index === null,
    historyChanged,
    refresh,
  };
}

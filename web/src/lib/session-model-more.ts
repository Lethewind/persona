// What only the model panels use of lib/session-models.ts: forgetting a model ID typed before, and whether an Agent's
// engine can be switched (the engine-switch feature). lib/session-models.ts keeps the lists the model pill reads.

import { t } from "../i18n";
import { credentialOwner, errorText } from "./api";
import { isExecutionProviderId } from "./execution-id";
import { activityOf, isStoppedAgent, sessionCan } from "./format";
import { forgetCustomModel, withoutCustom } from "./launcher-model-reads";
import { canSwitchModel } from "./model-switch";
import { catalogScope, changed, forgetting, launcherKeyParts, listKey, lists, reads, sessionEngine } from "./session-models";
import type { ModelForget } from "./session-models";
import type { Session } from "./types";

/** Forgets an ID typed before (#1644): off the list at once, back where it was when the hub says no. "": done; else why not. */
export async function forgetModel(mid: string, launcher: string, id: string, purpose?: "assistant", host?: string): Promise<string> {
  if (!launcher || isExecutionProviderId(launcher)) return "";
  const scope = catalogScope(purpose);
  const sharedKey = JSON.stringify(launcherKeyParts(mid, launcher, scope));
  const pending = forgetting.get(sharedKey) ?? new Map<string, ModelForget>();
  const existing = pending.get(id);
  if (existing) return existing.promise;
  if (!lists.get(listKey(mid, launcher, purpose, scope, host))?.list) return "";
  const prefix = sharedKey.slice(0, -1) + ",";
  const keys = () => [...lists.keys()].filter((key) => key.startsWith(prefix));
  const mutation: ModelForget = {
    restore: new Map(),
    promise: Promise.resolve().then(async () => {
      try {
        if (scope.owner !== credentialOwner()) return "";
        await forgetCustomModel(mid, launcher, id, { manager: scope.manager });
        return "";
      } catch (e) {
        for (const key of keys()) {
          reads.get(key)?.hidden.delete(id);
          const now = lists.get(key);
          const restore = mutation.restore.get(key);
          if (now?.list && restore) lists.set(key, { ...now, list: restore(now.list) });
        }
        changed();
        return t("composer.forget_failed", { id, error: errorText(e) });
      } finally {
        pending.delete(id);
        if (!pending.size) forgetting.delete(sharedKey);
      }
    }),
  };
  pending.set(id, mutation);
  forgetting.set(sharedKey, pending);
  for (const key of keys()) {
    const current = lists.get(key);
    if (current?.list) {
      const removed = withoutCustom(current.list, id);
      mutation.restore.set(key, removed.restore);
      lists.set(key, { ...current, list: removed.list });
    }
    reads.get(key)?.hidden.add(id);
  }
  changed();
  return mutation.promise;
}

/** The hub moves a running Agent between Claude Code and Codex with the user's next message (#5054,
 *  docs/protocol/protocol.md). */
export const ENGINE_SWITCH_FEATURE = "engine_switch";

/** Whether `s` may move to the other engine on a hub with ENGINE_SWITCH_FEATURE: a running Claude Code Agent whose model
 *  the app switches in a terminal (as for another launcher, #5035), or a Codex Agent in a terminal (its own row: a Codex
 *  app thread or a runtime's session has a source; a runtime's Claude Code switches its model there, not its engine,
 *  #8142). The node refuses the rest (`switch_unsupported`). */
export function engineSwitchable(s: Session): boolean {
  const engine = sessionEngine(s);
  if (engine === "claude") return !s.source_kind && activityOf(s) !== "offline" && !isStoppedAgent(s) && canSwitchModel(s);
  return (engine === "codex" || engine === "agy") && !s.assistant && !s.source_kind && Boolean(s.pane_id) && sessionCan(s, "send") && activityOf(s) !== "offline";
}

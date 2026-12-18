// Clearing the main conversation's context in place (#5095, guarded by #18013): POST /assistant/main/clear stops a turn
// it is on, archives it as "Old main chat · to <date>" and carries nothing over, so the next message starts a new
// conversation with a fresh context. A running turn, waiting cards or unsent attachments first ask in the app's own
// dialog. The page stays where it is: the chat empties and the composer stays at the bottom (PersonaAssistant's Starter,
// `cleared`), where the first message starts the new one.
import { useSyncExternalStore } from "react";
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { credentialOwner, errorText } from "./api";
import type { ClearDeps } from "./clear-main-context";
import type { ComposerCommand } from "./extension-prompts";
import { chosenManager, onDefaultManager, onManagerChoice } from "./manager-choice";
import { subscribeRoute } from "./router";
import { getState, subscribe } from "./store";

export const CLEAR_MAIN_FEATURE = "assistant_main_clear";

/** Persona's /clear command describes the action offered in this conversation. */
export function mainCommands(desc = t("chat-composer.cmd_clear_desc")): ComposerCommand[] {
  return [{ word: "/clear", desc, text: "/clear" }];
}

/** A message that is the /clear command: the word alone, no pictures (anything more is words for Persona). */
export function isClearCommand(text: string, images: number): boolean {
  return images === 0 && text.trim().toLowerCase() === "/clear";
}

// ── the conversation this tab cleared, while the main one is still to start ──
// The page keeps the conversation's layout for it (an empty chat, the composer at the bottom), for the manager it was
// cleared under only. Another main conversation of that manager in the store forgets it, whether the page is open or
// not, so a later "New main chat" or another device's change shows the ordinary start page.

const NONE = { manager: "", sid: "" };
let cleared = NONE;
const listeners = new Set<() => void>();
let unwatch: (() => void) | null = null;

const currentManager = () => chosenManager() ?? "";

function setCleared(next: { manager: string; sid: string }) {
  if (cleared.manager === next.manager && cleared.sid === next.sid) return;
  cleared = next;
  if (next.sid && !unwatch) {
    unwatch = subscribe(() => {
      const main = getState().assistant?.main;
      if (main && main !== cleared.sid && currentManager() === cleared.manager) forgetMainCleared();
    });
  } else if (!next.sid && unwatch) {
    unwatch();
    unwatch = null;
  }
  listeners.forEach((l) => l());
}

/** Keeps the docked conversation layout while this tab clears or replaces main conversation `sid`. */
export function markMainCleared(sid: string, manager = currentManager()) {
  setCleared({ manager, sid });
}

export function forgetMainCleared() {
  setCleared(NONE);
}

/** Forgets the docked cleared state only when it still matches `(sid, manager)` marked by the caller. */
export function forgetMainClearedIf(sid: string, manager = currentManager()) {
  if (cleared.manager === manager && cleared.sid === sid) forgetMainCleared();
}

/** Whether this tab cleared the main conversation of `manager` (the one chosen now by default) and none started since. */
export function mainCleared(manager = currentManager()): boolean {
  return cleared.sid !== "" && cleared.manager === manager;
}

export function useMainCleared(manager: string): boolean {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => mainCleared(manager),
    () => mainCleared(manager),
  );
}

const inFlight = new Set<string>();
const busyListeners = new Set<() => void>();
// A read-only recovery action can outlive the row that started it. Track changes once per tab so
// dismissing a retry needs no per-request subscription cleanup, even after leaving and coming back.
let watchingScope = false;
let pageVersion = 0;
let managerVersion = 0;
export function mainActionScope() {
  const url = globalThis.location?.href;
  if (!watchingScope) {
    watchingScope = true;
    let lastUrl = url;
    subscribeRoute(() => {
      const next = globalThis.location?.href;
      if (next !== lastUrl) { lastUrl = next; pageVersion++; }
    });
    onManagerChoice(() => { managerVersion++; });
    onDefaultManager(() => { managerVersion++; });
  }
  const page = pageVersion;
  const manager = managerVersion;
  const owner = safeCredentialOwner();
  return {
    current: () => manager === managerVersion && safeCredentialOwner() === owner,
    samePage: () => page === pageVersion && globalThis.location?.href === url,
  };
}

function notifyBusy() {
  busyListeners.forEach((l) => l());
}

/** Clearing and replacing both archive the same main. Only one mutation may own its docked layout at a time. */
export function beginMainChange(sid: string): (() => void) | undefined {
  if (inFlight.has(sid)) return;
  inFlight.add(sid);
  notifyBusy();
  return () => { inFlight.delete(sid); notifyBusy(); };
}

/** Whether a clear-main request is currently in flight (for `sid` when provided, or any main chat). */
export function isMainClearing(sid?: string): boolean {
  return sid ? inFlight.has(sid) : inFlight.size > 0;
}

export function useMainClearing(sid?: string): boolean {
  return useSyncExternalStore(
    (l) => {
      busyListeners.add(l);
      return () => busyListeners.delete(l);
    },
    () => isMainClearing(sid),
    () => isMainClearing(sid),
  );
}

function safeCredentialOwner(): string {
  try {
    return typeof localStorage === "undefined" ? "" : credentialOwner();
  } catch {
    return "";
  }
}

/** Clears the main conversation sid (the one this device shows; another device's change since is refused, then shown).
 *  True when it is done or another one shows now, so the /clear typed is used up; false when it failed (a toast says
 *  why), so it goes back into the box. A second clear of the same one while the first is on its way does nothing. */
export async function clearMainContext(sid: string, overrides: Partial<ClearDeps> = {}): Promise<boolean> {
  const release = beginMainChange(sid);
  if (!release) return true;
  const scope = mainActionScope();
  const manager = currentManager();
  try {
    const kit = await import("./clear-main-context").catch((e: unknown) => {
      if (scope.current() && scope.samePage()) (overrides.toast ?? toast)(t("assistant-assistantchat.clear_failed", { error: errorText(e) }), "error");
    });
    if (!kit || !scope.current()) return false;
    return await kit.runClearMainContext(sid, manager, scope, overrides);
  } finally {
    release();
  }
}

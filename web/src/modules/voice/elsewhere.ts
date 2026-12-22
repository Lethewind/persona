// Calls on the owner's other devices (#21320, docs/web/web.md "Voice chat"): the manager keeps the calls going on now
// (docs/assistant/voice.md "Calls going on now"); this browser shows the ones not on it (`here` false) in the shell's
// live strip and asks before calling while one is on. Read once this module's code is in (a chat page reached its
// slots: nothing on the first screen), again on each live_calls message (only sent when the list changes), on the
// socket's hello (a message may have been missed while it was down) and when the tab comes back into view. An older hub
// has no list (404): nothing shows and it is not asked again.
import { useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, onCredentialChange } from "../../lib/api";
import type { LiveCall, LiveCalls } from "../../lib/live-calls-wire";
import { onHubEvent } from "../../lib/store";
import { t } from "../../i18n";

let elsewhere: readonly LiveCall[] = [];
let started = false;
let missing = false;
let asked = 0;
let stops: (() => void)[] = [];
const listeners = new Set<() => void>();

function set(calls: readonly LiveCall[]) {
  elsewhere = calls.filter((c) => !c.here);
  listeners.forEach((l) => l());
}

/** Reads the list again; the newest answer wins. */
export async function readCallsElsewhere(): Promise<void> {
  if (missing) return;
  const owner = credentialOwner();
  const mine = ++asked;
  try {
    const r = await api<LiveCalls>("/assistant/live-calls", { dedupe: false });
    if (mine === asked && owner === credentialOwner()) set(r.calls ?? []);
  } catch (e) {
    if (mine !== asked || owner !== credentialOwner()) return;
    if (e instanceof ApiError && e.status === 404) {
      missing = true; // a hub from before #21320
      set([]);
    }
    // anything else: keep what shows until the next message or look
  }
}

function start() {
  if (started) return;
  started = true;
  void readCallsElsewhere();
  const onVisible = () => {
    if (document.visibilityState === "visible") void readCallsElsewhere();
  };
  document.addEventListener("visibilitychange", onVisible);
  stops = [
    onHubEvent("live_calls", () => void readCallsElsewhere()),
    onHubEvent("hello", () => void readCallsElsewhere()),
    ...(typeof onCredentialChange === "function"
      ? [
          onCredentialChange(() => {
            asked++;
            missing = false;
            set([]);
          }),
        ]
      : []),
    () => document.removeEventListener("visibilitychange", onVisible),
  ];
}

// The first subscriber starts the reads (React subscribes after the render commits; a render may run twice or be
// thrown away, so it starts nothing itself). start() is idempotent.
function subscribe(l: () => void) {
  start();
  listeners.add(l);
  return () => listeners.delete(l);
}

/** The calls going on now on the owner's other devices, the oldest first. */
export function useCallsElsewhere(): readonly LiveCall[] {
  return useSyncExternalStore(subscribe, () => elsewhere, () => elsewhere);
}

/** The calls on other devices as they are now (for a click's question: an event handler, never a render). */
export function callsElsewhere(): readonly LiveCall[] {
  start();
  return elsewhere;
}

/** Asks the device `call` is on to hang up. It shows as ending at once; the list then drops it as the hub says. */
export function endCallElsewhere(call: LiveCall): Promise<void> {
  const owner = credentialOwner();
  set(elsewhere.map((c) => (c.id === call.id ? { ...c, ending: true } : c)));
  return api<unknown>(`/assistant/live-calls/${encodeURIComponent(call.id)}/end`, { method: "POST" }).then(
    () => undefined,
    () => {
      if (owner === credentialOwner()) void readCallsElsewhere();
    }, // it ended already (404) or could not be asked: show what is true
  );
}

/** The device a call is on, as the hub names it, else what it is ("your phone"). */
export function deviceLabel(call: LiveCall): string {
  const name = call.device.name?.trim();
  if (name) return name;
  switch (call.device.kind) {
    case "phone":
      return t("voice.device_phone");
    case "web":
      return t("voice.device_web");
    case "watch":
      return t("voice.device_watch");
    default:
      return t("voice.device_other");
  }
}

/** For tests: forget what was read and start afresh. */
export function resetCallsElsewhere() {
  stops.forEach((stop) => stop());
  stops = [];
  elsewhere = [];
  started = false;
  missing = false;
  asked = 0;
  listeners.clear();
}

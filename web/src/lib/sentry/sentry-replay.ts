// The Sentry SDK's session replay (docs/web/web.md "Sentry SDK"): its own lazy chunk, which lib/sentry/sentry-start.ts
// adds once the SDK runs. It records the whole session and sends it every few seconds; a replay ends after
// MAX_REPLAY_MS or 15 minutes without activity, and the next activity starts another. Every text and every input is
// masked, every image, video, audio and SVG blocked, and the attributes that can carry a name, a label, a link or an id
// are masked too. Of the app's own API requests it keeps each one's sizes, status and the headers scrub.ts lists, never a
// body; of any other request nothing but its timing. What is recorded passes scrubRecordingEvent.
// Only the app's own page is recorded: other origins' frames are not. The recorder hands the SDK its snapshots without a
// hook, so the transport scrubs each recording before it leaves (lib/sentry/scrub.ts scrubEnvelope).
// The SDK ends a replay for good when a segment could not be sent or the recording passed its limits; keepRecording
// starts another at the next activity, so a page in use is never without one.
import { addIntegration, addEventProcessor, getClient, replayIntegration } from "@sentry/react";
import { REQUEST_HEADERS, RESPONSE_HEADERS, scrubRecordingEvent, scrubReplayEvent, type Scrubbers } from "./scrub";

/** The longest one replay may be: the SDK's own ceiling. */
export const MAX_REPLAY_MS = 60 * 60_000;

/** Attributes masked as well as the text: whatever may name a person, a conversation, a file or a link. */
export const MASKED_ATTRIBUTES = [
  "title", "placeholder", "aria-label", "aria-description", "aria-valuetext", "alt", "label", "value", "name", "id", "for",
  "href", "src", "srcset", "poster", "action", "download", "data-testid", "data-id",
];

/** After the SDK ends a replay for good, the next activity starts another once this long has passed; while each one
 *  started so ends again within RESTART_SHORT_MS, the wait doubles, to at most RESTART_MOST_MS. */
export const RESTART_FIRST_MS = 30_000;
export const RESTART_SHORT_MS = 2 * 60_000;
export const RESTART_MOST_MS = 10 * 60_000;
/** The ends that need nothing from here: ours (`manual`), and an idle or a full replay's, which the SDK follows with
 *  the next itself. Any other (`sendError`, `mutationLimit`, `eventBufferOverflow`, `eventBufferError`) is for good. */
const NOT_FOR_GOOD = new Set(["manual", "sessionExpired"]);
/** The page in use: pointing, typing, scrolling, or coming back to it. */
const ACTIVITY = ["pointerdown", "keydown", "wheel", "touchstart", "visibilitychange"];

export interface KeepDeps {
  now(): number;
  /** Where the page's activity is heard (the document). */
  target: EventTarget;
  hidden(): boolean;
}

/** Starts a new replay (`start`) at the page's next activity after the SDK ended one for good (`onEnd` tells each end
 *  and its reason); returns how to stop doing so. */
export function keepRecording(start: () => void, onEnd: (end: (reason: string) => void) => () => void, deps: KeepDeps): () => void {
  let endedAt: number | null = null;
  let startedAt = deps.now();
  let ours = false;
  let wait = RESTART_FIRST_MS;
  const off = onEnd((reason) => {
    if (NOT_FOR_GOOD.has(reason) || endedAt !== null) return;
    const now = deps.now();
    wait = ours && now - startedAt < RESTART_SHORT_MS ? Math.min(wait * 2, RESTART_MOST_MS) : RESTART_FIRST_MS;
    endedAt = now;
  });
  const used = () => {
    if (endedAt === null || deps.hidden() || deps.now() - endedAt < wait) return;
    endedAt = null;
    startedAt = deps.now();
    ours = true;
    try {
      start();
    } catch {
      // the SDK did not start one: its next end, or none, decides
    }
  };
  for (const type of ACTIVITY) deps.target.addEventListener(type, used, { capture: true, passive: true });
  return () => {
    off();
    for (const type of ACTIVITY) deps.target.removeEventListener(type, used, { capture: true });
  };
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Adds the recorder; returns how to stop it for good, with nothing more sent (the SDK's close() does not stop it). */
export function addReplay(s: Scrubbers): () => void {
  addEventProcessor((event) => (event.type === "replay_event" ? scrubReplayEvent(event, s) : event));
  const replay = replayIntegration({
    maskAllText: true,
    maskAllInputs: true,
    blockAllMedia: true,
    maskAttributes: MASKED_ATTRIBUTES,
    networkDetailAllowUrls: [new RegExp(`^${escapeRegExp(s.origin + s.base)}/api/v1/(?!telemetry/|error-reports)`)],
    networkCaptureBodies: false,
    networkRequestHeaders: REQUEST_HEADERS,
    networkResponseHeaders: RESPONSE_HEADERS,
    stickySession: false,
    // uncompressed, so the transport can scrub each recording before it leaves (scrub.ts scrubEnvelope); the
    // transport gzips the whole envelope instead
    useCompression: false,
    maxReplayDuration: MAX_REPLAY_MS,
    beforeAddRecordingEvent: (event) => scrubRecordingEvent(event, s),
  });
  addIntegration(replay);
  const client = getClient();
  const keep = client
    ? keepRecording(() => replay.start(), (end) => client.on("replayEnd", (e) => end(e.reason)), {
        now: Date.now,
        target: document,
        hidden: () => document.visibilityState === "hidden",
      })
    : () => {};
  return () => {
    keep();
    void replay.stop({ flush: false }).catch(() => {});
  };
}

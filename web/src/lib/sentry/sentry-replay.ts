// The Sentry SDK's session replay (docs/web/web.md "Sentry SDK"): its own lazy chunk, which lib/sentry/sentry-start.ts
// adds once the SDK runs. It records the whole session and sends it every few seconds; a replay ends after
// MAX_REPLAY_MS or 15 minutes without activity, and the next activity starts another. Every text and every input is
// masked, every image, video, audio and SVG blocked, and the attributes that can carry a name, a label, a link or an id
// are masked too. Of the app's own API requests it keeps each one's sizes, status and the headers scrub.ts lists, never a
// body; of any other request nothing but its timing. What is recorded passes scrubRecordingEvent.
// Only the app's own page is recorded: other origins' frames are not. The recorder hands the SDK its snapshots without a
// hook, so the transport scrubs each recording before it leaves (lib/sentry/scrub.ts scrubEnvelope).
import { addIntegration, addEventProcessor, replayIntegration } from "@sentry/react";
import { REQUEST_HEADERS, RESPONSE_HEADERS, scrubRecordingEvent, scrubReplayEvent, type Scrubbers } from "./scrub";

/** The longest one replay may be: the SDK's own ceiling. */
export const MAX_REPLAY_MS = 60 * 60_000;

/** Attributes masked as well as the text: whatever may name a person, a conversation, a file or a link. */
export const MASKED_ATTRIBUTES = [
  "title", "placeholder", "aria-label", "aria-description", "aria-valuetext", "alt", "label", "value", "name", "id", "for",
  "href", "src", "srcset", "poster", "action", "download", "data-testid", "data-id",
];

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
  return () => void replay.stop({ flush: false }).catch(() => {});
}

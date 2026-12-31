// The review meeting under the presenter's pages (docs/assistant/weekly-review.md "Meeting", #19126): the times the hub
// offers as buttons, "Just the document" and "Skip this week"; once booked, the time and Change. A pick is one tap: the
// hub books (or moves) the meeting's to-do and answers the review, which replaces the one shown. Once booked, what came
// of the booked time's call (#19127): Persona calling, on the call, missed, held; and Call Me Now while no call rings or
// is on and the meeting was not held (`choice: "call"`, the iPhone's WeeklyReviewMeeting). While one rings or is on, the review is read again every
// few seconds so the bar follows the call.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { formatLocale, t } from "../../i18n";
import { credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { Button } from "../../ui/atoms";
import { parseWeeklyReviewMeetingState, type WeeklyReview, type WeeklyReviewMeeting, type WeeklyReviewMeetingPick } from "../../lib/weekly-review-wire";
import { pickMeeting } from "./api";

/** A meeting time as the owner reads it: the weekday, the date and the time, in the interface language. */
export function meetingTime(at: string): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return at;
  return new Intl.DateTimeFormat(formatLocale(), { weekday: "short", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(d);
}

/** How often the review is read again while its call rings or is on. */
const CALL_POLL_MS = 5000;

/** Persona rings, or the owner is on the call: no second call. */
function onCall(m: WeeklyReviewMeeting | undefined): boolean {
  return m?.call === "ringing" || m?.call === "answered";
}

/** Call Me Now while no call rings or is on, and not once the meeting was held (its to-do is done: the hub refuses). */
function canCallNow(m: WeeklyReviewMeeting | undefined): boolean {
  return !onCall(m) && m?.call !== "ended";
}

/** A booked meeting's line, with what came of its call. */
function bookedLead(m: WeeklyReviewMeeting, at: string): string {
  const time = meetingTime(at);
  switch (m.call) {
    case "ringing":
      return t("weekly-review.meeting_call_ringing");
    case "answered":
      return t("weekly-review.meeting_call_answered");
    case "missed":
      return t("weekly-review.meeting_call_missed", { time });
    case "ended":
      return t("weekly-review.meeting_call_ended", { time });
    default:
      return t("weekly-review.meeting_booked", { time });
  }
}

export function MeetingBar({ review, manager, onReview, onStale }: {
  review: WeeklyReview; manager?: string; onReview: (r: WeeklyReview) => void; onStale: () => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = `${owner}\0${review.id}\0${manager ?? ""}`;
  const [busyState, setBusyState] = useState<{ scope: string; key: string } | null>(null);
  const [failedState, setFailedState] = useState<{ scope: string; message: string } | null>(null);
  const [changingScope, setChangingScope] = useState<string | null>(null);
  const epochRef = useRef(0);
  const sendingRef = useRef(false);
  useEffect(() => {
    const epoch = ++epochRef.current;
    sendingRef.current = false;
    setBusyState((cur) => (cur?.scope === scope ? cur : null));
    setFailedState((cur) => (cur?.scope === scope ? cur : null));
    setChangingScope((cur) => (cur === scope ? cur : null));
    return () => {
      if (epochRef.current === epoch) epochRef.current++;
      sendingRef.current = false;
    };
  }, [scope]);
  const calling = onCall(review.meeting);
  useEffect(() => {
    if (!calling) return;
    const pollOwner = owner;
    const id = setInterval(() => {
      if (credentialOwner() === pollOwner) onStale();
    }, CALL_POLL_MS);
    return () => clearInterval(id);
  }, [calling, onStale, owner]);
  const busy = busyState?.scope === scope ? busyState.key : null;
  const failed = failedState?.scope === scope ? failedState.message : null;
  const changing = changingScope === scope;
  const m = review.meeting;
  if (!m) return null;
  const state = parseWeeklyReviewMeetingState(m.state);
  if (typeof state !== "string") return null; // a newer state: nothing this app can offer
  const slots = m.slots ?? [];
  const send = (key: string, pick: WeeklyReviewMeetingPick) => {
    if (sendingRef.current) return;
    const activeOwner = credentialOwner();
    if (activeOwner !== owner) return;
    const reviewId = review.id;
    const requestScope = scope;
    const epoch = epochRef.current;
    const current = () => epochRef.current === epoch && credentialOwner() === activeOwner;
    sendingRef.current = true;
    setBusyState({ scope: requestScope, key });
    setFailedState(null);
    pickMeeting(reviewId, pick, manager).then((r) => {
      if (!current()) return;
      onReview(r);
      setChangingScope(null);
    }, (e: unknown) => {
      if (!current()) return;
      setFailedState({ scope: requestScope, message: errorText(e) });
      onStale(); // a time taken meanwhile: read the times free now
    }).finally(() => {
      if (epochRef.current === epoch && credentialOwner() === activeOwner) {
        sendingRef.current = false;
        setBusyState((cur) => (cur?.scope === requestScope ? null : cur));
      }
    });
  };
  const picking = state !== "booked" || changing;
  const lead = state === "booked" && m.at ? bookedLead(m, m.at)
    : state === "document" ? t("weekly-review.meeting_document_lead")
    : state === "skipped" ? t("weekly-review.meeting_skipped_lead")
    : slots.length > 0 ? t("weekly-review.meeting_offer") : t("weekly-review.meeting_none");
  return (
    <section aria-label={t("weekly-review.meeting")} className="shrink-0 px-5 pb-2 sm:px-12" data-testid="weekly-review-meeting">
      <div className="mx-auto flex w-full max-w-3xl flex-wrap items-center gap-2 rounded-2xl border border-line bg-surface px-4 py-3">
        <p className="mr-1 text-meta text-ink-2">{changing ? t("weekly-review.meeting_offer") : lead}</p>
        {picking && slots.map((at) => (
          <Button key={at} size="sm" busy={busy === at} disabled={busy !== null} onClick={() => send(at, { choice: "slot", at })}>
            {meetingTime(at)}
          </Button>
        ))}
        {state === "booked" && !changing && canCallNow(m) && (
          <Button size="sm" testId="weekly-review-call-now" busy={busy === "call"} disabled={busy !== null} onClick={() => send("call", { choice: "call" })}>
            {t("weekly-review.meeting_call_now")}
          </Button>
        )}
        {state === "booked" && !changing && slots.length > 0 && (
          <Button size="sm" tone="quiet" onClick={() => setChangingScope(scope)}>{t("weekly-review.meeting_change")}</Button>
        )}
        {(state === "offered" || state === "booked") && picking && (
          <>
            <Button size="sm" tone="quiet" busy={busy === "document"} disabled={busy !== null} onClick={() => send("document", { choice: "document" })}>
              {t("weekly-review.meeting_document")}
            </Button>
            <Button size="sm" tone="quiet" busy={busy === "skip"} disabled={busy !== null} onClick={() => send("skip", { choice: "skip" })}>
              {t("weekly-review.meeting_skip")}
            </Button>
          </>
        )}
        {changing && <Button size="sm" tone="quiet" onClick={() => setChangingScope(null)}>{t("weekly-review.meeting_keep")}</Button>}
        {failed && <p role="alert" className="w-full text-meta text-red">{failed}</p>}
      </div>
    </section>
  );
}

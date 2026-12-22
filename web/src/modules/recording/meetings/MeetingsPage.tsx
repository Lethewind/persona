// The Meetings page (/meetings, docs/web/web.md "Meetings"): the iPhone's Meetings page on the web. A quick start (the
// meeting's name, where its sound comes from, who transcribes) with Start Meeting at its foot, the meeting being
// recorded while one is, and the meetings so far. A web recording transcribes on the hub only (the owner's decision):
// the page says so before the first one, and says why when the hub can't. Above it, a meeting this browser did not finish
// (a tab closed, the hub out of reach at the end) is being finished, or how that went (recorder.ts finishKeptMeetings).
// On a hub that lists meetings_join, and once the owner turns the card on in Settings › Labs › Integrations (it is an
// optional placement, `module/recording/online-meetings`, hidden until then), Online meetings follows the quick start:
// the owner's upcoming online meetings at every provider the hub has, to join now or book ahead, and the bookings
// (OnlineMeetings.tsx); the assistant joins and this browser records nothing. Otherwise, on a hub that lists
// lark_meeting_join, Sound offers a Feishu meeting as before (LarkJoin.tsx), whose card takes the quick start's place
// meanwhile.
import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { formatDate, t } from "../../../i18n";
import { api } from "../../../lib/api";
import { readSpeechSetup, setUpMeetingsSpeech, type SpeechSetup, type SpeechSetupOffer as Offer } from "../../../lib/speech-setup";
import { SpeechSetupOffer } from "../../../components/SpeechSetupOffer";
import type { KBEntry, KBList } from "../../../lib/kb";
import { navigate } from "../../../lib/router";
import { integrationHref } from "../../../lib/settings-href";
import { usePublicUIPlacements } from "../../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../../lib/viewport";
import { Button, cx, Dialog, Menu, Spinner, useMenu, useNow, type MenuItem } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { DictationWave } from "../../../views/chat/DictationWave";
import { ONLINE_MEETINGS, projectOnlineMeetings } from "../../../views/meetings/online-meetings-placements";
import { durationLabel } from "../recording-view";
import {
  bookmark, cancelStartingRecording, clearRecording, desktopMeetingTranscriptionSupported, dismissFinishing, finishingMeetings, finishKeptMeetings, meterLevel, pauseRecording, recording, startRecording, stopRecording, subscribeRecording,
  type Finishing, type MeetingSource, type MeetingTranscriptionMode, type Recording,
} from "./recorder";
import { liveClock, sourceSupport, sourceWords } from "./meeting-parts";
import { ElsewhereConfirm, ElsewhereRows, useRecordingsElsewhere, type RecordingNow } from "./Elsewhere";
import { LiveAsk, useJustMeOn } from "./LiveAsk";
import { LarkJoinCard, LarkPicker, larkPickReady, useLark, useLarkJoinOn } from "./LarkJoin";
import { joinLark, leaveLark, meetingDigits } from "./lark-join";
import { MeetingReminder } from "./MeetingReminder";
import { MeetingsExtensionSections } from "./MeetingsExtensionSections";
import { OnlineMeetings, useOnlineMeetingsShown } from "./OnlineMeetings";
import { PhotoButton, PhotoStrip, usePhotosOn } from "./LivePhotos";

const SOURCE_KEY = "persona.meetings.source";
const TRANSCRIBE_KEY = "persona.meetings.transcribe";
/** Legacy single consent key: it recorded agreement to the hub/cloud copy and stays valid for hub mode only. */
const CONSENT_KEY = "persona.meetings.consented";
/** Consent is per transcription mode: the on-device privacy copy is a different agreement from the hub one. */
const consentKeyFor = (mode: MeetingTranscriptionMode): string => `persona.meetings.consented.${mode}`;

function hasMeetingConsent(mode: MeetingTranscriptionMode): boolean {
  if (localStorage.getItem(consentKeyFor(mode)) === "1") return true;
  return mode === "hub" && localStorage.getItem(CONSENT_KEY) === "1";
}
const SOURCES: MeetingSource[] = ["mic", "tab", "screen"];
/** Where a meeting's sound comes from: this browser's (a MeetingSource), or a Feishu meeting the hub's bot joins. */
type PageSource = MeetingSource | "lark";
/** The start refusals the page words itself; any other code (a hub problem it names) reads as "could not start". */
const WORDED_FAILURES = new Set([
  "not_allowed", "speech_denied", "audio_capture", "model_unavailable", "no_audio", "not_hub", "unavailable", "upload", "failed",
]);

export function useRecording(): Recording | null {
  return useSyncExternalStore(subscribeRecording, recording, recording);
}

function storedSource(): PageSource {
  const v = localStorage.getItem(SOURCE_KEY);
  return v === "tab" || v === "screen" || v === "lark" ? v : "mic";
}

function storedTranscribeMode(deviceSupported: boolean): MeetingTranscriptionMode {
  if (!deviceSupported) return "hub";
  const v = localStorage.getItem(TRANSCRIBE_KEY);
  if (v === "hub" || v === "device") return v;
  return "device";
}

export function MeetingsPage() {
  const rec = useRecording();
  useEffect(() => void finishKeptMeetings(), []);
  const others = useRecordingsElsewhere(rec?.id);
  const live = rec && (rec.phase === "starting" || rec.phase === "recording" || rec.phase === "paused");
  // Online meetings is an optional card: hidden until the owner turns it on in Settings › Labs › Integrations
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  const placed = useMemo(() => projectOnlineMeetings(placements, phone ? "compact" : "regular"), [placements, phone]);
  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-14 shrink-0 items-center border-b border-line px-3 sm:px-4">
        <h1 className="text-card-title font-semibold text-ink">{t("recording.meet_meetings_title")}</h1>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex w-full max-w-xl flex-col gap-4 px-4 py-5">
          <FinishingNotices />
          <ElsewhereRows list={others} />
          <MeetingsExtensionSections />
          {live ? <LiveMeeting rec={rec} /> : rec && rec.phase !== "failed" ? <EndedMeeting rec={rec} /> : <QuickStart failed={rec?.phase === "failed" ? rec.error : null} others={others} />}
          {placed.shown && <OnlineMeetings data-ui-placement={ONLINE_MEETINGS} />}
          <MeetingList />
        </div>
      </div>
    </div>
  );
}

/** The meetings this browser is finishing, or finished: sending, waiting for the hub, sent, or too late (said once). */
function FinishingNotices() {
  const list = useSyncExternalStore(subscribeRecording, finishingMeetings, finishingMeetings);
  if (!list.length) return null;
  return (
    <section data-testid="meeting-finishing" className="flex flex-col gap-2">
      {list.map((f) => (
        <FinishingRow key={f.id} f={f} />
      ))}
    </section>
  );
}

function FinishingRow({ f }: { f: Finishing }) {
  const words = t(`recording.meet_kept_${f.state}`, { name: f.title || t("recording.meet_meeting_now"), duration: durationLabel(f.seconds) });
  return (
    <div data-state={f.state} role={f.state === "too_late" ? "alert" : "status"} className="flex items-center gap-2.5 rounded-card bg-surface px-3 py-2.5 text-meta text-ink shadow-card">
      <span className={cx("flex size-5 shrink-0 items-center justify-center", f.state === "sent" ? "text-green" : f.state === "too_late" ? "text-orange" : "text-ink-3")}>
        {f.state === "sending" ? <Spinner size={14} /> : <Icon name={f.state === "sent" ? "check" : f.state === "too_late" ? "warning" : "cloud"} size={15} stroke={2} />}
      </span>
      <span className="min-w-0 flex-1">{words}</span>
      {(f.state === "sent" || f.state === "too_late") && (
        <button type="button" onClick={() => dismissFinishing(f.id)} aria-label={t("recording.meet_kept_dismiss")} title={t("recording.meet_kept_dismiss")} className="flex size-7 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover">
          <Icon name="x" size={13} stroke={2.2} />
        </button>
      )}
    </div>
  );
}

function QuickStart({ failed, others }: { failed: string | null; others: RecordingNow[] }) {
  // sendSync bridge probe is synchronous IPC; memoize it per mount so typing in the title does not re-probe on every render.
  const [deviceSupported] = useState(() => desktopMeetingTranscriptionSupported());
  const [elsewhere, setElsewhere] = useState<RecordingNow | null>(null);
  const [title, setTitle] = useState("");
  const [source, setSource] = useState<PageSource>(storedSource);
  const [mode, setMode] = useState<MeetingTranscriptionMode>(() => storedTranscribeMode(deviceSupported));
  const [asking, setAsking] = useState(false);
  const [ready, setReady] = useState<boolean | null>(null);
  // What the hub recommends while it can't transcribe (#23457): its service, steps and one button.
  const [offer, setOffer] = useState<Offer | null>(null);
  const menu = useMenu();
  const transcribeMenu = useMenu();
  // while the owner has Online meetings on, a hub that joins meetings at any provider lists them there; otherwise the
  // Feishu source stays here as before
  const meetingsOn = useOnlineMeetingsShown();
  const larkOn = useLarkJoinOn() && !meetingsOn;
  const { pick, join } = useLark();
  // the Feishu meeting only while the hub's bot can join one: before the hello lists it, or once the hub said it can't,
  // this computer's sound
  const lark = source === "lark" && larkOn;
  // a picked calendar event names the meeting: the name a recording here takes, should the owner record it here after all
  const pickedTitle = pick.event?.title.trim() ?? "";
  useEffect(() => {
    if (pickedTitle) setTitle(pickedTitle);
  }, [pickedTitle]);
  const takeSetup = (s: SpeechSetup) => {
    setReady(s.meetings.ready);
    setOffer(s.meetings.offer ?? null);
  };
  useEffect(() => {
    let live = true;
    readSpeechSetup().then(
      (s) => live && takeSetup(s),
      // a hub older than the speech setup answers only whether it is ready
      () => api<{ meeting_transcription_ready?: boolean }>("/assistant").then(
        (r) => live && setReady(r.meeting_transcription_ready ?? null),
        () => {},
      ),
    );
    return () => {
      live = false;
    };
  }, []);
  const effectiveMode: MeetingTranscriptionMode = deviceSupported ? mode : "hub";
  const support = sourceSupport();
  const deviceSource: MeetingSource = source === "lark" ? "mic" : source;
  const effectiveSource: MeetingSource = effectiveMode === "device" ? "mic" : (support.ok[deviceSource] ? deviceSource : "mic");
  const start = (name = title.trim()) => {
    clearRecording();
    void startRecording(effectiveSource, name, effectiveMode);
  };
  const consented = (name?: string) => (hasMeetingConsent(effectiveMode) ? start(name) : setAsking(true));
  // another device records a meeting now: ask first, so it is not recorded twice by mistake
  const begin = (name?: string) => (others.length ? setElsewhere(others[0]) : consented(name));
  const joinNow = () => {
    const event = pick.event;
    const meeting = event ? event.meeting_no : meetingDigits(pick.number);
    if (!meeting) return;
    const password = pick.password.trim();
    void joinLark({ meeting_no: meeting, ...(password ? { password } : {}), ...(event ? { event_id: event.event_id } : {}) }, event?.title.trim() ?? "");
  };
  // the bot couldn't join: this computer's microphone records it instead, started here when nothing has to be asked
  // first (else the consent, or the hub's speech setup, is one tap away)
  const recordHere = () => {
    const name = title.trim() || (join?.title.trim() ?? "");
    leaveLark();
    setSource("mic");
    setTitle(name);
    if (!(effectiveMode === "hub" && ready === false)) begin(name);
  };
  const items: MenuItem[] = SOURCES.map((s) => {
    const deviceOnlyMic = effectiveMode === "device" && s !== "mic";
    const words = sourceWords(s, support);
    return {
      key: s,
      label: words.label,
      detail: deviceOnlyMic ? t("recording.meet_source_off_device_mode") : words.detail,
      icon: s === "mic" ? "mic" : s === "tab" ? "web" : "monitor",
      radio: true,
      checked: !lark && s === effectiveSource,
      disabled: deviceOnlyMic || !support.ok[s],
      onSelect: () => {
        setSource(s);
        localStorage.setItem(SOURCE_KEY, s);
      },
    };
  });
  if (larkOn) {
    items.push({
      key: "lark",
      label: t("recording.meet_source_lark"),
      detail: t("recording.meet_source_lark_hint"),
      icon: "video",
      radio: true,
      checked: lark,
      divider: true,
      onSelect: () => {
        setSource("lark");
        localStorage.setItem(SOURCE_KEY, "lark");
      },
    });
  }
  const transcribeItems: MenuItem[] = [
    {
      key: "device",
      label: t("recording.meet_on_device_mac"),
      detail: t("recording.meet_on_device_mac_hint"),
      icon: "mic",
      radio: true,
      checked: effectiveMode === "device",
      onSelect: () => {
        setMode("device");
        localStorage.setItem(TRANSCRIBE_KEY, "device");
      },
    },
    {
      key: "hub",
      label: t("recording.meet_on_the_hub"),
      detail: ready === false ? t("recording.meet_hub_not_ready") : t("recording.meet_on_the_hub_hint"),
      icon: "cloud",
      radio: true,
      checked: effectiveMode === "hub",
      onSelect: () => {
        setMode("hub");
        localStorage.setItem(TRANSCRIBE_KEY, "hub");
      },
    },
  ];
  const hubBlocked = !lark && effectiveMode === "hub" && ready === false;
  const setup = hubBlocked ? offer : null;
  return (
    <>
      {join ? (
        <LarkJoinCard join={join} onRecordHere={recordHere} />
      ) : (
        <section data-testid="meeting-quick-start" data-source={lark ? "lark" : effectiveSource} className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
          {/* the hub names the bot's recording itself (after the calendar event): nothing to type for a Feishu meeting */}
          {!lark && (
            <input
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              placeholder={t("recording.meet_meeting_name_placeholder")}
              aria-label={t("recording.meet_meeting_name")}
              className="h-9 rounded-control bg-field px-3 text-meta text-ink outline-none placeholder:text-ink-3"
            />
          )}
          <button type="button" data-testid="meeting-source" onClick={menu.open} aria-haspopup="menu" className="flex items-center gap-3 rounded-control px-1 py-1.5 text-left text-meta hover:bg-hover">
            <span className="w-16 shrink-0 text-ink-2">{t("recording.meet_sound")}</span>
            <Icon name={lark ? "video" : effectiveSource === "mic" ? "mic" : effectiveSource === "tab" ? "web" : "monitor"} size={15} className="shrink-0 text-ink-2" />
            <span className="min-w-0 flex-1 truncate text-ink">{lark ? t("recording.meet_source_lark") : sourceWords(effectiveSource, support).label}</span>
            <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />
          </button>
          {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} width={320} items={items} />}
          {lark ? (
            <>
              <div className="-mx-4 border-t border-line" />
              <LarkPicker />
            </>
          ) : deviceSupported ? (
            <>
              <button type="button" data-testid="meeting-transcribe-mode" onClick={transcribeMenu.open} aria-haspopup="menu" className="flex items-center gap-3 rounded-control px-1 py-1.5 text-left text-meta hover:bg-hover">
                <span className="w-16 shrink-0 text-ink-2">{t("recording.meet_transcribe")}</span>
                <span className={cx("min-w-0 flex-1 truncate", setup ? "text-ink-3" : hubBlocked ? "text-orange" : "text-ink")}>
                  {effectiveMode === "device"
                    ? t("recording.meet_on_device_mac")
                    : setup
                      ? t("speech-setup.no_service")
                      : hubBlocked
                        ? t("recording.meet_hub_not_ready")
                        : t("recording.meet_on_the_hub")}
                </span>
                <Icon name="chevronRight" size={13} stroke={2.2} className="shrink-0 text-ink-3" />
              </button>
              {transcribeMenu.anchor && <Menu anchor={transcribeMenu.anchor} onClose={transcribeMenu.close} width={340} items={transcribeItems} />}
            </>
          ) : (
            <div className="flex items-center gap-3 px-1 text-meta">
              <span className="w-16 shrink-0 text-ink-2">{t("recording.meet_transcribe")}</span>
              <span className={cx("min-w-0 flex-1 truncate", setup ? "text-ink-3" : ready === false ? "text-orange" : "text-ink")}>
                {setup ? t("speech-setup.no_service") : ready === false ? t("recording.meet_hub_not_ready") : t("recording.meet_on_the_hub")}
              </span>
            </div>
          )}
          {setup ? (
            <>
              <div className="-mx-4 border-t border-line" />
              <SpeechSetupOffer offer={setup} post={setUpMeetingsSpeech} onDone={takeSetup} />
              <Button
                tone="quiet"
                size="sm"
                testId="speech-setup-other-service"
                onClick={() => navigate(integrationHref({ kind: "list" }))}
                className="self-start"
              >
                {t("speech-setup.other_service")}
              </Button>
            </>
          ) : (
            <p className="px-1 text-label text-ink-3">
              {lark ? t("recording.meet_lark_info") : effectiveMode === "device" ? t("recording.meet_device_privacy") : t("recording.meet_hub_privacy")}
            </p>
          )}
          {failed && !lark && (
            <p role="alert" data-testid="meeting-failed" className="rounded-control bg-inset px-3 py-2 text-label text-orange">
              {t(`recording.meet_failed_${WORDED_FAILURES.has(failed) ? failed : "other"}`)}
            </p>
          )}
          {lark ? (
            <Button tone="primary" icon="video" testId="meeting-start" data-mode="lark" onClick={joinNow} disabled={!larkPickReady(pick)} className="h-10 w-full">
              {t("recording.meet_lark_join")}
            </Button>
          ) : (
            <Button tone={setup ? "secondary" : "primary"} icon="mic" testId="meeting-start" onClick={() => begin()} disabled={hubBlocked} className="h-10 w-full">
              {t("recording.meet_start_meeting")}
            </Button>
          )}
        </section>
      )}
      <ElsewhereConfirm
        other={elsewhere}
        onClose={() => setElsewhere(null)}
        onStart={() => {
          setElsewhere(null);
          consented();
        }}
      />
      <Dialog
        open={asking}
        onClose={() => setAsking(false)}
        title={t("recording.meet_consent_title")}
        width={420}
        footer={
          <>
            <Button tone="quiet" testId="meeting-consent-cancel" onClick={() => setAsking(false)}>{t("recording.meet_cancel")}</Button>
            <Button
              tone="primary"
              testId="meeting-consent-ok"
              onClick={() => {
                localStorage.setItem(consentKeyFor(effectiveMode), "1");
                // Keep the legacy key in sync for hub mode so older builds and the old check keep working.
                if (effectiveMode === "hub") localStorage.setItem(CONSENT_KEY, "1");
                setAsking(false);
                start();
              }}
            >
              {t("recording.meet_consent_ok")}
            </Button>
          </>
        }
      >
        <p className="text-meta leading-relaxed text-ink">{effectiveMode === "device" ? t("recording.meet_consent_body_device") : t("recording.meet_consent_body")}</p>
      </Dialog>
    </>
  );
}

function LiveMeeting({ rec }: { rec: Recording }) {
  const [ending, setEnding] = useState(false);
  const photosOn = usePhotosOn();
  const justMeOn = useJustMeOn();
  const shown = [...rec.lines.slice(-8), ...(rec.interim ? [{ ...rec.interim, n: -1 }] : [])];
  const paused = rec.phase === "paused";
  return (
    <section data-testid="meeting-live" data-phase={rec.phase} className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
      <div className="flex min-w-0 items-center gap-2">
        <span className={cx("size-2 shrink-0 rounded-full", paused ? "bg-ink-3" : "bg-red")} />
        <span className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">{rec.title || t("recording.meet_meeting_now")}</span>
        <span className="shrink-0 text-meta text-ink-2 tabular-nums">{liveClock(rec.seconds * 1000)}</span>
      </div>
      <div className="flex min-w-0 items-center gap-2">
        <div className="flex flex-wrap items-center gap-1.5 text-label">
          <span className="rounded-full bg-field px-2 py-0.5 text-ink-2">{sourceWords(rec.source, sourceSupport()).label}</span>
          {rec.transcription === "device" && <span className="rounded-full bg-field px-2 py-0.5 text-ink-2">{t("recording.meet_on_device_mac")}</span>}
          {rec.source !== "mic" && !rec.shared && <span className="rounded-full bg-orange-tint px-2 py-0.5 text-orange">{t("recording.meet_no_shared_sound")}</span>}
          {rec.link !== "live" && rec.phase !== "starting" && (
            <span className="rounded-full bg-orange-tint px-2 py-0.5 text-orange">
              {rec.transcription === "device" ? t("recording.meet_link_down_device") : t("recording.meet_link_down")}
            </span>
          )}
          {rec.problem && <span className="rounded-full bg-orange-tint px-2 py-0.5 text-orange">{t("recording.meet_transcription_problem")}</span>}
          {rec.error && <span className="rounded-full bg-orange-tint px-2 py-0.5 text-orange">{t("recording.meet_transcription_stopped")}</span>}
        </div>
        {/* what the microphone hears, the dictation bar's wave: a level, never a progress bar */}
        <DictationWave level={meterLevel} paused={paused || rec.phase === "starting"} />
      </div>
      <MeetingReminder rec={rec} onEnd={() => setEnding(true)} />
      <div data-testid="meeting-captions" className="flex min-h-24 flex-col gap-1.5">
        {shown.length === 0 ? (
          <p className="text-meta text-ink-3">{t("recording.meet_live_empty")}</p>
        ) : (
          shown.map((l) => (
            <p key={`${l.n ?? "c"}:${l.start}`} className={cx("flex gap-2 text-meta leading-relaxed", l.n === -1 ? "text-ink-3" : "text-ink")}>
              <span className="w-10 shrink-0 text-label text-ink-3 tabular-nums">{liveClock(l.start * 1000)}</span>
              <span className="min-w-0">{l.text}</span>
            </p>
          ))
        )}
      </div>
      {photosOn && <PhotoStrip rec={rec} />}
      {justMeOn && <LiveAsk rec={rec} />}
      <div className="flex items-center gap-2">
        <Button tone="secondary" icon="flag" testId="meeting-bookmark" onClick={bookmark} disabled={rec.phase === "starting"}>{t("recording.meet_bookmark")}</Button>
        <Button tone="secondary" icon={paused ? "play" : "pause"} testId="meeting-pause" onClick={() => pauseRecording(!paused)} disabled={rec.phase === "starting"}>
          {paused ? t("recording.meet_resume") : t("recording.meet_pause")}
        </Button>
        {photosOn && <PhotoButton rec={rec} />}
        {rec.phase === "starting" && rec.transcription === "device" ? (
          <Button tone="secondary" icon="x" testId="meeting-cancel-start" onClick={() => cancelStartingRecording()} className="ml-auto text-red">
            {t("recording.meet_cancel")}
          </Button>
        ) : (
          <Button tone="secondary" icon="stop" testId="meeting-stop" onClick={() => setEnding(true)} disabled={rec.phase === "starting"} className="ml-auto text-red">
            {t("recording.meet_stop")}
          </Button>
        )}
      </div>
      <Dialog
        open={ending}
        onClose={() => setEnding(false)}
        title={t("recording.meet_stop_title")}
        width={380}
        footer={
          <>
            <Button tone="quiet" onClick={() => setEnding(false)}>{t("recording.meet_keep_recording")}</Button>
            <Button
              tone="danger"
              testId="meeting-stop-confirm"
              onClick={() => {
                setEnding(false);
                void stopRecording();
              }}
            >
              {t("recording.meet_stop")}
            </Button>
          </>
        }
      >
        <p className="text-meta text-ink-2">{t("recording.meet_stop_body")}</p>
      </Dialog>
    </section>
  );
}

function EndedMeeting({ rec }: { rec: Recording }) {
  const done = rec.phase === "ended";
  const photosOn = usePhotosOn();
  return (
    <section data-testid="meeting-ended" className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
      <div className="text-card-title font-semibold text-ink">{rec.title || t("recording.meet_meeting_now")}</div>
      {rec.endedElsewhere && <p className="text-meta text-ink-2">{t("recording.meet_ended_elsewhere")}</p>}
      <ol className="flex flex-col gap-2 text-meta">
        <li className={cx("flex items-center gap-2", done ? "text-green" : "text-orange")}>
          <Icon name={done ? "check" : "clock"} size={14} stroke={2.2} />
          {done ? t("recording.meet_step_saved") : t("recording.meet_step_saving")}
        </li>
        <li className={cx("flex items-center gap-2", done ? "text-orange" : "text-ink-3")}>
          <Icon name="sparkles" size={14} stroke={2} />
          {t("recording.meet_step_minutes")}
        </li>
      </ol>
      {photosOn && <PhotoStrip rec={rec} />}
      <div className="flex gap-2">
        <Button tone="secondary" onClick={() => navigate(`/kb/recordings/${rec.id}`)} disabled={!done}>{t("recording.meet_open_meeting")}</Button>
        <Button tone="quiet" onClick={clearRecording} disabled={!done}>{t("recording.meet_another")}</Button>
      </div>
    </section>
  );
}

function MeetingList() {
  const [items, setItems] = useState<KBEntry[] | null>(null);
  const now = useNow(60_000, true);
  useEffect(() => {
    let live = true;
    api<KBList>("/kb/recordings").then(
      (r) => live && setItems((r.items ?? []).filter((x) => x.recording_kind === "meeting")),
      () => live && setItems([]),
    );
    return () => {
      live = false;
    };
  }, []);
  if (!items) return null;
  return (
    <section className="flex flex-col gap-1.5">
      <h2 className="px-1 text-label font-semibold text-ink-3">{t("recording.meet_all_meetings")}</h2>
      {items.length === 0 ? (
        <p className="px-1 text-meta text-ink-3">{t("recording.meet_no_meetings")}</p>
      ) : (
        <div className="flex flex-col rounded-card bg-surface p-1 shadow-card">
          {items.slice(0, 30).map((m) => (
            <button
              key={m.id}
              type="button"
              onClick={() => navigate(`/kb/recordings/${m.id}`)}
              className="flex min-w-0 items-center gap-3 rounded-control px-3 py-2 text-left hover:bg-hover"
            >
              <Icon name="users" size={15} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 truncate text-meta text-ink">{m.name}</span>
              {m.updated && <span className="shrink-0 text-label text-ink-3" title={m.updated}>{ago(now, m.updated)}</span>}
            </button>
          ))}
        </div>
      )}
    </section>
  );
}

function ago(now: number, iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "" : formatDate(d, now - d.getTime() < 6 * 864e5 ? { weekday: "short" } : { month: "short", day: "numeric" });
}

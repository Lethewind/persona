// The bar above the composer while an Agent works, as cindy's RunningStatusBar (#1963; the owner asked on 2026-11-12
// that it follow cindy, #5312). Left, a short state: in an Agent session cindy's words for what the turn is doing
// ("Thinking…", "Editing files…", "Bash running…", "Spawning a subagent…", "Compacting context…"), worked out from its
// status line and its newest steps (lib/run-step.ts); in a Persona conversation cindy's plain phases ("Thinking…",
// "Replying…", "Reading files…"), for everyday people (super rules 0 and 4). Right, how long the turn has run, in the
// work summary's format, then in an Agent session either the latest speed ("42 tok/s", lib/token-rate.ts), a button
// whose card shows the speed history, or the tokens written so far ("↓ 1.2k tok"); never both. It breathes once each
// time its words or count move (output, not just time passing); when the turn finishes it says ✓ Done for a second (a
// turn waiting on you, stopped or cut off by an error keeps its last words), then fades out. Without a status line (another agent, an older hub) it counts from when the turn started.
// Once the turn is over, background work takes over in this order: workflow, subagents, waiting commands, then working
// commands. A workflow (#3434, `background_working`) says "Background workflow · Verify · 169/185+", timed from its start
// (not the turn's leftover clock); the count stays whole on a narrow screen. A subagent still running (#5030, cindy's
// background subtasks) gets cindy's Activity mark and "Background subtasks running, still consuming model usage…" with
// no time and no tokens; cindy's "Stop all" waits for a node that can stop one (#5044). Commands that only wait (#6045,
// `background_waiting`) get a still line, timed from when the wait began, with no breath and no tokens. A real
// background command or Monitor (#7341) instead gets the working treatment: a terminal mark and "Background task", then
// the command's description or one-line command and "N more", timed only from that command's own start, with no time
// when it has none and never the turn's tokens or speed. With the hub out of reach the bar says so in front of the last
// state it knew, its clock stands still (nothing new can have arrived) and it shows no speed.
import { useCallback, useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { useSessionLive } from "../../../lib/live";
import type { RunStep } from "../../../lib/run-step";
import { useStore } from "../../../lib/store";
import { formatTokens } from "../../../lib/tokens";
import { timeOrNaN } from "../../../lib/times";
import type { Item, SessionLive } from "../../../lib/types";
import { TICKING_DURATION, workDuration } from "../../../lib/work-groups";
import { workflowCounts, type BackgroundLine, type WaitLine } from "../../../lib/workflow-reads";
import { stalledText } from "../../../lib/background-work";
import { stateName } from "../../../lib/state-labels";
import { cx, ShimmerBand, useNow } from "../../../ui/atoms";
import { Icon, type IconName } from "../../../ui/icons";
import { FADE_OUT_MS, LINGER_MS, useBreath, useCountUp } from "../../../ui/motion";
import { Rolling } from "../../../ui/Rolling";
import "../../../ui/stream/stream.css";
import { t } from "../../../i18n";
import { retryWords, statusWords } from "../../chat/running-status-words";
import { formatBackgroundWhat } from "../../chat/background-what";
export { statusWords, formatBackgroundWhat };

// The speed (its history, the button and its card) loads once an Agent's turn runs (or opt-in Assistant TPS is on),
// off the chat's first screen: a speed shows only once one is measured, seconds in, and until then the time and the
// tokens stand as they are.
type SpeedModule = Pick<typeof import("../../chat/RunningSpeedCard"), "RunningSpeed" | "resolveSettledSpeed">;
let speedModule: SpeedModule | undefined;
const loadSpeed = () => import("../../chat/RunningSpeedCard").then((m) => (speedModule = { RunningSpeed: m.RunningSpeed, resolveSettledSpeed: m.resolveSettledSpeed }));

function useSpeedModule(want: boolean): SpeedModule | undefined {
  const [, loaded] = useState(0);
  useEffect(() => {
    // a chunk that fails to load leaves the time and the tokens; the next turn tries again
    if (want && !speedModule) loadSpeed().then(() => loaded((n) => n + 1), () => {});
  }, [want]);
  return speedModule;
}

/** The tick in the bar's time ("1m 5s"): the work summary's format with cindy's status bar options. */
const elapsedText = (seconds: number) => workDuration(seconds * 1000, TICKING_DURATION);

export interface RunningStatusProps {
  working: boolean;
  /** Once it is not working: the turn finished (ChatView turnDone), so the bar says ✓ Done; otherwise its last words. */
  done?: boolean;
  /** Claude Code took the message back before answering it (#24231): there is no turn to linger over. The bar goes at
   *  once instead of keeping its last words for a second, so nothing says "Thinking" over a message the chat dropped. */
  withdrawn?: boolean;
  startedAt?: string;
  /** Whether the dock owns the foreground clock. Background work has its own clock. */
  clock?: boolean;
  /** The Persona conversation: plain words and the time, no tokens and no speed unless `showSpeed` is enabled. */
  plain?: boolean;
  /** Opt-in Assistant token speed (#26174): keeps plain status words while surfacing live & latest-turn tok/s and speed details. */
  showSpeed?: boolean;
  /** Transcript items used to fall back to latest-turn tok/s when `showSpeed` is enabled (#26174). */
  items?: readonly Item[];
  /** What the turn is doing, from its newest steps (ChatView, lib/run-step.ts). */
  step?: RunStep;
  background?: BackgroundLine | null;
  subtasks?: boolean;
  /** A real background command after the turn, with its own optional start (#7341). */
  command?: WaitLine | null;
  /** The in-stream live WorkGroup capsule currently owns the foreground status verb, so omit the duplicate left verb. */
  hideForegroundVerb?: boolean;
  /** The dock owns interruption for an active injected round on every viewport. */
  backgroundRound?: boolean;
  onStop?: () => void;
  stopping?: boolean;
  /** Whether the bar is drawn: while it is, the chat puts what moves the reader (the plan's pill, Jump to bottom) on
   *  its row, at its start (the owner, 2026-12-02: one row instead of a row of pills and a pill over the chat). */
  onShown?: (shown: boolean) => void;
}

export function RunningStatusBar({ mid, sid, wait, ...props }: RunningStatusProps & { mid: string; sid: string; wait?: WaitLine | null }) {
  const live = useSessionLive(mid, sid);
  const offline = useStore((s) => s.conn !== "online");
  const speedKey = `${mid}/${sid}`;
  if (wait && props.working) return <WaitingRow onShown={props.onShown}><WaitingView wait={wait} offline={offline} /></WaitingRow>;
  return <RunningStatusView key={speedKey} {...props} live={live} offline={offline} speedKey={speedKey} />;
}

/** The still line of a wait is always drawn. */
function WaitingRow({ onShown, children }: { onShown?: (shown: boolean) => void; children: ReactNode }) {
  useEffect(() => {
    onShown?.(true);
    return () => onShown?.(false);
  }, [onShown]);
  return children;
}

/** In front of the last state the bar knows, while the hub is out of reach. */
function Disconnected({ sep = true }: { sep?: boolean }) {
  return <span className="shrink-0 text-ink-3" data-running-offline>{t("chat-runningstatusbar.disconnected")}{sep ? " ·" : ""}</span>;
}

/** The bar of an agent that only waits in the background (#6045): still, timed from when it began. */
export function WaitingView({ wait, offline }: { wait: WaitLine; offline?: boolean }) {
  const now = useNow(1000, !offline);
  const since = timeOrNaN(wait.since);
  // what it waits on: the header's title line says the state ("Waiting in the background"), once (#3956); the state's name
  // only stands in when the wait has no words of its own
  const words = [wait.what || stateName("bg_waiting"), wait.more > 0 ? t("chat-runningstatusbar.more_waits", { count: wait.more }) : ""].filter(Boolean).join(" · ");
  return (
    <div data-running-status="on" data-running-background="waiting" className="flex select-none items-center justify-between gap-3 px-2 py-1.5 text-[13px] font-medium">
      <div className="flex min-w-0 items-center gap-1.5 text-ink-2">
        <Icon name="clock" size={14} className="shrink-0 -translate-y-px text-accent-ink" />
        {offline && <Disconnected />}
        <span className="truncate" data-running-verb>{words}</span>
      </div>
      {Number.isFinite(since) && <span className="shrink-0 whitespace-nowrap text-ink-3 tabular-nums" data-running-elapsed>{elapsedText(Math.max(0, Math.floor((now - since) / 1000)))}</span>}
    </div>
  );
}

/** Whether the bar speaks of the background workflow: the hub says the turn is over, or (a hub from before
 *  background_working) a workflow runs and no turn of the agent's own shows: no status line, no live work line
 *  ticking in the chat (`clock`) and no call it waits on (a subagent launched in the foreground, say). */
function inBackground(background: BackgroundLine | null | undefined, live: SessionLive | null, clock: boolean, step: RunStep | undefined): background is BackgroundLine {
  return Boolean(background && (!background.guessed || (!live?.retry_error && clock && !(live?.verb || live?.thinking) && step?.kind !== "tool")));
}

/** The words for it: "Background workflow · Verify · 169/185+ · 1 more". Only the words before the count shrink (the
 *  name for it first, then the phase), so a narrow bar keeps the count and the other runs whole. */
function BackgroundWords({ line }: { line: BackgroundLine }) {
  const w = line.run;
  return (
    <span className="flex min-w-0 items-center whitespace-pre tabular-nums" data-running-verb>
      <span className="min-w-0 truncate">{t("chat-runningstatusbar.background_workflow")}</span>
      {/* not `truncate`: its nowrap would drop the space the piece starts with */}
      {w.phase && <span className="max-w-[40%] shrink-0 overflow-hidden text-ellipsis">{` · ${w.phase}`}</span>}
      <span className="shrink-0" data-running-counts>
        {" · "}
        <Rolling value={workflowCounts(w)} />
      </span>
      {line.more > 0 && <span className="shrink-0" data-running-more>{` · ${t("chat-runningstatusbar.more_workflows", { count: line.more })}`}</span>}
    </span>
  );
}

function BackgroundCommandWords({ line, now }: { line: WaitLine; now: number }) {
  const stalled = stalledText(line.stalled, now);
  const what = line.what ? formatBackgroundWhat(line.what) : "";
  return (
    <span className="flex min-w-0 items-center whitespace-pre" data-running-verb>
      <span className="shrink-0">{t("chat-runningstatusbar.background_task")}</span>
      {what && (
        <>
          <span className="shrink-0" data-running-command-separator>{` · `}</span>
          <span className="min-w-0 truncate">{what}</span>
        </>
      )}
      {line.more > 0 && <span className="shrink-0">{` · ${t("chat-runningstatusbar.more_waits", { count: line.more })}`}</span>}
      {stalled && <span className="min-w-0 truncate font-normal text-ink-3" data-running-stalled title={t("lib-state-labels.bg_stalled_hint")}>{` · ${stalled}`}</span>}
    </span>
  );
}

type Phase = "on" | "linger" | "fading" | "off";

/** The bar for a given status line (RunningStatusBar subscribes; tests render this). `speedKey`: the conversation its
 *  speed history is kept for while the page is open. */
export function RunningStatusView({ live, working, done: finished, withdrawn, startedAt, clock = true, plain, showSpeed, items, step, background, subtasks, command, hideForegroundVerb, backgroundRound, onStop, stopping, onShown, offline, speedKey = "" }: RunningStatusProps & { live: SessionLive | null; offline?: boolean; speedKey?: string }) {
  const phase = usePhase(working, withdrawn, speedKey);
  const [pinned, setPinned] = useState(false);
  const prevSpeedKey = useRef(speedKey);
  const sessionSwitched = prevSpeedKey.current !== speedKey;
  if (sessionSwitched) prevSpeedKey.current = speedKey;
  // after the turn: what it last said, while it lingers and fades. Its status line goes a moment before the turn ends,
  // so the last one of this turn stays for that (not one from a turn before, nor from another conversation)
  const last = useRef({ live, background, clock, subtasks, command, step });
  const wasWorking = useRef(working);
  if (sessionSwitched) {
    last.current = { live, background, clock, subtasks, command, step };
  } else if (working) {
    last.current = { live: live ?? (wasWorking.current ? last.current.live : null), background, clock, subtasks, command, step };
  }
  wasWorking.current = working;
  const kept = working ? { live, background, clock, subtasks, command, step } : last.current;
  const shown = kept.live;
  // Retry text is transient: never resurrect it from `last` after a null, normal-work or turn-end update.
  const retryText = working ? retryWords(live) : null;
  const retry = retryText && live?.retry_error ? { error: live.retry_error, words: retryText } : null;
  const bg = retry || backgroundRound ? null : kept.background;
  const behind = inBackground(bg, shown, kept.clock, kept.step);
  // the turn is over and background subagents run on: neither the turn's time nor its tokens say anything of them
  const usage = !retry && !backgroundRound && Boolean(kept.subtasks);
  // a real background command has its own optional clock; there is no turn-clock or mount-time fallback for it
  const task = retry || backgroundRound ? null : kept.command;
  const commandStart = timeOrNaN(task?.since);
  // The hub can serialize Go's zero time as 0001-01-01: that is an absent start, not a gigantic elapsed time.
  const commandTimed = Number.isFinite(commandStart) && commandStart > 0;
  // the turn's own work, measured: an Agent's (or an Assistant chat with opt-in TPS enabled), not background work's
  const own = (!plain || Boolean(showSpeed)) && !behind && !usage && !task;
  const persistLatestSpeed = Boolean(plain && showSpeed) && !behind && !usage && !task && !backgroundRound;
  const now = useNow(task?.stalled && !commandTimed ? 60_000 : 1000, phase === "on" && !backgroundRound && !offline && !usage && (!task || commandTimed || Boolean(task.stalled)));
  // from the run's start; a run that does not say when it started, from the turn's (not from when the bar appeared).
  // After the turn it stays as it last was (cindy): the turn's start and its status line are gone by then.
  const counted = useElapsed(behind || task ? null : shown, behind ? (bg.since ?? startedAt) : task ? undefined : startedAt, now);
  const commandCounted = task && commandTimed ? Math.max(0, Math.floor((now - commandStart) / 1000)) : 0;
  const visibleCounted = task ? commandCounted : counted;
  const lastElapsed = useRef(visibleCounted);
  if (working || sessionSwitched) lastElapsed.current = visibleCounted;
  const elapsed = working ? visibleCounted : lastElapsed.current;
  const done = !working && Boolean(finished) && !behind && !usage && !task;
  const state = statusWords(shown, kept.step, plain);
  const commandWords = task ? [t("chat-runningstatusbar.background_task"), task.what ? formatBackgroundWhat(task.what) : "", task.more > 0 ? t("chat-runningstatusbar.more_waits", { count: task.more }) : ""].filter(Boolean).join(" · ") : "";
  const words = retry ? retry.words : behind ? "" : usage ? t("chat-runningstatusbar.background_subtasks") : task ? commandWords : done ? t("chat-runningstatusbar.done") : backgroundRound ? t("chat-lines.supervision_running") : state.text;
  const stopLabel = t(stopping ? "chat-composer.stopping" : "chat-runningstatusbar.interrupt");
  const compacting = !retry && !backgroundRound && !behind && !usage && !task && !done && state.compacting;
  const breath = useBreath(useMoves(`${words}\n${shown?.tokens_down ?? ""}`), phase === "on");
  const onPinned = useCallback((p: boolean) => setPinned(p), []);
  const speedMod = useSpeedModule((working && own) || persistLatestSpeed);
  const SpeedView = speedMod?.RunningSpeed;
  const settled = persistLatestSpeed && !working && !offline && !withdrawn && speedMod
    ? speedMod.resolveSettledSpeed(speedKey, items, shown?.tokens_down, elapsed)
    : null;
  const settledOnly = Boolean(settled && (phase === "off" || (plain && showSpeed && hideForegroundVerb && !working)));
  const count = own && shown?.tokens_down ? <RunningTokenCount tokens={shown.tokens_down} /> : null;
  const time = !backgroundRound && !settledOnly && (!working || kept.clock || behind || task) ? <span data-running-elapsed>{elapsedText(elapsed)}</span> : null;
  const hideLeft = settledOnly || Boolean(hideForegroundVerb && working && !retry && !offline && !done && !behind && !usage && !task && !compacting);
  // The dock needs no metrics card when the in-stream clock has taken over and there are no tokens or settled speed to show.
  const cardless = (!time && !count && !settled) || (Boolean(usage || (task && !commandTimed)) && !(working && onStop));
  const emptyAssistantTurn = Boolean(plain && showSpeed && hideLeft && cardless && !(working && onStop) && !pinned);
  const drawn = !emptyAssistantTurn && (phase !== "off" || pinned || Boolean(settled));
  useEffect(() => {
    onShown?.(drawn);
  }, [drawn, onShown]);
  useEffect(() => () => onShown?.(false), [onShown]);
  // a card pinned open (or settled latest-turn speed in opt-in Assistant mode) keeps its button after the turn
  if (!drawn) return null;
  const hidden = phase === "off" && !settledOnly;
  // each side fades on its own: a pinned card's button or settled latest-turn speed pill stays as it is
  const fade: CSSProperties | undefined = hidden ? undefined : { opacity: phase === "fading" ? 0 : 1, transition: `opacity ${FADE_OUT_MS}ms ease-out` };
  const cardFade: CSSProperties | undefined = pinned || settledOnly ? undefined : fade;
  const icon: IconName = retry ? "retry" : behind ? "workflow" : usage ? "activity" : task ? "terminal" : done ? "check" : compacting ? "layers" : "sparkles";
  const shimmer = !retry && phase === "on" && !done;
  const iconTone = retry ? "text-status-working" : behind ? "text-ai" : "text-accent-ink";
  const offlineOnly = Boolean(hideForegroundVerb && working && offline && !retry && !done && !behind && !usage && !task && !compacting);
  const settledElapsedText = elapsedText(settled?.elapsedSeconds ?? elapsed);
  return (
    <div
      data-running-status={settledOnly && phase === "off" ? "settled" : phase}
      data-running-background={behind ? "workflow" : usage ? "subtasks" : task ? "command" : undefined}
      className={`flex select-none items-center ${hideLeft ? "justify-end" : "justify-between"} gap-3 px-2 py-1.5 text-[13px] font-medium`}
    >
      {!hideLeft && (
        <div
          onAnimationEnd={done ? undefined : breath.ended}
          aria-hidden={hidden || undefined}
          className={`flex min-w-0 items-center gap-1.5 ${retry ? "text-orange" : "text-ink-2"} ${hidden ? "invisible" : done ? "status-done" : breath.cycle ? "status-breath" : ""}`}
          data-running-done={done || undefined}
          style={breath.cycle && !done && !hidden && !(breath.cycle % 2) ? { ...fade, animationName: "status-breath-again" } : fade}
        >
          <Icon name={icon} size={14} stroke={done ? 2.5 : undefined} className={`shrink-0 ${iconTone} ${done ? "" : "-translate-y-px"}`} />
          {offline && <Disconnected sep={!offlineOnly} />}
          {offlineOnly ? null : behind ? <BackgroundWords line={bg} /> : task ? <BackgroundCommandWords line={task} now={now} />
            : <span className={shimmer ? "chat-shimmer truncate" : "truncate"} data-running-verb title={plain ? undefined : retry?.error}>{words}{shimmer && <ShimmerBand text={words} />}</span>}
        </div>
      )}
      {/* the time and Interrupt on a card of their own: the row's controls, apart from what moves the reader (2026-12-02) */}
      <div
        data-status-card={cardless ? undefined : ""}
        className={cx(
          "flex shrink-0 items-center gap-1.5 whitespace-nowrap text-ink-3 tabular-nums",
          !cardless && "rounded-full border border-line bg-surface py-0.5 px-2.5",
          // Reserve the speed button's height including the card's padding and border.
          !cardless && own && "min-h-7.5",
        )}
        style={cardFade}
      >
        {usage || (task && !commandTimed) ? null : own && SpeedView ? (
          <SpeedView speedKey={speedKey} turn={startedAt} live={shown} working={working} paused={kept.step?.kind === "tool"} offline={offline} now={now} elapsed={settledOnly ? settledElapsedText : elapsedText(elapsed)} time={time} count={count} settled={settled} onPinned={onPinned} />
        ) : (
          <>
            {time}
            {time && count && <span aria-hidden>·</span>}
            {count}
          </>
        )}
        {working && onStop && (
          <button
            type="button"
            onClick={onStop}
            aria-label={stopLabel}
            title={stopping ? stopLabel : t("chat-runningstatusbar.interrupt_hint")}
            disabled={stopping}
            className={cx("ml-1 items-center gap-1 rounded-full px-1.5 py-0.5 text-label font-medium text-ink-2 transition-colors enabled:hover:bg-hover enabled:hover:text-ink disabled:opacity-60",
              backgroundRound ? "touch-hit inline-flex" : "hidden sm:inline-flex")}
            // inside the card: no frame of its own, hugging the card's end
            style={{ marginRight: -6 }}
          >
            <span>{stopLabel}</span>
            <kbd className={cx("rounded-[4px] bg-inset px-1 py-px font-mono text-submeta leading-tight text-ink-3", backgroundRound && "hidden sm:inline")}>Esc</kbd>
          </button>
        )}
      </div>
    </div>
  );
}

/** Only a visible count schedules frames. When speed takes over, this component unmounts and cancels its frame. */
function RunningTokenCount({ tokens }: { tokens: number }) {
  const count = useCountUp(tokens);
  return (
    <>
      <Icon name="arrowDown" size={13} className="shrink-0" />
      <span data-running-tokens>{t("chat-runningstatusbar.token_count", { tokens: formatTokens(count) })}</span>
    </>
  );
}

/** A number that goes up each time `key` changes: what the bar breathes on (cindy: its words or its count moved). */
function useMoves(key: string): number {
  const moves = useRef({ key, n: 0 });
  if (moves.current.key !== key) moves.current = { key, n: moves.current.n + 1 };
  return moves.current.n;
}

/** on while working; after it, a second as it was, then the fade, then gone. A withdrawn turn skips all of that: there
 *  is nothing left of it to show. */
function usePhase(working: boolean, withdrawn?: boolean, speedKey = ""): Phase {
  const [phase, setPhase] = useState<Phase>(working ? "on" : "off");
  const prevKey = useRef(speedKey);
  const switched = prevKey.current !== speedKey;
  if (switched) prevKey.current = speedKey;
  useEffect(() => {
    if (working) {
      setPhase("on");
      return;
    }
    if (withdrawn || switched) {
      setPhase("off");
      return;
    }
    if (phase === "off") return;
    const a = window.setTimeout(() => setPhase("fading"), LINGER_MS);
    const b = window.setTimeout(() => setPhase("off"), LINGER_MS + FADE_OUT_MS);
    return () => {
      clearTimeout(a);
      clearTimeout(b);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [working, withdrawn, speedKey]);
  if ((withdrawn || switched) && !working) return "off";
  return working ? "on" : phase === "on" ? "linger" : phase;
}

/**
 * Seconds the turn has run: the status line's count, going on locally between its updates (about one a second);
 * without one, from `startedAt` (or from when the bar appeared).
 */
function useElapsed(live: SessionLive | null, startedAt: string | undefined, now: number): number {
  const base = useRef<{ s: number; at: number } | null>(null);
  const mounted = useRef(Date.now());
  if (live?.elapsed_s === undefined) base.current = null;
  else if (base.current?.s !== live.elapsed_s) base.current = { s: live.elapsed_s, at: Date.now() };
  if (base.current) return base.current.s + Math.max(0, Math.floor((now - base.current.at) / 1000));
  const from = timeOrNaN(startedAt);
  return Math.max(0, Math.floor((now - (Number.isNaN(from) ? mounted.current : from)) / 1000));
}

import type { CSSProperties } from "react";
import { stateColor } from "../lib/format";
import { FOLDED_ORDER, type FoldedCounts } from "../lib/folded-counts";
import { t } from "../i18n";
import { BUSY_MOTION } from "../lib/busy-motion";
import { Icon } from "./icons";
import type { StatusMarkState } from "../lib/types";
import { STATE_LABEL, stateCount, stateName } from "../lib/state-labels";

/** How a state is drawn (#3559, after Moshi). The shapes differ, so a state never rests on color alone:
 *  - arc: working (foreground turn), a short arc that turns;
 *  - bg: working only in the background (background commands or subtasks while the latest turn is done), a neutral
 *    activity pulse icon that gently breathes;
 *  - alert: needs you, a glowing dot with a thin ring around it;
 *  - glow: done and not seen, a glowing dot;
 *  - dot: idle or unknown, a plain dot; seen and awaiting the user's reply (Awaiting Reply, #5096), or done before
 *    anybody looked (Just finished, #9751), a plain dot in the unread tint, between the glowing unread dot and the grey
 *    seen one;
 *  - ring: offline, a hollow ring;
 *  - wait: working, but only waiting on background commands (#6045): a clock in the faded working color, the same clock
 *    as the chat's running bar says it with. */
export type MarkShape = "arc" | "bg" | "alert" | "glow" | "dot" | "ring" | "wait";

const SHAPE: Record<StatusMarkState, MarkShape> = { done: "glow", error: "alert", working: "arc", needs_you: "alert", unread: "glow", idle: "dot", unknown: "dot", offline: "ring" };

/** The shape and the color token a state is drawn with. */
export function markOf(state: StatusMarkState): { shape: MarkShape; color: string } {
  return { shape: SHAPE[state], color: stateColor(state) };
}

/** The one place an agent's state is drawn: sidebar rows, the session header, the terminal tree, the palette, pane
 *  tabs, subagent cards. Sizes, glow and the arc's speed are tokens (styles.css, "status marks"); `sm` is for the
 *  dense rows. Reduced motion slows the arc (the busy-motion class, lib/busy-motion.ts), it does not stop it. */
export function StatusMark({ state, size = "md", label = true, awaiting = false, finished = false, waiting = false, starting = false, background = false, neutral = false, title }: { state: StatusMarkState; size?: "sm" | "md"; label?: boolean; /** Seen and awaiting the user's reply (lib/agent-groups.ts awaitsReply); only drawn on an idle state. */ awaiting?: boolean; /** Just finished (lib/agent-groups.ts justFinished); only drawn on an idle state. */ finished?: boolean; /** Working only because background commands wait (lib/format.ts backgroundWaiting); only drawn on a working state. */ waiting?: boolean; /** A dispatched subtask is starting its agent (hollow orange ring); only drawn on a working state. */ starting?: boolean; /** Working only in the background (latest turn finished while background tasks/subtasks run); draws a neutral breathing activity pulse. */ background?: boolean; /** Background work that is not asking anything (scheme A): neutral ink instead of the warm working color. */ neutral?: boolean; /** Optional hover explanation for the mark (used by waiting clocks to name the command or supervised task). */ title?: string }) {
  const reply = awaiting && state === "idle";
  const done = finished && state === "idle" && !reply;
  const start = starting && state === "working" && !waiting;
  const bgWait = waiting && state === "working";
  const bgRun = background && state === "working" && !waiting && !starting;
  const { shape, color } = reply || done
    ? { shape: "dot" as const, color: stateColor("unread") }
    : bgWait
      ? { shape: "wait" as const, color: "var(--status-waiting)" }
      : start
        ? { shape: "ring" as const, color: neutral ? "var(--ink-2)" : stateColor("working") }
        : bgRun
          ? { shape: "bg" as const, color: "var(--ink-2)" }
          : neutral && state === "working"
            ? { shape: "arc" as const, color: "var(--ink-2)" }
            : markOf(state);
  const style = { "--mark-color": color, ...(neutral && { color }) } as CSSProperties;
  const name = reply ? stateName("awaits_reply") : done ? stateName("just_finished") : bgWait ? stateName("bg_waiting") : start ? t("sidebar.subtask_starting") : bgRun ? stateName("background") : STATE_LABEL[state];
  const waitTitle = bgWait ? (title?.trim() || name) : undefined;
  const a11y = label ? ({ role: "img", "aria-label": waitTitle ?? name } as const) : ({ "aria-hidden": true } as const);
  if (shape === "wait") {
    return (
      <span {...a11y} title={label ? waitTitle : undefined} className="status-mark" data-shape={shape} data-state="bg_waiting" data-size={size} style={style}>
        <Icon name="clock" stroke={2.2} />
      </span>
    );
  }
  if (shape === "bg") {
    return (
      <span {...a11y} className="status-mark" data-shape={shape} data-state="bg_working" data-size={size} style={style}>
        <Icon name="activity" stroke={2.2} />
      </span>
    );
  }
  if (shape === "arc") {
    // Moshi's loader: a circle drawn as 28 of 100 units, round caps, turning once in 0.9 s.
    return (
      <svg {...a11y} className={`status-mark ${BUSY_MOTION}`} data-shape={shape} data-state={state} data-size={size} style={style} viewBox="0 0 18 18">
        <circle cx="9" cy="9" r="7.5" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" pathLength={100} strokeDasharray="28 72" />
      </svg>
    );
  }
  return <span {...a11y} className="status-mark" data-shape={shape} data-state={reply ? "awaits_reply" : done ? "just_finished" : start ? "starting" : state} data-size={size} style={style} />;
}

/** The working arc that orbits a circular Persona avatar (`circle`) or a concentric rounded-square RPG tile (`tile`).
 *  When `background` is true (foreground turn finished, only background tasks/subtasks running), draws a calm neutral
 *  breathing ring instead of the warm foreground spinning arc. */
export function PersonaProgressOrbit({ shape = "circle", size, background = false }: { shape?: "circle" | "tile"; size?: 22 | 24; background?: boolean }) {
  if (shape === "tile") {
    const box = size ?? 24;
    if (background) {
      return (
        <span
          aria-hidden
          data-persona-orbit
          data-orbit-shape="tile"
          className="status-mark sidebar-persona-orbit"
          data-shape="bg"
          data-state="bg_working"
          style={{ "--sidebar-tile-orbit": `${box}px`, "--mark-color": "var(--ink-2)" } as CSSProperties}
        />
      );
    }
    return (
      <span
        aria-hidden
        data-persona-orbit
        data-orbit-shape="tile"
        className="status-mark sidebar-persona-orbit"
        data-shape="arc"
        data-state="working"
        style={{ "--sidebar-tile-orbit": `${box}px` } as CSSProperties}
      >
        <span className={`sidebar-tile-orbit-track ${BUSY_MOTION}`} />
      </span>
    );
  }
  if (background) {
    return (
      <svg
        aria-hidden
        data-persona-orbit
        className="status-mark sidebar-persona-orbit"
        data-shape="bg"
        data-state="bg_working"
        style={{ "--mark-color": "var(--ink-2)" } as CSSProperties}
        viewBox="0 0 22 22"
      >
        <circle cx="11" cy="11" r="10.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
      </svg>
    );
  }
  return (
    <svg aria-hidden data-persona-orbit className={`status-mark sidebar-persona-orbit ${BUSY_MOTION}`} data-shape="arc" data-state="working" viewBox="0 0 22 22">
      <circle cx="11" cy="11" r="10.25" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" pathLength={100} strokeDasharray="28 72" />
    </svg>
  );
}

/** What a folded group still shows of its agents: a mark and a monospace count for each of needs you, working and done,
 *  needs you first. Spoken as one phrase; the marks and numbers themselves are hidden from a screen reader. `chats`:
 *  the group holds Persona chats, not agents (the sidebar's Persona chats and Recent, #13425), and the phrase says so. */
export function StateTally({ counts, className, chats = false, rest = 0 }: { counts: FoldedCounts; className?: string; chats?: boolean; /** The others (idle, offline), a grey mark and number after the states, as the phone's group headings end. */ rest?: number }) {
  const shown = FOLDED_ORDER.filter((k) => counts[k.key] > 0);
  if (!shown.length) return null;
  const list = shown.map((k) => stateCount(k.key, counts[k.key])).join(t("sidebar.list_separator"));
  const label = chats ? t("sidebar.folded_chats", { list }) : t("sidebar.folded_states", { list });
  return (
    <span title={label} className={className ? `state-tally ${className}` : "state-tally"} data-testid="state-tally">
      <span className="sr-only">{label}</span>
      {shown.map((k) => (
        <span key={k.key} aria-hidden data-state={"waiting" in k && k.waiting ? "bg_waiting" : k.state}>
          <StatusMark state={k.state} size="sm" label={false} waiting={"waiting" in k && k.waiting} />
          {counts[k.key]}
        </span>
      ))}
      {rest > 0 && (
        <span aria-hidden data-state="idle">
          <StatusMark state="idle" size="sm" label={false} />
          {rest}
        </span>
      )}
    </span>
  );
}

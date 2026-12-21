// The reads only the background panel, a background command's detail and the subagent cards draw: a /loop's task, a
// background task's title, status and duration, a subagent's end and summary, a model chip's label. lib/tasks.ts keeps
// what the chat's rows read; this loads with those lazy chunks.

import { t } from "../i18n";
import { isLaunchReceipt } from "./tasks";
import type { BackgroundTask, Item, LoopInfo, Subagent } from "./types";
import type { AgentStatus } from "./work-groups";

/** The task, without the "/loop" command word. */
export function loopTask(loop: LoopInfo): string {
  const p = (loop.prompt ?? "").trim();
  return p.startsWith("/loop") ? p.slice(5).trim() : p;
}

/** A background task in one line: the description Claude gave, else the command. */
export function backgroundTitle(task: BackgroundTask): string {
  if (task.description) return task.description;
  return task.command?.split("\n")[0] || (task.kind === "agent" ? t("lib-tasks.background_agent") : t("lib-tasks.kind_shell"));
}

/** A retained terminal outcome is authoritative; list membership is only the running fallback. */
export function backgroundStatus(task: BackgroundTask, listedRunning: boolean): AgentStatus | undefined {
  if (task.status === "killed" || task.status === "stopped") return "stopped";
  if (task.status === "failed" || ((task.exit_code ?? 0) !== 0 && task.status !== "running")) return "failed";
  if (["completed", "ended", "done"].includes(task.status ?? "") || (!listedRunning && task.exit_code === 0)) return "completed";
  if (listedRunning || task.status === "running") return "running";
  return undefined;
}

/** Elapsed time while running, or the recorded final duration. Never infer a final duration from the current clock. */
export function backgroundDurationMs(task: BackgroundTask, running: boolean, now: number): number | null {
  const started = Date.parse(task.started_at ?? "");
  if (!Number.isFinite(started)) return null;
  const end = running ? now : Date.parse(task.ended_at ?? "");
  return Number.isFinite(end) ? Math.max(0, end - started) : null;
}

/** The "agentId: …" line Claude Code appends to a subagent's report. */
const AGENT_ID_LINE = /^\s*agentId:.*$/gm;

/** When a finished subagent ended (ms): at its result, but a background one's result is the launch receipt, written as
 *  it started, so at its last line (#5602: its card said it took no time). */
export function subagentEnded(result: Item | undefined, meta: Subagent | undefined): number | undefined {
  const at = (ts?: string) => {
    const v = Date.parse(ts ?? "");
    return Number.isFinite(v) ? v : undefined;
  };
  return isLaunchReceipt(result) ? (at(meta?.updated_at) ?? at(result?.ts)) : (at(result?.ts) ?? at(meta?.updated_at));
}

/** What the subagent reported, without its agentId line; a launch receipt says nothing yet (its latest words do). */
export function agentSummary(result: Item | undefined, meta: Subagent | undefined): string {
  const text = isLaunchReceipt(result) ? "" : (result?.text ?? "").replace(AGENT_ID_LINE, "").trim();
  return text || meta?.last_text?.trim() || "";
}

/** A subagent's model as its card's chip says it (#5030): a Claude id as its family and version ("claude-haiku-4-5-20251001"
 *  → "Haiku 4.5", "claude-opus-4-8[1m]" → "Opus 4.8"), a GPT id as OpenAI writes it ("gpt-5.4-mini" → "GPT-5.4 Mini"),
 *  anything else in title case. A gateway's "<provider>/<model>" and a cloud route's "anthropic." prefix are dropped. */
export function modelChipLabel(model: string | undefined): string {
  let id = (model ?? "").trim().split("/").pop() ?? "";
  id = id.replace(/\[1m\]$/i, "").replace(/-\d{8}$/, "").replace(/^(?:[a-z]{2}\.)?anthropic\./i, "");
  if (!id) return "";
  const word = (w: string) => w.charAt(0).toUpperCase() + w.slice(1).toLowerCase();
  const claude = /^claude-([a-z]+)-(\d+)(?:-(\d+))?$/i.exec(id);
  if (claude) return `${word(claude[1])} ${claude[3] ? `${claude[2]}.${claude[3]}` : claude[2]}`;
  const gpt = /^gpt-([\d.]+)((?:-[a-z0-9]+)*)$/i.exec(id);
  if (gpt) return `GPT-${gpt[1]}${gpt[2].split("-").filter(Boolean).map((w) => ` ${word(w)}`).join("")}`;
  return id.split("-").filter(Boolean).map(word).join(" ");
}

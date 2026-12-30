// The line under the composer about a /loop draft (lib/loop-command.ts): a chunk of its own, loaded with the first such
// draft, as its words are not the first screen's.
import { t } from "../i18n";
import { isLoopDraft } from "./loop-command";

/** Claude Code's interval forms: a number and s / m / h / d (seconds round up to a minute). */
const INTERVAL = /^(\d+)([smhd])$/i;

const UNIT: Record<string, string> = { s: "lib-loop-command.unit_seconds", m: "lib-loop-command.unit_minutes", h: "lib-loop-command.unit_hours", d: "lib-loop-command.unit_days" };

export interface LoopHint {
  /** One line under the box: what it will do, or what is still missing. */
  text: string;
  /** Nothing to repeat yet: sending would only start Claude's own /loop help. */
  missing: boolean;
}

/** What a /loop draft will do, in words; null for any other draft. */
export function loopHint(draft: string): LoopHint | null {
  if (!isLoopDraft(draft)) return null;
  const words = draft.slice(5).trim().split(/\s+/).filter(Boolean);
  const m = words[0] ? INTERVAL.exec(words[0]) : null;
  const task = (m ? words.slice(1) : words).join(" ");
  if (!task) {
    return {
      missing: true,
      text: m
        ? t("lib-loop-command.every_no_task", { every: every(m) })
        : t("lib-loop-command.usage"),
    };
  }
  return { missing: false, text: m ? t("lib-loop-command.every_task", { every: every(m), task }) : t("lib-loop-command.self_paced_task", { task }) };
}

function every(m: RegExpExecArray): string {
  const n = Number(m[1]);
  const unit = m[2].toLowerCase();
  return t(UNIT[unit], { count: n });
}

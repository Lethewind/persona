import { cx } from "./atoms";

/** A row's line under its title (rowLine, or draftLine): the red lead, then the words. Every list that names Persona
 *  chats draws a draft with it (#38161): All Persona chats is these rows, and the All chats page and ⌘K put it in place
 *  of a chat's last message, each in its own line's size (`className`). */
export function SecondLine({ line, draft, className = "truncate text-label leading-4 text-ink-3" }: { line: { lead?: string; text: string; tone?: "needs" | "reply" }; draft: boolean; className?: string }) {
  return (
    <span data-row-line data-draft={draft ? "" : undefined} className={className}>
      {line.lead && <span className={cx("font-medium", line.tone === "reply" ? "text-green" : "text-status-needs-ink")}>{line.lead}</span>}
      {line.text}
    </span>
  );
}

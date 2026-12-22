import type { ReactNode } from "react";
import { t } from "../../i18n";
import { shortPath } from "../../lib/format";
import { Icon, type IconName } from "../../ui/icons";

/** The prompts' row and one prompt, for a page that draws its own prompts in this shape (Health, #36574). */
export const STARTER_CHIPS = "flex flex-wrap justify-center gap-2 mt-5 max-w-[520px]";
export const STARTER_CHIP = "rounded-full border border-line bg-surface px-3 py-1.5 text-xs text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink cursor-pointer";

/** The new-conversation screen's head, with no action of its own: its icon, title and one line. */
export function ChatEmptyHead({ icon, iconColor, title, subtitle, path }: {
  icon: IconName;
  iconColor?: string;
  title: string;
  subtitle: string;
  /** The line is a shortened folder; this is the whole one. */
  path?: string;
}) {
  return (
    <>
      <div className="size-10 rounded-[12px] bg-inset border border-line flex items-center justify-center text-ink-2 mb-3" style={iconColor ? { color: iconColor } : undefined}>
        <Icon name={icon} size={18} />
      </div>
      <h2 className="text-[length:var(--chat-body)] font-semibold text-ink">{title}</h2>
      <p className={`text-xs text-ink-3 mt-1 max-w-[440px] ${path ? "font-mono truncate" : ""}`} title={path}>
        {subtitle}
      </p>
    </>
  );
}

/** A quiet line under the prompts (Health's: where its data comes from). */
export function ChatEmptyNote({ icon, children }: { icon: IconName; children: ReactNode }) {
  return (
    <p className="mt-4 flex items-center justify-center gap-1.5 text-xs text-ink-3">
      <Icon name={icon} size={13} className="shrink-0" />
      {children}
    </p>
  );
}

export interface ChatEmptyStateProps {
  assistant?: boolean;
  personaName?: string;
  cwd?: string;
  canCompose?: boolean;
  onPick: (prompt: string) => void;
}

export function ChatEmptyState({
  assistant,
  personaName,
  cwd,
  canCompose,
  onPick,
}: ChatEmptyStateProps) {
  const title = assistant
    ? t("chat-emptystate.ask_persona", { name: personaName?.trim() || "Persona" })
    : t("chat-emptystate.new_chat");
  const shortenedCwd = !assistant && cwd ? shortPath(cwd) : "";
  const subtitle = shortenedCwd || t("chat-emptystate.subtitle");
  const starters = assistant
    ? [
        t("chat-emptystate.assistant_starter_todos"),
        t("chat-emptystate.assistant_starter_messages"),
        t("chat-emptystate.assistant_starter_tasks"),
      ]
    : [
        t("chat-emptystate.agent_starter_repo"),
        t("chat-emptystate.agent_starter_git"),
        t("chat-emptystate.agent_starter_tests"),
      ];

  return (
    <div className="my-auto flex flex-col items-center justify-center py-14 text-center">
      <ChatEmptyHead icon={assistant ? "sparkles" : "chat"} title={title} subtitle={subtitle} path={shortenedCwd ? cwd : undefined} />
      {canCompose && (
        <div className={STARTER_CHIPS}>
          {starters.map((prompt) => (
            <button
              key={prompt}
              type="button"
              onClick={() => onPick(prompt)}
              className={`${STARTER_CHIP} whitespace-nowrap`}
            >
              {prompt}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

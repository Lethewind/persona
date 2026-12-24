import { memo, type ReactElement } from "react";
import { t } from "../../i18n";
import { agentSelectionDomKey } from "../../lib/agent-selection-key";
import type { AgentPhase } from "../../lib/agent-view-wire";
import { href } from "../../lib/router";
import type { Session } from "../../lib/types";
import { cx, IconButton, StatePill } from "../../ui/atoms";
import { contextMenuProps } from "../../ui/context-menu";
import { Icon } from "../../ui/icons";
import type { MenuAt } from "../../ui/menu-model";
import { When } from "../../ui/When";

export type RowMenuTarget = { s: Session; anchor: HTMLElement; at?: MenuAt };

/** One card. Memoized: the page draws the whole fleet, and a push changes a row or two of it. What a card says is worked
 *  out by the list on each push (some of it reads the clock or other stores) and handed down as plain values. */
export const AgentsDirectoryRow = memo(function AgentsDirectoryRow({
  s, avatar, active, title, state, awaiting, waiting, pending, machineName, folder, lead, tone, line,
  selectionOn, selecting, selected, toggle, openSession, setRowMenu,
}: {
  s: Session;
  /** The same element while the session is the same object, or the card is drawn again. */
  avatar: ReactElement;
  active: boolean;
  title: string;
  state: AgentPhase;
  awaiting: boolean;
  waiting: boolean;
  pending: number;
  machineName: string;
  folder: string;
  lead?: string;
  tone?: "needs" | "reply";
  line: string;
  selectionOn: boolean;
  selecting: boolean;
  selected: boolean;
  toggle: (s: Session) => void;
  openSession: (s: Session) => void;
  setRowMenu: (target: RowMenuTarget) => void;
}) {
  return (
    <li
      data-agent-directory-row={agentSelectionDomKey(s)}
      data-agent-select-key={selecting ? agentSelectionDomKey(s) : undefined}
      data-agent-selected={selecting ? (selected ? "true" : "false") : undefined}
      {...(!selectionOn ? contextMenuProps((at, el) => setRowMenu({ s, anchor: el, at })) : {})}
      className={cx(
        "group relative flex items-start gap-3 rounded-card bg-surface px-3.5 py-3 shadow-hairline transition-colors hover:bg-hover/60 sm:px-4",
        selecting && "cursor-pointer select-none",
        selected ? "bg-accent-tint ring-1 ring-accent" : active && "ring-1 ring-accent",
      )}
    >
      <a
        href={href({ name: "session", mid: s.machine_id, sid: s.session_id })}
        role={selecting ? "checkbox" : undefined}
        aria-checked={selecting ? selected : undefined}
        aria-label={selecting ? title : undefined}
        onClick={(e) => {
          if (selecting) {
            e.preventDefault();
            e.stopPropagation();
            toggle(s);
            return;
          }
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
          e.preventDefault();
          openSession(s);
        }}
        onKeyDown={selecting ? (e) => {
          if (e.key !== " " && e.key !== "Enter") return;
          e.preventDefault();
          e.stopPropagation();
          toggle(s);
        } : undefined}
        className="flex min-w-0 flex-1 items-start gap-3 text-left focus-visible:outline-2 focus-visible:outline-accent"
      >
        {selecting && (
          <span
            aria-hidden
            data-agent-select-checkbox={selected ? "checked" : "unchecked"}
            className={cx(
              "mt-2 flex size-4 shrink-0 items-center justify-center rounded-chip border transition-colors",
              selected ? "border-accent bg-accent text-white" : "border-line-strong bg-surface",
            )}
          >
            {selected && <Icon name="check" size={11} stroke={2.6} />}
          </span>
        )}
        <div className="mt-0.5 shrink-0">
          {avatar}
        </div>
        <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          <span className="min-w-0 truncate text-card-title font-medium text-ink">
            {title}
          </span>
          <StatePill state={state} awaiting={awaiting} waiting={waiting} />
          {pending > 0 && (
            <span
              data-pending-approvals={pending}
              className="inline-flex items-center gap-1 rounded-full bg-status-needs/12 px-2 py-0.5 text-submeta font-medium whitespace-nowrap text-status-needs-ink tabular-nums"
            >
              <Icon name="warning" size={11} stroke={2} className="shrink-0" />
              {t("agentspage.dir_pending", { count: pending })}
            </span>
          )}
          {s.todo?.title && (
            <span className="inline-block max-w-full sm:max-w-48 truncate align-middle rounded-full bg-field px-2 py-0.5 text-submeta text-ink-2">
              {s.todo.title}
            </span>
          )}
        </div>

        <div className="mt-1 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 text-label text-ink-2">
          <span className="inline-flex min-w-0 items-center gap-1 truncate">
            <Icon name="machine" size={12} stroke={1.9} className="shrink-0 text-ink-3" />
            <span className="truncate">{machineName}</span>
          </span>
          {folder && (
            <span className="inline-flex min-w-0 items-center gap-1 truncate text-ink-3">
              <Icon name="folder" size={12} stroke={1.9} className="shrink-0" />
              <span className="truncate">{folder}</span>
            </span>
          )}
          {s.updated_at && (
            <When at={s.updated_at} className="text-submeta text-ink-3 sm:hidden" />
          )}
        </div>

        <p className="mt-1.5 truncate text-meta text-ink-3">
          {lead && (
            <span className={cx("font-medium", tone === "needs" ? "text-status-needs-ink" : "text-ink-2")}>
              {lead}
            </span>
          )}
          {line}
        </p>
        </div>
      </a>

      <div className="flex shrink-0 items-center gap-1.5 pt-0.5">
        {s.updated_at && (
          <When at={s.updated_at} className="hidden text-submeta whitespace-nowrap text-ink-3 sm:inline" />
        )}
        <span className={cx(selectionOn && "hidden")}>
          {/* host-protected row overflow trigger */}
          <IconButton
            icon="more"
            size={28}
            label={t("chat-chatview.more_actions")}
            onClick={(e) => {
              e.stopPropagation();
              setRowMenu({ s, anchor: e.currentTarget });
            }}
          />
        </span>
      </div>
    </li>
  );
});

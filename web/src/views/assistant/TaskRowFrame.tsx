// The one task row the Assistant draws, wherever a task is listed (#24888). Loaded with the trays, the task board and
// the side panel, never from the first screen.
import type { ButtonHTMLAttributes, ReactNode } from "react";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

/** The row's own frame: mark · title · what it is doing, with the state in its own right-hand column and one thing at
 *  the end. Kept here so the trays' rows, the task board and the side panel cannot drift apart again. */
export const TASK_ROW = "flex w-full min-w-0 items-center gap-3 px-3 text-left hover:bg-hover disabled:cursor-default";

/** The state's column: the rows' states scan down it, each cut rather than pushing the title. */
export const TASK_ROW_STATE = "max-w-[40%] shrink-0 truncate text-right text-xs";

export interface TaskRowFrameProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, "title"> {
  /** the state mark, in its own 4-wide column (or 7-wide avatar slot) so the marks line up down the list */
  mark: ReactNode;
  /** optional class override for the leading mark slot (defaults to `w-4`) */
  markClass?: string;
  markAttrs?: Record<string, string | undefined>;
  title: ReactNode;
  /** the whole title, for a row that cuts it */
  titleTooltip?: string;
  /** beside the title: the source label, the to-do chip */
  titleAfter?: ReactNode;
  /** under the title: what the task is doing */
  line?: ReactNode;
  /** under that: the progress meter */
  below?: ReactNode;
  /** added to the text column (the trays' `@container/task-row`, which places the source label) */
  textClass?: string;
  /** the state, in its own column; a list whose heading already says it leaves it out */
  state?: ReactNode;
  stateClass?: string;
  stateAttrs?: Record<string, string | undefined>;
  /** the row's end, one thing only: › unless the row says otherwise */
  end?: ReactNode;
  /** the row's vertical padding, for a row that carries something of its own underneath */
  padClass?: string;
  /** what the list marks its own rows with (a card's slot, a board row), passed on to the button */
  [key: `data-${string}`]: unknown;
}

export function TaskRowFrame({
  mark, markClass = "w-4", markAttrs, title, titleTooltip, titleAfter, line, below, textClass,
  state, stateClass, stateAttrs, end, padClass = "py-2.5", className, ...button
}: TaskRowFrameProps) {
  return (
    <button type="button" {...button} className={cx(TASK_ROW, padClass, className)}>
      <span {...markAttrs} className={cx("flex shrink-0 items-center justify-center", markClass)}>{mark}</span>
      <div className={cx("min-w-0 flex-1", textClass)}>
        <div className="flex min-w-0 items-center gap-1.5">
          <span className="min-w-0 truncate text-sm font-semibold" title={titleTooltip}>{title}</span>
          {titleAfter}
        </div>
        {line}
        {below}
      </div>
      {state !== undefined && state !== false && (
        <span {...stateAttrs} className={cx(TASK_ROW_STATE, stateClass)}>{state}</span>
      )}
      <span className="flex w-4 shrink-0 justify-center">{end ?? <Icon name="chevronRight" className="text-ink-3" />}</span>
    </button>
  );
}

/** What a row says it is doing, under its title. */
export function TaskRowLine({ children, title }: { children: ReactNode; title?: string }) {
  return <div className="truncate text-xs text-ink-2" title={title}>{children}</div>;
}

/** A list that puts a control over its rows' end column wraps each row in this (#24596, the owner's option A). */
export const ROW_END_GROUP = "group/row-end relative flex min-w-0 items-center hover:bg-hover";

/** The row's own › while that control is there: gone under the pointer, gone for good where nothing hovers. */
export const ROW_END_HIDDEN = "group-hover/row-end:opacity-0 [@media(hover:none)]:opacity-0";

/** The control that shares a row's end column with its › : with a pointer the › is there until the row is hovered or
 *  this has the focus, and on a touch screen, where nothing hovers, this is there instead. The row itself still opens
 *  what it opens. `icon`: × takes the row off a list, the bin removes the task itself. */
export function RowEndRemove({ label, icon = "x", onClick, ...attrs }: {
  label: string;
  icon?: "x" | "trash";
  onClick: (e: React.MouseEvent<HTMLButtonElement>) => void;
} & { [key: `data-${string}`]: string | undefined }) {
  return (
    <button
      type="button"
      {...attrs}
      aria-label={label}
      title={label}
      onClick={onClick}
      className="touch-hit absolute right-3 flex size-7 shrink-0 translate-x-1.5 items-center justify-center rounded-control bg-surface text-ink-3 opacity-0 transition-[opacity,background-color,color,transform] duration-150 group-hover/row-end:bg-hover group-hover/row-end:opacity-100 hover:bg-hover-2! hover:text-ink focus-visible:opacity-100 active:scale-[0.94] [@media(hover:none)]:opacity-100"
    >
      <Icon name={icon} size={14} />
    </button>
  );
}

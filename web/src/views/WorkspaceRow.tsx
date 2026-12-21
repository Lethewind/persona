// The right-hand workspace as drawn (#30419, views/WorkspaceTabs.tsx works out what is in it): its tab row (ui/Tabs) with
// + for a New tab, the New tab's page (#35847) and, beside a Persona chat, the picker of the Agent it follows. The side
// panel loads it only once the trial is on, apart
// from its own chunk, so that chunk does not list ui/Tabs, the menu or the marks among the files it needs: a list the
// first screen carries for every lazy page.
import { useEffect, useId, useMemo, useRef, type ReactNode } from "react";
import { t } from "../i18n";
import { useStore } from "../lib/store";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { PHONE, useMedia } from "../lib/viewport";
import type { WorkspaceTab } from "../lib/workspace";
import { cx, Menu, useMenu, type MenuItem } from "../ui/atoms";
import { Icon, type IconName } from "../ui/icons";
import { PANEL_TITLE_TEXT } from "../ui/PanelHeader";
import { onSegmentKey, SegmentedTrack } from "../ui/Segmented";
import { StatusMark } from "../ui/StatusMark";
import { Tabs, type TabItem } from "../ui/Tabs";
import { useSidewaysRow } from "../ui/use-sideways-row";
// types only from WorkspaceTabs: a value imported from it would make that module a chunk shared by two lazy parts
import type { ChatAgent } from "./WorkspaceTabs";
// read only here, for the same reason: the New tab's placement (#35847)
import { projectWorkspaceNewTab, WORKSPACE_NEW_TAB } from "./workspace-new-tab-placements";

export function WorkspaceTabRow({ items, value, onChange, onClose, onAdd, end, narrow }: {
  items: TabItem<WorkspaceTab>[];
  value: WorkspaceTab;
  onChange: (id: WorkspaceTab) => void;
  /** The temporary tab's ×; `blank`: a New tab may take its place (lib/workspace.ts closeTempTab). */
  onClose: (blank: boolean) => void;
  /** + : a New tab (#35847), right after the last tab, outside the scrolling tabs so it is always in view. */
  onAdd: () => void;
  end: ReactNode;
  narrow?: boolean;
}) {
  // the New tab is an optional placement (core/shell.side-workspace-new-tab): without it, no + and no New tab
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  const placed = useMemo(() => projectWorkspaceNewTab(placements, phone ? "compact" : "regular"), [placements, phone]);
  // drawn as IconButton is (ui/atoms.tsx), as a button that can carry its placement
  const add = placed.newTab && (
    <button
      type="button"
      data-ui-placement={WORKSPACE_NEW_TAB}
      data-testid="workspace-new-tab"
      aria-label={t("sidepanel.new_tab_open")}
      title={t("sidepanel.new_tab_open")}
      onClick={onAdd}
      className="button-press touch-hit flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 enabled:active:scale-[0.94] enabled:hover:bg-hover enabled:hover:text-ink"
    >
      <Icon name="plus" size={15} />
    </button>
  );
  if (narrow) return <WorkspaceSegments items={items} value={value} onChange={onChange} add={add} end={end} />;
  return (
    <Tabs
      items={items}
      value={value}
      onChange={onChange}
      label={t("sidepanel.workspace")}
      onClose={() => onClose(placed.newTab)}
      closeLabel={t("side-question.close_tab")}
      after={add}
      end={end}
      data-workspace-tabs=""
      className="shrink-0 flex-nowrap px-3 pt-2"
    />
  );
}

/** Where the panel covers the page (below lg, a phone's whole screen): the same tabs as one segmented control, the
 *  panel's × at its end (#30419, the plan's phone layout). A radio group on SegmentedTrack (docs/design/DESIGN_SYSTEM.md
 *  3.7.1.1; a page writes no tab list of its own), words without marks so four fit a phone's width, each as wide as the
 *  others while they fit and the row scrolling sideways when they do not, the chosen one kept in view. The temporary one
 *  has no × of its own here: the panel's × closes it with the panel, as it does on a wide screen. + stays between the
 *  segments and ×, outside what scrolls. */
function WorkspaceSegments({ items, value, onChange, add, end }: {
  items: TabItem<WorkspaceTab>[];
  value: WorkspaceTab;
  onChange: (id: WorkspaceTab) => void;
  add: ReactNode;
  end: ReactNode;
}) {
  const row = useSidewaysRow({ chosen: value });
  const choose = (i: number) => {
    const id = items[i]?.id;
    if (id && id !== value) onChange(id);
  };
  return (
    <div data-workspace-tabs="" data-workspace-segments="" className="flex shrink-0 items-center gap-2 border-b border-line px-3 py-2">
      <SegmentedTrack ref={row} role="radiogroup" label={t("sidepanel.workspace")} className="flex min-w-0 flex-1 gap-0.5 overflow-x-auto rounded-control p-0.5 scrollbar-none" thumbClassName="rounded-chip">
        {items.map((it, i) => {
          const on = it.id === value;
          return (
            <button
              key={it.id}
              type="button"
              role="radio"
              aria-checked={on}
              data-selected={on}
              data-workspace-segment={it.id}
              data-testid={it.testId}
              tabIndex={on ? 0 : -1}
              onClick={() => choose(i)}
              onKeyDown={(e) => onSegmentKey(e, i, items.length, choose)}
              className={cx(
                "touch-hit relative z-[1] flex h-8 min-w-fit flex-1 items-center justify-center gap-1 rounded-chip px-2.5 text-meta whitespace-nowrap transition-colors motion-reduce:transition-none",
                on ? "font-medium text-ink" : "text-ink-3",
              )}
            >
              <span className={it.id === "temp" ? "max-w-28 truncate" : undefined}>{it.label}</span>
              {it.trailing}
            </button>
          );
        })}
      </SegmentedTrack>
      {add}
      {end}
    </div>
  );
}

/** The New tab (#35847): the pages the conversation can open, as cards, to choose one (lib/workspace.ts pickPage). It
 *  takes the focus when the + or a closed tab's × brought it, so the keyboard goes on from there; never from a tab chosen
 *  in the row, whose arrow keys keep moving along the tabs. With its placement hidden it shows nothing and goes. */
export function NewTabPage({ pages, onPick, onGone, note }: {
  /** `detail`: a second line, the Agent a Persona chat's page is of. */
  pages: readonly { id: string; label: string; icon: IconName; detail?: string }[];
  onPick: (id: string) => void;
  onGone: () => void;
  /** Why some pages are not there yet. */
  note?: string;
}) {
  const placements = usePublicUIPlacements();
  const phone = useMedia(PHONE);
  const placed = useMemo(() => projectWorkspaceNewTab(placements, phone ? "compact" : "regular"), [placements, phone]);
  const gone = useRef(onGone);
  gone.current = onGone;
  useEffect(() => {
    if (!placed.newTab) gone.current();
  }, [placed.newTab]);
  const heading = useId();
  const grid = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const was = document.activeElement;
    if (was && was !== document.body && (!was.closest("[data-workspace-tabs]") || was.closest('[role="tab"]'))) return;
    grid.current?.querySelector<HTMLElement>("button")?.focus({ preventScroll: true });
  }, []);
  return (
    <section aria-labelledby={heading} data-workspace-new-tab="" className="@container flex min-h-0 flex-1 flex-col overflow-y-auto px-6 py-8">
      <div className="m-auto flex w-full max-w-xl flex-col gap-3">
        <h2 id={heading} className="text-submeta font-medium text-ink-3">{t("sidepanel.new_tab_heading")}</h2>
        <div ref={grid} className="grid grid-cols-2 gap-2 @lg:grid-cols-4">
          {pages.map((p) => placed.newTab && (
            <button
              key={p.id}
              type="button"
              data-ui-placement={WORKSPACE_NEW_TAB}
              data-workspace-page={p.id}
              onClick={() => onPick(p.id)}
              className="flex min-w-0 flex-col items-start gap-2 rounded-card border border-line bg-inset p-3 text-left text-meta text-ink hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              <Icon name={p.icon} size={16} className="shrink-0 text-ink-2" />
              <span className="flex max-w-full min-w-0 flex-col">
                <span className="truncate font-medium">{p.label}</span>
                {p.detail && <span className="truncate text-submeta text-ink-3">{p.detail}</span>}
              </span>
            </button>
          ))}
        </div>
        {note && <p className="text-submeta text-ink-3">{note}</p>}
      </div>
    </section>
  );
}

/** The Agent a Persona chat's workspace follows, as the slim bar's title: its state, name and computer; a menu of the
 *  chat's Agents changes it, the tab shown staying. */
export function SubjectPicker({ agents, shown, onPick }: { agents: readonly ChatAgent[]; shown?: ChatAgent; onPick: (a: ChatAgent) => void }) {
  const menu = useMenu();
  const machines = useStore((s) => s.machines);
  const where = (mid: string) => machines.find((m) => m.id === mid)?.name || mid;
  const items: MenuItem[] = agents.map((a) => ({
    key: a.key, label: a.label, state: a.state, hint: where(a.mid), radio: true, checked: a === shown, onSelect: () => onPick(a),
  }));
  return (
    <div className="min-w-0 flex-1">
      <button
        type="button"
        data-workspace-subject={shown?.key ?? ""}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        aria-label={t("sidepanel.pick_agent")}
        onClick={menu.open}
        className="touch-hit -ml-1.5 flex max-w-full min-w-0 items-center gap-1.5 rounded-control px-1.5 py-1 text-left hover:bg-hover"
      >
        {shown?.state && <StatusMark state={shown.state} size="sm" label={false} />}
        <span className={cx("min-w-0 truncate", PANEL_TITLE_TEXT)}>{shown?.label ?? ""}</span>
        {shown && <span className="shrink-0 text-submeta text-ink-3">· {where(shown.mid)}</span>}
        <Icon name="chevron" size={12} stroke={2.1} className="shrink-0 text-ink-3" />
      </button>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} items={items} width={320} />}
    </div>
  );
}

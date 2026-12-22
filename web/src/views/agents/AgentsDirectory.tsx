import { memo, useCallback, useEffect, useMemo, useState, useSyncExternalStore, type ReactNode } from "react";
import { t } from "../../i18n";
import { awaitsReply, justFinished } from "../../lib/agent-groups";
import { useScopedInteractions, useScopedMachines } from "../../lib/current-assistant";
import { backgroundWaiting, baseName, sessionPreview, sessionTitle, stateOf } from "../../lib/format";
import { machineWithHub } from "../../lib/mesh";
import { plainMarkdown } from "../../lib/plain-markdown";
import { href, navigate, type Route } from "../../lib/router";
import { rowLine } from "../../lib/row-line";
import { runtimeAgents, runtimeOrder, supportsPagedAgents } from "../../lib/runtime-list";
import { useAgentSessions } from "../../lib/sessions";
import { useHomeShells } from "../../lib/shell-entry";
import { spaceLabel } from "../../lib/space-name";
import { stateName } from "../../lib/state-labels";
import { rememberSessionRow, useStore } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { Button, cx, IconButton, StatePill } from "../../ui/atoms";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { Icon } from "../../ui/icons";
import { When } from "../../ui/When";
import { AgentRowMenu } from "../AgentMenus";
import { DeleteSessionDialog, RenameDialog } from "../chat/SessionDialogs";
import { lazyDialog } from "../LazyOverlay";
import { NoComputers, useAddComputer } from "../machines/AddComputerEntry";
import { HISTORY_ICON } from "../SidebarParts";
import { unreadShown } from "../../lib/session-unread";
import {
  AGENTS_DIR_FILTERS,
  AGENTS_DIR_NEW_AGENT,
  AGENTS_DIR_NEW_TERMINAL,
  AGENTS_DIR_SHELL,
  AGENTS_DIR_TERMINAL_HISTORY,
  projectAgentsDirectory,
} from "./agents-directory-placements";

const LinkTodoDialog = memo(lazyDialog(() => import("../LinkTodoDialog").then((m) => m.LinkTodoDialog)));
const MoveToDirectionDialog = memo(lazyDialog(() => import("../MoveToDirectionDialog").then((m) => m.MoveToDirectionDialog)));
const NewTerminalDialog = memo(lazyDialog(() => import("../terminal/NewTerminalDialog").then((m) => m.NewTerminalDialog)));

type FilterKind = "all" | "needs" | "working" | "unread";

function sessionKey(s: Pick<Session, "machine_id" | "session_id">): string {
  return `${s.machine_id}/${s.session_id}`;
}

function pendingApprovalsFor(s: Session, interactions: readonly Interaction[]): number {
  const fromCards = interactions.filter((ix) => ix.machine_id === s.machine_id && ix.session_id === s.session_id).length;
  return Math.max(s.pending_interactions ?? 0, fromCards);
}

function urgencyRank(s: Session, pending: number): number {
  const st = stateOf(s);
  if (st === "needs_you" || pending > 0) return 0;
  if (st === "working") return 1;
  if (unreadShown(s)) return 2;
  return 3;
}

/** Main-area directory for `/agents`: lists active sessions directly with title, computer, state, last line,
 *  and pending approvals, avoiding a collapsed duplicate of the sidebar. Lazy-loaded off the first screen. */
export function AgentsDirectory({
  route,
  onNewAgent,
  fullSessions,
  hiddenControl,
}: {
  route: Route;
  onNewAgent: () => void;
  fullSessions?: readonly Session[];
  hiddenControl?: ReactNode;
}) {
  const storeSessions = useAgentSessions();
  const machines = useScopedMachines();
  const interactions = useScopedInteractions();
  const features = useStore((s) => s.features);
  const loaded = useStore((s) => s.loaded);
  const hasLaunches = useStore((s) => Object.keys(s.launches).length > 0);
  const paged = supportsPagedAgents(features);
  const pagedSnap = useSyncExternalStore(runtimeAgents.subscribe, runtimeAgents.getSnapshot, runtimeAgents.getSnapshot);
  useEffect(() => {
    if (paged && !pagedSnap.loaded) void runtimeAgents.load();
  }, [paged, pagedSnap.loaded]);

  const adding = useAddComputer();
  const panes = features.includes("terminal_panes");
  const homeShells = useHomeShells();
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const dirPlacements = useMemo(() => projectAgentsDirectory(publicPlacements, formFactor), [publicPlacements, formFactor]);
  const [filter, setFilter] = useState<FilterKind>("all");
  const effectiveFilter: FilterKind = dirPlacements.showFilters ? filter : "all";
  const [newTerminalOpen, setNewTerminalOpen] = useState(false);
  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [linkTarget, setLinkTarget] = useState<Session | null>(null);
  const [moveTarget, setMoveTarget] = useState<Session | null>(null);

  const sessions = useMemo(() => {
    const merged = new Map<string, Session>();
    for (const s of pagedSnap.rows) {
      if (!s.assistant || s.listed_in_agents) merged.set(sessionKey(s), s);
    }
    if (fullSessions) {
      for (const s of fullSessions) {
        if (!s.assistant || s.listed_in_agents) merged.set(sessionKey(s), s);
      }
    }
    for (const s of storeSessions) {
      if (!s.assistant || s.listed_in_agents) merged.set(sessionKey(s), s);
    }
    const list = [...merged.values()];
    list.sort((a, b) => {
      const pa = pendingApprovalsFor(a, interactions);
      const pb = pendingApprovalsFor(b, interactions);
      const ra = urgencyRank(a, pa);
      const rb = urgencyRank(b, pb);
      if (ra !== rb) return ra - rb;
      if (pa !== pb) return pb - pa;
      return runtimeOrder(a, b);
    });
    return list;
  }, [pagedSnap.rows, fullSessions, storeSessions, interactions]);

  const counts = useMemo(() => {
    let needs = 0;
    let working = 0;
    let unread = 0;
    for (const s of sessions) {
      const st = stateOf(s);
      const pending = pendingApprovalsFor(s, interactions);
      if (st === "needs_you" || pending > 0) needs++;
      if (st === "working") working++;
      if (unreadShown(s)) unread++;
    }
    return { all: sessions.length, needs, working, unread };
  }, [sessions, interactions]);

  const filtered = useMemo(() => {
    if (effectiveFilter === "all") return sessions;
    return sessions.filter((s) => {
      const st = stateOf(s);
      if (effectiveFilter === "needs") return st === "needs_you" || pendingApprovalsFor(s, interactions) > 0;
      if (effectiveFilter === "working") return st === "working";
      if (effectiveFilter === "unread") return unreadShown(s);
      return true;
    });
  }, [sessions, effectiveFilter, interactions]);

  const totalCount = paged && pagedSnap.loaded && pagedSnap.total > sessions.length ? pagedSnap.total : sessions.length;
  const noComputers = sessions.length === 0 && loaded && machines.length === 0 && !hasLaunches;

  const openSession = useCallback((s: Session) => {
    rememberSessionRow(s);
    navigate({ name: "session", mid: s.machine_id, sid: s.session_id });
  }, []);

  if (noComputers) {
    return (
      <div className="mx-auto max-w-[640px] px-4 py-6">
        <NoComputers body={t("agentspage.no_computers_body")} onAdd={adding.open} />
        {adding.dialog}
      </div>
    );
  }

  const filterChips: { id: FilterKind; label: string; count: number; show: boolean }[] = [
    { id: "all", label: t("agentspage.dir_filter_all"), count: counts.all, show: true },
    { id: "needs", label: stateName("needs_you"), count: counts.needs, show: counts.needs > 0 || effectiveFilter === "needs" },
    { id: "working", label: stateName("working"), count: counts.working, show: counts.working > 0 || effectiveFilter === "working" },
    { id: "unread", label: stateName("unread"), count: counts.unread, show: counts.unread > 0 || effectiveFilter === "unread" },
  ];

  const activeSessionKey = route.name === "session" ? `${route.mid}/${route.sid}` : "";

  return (
    <div data-testid="agents-directory" className="mx-auto w-full max-w-[960px] px-3 py-4 sm:px-6 sm:py-5">
      {/* Toolbar: session count + state filters on the left; structured controls on the right. */}
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span data-session-total className="text-meta font-medium text-ink-2 tabular-nums">
            {t("paged-agents.count", { count: totalCount })}
          </span>
          {dirPlacements.showFilters && sessions.length > 0 && (
            <div role="group" aria-label={t("agentspage.title")} data-ui-placement={AGENTS_DIR_FILTERS} className="inline-flex flex-wrap items-center gap-1 rounded-full bg-inset p-0.5 shadow-hairline">
              {filterChips.filter((c) => c.show).map((chip) => {
                const selected = effectiveFilter === chip.id;
                return (
                  /* projected core/agents.directory-filters chip */
                  <button
                    key={chip.id}
                    type="button"
                    data-dir-filter={chip.id}
                    aria-pressed={selected}
                    onClick={() => setFilter(chip.id)}
                    className={cx(
                      "inline-flex min-h-7 items-center gap-1.5 rounded-full px-2.5 py-1 text-label font-medium whitespace-nowrap transition-colors",
                      selected
                        ? "bg-surface text-ink shadow-btn"
                        : "text-ink-2 hover:bg-hover hover:text-ink",
                    )}
                  >
                    <span>{chip.label}</span>
                    {chip.id !== "all" && chip.count > 0 && (
                      <span className={cx("tabular-nums", chip.id === "needs" ? "font-semibold text-status-needs-ink" : "text-ink-3")}>
                        {chip.count}
                      </span>
                    )}
                  </button>
                );
              })}
            </div>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2" data-testid="agents-directory-toolbar">
          {hiddenControl}
          {dirPlacements.toolbarOrder.map((id) => {
            if (id === AGENTS_DIR_TERMINAL_HISTORY) {
              return (
                /* projected core/agents.directory-terminal-history button */
                <Button
                  key={id}
                  tone="secondary"
                  size="sm"
                  icon={HISTORY_ICON}
                  data-ui-placement={id}
                  onClick={() => navigate({ name: "terminal" })}
                  className="rounded-control whitespace-nowrap"
                >
                  {t("agentspage.dir_history")}
                </Button>
              );
            }
            if (id === AGENTS_DIR_NEW_AGENT) {
              return (
                /* projected core/agents.directory-new-agent button */
                <Button
                  key={id}
                  tone="primary"
                  size="sm"
                  icon="plus"
                  data-ui-placement={id}
                  onClick={onNewAgent}
                  className={cx("rounded-control whitespace-nowrap", !dirPlacements.live && "max-sm:hidden")}
                >
                  {t("agentspage.new_agent")}
                </Button>
              );
            }
            if (id === AGENTS_DIR_NEW_TERMINAL && panes) {
              return (
                /* projected core/agents.directory-new-terminal button */
                <Button
                  key={id}
                  tone="secondary"
                  size="sm"
                  icon="terminal"
                  data-ui-placement={id}
                  onClick={() => setNewTerminalOpen(true)}
                  className="rounded-control whitespace-nowrap"
                >
                  {t("terminal-terminalpage.new_terminal")}
                </Button>
              );
            }
            if (id === AGENTS_DIR_SHELL && panes) {
              return (
                /* projected core/agents.directory-shell button */
                <Button
                  key={id}
                  tone="secondary"
                  size="sm"
                  icon={homeShells ? "terminal" : "list"}
                  data-ui-placement={id}
                  onClick={() => navigate(homeShells ? { name: "shell" } : { name: "terminal", view: "terminals" })}
                  className="rounded-control whitespace-nowrap"
                >
                  {homeShells ? t("sidebar.nav_shell") : t("session-history.open_terminals")}
                </Button>
              );
            }
            return null;
          })}
        </div>
      </div>

      {/* Session rows */}
      {sessions.length === 0 ? (
        <div className="rounded-card bg-surface px-5 py-10 text-center shadow-hairline">
          <p className="text-card-title font-medium text-ink">{t("agentspage.dir_empty_title")}</p>
          <p className="mx-auto mt-1.5 max-w-md text-meta text-ink-3">{t("agentspage.dir_empty_body")}</p>
          <div className="mt-4 flex justify-center">
            {/* host-protected empty-state primary creation CTA */}
            <Button tone="primary" icon="plus" onClick={onNewAgent} className="rounded-control whitespace-nowrap">
              {t("agentspage.new_agent")}
            </Button>
          </div>
        </div>
      ) : filtered.length === 0 ? (
        <div className="rounded-card bg-surface px-5 py-8 text-center shadow-hairline">
          <p className="text-meta text-ink-2">{t("agentspage.dir_filter_empty")}</p>
          <div className="mt-3 flex justify-center">
            {/* host-protected reset button for empty filtered list */}
            <Button tone="secondary" size="sm" onClick={() => setFilter("all")} className="rounded-control whitespace-nowrap">
              {t("agentspage.dir_filter_all")}
            </Button>
          </div>
        </div>
      ) : (
        <ul className="flex flex-col gap-2" data-testid="agents-directory-list">
          {filtered.map((s) => {
            const key = sessionKey(s);
            const st = stateOf(s);
            const awaiting = awaitsReply(s);
            const finished = justFinished(s);
            const waiting = backgroundWaiting(s);
            const sessionIx = interactions.filter((ix) => ix.machine_id === s.machine_id && ix.session_id === s.session_id);
            const pending = pendingApprovalsFor(s, interactions);
            const title = sessionTitle(s);
            const machineName = machineWithHub(s.machine_id, machines);
            const folder = spaceLabel(s) || baseName(s.cwd);
            const rawPreview = rowLine(s, sessionIx[0], awaiting, finished);
            // The fallback is the session's last words as raw Markdown; the card's one line shows the plain summary
            // the sidebar rows already use (plainMarkdown), so marks never leak into the card (#27390).
            const fallbackPreview = plainMarkdown(sessionPreview(s)).trim();
            const preview = rawPreview && !rawPreview.lead && fallbackPreview && rawPreview.text === stateName(st)
              ? undefined
              : rawPreview;
            const isActive = activeSessionKey === key;
            const sessionHref = href({ name: "session", mid: s.machine_id, sid: s.session_id });

            return (
              <li
                key={key}
                data-agent-directory-row={key}
                className={cx(
                  "group relative flex items-start gap-3 rounded-card bg-surface px-3.5 py-3 shadow-hairline transition-colors hover:bg-hover/60 sm:px-4",
                  isActive && "ring-1 ring-accent",
                )}
              >
                <div className="mt-0.5 shrink-0">
                  <CodingAgentAvatar session={s} size={32} ring="surface" />
                </div>

                <a
                  href={sessionHref}
                  onClick={(e) => {
                    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                    e.preventDefault();
                    openSession(s);
                  }}
                  className="min-w-0 flex-1 text-left focus-visible:outline-2 focus-visible:outline-accent"
                >
                  <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                    <span className="min-w-0 truncate text-card-title font-medium text-ink">
                      {title}
                    </span>
                    <StatePill state={st} awaiting={awaiting} waiting={waiting} />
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
                    {preview ? (
                      <>
                        {preview.lead && (
                          <span className={cx("font-medium", preview.tone === "needs" ? "text-status-needs-ink" : preview.tone === "reply" ? "text-ink-2" : "text-ink-2")}>
                            {preview.lead}
                          </span>
                        )}
                        {preview.text}
                      </>
                    ) : fallbackPreview || t("agentspage.dir_no_messages")}
                  </p>
                </a>

                <div className="flex shrink-0 items-center gap-1.5 pt-0.5">
                  {s.updated_at && (
                    <When at={s.updated_at} className="hidden text-submeta whitespace-nowrap text-ink-3 sm:inline" />
                  )}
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
                </div>
              </li>
            );
          })}
        </ul>
      )}

      {paged && pagedSnap.hasMore && (
        <div className="mt-4 flex justify-center">
          {/* host-protected pagination button */}
          <Button
            tone="secondary"
            size="sm"
            busy={pagedSnap.loadingMore}
            onClick={() => void runtimeAgents.more()}
            className="rounded-control whitespace-nowrap"
          >
            {t("paged-agents.more")}
          </Button>
        </div>
      )}

      {rowMenu && (
        <AgentRowMenu
          s={rowMenu.s}
          anchor={rowMenu.anchor}
          onClose={() => setRowMenu(null)}
          onRename={setRenaming}
          onDelete={setDeleting}
          onLinkTodo={setLinkTarget}
          onMoveToDirection={setMoveTarget}
        />
      )}
      {renaming && <RenameDialog open session={renaming} onClose={() => setRenaming(null)} />}
      {deleting && (
        <DeleteSessionDialog
          open
          session={deleting}
          machineName={machineWithHub(deleting.machine_id, machines)}
          onClose={() => setDeleting(null)}
        />
      )}
      <LinkTodoDialog open={Boolean(linkTarget)} session={linkTarget ?? undefined} onClose={() => setLinkTarget(null)} />
      <MoveToDirectionDialog open={Boolean(moveTarget)} session={moveTarget} onClose={() => setMoveTarget(null)} />
      <NewTerminalDialog open={newTerminalOpen} onClose={() => setNewTerminalOpen(false)} />
      {adding.dialog}
    </div>
  );
}

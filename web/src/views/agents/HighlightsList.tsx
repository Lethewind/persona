// Lazy-loaded Agents Highlights tab view (#18803, #18807).
// Renders server-ranked needs_you / focused / recent_quiet groups reusing SessionRow, Section, NeedsCount, ShowMoreRow, and AgentRowMenu.
import { useCallback, useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { t } from "../../i18n";
import {
  cachedAgentsHighlights,
  fetchAgentsHighlights,
  filterHighlightGroups,
  FOCUSED_PREVIEW_LIMIT,
  formatHighlightGroupTitle,
  formatHighlightReason,
  HighlightsUnsupportedError,
  itemKey,
  lockHighlightGroupsOrder,
  resolveHighlightSession,
  type AgentsHighlights,
  type HighlightsGroup,
  type HighlightsItem,
} from "../../lib/agent-highlights";
import { baseName } from "../../lib/format";
import { machineWithHub } from "../../lib/mesh";
import { useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { useSidebarEngaged } from "../../lib/sidebar-engaged";
import { useStore } from "../../lib/store";
import { useFolded } from "../../lib/use-folded";
import type { Machine, Session } from "../../lib/types";
import type { MenuAt } from "../../ui/menu-model";
import { ListError } from "../../ui/ListError";
import { StatusMark } from "../../ui/StatusMark";
import { useNow } from "../../ui/atoms";
import { AgentRowMenu } from "../AgentMenus";
import { DeleteSessionDialog, RenameDialog } from "../chat/SessionDialogs";
import { lazyDialog } from "../LazyOverlay";
import { LinkTodoDialog } from "../LinkTodoDialog";

const MoveToDirectionDialog = lazyDialog(() => import("../MoveToDirectionDialog").then((m) => m.MoveToDirectionDialog));
import { type GoFn, GroupCount, type RegFn, rowKey, type RowMenuFn, Section, SidebarGroup } from "../SidebarParts";
import { useSidebarRows } from "../sidebar-rows-surface";
import { NeedsCount, ShowMoreRow } from "../SidebarSection";
import { ListLoading } from "../../ui/ListError";
import { spaceLabel } from "../../lib/space-name";

const REFRESH_THROTTLE_MS = 5_000;

export interface HighlightsListProps {
  groupsRef: RefObject<HTMLDivElement | null>;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  query: string;
  hubUnreachable: boolean;
  onClearQuery?: () => void;
  onViewAll: () => void;
  onUnsupported: () => void;
}

function HighlightsSection({
  group,
  first,
  machines,
  liveByMachine,
  summaries,
  nowMs,
  reg,
  hover,
  activeKey,
  go,
  onRowMenu,
}: {
  group: HighlightsGroup;
  first: boolean;
  machines: readonly Machine[];
  liveByMachine: Readonly<Record<string, readonly Session[]>>;
  summaries: readonly Session[];
  nowMs: number;
  reg: RegFn;
  hover: (k: string | null) => void;
  activeKey: string;
  go: GoFn;
  onRowMenu: RowMenuFn;
}) {
  const { SessionRow } = useSidebarRows();
  const holds = group.items.some((it) => `s:${it.machine_id}/${it.session_id}` === activeKey);
  const [folded, toggleFolded] = useFolded(`highlights:${group.id}`, group.default_folded, { follow: true, holds });
  const [expandedAll, setExpandedAll] = useState(false);

  const isNeedsYou = group.kind === "needs_you";
  const isFocused = group.kind === "focused";
  const canPreviewCap = isFocused && group.items.length > FOCUSED_PREVIEW_LIMIT;
  const visibleItems = canPreviewCap && !expandedAll ? group.items.slice(0, FOCUSED_PREVIEW_LIMIT) : group.items;
  const hiddenCount = group.items.length - visibleItems.length;

  const title = formatHighlightGroupTitle(group);
  const resolvedCount = useMemo(() => {
    if (!isNeedsYou) return group.items.length;
    const counted = group.items.reduce((acc, it) => {
      const s = resolveHighlightSession(it, liveByMachine, summaries);
      return acc + (s.view?.counted === true ? 1 : 0);
    }, 0);
    return counted > 0 ? counted : group.items.length;
  }, [group.items, isNeedsYou, liveByMachine, summaries]);

  const renderItem = (it: HighlightsItem) => {
    const s = resolveHighlightSession(it, liveByMachine, summaries);
    const k = rowKey(s);
    const where = [
      machines.length > 1 ? machineWithHub(s.machine_id, [...machines]) : "",
      spaceLabel(s) || baseName(s.cwd),
    ].filter(Boolean).join(" · ");
    const subline = formatHighlightReason(it, nowMs);
    return (
      <SessionRow
        key={itemKey(it)}
        s={s}
        k={k}
        reg={reg}
        hover={hover}
        active={activeKey === k}
        to={{ name: "session", mid: s.machine_id, sid: s.session_id }}
        go={go}
        hint={where}
        pinned={it.pinned}
        subline={subline}
        showTodoTag={it.reason_code !== "todo"}
        onMenu={onRowMenu}
      />
    );
  };

  // Needs you is always visible without opening anything (DESIGN_SYSTEM.md 3.4).
  if (isNeedsYou) {
    return (
      <SidebarGroup
        className={first ? "mt-1" : "mt-3"}
        heading={
          <div className="relative flex select-none items-center gap-1.5 px-2 pb-1">
            <StatusMark state="needs_you" size="sm" label={false} />
            <span className="min-w-0 flex-1 truncate text-submeta font-semibold text-ink-2">{title}</span>
            <NeedsCount n={resolvedCount} />
          </div>
        }
      >
        <div data-highlights-group={group.kind} className="flex flex-col gap-px">
          {visibleItems.map(renderItem)}
        </div>
      </SidebarGroup>
    );
  }

  return (
    <Section
      first={first}
      title={title}
      folded={folded}
      onToggle={toggleFolded}
      right={<GroupCount n={resolvedCount} label={`${title} ${resolvedCount}`} />}
    >
      <div data-highlights-group={group.kind} className="flex flex-col gap-px">
        {visibleItems.map(renderItem)}
        {canPreviewCap && (
          <div data-highlights-expand>
            <ShowMoreRow
              label={expandedAll ? t("agents-highlights.show_less") : t("agents-highlights.show_more", { count: hiddenCount })}
              onClick={() => setExpandedAll((v) => !v)}
            />
          </div>
        )}
      </div>
    </Section>
  );
}

export function HighlightsList({
  groupsRef,
  reg,
  hover,
  activeKey,
  go,
  query,
  hubUnreachable,
  onClearQuery,
  onViewAll,
  onUnsupported,
}: HighlightsListProps) {
  const chosen = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = chosen ?? knownDefault ?? null;

  const machines = useStore((s) => s.machines);
  const liveByMachine = useStore((s) => s.sessions);
  const summaries = useStore((s) => s.sessionSummaries);
  const pins = useStore((s) => s.pins);
  const mutes = useStore((s) => s.mutes);
  const todos = useStore((s) => s.todos);
  const assistant = useStore((s) => s.assistant);

  const [data, setData] = useState<AgentsHighlights | null>(() => cachedAgentsHighlights(manager));
  const [loading, setLoading] = useState(() => cachedAgentsHighlights(manager) === null);
  const [error, setError] = useState<string | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  const engaged = useSidebarEngaged(groupsRef);
  const lockedRef = useRef<HighlightsGroup[]>([]);
  const lastFetchRef = useRef(0);
  const timerRef = useRef<number | null>(null);
  const nowMs = useNow(60_000, Boolean(data?.groups.length));

  const [rowMenu, setRowMenu] = useState<{ s: Session; anchor: HTMLElement; at?: MenuAt; readSource?: () => Session | undefined } | null>(null);
  const [renaming, setRenaming] = useState<Session | null>(null);
  const [deleting, setDeleting] = useState<Session | null>(null);
  const [linkTarget, setLinkTarget] = useState<Session | null>(null);
  const [moveTarget, setMoveTarget] = useState<Session | null>(null);
  const onRowMenu = useCallback<RowMenuFn>((s, anchor, at, readSource) => {
    setRowMenu((m) => (!at && m?.anchor === anchor ? null : { s, anchor, at, readSource }));
  }, []);

  const load = useCallback((force = false) => {
    const now = Date.now();
    if (!force && now - lastFetchRef.current < REFRESH_THROTTLE_MS) {
      if (timerRef.current === null) {
        const wait = REFRESH_THROTTLE_MS - (now - lastFetchRef.current);
        timerRef.current = window.setTimeout(() => {
          timerRef.current = null;
          setRefreshTick((n) => n + 1);
        }, wait);
      }
      return;
    }
    lastFetchRef.current = now;
    setRefreshTick((n) => n + 1);
  }, []);

  useEffect(() => {
    const ctrl = new AbortController();
    const cached = cachedAgentsHighlights(manager);
    if (cached && !data) setData(cached);
    setLoading((prev) => prev && cached === null);
    lastFetchRef.current = Date.now();
    fetchAgentsHighlights(manager, ctrl.signal).then(
      (res) => {
        if (ctrl.signal.aborted) return;
        setData(res);
        setError(null);
        setLoading(false);
      },
      (err: unknown) => {
        if (ctrl.signal.aborted) return;
        if (err instanceof HighlightsUnsupportedError) {
          onUnsupported();
          return;
        }
        setLoading(false);
        setError(err instanceof Error ? err.message : String(err));
      },
    );
    return () => ctrl.abort();
  }, [manager, refreshTick, onUnsupported]);

  const firstMountRef = useRef(true);
  useEffect(() => {
    if (firstMountRef.current) {
      firstMountRef.current = false;
      return;
    }
    load(false);
  }, [liveByMachine, summaries, pins, mutes, todos, assistant, load]);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") load(false);
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
        timerRef.current = null;
      }
    };
  }, [load]);

  const rawGroups = data?.groups ?? [];
  const stabilizedGroups = useMemo(() => {
    if (engaged && lockedRef.current.length > 0) {
      return lockHighlightGroupsOrder(lockedRef.current, rawGroups);
    }
    lockedRef.current = rawGroups;
    return rawGroups;
  }, [engaged, rawGroups]);

  const filteredGroups = useMemo(
    () => filterHighlightGroups(stabilizedGroups, query, liveByMachine, summaries),
    [stabilizedGroups, query, liveByMachine, summaries],
  );

  const hasQuery = query.trim().length > 0;
  const offlineOrError = hubUnreachable || Boolean(error);

  return (
    <div data-agents-highlights>
      {offlineOrError && data && (
        <div data-highlights-offline className="mx-1 mt-1.5 rounded-row bg-inset px-2 py-1 text-submeta text-ink-3">
          {t("agents-highlights.offline_cached")}
        </div>
      )}

      {loading && !data && (
        <ListLoading />
      )}

      {!loading && !data && error && (
        <ListError text={t("sidebar.agents_read_failed")} original={error} onRetry={() => load(true)} />
      )}

      {!loading && data && rawGroups.length === 0 && (
        <div data-highlights-empty className="mx-1 mt-2 rounded-[10px] border border-hairline bg-inset/50 px-3 py-4 text-center">
          <div className="text-tree-row font-medium text-ink-2">{t("agents-highlights.empty_title")}</div>
          <p className="mt-1 text-submeta leading-4 text-ink-3">{t("agents-highlights.empty_body")}</p>
          <button
            type="button"
            data-highlights-view-all
            onClick={onViewAll}
            className="touch-hit relative z-10 mt-2.5 inline-flex items-center justify-center rounded-full bg-surface px-3 py-1 text-label font-medium text-ink shadow-btn transition-colors hover:bg-hover"
          >
            {t("agents-highlights.view_all_agents")}
          </button>
        </div>
      )}

      {!loading && data && rawGroups.length > 0 && hasQuery && filteredGroups.length === 0 && (
        <div className="mt-2 flex items-center gap-2 px-2 py-1.5 text-label text-ink-3">
          <span className="min-w-0 flex-1 truncate">{t("sidebar.no_match")}</span>
          {onClearQuery && (
            <button
              type="button"
              onClick={onClearQuery}
              className="touch-hit relative z-10 shrink-0 whitespace-nowrap rounded-control px-1.5 py-0.5 text-label font-medium text-accent-ink hover:bg-hover"
            >
              {t("sidebar.show_all")}
            </button>
          )}
        </div>
      )}

      {filteredGroups.map((g, i) => (
        <HighlightsSection
          key={g.id}
          group={g}
          first={i === 0}
          machines={machines}
          liveByMachine={liveByMachine}
          summaries={summaries}
          nowMs={nowMs}
          reg={reg}
          hover={hover}
          activeKey={activeKey}
          go={go}
          onRowMenu={onRowMenu}
        />
      ))}

      {rowMenu && (
        <AgentRowMenu
          s={rowMenu.s}
          readSource={rowMenu.readSource}
          anchor={rowMenu.anchor}
          at={rowMenu.at}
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
      <MoveToDirectionDialog open={Boolean(moveTarget)} session={moveTarget ?? undefined} onClose={() => setMoveTarget(null)} />
    </div>
  );
}

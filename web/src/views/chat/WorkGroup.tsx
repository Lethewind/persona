// One folded execution summary while running or completed; manual expansion reveals its complete trace (#2602): with
// intermediate narration and flat action groups, with one rail and one latest-text slot (#10247).
import { type ComponentProps, lazy, memo, type ReactElement, type ReactNode, type RefObject, Suspense, useContext, useEffect, useMemo, useRef, useState } from "react";
import { childMachineOf, childSessionOf, isChildSessionStep } from "../../lib/child-cards";
import { useSessionLive, useSessionLiveRetry } from "../../lib/live";
import type { Interaction, Item } from "../../lib/types";
import { actionSummary, groupTitle, isThinkingOnlyGroup, thinkingOnlyTitle, nestedLineDefault, togglesLiveOverride, workLineOpen, workLineOpens, isAgentStep, isCollaborationStep, isPlanStep, isRowStep, isWorkflowStep, type AgentStatus, type ToolStep, type WorkGroupNode, type WorkLineStyle, type WorkNode } from "../../lib/work-groups";
import type { WorkflowCalls } from "../../lib/workflow-reads";
import type { Segment, Step } from "../../lib/turns";
import { Collapse, cx, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export const WORK_GROUP_HEADER_BASE = "flex w-full min-w-0 items-center gap-1.5 py-[2px] text-left select-none [@media(pointer:coarse)]:-my-[7.5px] [@media(pointer:coarse)]:min-h-10";
import { useFreshWords } from "./fresh-words";
import { inOpenedFold, openFoldRange, useExpanded, useLiveOverride } from "./expanded";
import { useReveal } from "./search-reveal";
import { stepWeight, useStepBudget, withinBudget } from "./work-budget";
import { nodeItemIds } from "../../lib/chat-search";
import { useStore } from "../../lib/store";
import { onDemand } from "../../lib/on-demand";
import { assignAwaitingSteps, candidatesFromToolSteps, NO_AWAITING, reuseAwaiting } from "../../lib/approval-wait";
import { AwaitingMapContext } from "../../lib/awaiting-context";
import type { LatestPlan } from "./latest-plan";

/** Re-exported for callers/tests that resolve the shared map from the chat view module. */
export { AwaitingMapContext };
import { Answer } from "./SegmentView";
import { Thumb } from "./LazyPhotos";
import { TurnStatusCapsule } from "./TurnStatusCapsule";
import { LiveThinking as LiveThinkingLine } from "./ThinkingCard";
import { retryWords } from "./running-status-words";
import { t } from "../../i18n";

// Tool rows, workflow call cards and their grouped task shell stay behind the collapsed summary (super rule 2) and
// preload on pointer/focus intent over the summary header so opening stays immediate without suspending the chat.
export const workActionRow = onDemand(() => import("./ActionRow"));
export const workWorkflowCard = onDemand(() => import("./WorkflowCard"));
export const workTaskCard = onDemand(() => import("./TaskCard"));
const workNoticeRow = onDemand(() => import("./Steps"));

/** Preloads the opened-summary row and task card chunks (used by tests that assert synchronously after expand). */
export const preloadWorkDetails = () => Promise.all([workActionRow.load(), workWorkflowCard.load(), workTaskCard.load(), workNoticeRow.load()]);

function ActionRow(props: ComponentProps<typeof import("./ActionRow").ActionRow>) {
  const mod = workActionRow.useModule(true);
  return mod ? <mod.ActionRow {...props} /> : null;
}

function NoticeRow(props: ComponentProps<typeof import("./Steps").NoticeRow>) {
  const mod = workNoticeRow.useModule(true);
  return mod ? <mod.NoticeRow {...props} /> : null;
}

function WorkflowCallCard(props: ComponentProps<typeof import("./WorkflowCard").WorkflowCallCard>) {
  const mod = workWorkflowCard.useModule(true);
  return mod ? <mod.WorkflowCallCard {...props} /> : null;
}

function TaskCardGroup(props: ComponentProps<typeof import("./TaskCard").TaskCardGroup>) {
  const mod = workTaskCard.useModule(true);
  return mod ? <mod.TaskCardGroup {...props} /> : <>{props.children}</>;
}

// Subagent cards load when their row is drawn, including standalone collaboration rows.
const SubagentCard = lazy(() => import("./SubagentCard").then((m) => ({ default: m.SubagentCard })));
// the header with the plan's chip after it loads with the plan, off the first screen
const PlanHead = lazy(() => import("./PlanCard").then((m) => ({ default: m.PlanHead })));
// Thought rows too (#5155), with their emphasis parser: only an opened summary draws them.
const ThinkingRow = lazy(() => import("./ThinkingRow").then((m) => ({ default: m.ThinkingRow })));
// A child session's card (#5120) the same way: drawn only once the work summary it sits in is opened.
const ChildSessionCard = lazy(() => import("./ChildSessionCard").then((m) => ({ default: m.ChildSessionCard })));
// A Codex visualization fragment (#10321) the same way: its runtime is a lazy chunk off the first screen.
const VisualizationCard = lazy(() => import("./VisualizationCard"));

export interface WorkProps {
  mid: string;
  sid: string;
  /** Keys the reader's open / closed state (expanded.ts) to this chat. */
  scope: string;
  expandFold: (f: Item) => Promise<boolean | void>;
  agentStatus: (s: ToolStep) => AgentStatus;
  /** The Workflow calls whose run the hub lists (#3434): those draw the run's card. */
  workflowCalls?: WorkflowCalls;
  /** An action group inside the manually opened summary; it shares the outer rail and indentation. */
  nested?: boolean;
  /** Inside an open group: whether its outermost group is live. A call without its result spins while it is, in every
   *  inner group, a finished one too (the run was over, the call may not be); nested groups keep their outer's. */
  rowsLive?: boolean;
  /** The exchange these steps are of (its segment's id): what of it the reader opened is kept under it. */
  segment?: string;
  /** Show every tool's original input/result in place in an opened supervision trace. */
  trace?: boolean;
  /** How its work lines open (work-groups.ts workLineOpen): "assistant" in a Persona conversation; "agents" when unset. */
  lineStyle?: WorkLineStyle;
  collaborationRoles?: boolean;
  manager?: string;
  /** The exchange these steps are of is still running. */
  turnLive?: boolean;
  /** The chat's newest plan (latest-plan.ts, the pill's), set on its last exchange while it runs or once it was cut
   *  short: the outermost header shows it as a chip (PlanCard.tsx PlanHead). Every plan update is a row among the steps. */
  plan?: LatestPlan;
  /** Loaded segments for resolving per-step jump anchors lazily inside PlanCard when the reveal flyout opens. */
  planSegs?: readonly Segment[];
  /** The exchange ended in a model API error or an interruption (Segment.cut): the plan's chip stays while steps are left. */
  cut?: boolean;
  /** The outermost group's fold fetch failed and is waiting for manual retry: suppress the fold loading spinner. */
  foldFailed?: boolean;
  /** Semantic stage label for a live foreground turn header, passed from ChatView's current RunStep. */
  liveLabel?: string;
  /** Suppress live thinking indicator when `core/message.thinking-block` is hidden or rendered in its own block. */
  hideThinking?: boolean;
  /** Render a top-level thinking-only group using the Thinking heading. */
  thinkingBlock?: boolean;
}

/** A Workflow call that draws its run's card (the hub lists the run); one that does not is the row it always was. */
const workflowCard = (s: ToolStep, p: WorkProps) => isWorkflowStep(s) && Boolean(s.use.tool_use_id && p.workflowCalls?.known.has(s.use.tool_use_id));

/** A step drawn as an action row, sitting with the rows next to it. */
const drawnAsRow = (s: Step, p: WorkProps): s is ToolStep =>
  !(p.collaborationRoles && isCollaborationStep(s)) &&
  ((p.trace && s.kind === "tool") || isRowStep(s) || (isWorkflowStep(s) && !workflowCard(s, p)) || isPlanStep(s));

/** A step drawn as a task the agent started (TaskCard): a subagent, a child session or a workflow run. Those next to
 *  each other are rows of one card (#24666, P6 Q3), in the order they were started. */
const drawnAsTask = (s: Step, p: WorkProps): s is ToolStep =>
  !p.trace && s.kind === "tool" && (isChildSessionStep(s) || isAgentStep(s) || workflowCard(s, p));

const READ_TOOLS = new Set(["Read", "NotebookRead"]);
const EDIT_TOOLS = new Set(["Edit", "Write", "MultiEdit", "NotebookEdit"]);
const CMD_TOOLS = new Set(["Bash", "Shell", "shell", "exec_command", "PowerShell"]);
const SEARCH_TOOLS = new Set(["Grep", "Glob", "WebSearch", "WebFetch"]);
const SUBAGENT_TOOLS = new Set(["Agent", "Task"]);

/** Collect every tool call inside a list of work nodes or steps (including nested groups). */
export function collectToolSteps(items: readonly (WorkNode | Step)[]): ToolStep[] {
  const out: ToolStep[] = [];
  for (const item of items) {
    if (item.kind === "group") out.push(...collectToolSteps(item.children));
    else if (item.kind === "step") {
      if (item.step.kind === "tool") out.push(item.step);
    } else if (item.kind === "tool") {
      out.push(item);
    }
  }
  return out;
}

/** Aggregate tool calls in a WorkGroup into a concise Chinese summary string (e.g. 「读 3 个文件、编辑 1 处」). */
export function summarizeWorkSteps(steps: readonly (WorkNode | Step)[]): string {
  const tools = collectToolSteps(steps);
  if (!tools.length) return "";
  let reads = 0;
  let edits = 0;
  let cmds = 0;
  let searches = 0;
  let agents = 0;
  let other = 0;
  for (const step of tools) {
    const name = step.use.tool_name ?? "";
    if (READ_TOOLS.has(name)) reads++;
    else if (EDIT_TOOLS.has(name)) edits++;
    else if (CMD_TOOLS.has(name)) cmds++;
    else if (SEARCH_TOOLS.has(name)) searches++;
    else if (SUBAGENT_TOOLS.has(name)) agents++;
    else other++;
  }
  const parts: string[] = [];
  if (reads) parts.push(t("chat-workgroup-details.summary_reads", { count: reads }));
  if (edits) parts.push(t("chat-workgroup-details.summary_edits", { count: edits }));
  if (cmds) parts.push(t("chat-workgroup-details.summary_cmds", { count: cmds }));
  if (searches) parts.push(t("chat-workgroup-details.summary_searches", { count: searches }));
  if (agents) parts.push(t("chat-workgroup-details.summary_agents", { count: agents }));
  if (other) parts.push(t("chat-workgroup-details.summary_other", { count: other }));
  return parts.join(t("chat-workgroup-details.summary_sep"));
}

/** Every fold under a group, nested ones too: opening it fetches their steps. */
function foldsOf(g: WorkGroupNode): Item[] {
  return g.children.flatMap((c) => (c.kind === "group" ? foldsOf(c) : c.step.kind === "fold" ? [c.step.item] : []));
}

/** Whether a group's subtree has any visible step outside unloaded folds. */
function hasNonFoldContent(nodes: readonly WorkNode[]): boolean {
  return nodes.some((c) => (c.kind === "group" ? hasNonFoldContent(c.children) : c.step.kind !== "fold"));
}

/** The screen's status line while this exchange is live (contract §3): a thinking line at the live group's end. Read
 *  here, not handed down: it changes about once a second while the agent works, and only this line shows it (#5417). */
function useThinkingNow(mid: string, sid: string) {
  const status = useSessionLive(mid, sid);
  return status?.thinking ? <LiveThinkingLine /> : null;
}

function LiveThinking({ mid, sid }: { mid: string; sid: string }) {
  return useThinkingNow(mid, sid);
}

const WORK_RAIL = "ml-1.5 border-l-2 border-tool-rail";
/** What makes an opened outermost header stick, and says when it is stuck (#32808): with the first summary opened. */
const headWatch = onDemand(() => import("./work-head-watch"));
/** How long an outermost header stays pinned after its summary is folded: the fold's own longest run (atoms.tsx
 *  Collapse), so the header holds its place over the steps going away instead of jumping back to where it starts. */
const UNPIN_AFTER = 450;

/** What an opened outermost header shows at its end while it is stuck at the top of the chat (work-head.ts). */
function StuckCollapse() {
  return (
    <span data-work-collapse className="ml-auto hidden shrink-0 items-center gap-1 pl-3 text-[length:var(--chat-secondary)] text-ink-3">
      {t("ui-disclosure.collapse")}
      <Icon name="chevronRight" size={12} stroke={2.2} style={{ transform: "rotate(-90deg)" }} />
    </span>
  );
}

/** The outermost header `head`, with the exchange's plan as a chip after it where it has one (`plan`, PlanCard.tsx
 *  PlanHead, loaded with it): the header alone until then. `collapse`: the summary is open (its Collapse). */
const planSlot = (plan: unknown, head: ReactElement, g: WorkGroupNode, p: WorkProps, collapse?: () => void) =>
  plan ? (
    <Suspense fallback={head}>
      <PlanHead head={head} g={g} p={p} collapse={collapse} />
    </Suspense>
  ) : (
    head
  );

/** `limit`: inside an open group whose budget (work-budget.ts) does not reach all of this one, how many of its steps it
 *  draws for now. */
export const WorkGroup = memo(function WorkGroup({ g, p, limit, liveAnswerTarget }: { g: WorkGroupNode; p: WorkProps; limit?: number; liveAnswerTarget?: RefObject<HTMLDivElement | null> }) {
  // an outer group whose folded steps the reader just opened: open under whatever key it has once they are in
  const style = p.lineStyle ?? "agents";
  const turnLive = Boolean(p.turnLive ?? g.live) && g.live && !p.nested;
  const key = `${p.scope}${g.id}`;
  const [remembered, setRemembered] = useExpanded(key, p.nested ? (!p.rowsLive || g.live) && nestedLineDefault(style) : inOpenedFold(p.scope, g.seq));
  // All conversation styles keep manual run toggles separately, then collapse on completion (#2602).
  const runToggle = togglesLiveOverride(style, turnLive);
  const [liveOverride, setLiveOverride] = useLiveOverride(key, runToggle);
  const setOpen = runToggle ? setLiveOverride : setRemembered;
  // A run just superseded by narration closes inside the trace the reader opened.
  const [wasLive, setWasLive] = useState(g.live);
  if (wasLive !== g.live) {
    setWasLive(g.live);
    if (p.nested && p.rowsLive && wasLive) setRemembered(false);
  }
  const actions = useMemo(() => (p.nested ? actionSummary(g) : null), [p.nested, g]);
  const topLiveCapsule = !p.nested && g.live;
  // A finished nested run of only thinking steps gets the static Thinking label
  // instead of the duration title, avoiding a redundant "Worked for Ns" wrapper
  // under a live "Working…" capsule (#20097).
  const thinkingOnly = (p.nested || p.thinkingBlock) && isThinkingOnlyGroup(g);
  const thinkingOnlyHeading = thinkingOnly ? thinkingOnlyTitle() : "";
  // In a Persona conversation the dock bar is hidden, so a model retry shows here instead of "Replying…" (#30411).
  const liveRetry = useSessionLiveRetry(p.mid, p.sid, topLiveCapsule && style === "assistant");
  const retryHeading = liveRetry ? retryWords(liveRetry) : null;
  const liveHeading = retryHeading || p.liveLabel;
  const heading = p.nested && actions?.text ? actions.text : topLiveCapsule && liveHeading ? liveHeading : thinkingOnlyHeading || groupTitle(g);
  const [loading, setLoading] = useState(false);
  // a fetch that failed (the hub restarting, the network): the group says so, and "Retry" runs it again
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const opens = workLineOpens(g, style, turnLive);
  const open = workLineOpen({ style, turnLive, remembered, liveOverride }) && opens;
  const rowsLive = p.nested ? Boolean(p.rowsLive) : g.live;
  const foldFailed = p.nested ? Boolean(p.foldFailed) : failed && !loading;
  const inside = useMemo(() => ({ ...p, nested: true, rowsLive, foldFailed }), [p, rowsLive, foldFailed]);
  const preloadWorkIntent = () => {
    void workActionRow.load().catch(() => {});
    const tools = collectToolSteps(g.children);
    if (tools.some((s) => drawnAsTask(s, p))) void workTaskCard.load().catch(() => {});
    if (tools.some((s) => workflowCard(s, p))) void workWorkflowCard.load().catch(() => {});
  };
  const toggle = () => {
    const next = !open;
    if (next) preloadWorkIntent();
    setOpen(next);
    if (next) for (const f of foldsOf(g)) if (f.fold) openFoldRange(p.scope, f.seq, f.fold.through_seq);
  };
  // a long trace is drawn a screenful at a time (work-budget.ts): the outermost group keeps the budget, nested ones draw
  // what it leaves them; a jump to a call in it (jump.ts) draws it whole
  const budget = useStepBudget(p.nested ? undefined : key, open && !p.nested, stepWeight(g) - 1, g.live);
  const drawn = p.nested ? limit : budget.drawn;
  // a search hit inside it (search-reveal.ts): it opens, with every step drawn so the hit's row is there to land on,
  // and "Back to where you were" closes it again
  const ids = useMemo(() => nodeItemIds(g.children), [g.children]);
  useReveal(p.scope, ids, () => {
    budget.showAll();
    if (open || !opens) return;
    toggle();
    return () => setOpen(false);
  });
  // an open group's folded steps are fetched: opened just now, or remembered open when the chat comes back (#1996: it
  // stayed at "Loading N steps" then); once in, the folds are gone and this has nothing left to do. The outer group fetches
  // its nested groups' folds too.
  const folds = useMemo(() => (open && !p.nested ? foldsOf(g) : []), [open, p.nested, g]);
  const foldKey = folds.map((f) => f.id).join(" ");
  const expandFold = p.expandFold;
  useEffect(() => {
    // every fold is in: done. A run cut short by the last fold coming in (its key changed) does not get to say so, and
    // the header's spinner kept spinning (#1614)
    if (!foldKey) {
      setFailed(false);
      setLoading(false);
      return;
    }
    let live = true;
    setLoading(true);
    setFailed(false);
    folds
      // each fold that comes in runs this again with the rest: this run stops there
      .reduce<Promise<boolean | void>>(
        (done, f) =>
          done.then(() =>
            live
              ? Promise.resolve()
                  .then(() => expandFold(f))
                  .then((ok) => {
                    if (live && ok === false) setFailed(true);
                  })
                  .catch(() => live && setFailed(true))
              : undefined,
          ),
        Promise.resolve(),
      )
      .catch(() => live && setFailed(true))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
    // the folds by their ids: a new `g` with the same folds is not a new fetch
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [foldKey, expandFold, attempt]);
  const compactHeader = !p.nested && !g.live;
  // An opened outermost summary's header stays at the top of the chat while its steps scroll (#32808, work-head.ts);
  // pinned until its fold has run, so it holds its place while the steps go. The mark and its stuck watch follow the
  // pin, not the open state: a header folded while stuck stays pinned through the fold's run and keeps its opaque
  // stuck fill over the steps going away.
  const outermostOpen = open && !p.nested;
  const [pinned, setPinned] = useState(outermostOpen);
  if (outermostOpen && !pinned) setPinned(true);
  useEffect(() => {
    if (outermostOpen || !pinned) return;
    const t = setTimeout(() => setPinned(false), UNPIN_AFTER);
    return () => clearTimeout(t);
  }, [outermostOpen, pinned]);
  const box = useRef<HTMLDivElement>(null);
  const mark = useRef<HTMLSpanElement>(null);
  useEffect(() => {
    if (!pinned) return;
    let stop: (() => void) | undefined;
    let gone = false;
    headWatch.load().then((m) => { if (!gone && mark.current && box.current) stop = m.watchWorkHead(mark.current, box.current); }, () => {});
    return () => { gone = true; stop?.(); };
  }, [pinned]);
  const chevron = <Icon name="chevronRight" size={14} stroke={2.2} className={cx("shrink-0 transition-transform duration-150 motion-reduce:transition-none", p.nested ? "text-ink-3" : "text-tool-ink")} style={{ transform: open ? "rotate(90deg)" : "none" }} />;
  const disclosure = opens && chevron;
  const leadingIcon = p.nested && actions?.text && actions.icon
    ? <Icon name={actions.icon} size={14} />
    : g.live
      ? <Spinner size={14} />
      : thinkingOnly ? <Icon name="light" size={14} /> : null;
  const titleText = p.nested && actions?.text ? actions.text : g.clock ? t(g.clock === "run" ? "chat-workgroup.run_clock" : "chat-workgroup.exchange_clock") : undefined;
  return (
    <div
      ref={box}
      className="flex w-full min-w-0 flex-col"
      data-work-group={g.live ? "live" : "done"}
      data-pin={pinned || undefined}
      data-group-id={g.id}
      data-ui-placement={!p.nested ? (p.thinkingBlock ? "core/message.thinking-block" : "core/message.work-steps") : undefined}
    >
      {pinned && <span aria-hidden className="relative block h-0"><span ref={mark} className="pointer-events-none absolute left-0 h-px w-px" /></span>}
      {planSlot(
        !p.nested && p.plan,
        topLiveCapsule ? (
          <TurnStatusCapsule
            mode={style === "assistant" ? "assistant" : "agents"}
            phase="working"
            tone="warm"
            label={heading}
            liveGroup={g}
            meta={loading ? <Spinner size={11} /> : undefined}
            metaDivider
            metaYields={Boolean(retryHeading)}
            disclosure={disclosure || chevron}
            trailing={outermostOpen ? <StuckCollapse /> : undefined}
            opens={opens}
            open={open}
            onClick={toggle}
            onIntent={opens ? preloadWorkIntent : undefined}
            title={titleText}
          />
        ) : (
          <button
            type="button"
            onClick={opens ? toggle : undefined}
            onPointerEnter={opens ? preloadWorkIntent : undefined}
            onPointerDown={opens ? preloadWorkIntent : undefined}
            onFocus={opens ? preloadWorkIntent : undefined}
            disabled={!opens}
            aria-expanded={opens ? open : undefined}
            title={titleText}
            // on a touch screen 40 tall, the margin taking back what it adds, so nothing around it moves
            className={cx(WORK_GROUP_HEADER_BASE, compactHeader && "motion-safe:animate-[fade-in_220ms_var(--ease-out-strong)_both]", opens ? "cursor-pointer transition-opacity hover:opacity-80" : "cursor-default")}
          >
            {!compactHeader && leadingIcon && <span className="inline-flex h-[1lh] shrink-0 items-center text-tool-ink">{leadingIcon}</span>}
            <span className={cx("min-w-0 translate-y-[1px] truncate text-[length:var(--chat-secondary)]", p.nested ? "font-medium text-work-step-ink" : "text-tool-ink")}>{heading}</span>
            {compactHeader && disclosure}
            {loading && <Spinner size={11} />}
            {!compactHeader && disclosure}
            {outermostOpen && <StuckCollapse />}
          </button>
        ),
        g,
        p,
        outermostOpen ? toggle : undefined,
      )}
      {open && failed && !loading && (
        <div className="mt-1 flex items-center gap-2 pl-5 text-[12px] text-ink-3" role="status">
          {t("chat-workgroup.load_failed")}
          <button type="button" onClick={() => setAttempt((n) => n + 1)} className="touch-hit rounded-control px-1.5 py-0.5 font-medium whitespace-nowrap text-accent-ink hover:bg-hover">{t("chat-workgroup.retry")}</button>
        </div>
      )}
      {(!foldFailed || hasNonFoldContent(g.children) || (g.live && !g.children.some((c) => c.kind === "group" && c.live))) && (
        <div className={liveAnswerTarget ? cx("mt-1 flex min-w-0 flex-col gap-2 pb-[2px]", WORK_RAIL) : "contents"} data-work-detail={liveAnswerTarget ? true : undefined}>
          <Collapse open={open} lazy>
            <div className={cx("flex min-w-0 flex-col gap-2 pl-3", liveAnswerTarget ? "pt-1 pb-[2px]" : "mt-1 py-[2px]", !p.nested && !liveAnswerTarget && WORK_RAIL)} data-work-detail={!liveAnswerTarget || undefined}>
              <WorkNodes nodes={g.children} p={inside} live={rowsLive} limit={drawn} />
              {/* once, in the innermost live group: a live timeline's last run is live too */}
              {!p.hideThinking && g.live && !g.children.some((c) => c.kind === "group" && c.live) && <LiveThinking mid={p.mid} sid={p.sid} />}
            </div>
          </Collapse>
          {/* Keep the current words visible while the earlier steps expand above them. */}
          {liveAnswerTarget && <div ref={liveAnswerTarget} className="min-w-0 pl-3" />}
        </div>
      )}
    </div>
  );
});

export type ClusterCategory = "read" | "search" | "command";

export interface WorkClusterNode {
  kind: "cluster";
  id: string;
  category: ClusterCategory;
  label: string;
  children: ToolStep[];
  hasError: boolean;
  hasRunning: boolean;
}

export type ClusteredWorkNode = WorkNode | WorkClusterNode;

const MIN_CLUSTER_SIZE = 3;

function clusterCategoryOf(node: WorkNode): ClusterCategory | null {
  if (node.kind !== "step" || node.step.kind !== "tool" || !isRowStep(node.step)) return null;
  const name = node.step.use.tool_name ?? "";
  if (READ_TOOLS.has(name)) return "read";
  if (SEARCH_TOOLS.has(name)) return "search";
  if (CMD_TOOLS.has(name)) return "command";
  return null;
}

function clusterLabel(category: ClusterCategory, count: number): string {
  switch (category) {
    case "read":
      return t("chat-workgroup-details.cluster_read", { count });
    case "search":
      return t("chat-workgroup-details.cluster_search", { count });
    case "command":
      return t("chat-workgroup-details.cluster_command", { count });
  }
}

/** Group >= 3 consecutive step nodes of the same clusterable category (read / search / command) into a collapsible cluster. */
export function clusterWorkChildren(children: readonly WorkNode[]): ClusteredWorkNode[] {
  const out: ClusteredWorkNode[] = [];
  let i = 0;
  while (i < children.length) {
    const cat = clusterCategoryOf(children[i]);
    if (!cat) {
      out.push(children[i++]);
      continue;
    }
    let j = i + 1;
    while (j < children.length && clusterCategoryOf(children[j]) === cat) j++;
    const count = j - i;
    if (count >= MIN_CLUSTER_SIZE) {
      const steps: ToolStep[] = [];
      for (let k = i; k < j; k++) {
        const node = children[k];
        if (node.kind === "step" && node.step.kind === "tool") steps.push(node.step);
      }
      out.push({
        kind: "cluster",
        id: `cluster-${cat}-${steps[0].id}`,
        category: cat,
        label: clusterLabel(cat, steps.length),
        children: steps,
        hasError: steps.some((s) => Boolean(s.result?.is_error)),
        hasRunning: steps.some((s) => !s.result),
      });
    } else {
      for (let k = i; k < j; k++) out.push(children[k]);
    }
    i = j;
  }
  return out;
}

/** The tasks the agent started next to each other, drawn as rows of one card (#24666, P6 Q3). */
type TaskRun = { kind: "tasks"; steps: ToolStep[] };

/** Nodes in order; tool calls next to each other sit together without a gap, like cindy's tool segments; the tasks the
 *  agent started are rows of one card, in the order it started them (#5030, #24666). `fade`: the agent's words among
 *  them that just came in fade in (fresh-words.ts); not inside a group. `limit`: only the first that many steps for
 *  now (an open group's budget, work-budget.ts); absent, all of them. */
export function WorkNodes({ nodes, p, live, fade, limit, liveAnswerTarget }: { nodes: WorkNode[]; p: WorkProps; live?: boolean; fade?: boolean; limit?: number; liveAnswerTarget?: RefObject<HTMLDivElement | null> }) {
  const { shown, limits } = withinBudget(nodes, limit);
  const inheritedAwaiting = useContext(AwaitingMapContext);
  // Under a shared map the cards are not read here, so their changes do not redraw these nodes.
  const interactions = useStore((s) => (inheritedAwaiting ? undefined : s.interactions));
  // Resolve command-only approval cards once against every tool step in this subtree, one-to-one, so two identical
  // in-flight calls do not both read as waiting for the same card (review r2/r3). When a parent already resolved the
  // whole session/segment, share that map instead of reassigning.
  const localSteps = useMemo(() => (inheritedAwaiting ? [] : collectToolSteps(nodes)), [nodes, inheritedAwaiting]);
  const localAwaiting = useAwaitingSteps(interactions, localSteps, p.mid, p.sid);
  const awaitingKeys = inheritedAwaiting ?? localAwaiting;
  const runs: (WorkNode | ToolStep[] | TaskRun)[] = [];
  for (const n of shown) {
    const last = runs[runs.length - 1];
    if (n.kind === "step" && drawnAsRow(n.step, p)) {
      if (Array.isArray(last)) last.push(n.step);
      else runs.push([n.step]);
    } else if (n.kind === "step" && drawnAsTask(n.step, p)) {
      if (!Array.isArray(last) && last?.kind === "tasks") last.steps.push(n.step);
      else runs.push({ kind: "tasks", steps: [n.step] });
    } else {
      runs.push(n);
    }
  }
  return (
    <AwaitingMapContext.Provider value={awaitingKeys}>
      <>
      {runs.map((run) =>
        Array.isArray(run) ? (
          <div key={run[0].id} className="flex min-w-0 flex-col">
            {run.map((s) => (
              <ActionRow key={s.id} step={s} running={live && !s.result} mid={p.mid} sid={p.sid} trace={p.trace} awaitingApproval={awaitingKeys.has(s.id)} />
            ))}
          </div>
        ) : run.kind === "tasks" ? (
          <TaskCardGroup key={run.steps[0]!.id} count={run.steps.length}>
            {run.steps.map((step) => <StepView key={step.id} step={step} p={p} live={live} />)}
          </TaskCardGroup>
        ) : run.kind === "group" ? (
          <WorkGroup key={run.id} g={run} p={p} limit={limits?.get(run)} liveAnswerTarget={run.live ? liveAnswerTarget : undefined} />
        ) : (
          <StepView key={run.step.id} step={run.step} p={p} live={live} fade={fade} awaitingApproval={awaitingKeys.has(run.step.id)} />
        ),
      )}
      </>
    </AwaitingMapContext.Provider>
  );
}

/** The waiting step keys among `steps`: the same set object for as long as its keys are the same. */
function useAwaitingSteps(interactions: readonly Interaction[] | undefined, steps: readonly Step[], mid: string, sid: string): ReadonlySet<string> {
  const previous = useRef(NO_AWAITING);
  const value = useMemo(() => {
    if (!interactions?.length) return NO_AWAITING;
    const candidates = () => candidatesFromToolSteps(steps.filter((s): s is ToolStep => s.kind === "tool"));
    return reuseAwaiting(previous.current, assignAwaitingSteps(interactions, candidates, { mid, sid }));
  }, [interactions, steps, mid, sid]);
  previous.current = value;
  return value;
}

/** Session/segment-wide provider that resolves command-only cards once over every tool step and shares the resulting
 *  set through {@link AwaitingMapContext}, so nested groups and adjacent segments/WorkNodes never re-claim a card. */
export function SessionAwaitingProvider({ mid, sid, steps, children }: { mid: string; sid: string; steps: readonly Step[]; children: ReactNode }) {
  const interactions = useStore((s) => s.interactions);
  const value = useAwaitingSteps(interactions, steps, mid, sid);
  return <AwaitingMapContext.Provider value={value}>{children}</AwaitingMapContext.Provider>;
}

/** Words that fade in if they just came in: each reads its own id in fresh-words.ts, so a new reply renders its own
 *  words, not the chat's. Memo: a streamed delta re-renders the segment, not these. */
const FreshAnswer = memo(function FreshAnswer({ item, mid, sid }: { item: Item; mid: string; sid: string }) {
  const fade = useFreshWords(mid, sid, item.id);
  return <Answer item={item} mid={mid} sid={sid} fade={fade} />;
});

/** A step on its own: in the open, or inside an open group. Memo: its props stay the same objects while the reply
 *  streams (SegmentView memoizes steps and p on the segment), so a delta skips every step of the turn. */
export const StepView = memo(function StepView({ step, p, live, fade, awaitingApproval }: { step: Step; p: WorkProps; live?: boolean; fade?: boolean; awaitingApproval?: boolean }) {
  switch (step.kind) {
    case "tool":
      if (p.collaborationRoles && isCollaborationStep(step)) return <Suspense fallback={null}><SubagentCard step={step} status={p.agentStatus(step)} mid={p.mid} sid={p.sid} scope={p.scope} collaborationRoles manager={p.manager} quiet={p.nested || p.trace} /></Suspense>;
      if (p.trace) return <ActionRow step={step} running={live && !step.result} mid={p.mid} sid={p.sid} trace awaitingApproval={awaitingApproval} />;
      if (isChildSessionStep(step)) return <Suspense fallback={null}><ChildSessionCard mid={childMachineOf(step, p.mid)} sid={childSessionOf(step)} parentMid={p.mid} parentSid={p.sid} scope={p.scope} /></Suspense>;
      if (isAgentStep(step)) return <Suspense fallback={null}><SubagentCard step={step} status={p.agentStatus(step)} mid={p.mid} sid={p.sid} scope={p.scope} /></Suspense>;
      if (workflowCard(step, p)) return <WorkflowCallCard step={step} mid={p.mid} sid={p.sid} scope={p.scope} />;
      return <ActionRow step={step} running={live && !step.result} mid={p.mid} sid={p.sid} awaitingApproval={awaitingApproval} />;
    case "thinking":
      return <Suspense fallback={null}><ThinkingRow item={step.item} scope={p.scope} mid={p.mid} sid={p.sid} /></Suspense>;
    case "text":
      return fade ? <FreshAnswer item={step.item} mid={p.mid} sid={p.sid} /> : <Answer item={step.item} mid={p.mid} sid={p.sid} />;
    case "notice":
      return <NoticeRow item={step.item} mid={p.mid} sid={p.sid} />;
    case "image":
      return (
        <div className="py-1">
          <Thumb item={step.item} mid={p.mid} sid={p.sid} />
        </div>
      );
    case "visualization":
      return (
        <div className="py-1">
          <Suspense fallback={null}><VisualizationCard item={step.item} mid={p.mid} sid={p.sid} /></Suspense>
        </div>
      );
    case "fold":
      if (p.foldFailed) return null;
      return (
        <div className="flex h-7 items-center gap-2 px-2 text-[13px] text-tool-ink">
          <Spinner size={11} /> {t("chat-workgroup.loading_steps", { count: step.item.fold?.items ?? 0 })}
        </div>
      );
  }
});

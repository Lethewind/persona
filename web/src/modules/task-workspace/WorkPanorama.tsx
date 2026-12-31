// A read-only lens over the workspace. Only the selected record requests a Journey.
import { useId, useMemo, useState, type ReactNode } from "react";
import { taskWaitWords, type TaskSummary } from "../../features/tasks";
import { formatDate, t } from "../../i18n";
import { todoID } from "../../lib/ids-wire";
import { servedChangeClaim } from "../../lib/task-story";
import type { TodoJourneyNextAction, TodoServedStory, TodoStoryChange } from "../../lib/task-story-journey";
import { Button, cx, PageLoading } from "../../ui/atoms";
import { DisclosureButton } from "../../ui/Disclosure";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { When } from "../../ui/When";
import { useJourney } from "../../views/assistant/TaskStory";
import { taskDecisionCue } from "../../views/tasks/task-decision-cue";
import { TaskStatusIndicator } from "./TaskStatusMark";
import { buildSectionTaskTree, filterTreeBySearch, type WorkspaceSidebarTask, type WorkspaceTreeNode } from "./workspace-tree";

interface Props {
  tasks?: ReadonlyMap<string, WorkspaceSidebarTask>;
  summaries: ReadonlyMap<string, TaskSummary>;
  manager?: string;
  scope: ReadonlySet<string> | null;
  includeOwnerAsks: boolean;
  query: string;
  refreshTick: number;
  onSelectTask: (id: string, manager?: string) => void;
  bucketLabel: (key: string) => string;
}

// The board omits personal decisions. Only add open asks from the owner's own
// list in the unfiltered workspace, never to a repository or direction subset.
function rootsFor({ tasks, summaries, scope, includeOwnerAsks, manager, query }: Pick<Props, "tasks" | "summaries" | "scope" | "includeOwnerAsks" | "manager" | "query">) {
  const rows = [...(tasks?.values() ?? [])].filter(task => !task.isClosed && (!scope || scope.has(task.id)) &&
    (!manager || !task.manager || task.manager === manager));
  if (includeOwnerAsks && !scope) {
    for (const item of summaries.values()) {
      if (!item.ask_pending || item.phase !== "needs_you" || item.done_at || item.cancelled_at || tasks?.has(item.id) ||
        (manager && item.manager && item.manager !== manager)) continue;
      rows.push({
        id: item.id, manager: item.manager || manager, title: item.title, updatedAt: item.updated_at,
        entry: { todo_id: todoID(item.id), part_of: item.part_of ? todoID(item.part_of) : undefined },
        bucket: "needs_you", isClosed: false, waitReason: "", hasPendingDecision: true, repos: [],
      });
    }
  }
  return filterTreeBySearch(buildSectionTaskTree(rows), query);
}

function flatten(node: WorkspaceTreeNode): WorkspaceSidebarTask[] {
  return [node.task, ...node.children.flatMap(flatten)];
}

function status(task: WorkspaceSidebarTask, summary: TaskSummary | undefined, bucketLabel: Props["bucketLabel"]) {
  const cue = summary && taskDecisionCue(summary);
  if (cue?.recheck) return t("task-workspace.story_recheck");
  if (cue?.quiet || (summary?.quiet && task.bucket === "needs_you")) return t("task-workspace.story_quiet");
  return bucketLabel(task.bucket);
}

export default function WorkPanorama(props: Props) {
  const { summaries, bucketLabel, refreshTick, onSelectTask } = props;
  const { tasks, scope, includeOwnerAsks, manager, query } = props;
  const roots = useMemo(() => rootsFor({ tasks, summaries, scope, includeOwnerAsks, manager, query }),
    [tasks, summaries, scope, includeOwnerAsks, manager, query]);
  const [picked, setPicked] = useState<string>();
  const group = roots.find(root => root.task.id === picked || (root.children.length && flatten(root).some(t => t.id === picked))) ?? roots[0];
  if (!group) return <p role="status" className="py-8 text-center text-sm text-ink-2">{t("task-workspace.empty_filtered_title")}</p>;
  const family = flatten(group);
  const task = family.find(t => t.id === picked) ?? group.task;
  return (
    <div data-testid="tw-panorama" className="grid min-w-0 items-start gap-4 @2xl:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
      <nav aria-label={t("task-workspace.panorama")} className="min-w-0">
        <h3 className="mb-2 text-meta font-semibold text-ink-2">{t("task-workspace.story_roots", { count: roots.length })}</h3>
        <div className="max-h-32 space-y-1 overflow-y-auto overscroll-contain @2xl:max-h-[60dvh]">
          {roots.map(root => {
            const row = root.task;
            const summary = summaries.get(row.id);
            const label = status(row, summary, bucketLabel);
            const muted = summary && (taskDecisionCue(summary)?.muted || (summary.quiet && row.bucket === "needs_you"));
            const progress = summary?.story_progress;
            const selected = group === root;
            return (
              <button key={row.id} type="button" aria-pressed={selected} data-testid="tw-story-row"
                className={cx("block w-full min-w-0 rounded-card border px-3 py-2.5 text-left", selected ? "border-accent bg-field" : "border-transparent hover:bg-hover")}
                onClick={() => setPicked(row.id)}>
                <span className="flex flex-wrap items-center gap-x-2 text-submeta text-ink-2">
                  <TaskStatusIndicator bucket={muted ? "can_wait" : row.bucket} />
                  {label}
                  {root.progress && <span className="tabular-nums">{t("task-workspace.story_children", { done: root.progress.done, total: root.progress.total })}</span>}
                  {row.updatedAt && <When at={row.updatedAt} className="ml-auto shrink-0 text-ink-3" />}
                </span>
                <span className="mt-1 line-clamp-2 text-sm font-medium text-ink [overflow-wrap:anywhere]">{row.title}</span>
                {row.direction && <span className="block truncate text-submeta text-ink-3">{row.direction.label}</span>}
                {progress && <span className="block truncate text-submeta text-ink-2">
                  {progress.verification === "verified" ? t("task-workspace.story_verified") : t("task-workspace.story_reported")} · {progress.criterion}
                </span>}
              </button>
            );
          })}
        </div>
      </nav>
      <article className="@container min-w-0 rounded-card border border-line bg-panel p-3 [overflow-wrap:anywhere]">
        {family.length > 1 && <div className="mb-3 flex flex-wrap gap-1.5" role="group" aria-label={t("task-workspace.story_parts")}>
          {family.map((part, i) => <button type="button" key={part.id} aria-pressed={part.id === task.id}
            onClick={() => setPicked(part.id)} title={part.title}
            className={cx("min-w-0 max-w-full truncate rounded-control px-2.5 py-1.5 text-submeta", part.id === task.id ? "bg-field text-accent-ink" : "text-ink-2 hover:bg-hover")}>
            {i === 0 ? t("task-workspace.story_parent") : part.title}
          </button>)}
        </div>}
        <div className="mb-1 text-submeta font-medium text-ink-2">{status(task, summaries.get(task.id), bucketLabel)}</div>
        <h2 className="text-body font-semibold leading-snug text-ink">{task.title}</h2>
        <Scene key={JSON.stringify([task.manager, task.id])} task={task} summary={summaries.get(task.id)} refreshTick={refreshTick} />
        <Button tone="secondary" size="sm" icon="chevronRight" className="mt-4" onClick={() => onSelectTask(task.id, task.manager)}>
          {t("task-workspace.story_open")}
        </Button>
      </article>
    </div>
  );
}

function nextStep(action: TodoJourneyNextAction["action"]) {
  switch (action) {
    case "verify_work": return t("task-workspace.story_verify");
    case "answer_decision": return t("task-workspace.story_decide");
    case "unblock": return t("task-workspace.story_unblock");
    case "review_wait": return t("task-workspace.story_wait");
    case "monitor_running": return t("task-workspace.story_monitor");
    case "start_or_plan": return t("task-workspace.story_plan");
    case "recipient_invalid": case "expired": case "recheck_stale": return t("task-workspace.story_check");
    case "closed": return t("task-workspace.story_closed");
    default: return t("task-workspace.story_unknown");
  }
}

function Scene({ task, summary, refreshTick }: { task: WorkspaceSidebarTask; summary?: TaskSummary; refreshTick: number }) {
  const { state, stale, retry } = useJourney({ id: task.id, manager: task.manager, updated_at: task.updatedAt ?? "" }, refreshTick);
  if (state.status === "loading") return <PageLoading className="h-32" />;
  const story = state.journey?.story;
  if (!story || state.journey?.todo_id !== task.id || story.task.id !== task.id) {
    return <div role="status" className="mt-3 text-sm text-ink-2">
      {state.status === "error" ? t("task-workspace.story_read_error") : t("task-workspace.story_unavailable")}
      <Button tone="quiet" size="sm" onClick={retry}>{t("task-workspace.retry")}</Button>
    </div>;
  }
  return <>
    <div className="mt-1 flex flex-wrap items-center gap-x-2 text-submeta text-ink-3">
      {story.as_of && Number.isFinite(Date.parse(story.as_of)) &&
        <time dateTime={story.as_of}>{t("task-story.as_of", { time: formatDate(story.as_of, { dateStyle: "short", timeStyle: "short" }) })}</time>}
      {stale && <span role="status" className="text-status-needs-ink">{t("task-story-diagram.stale")}</span>}
      {state.error !== undefined && <Button tone="quiet" size="sm" onClick={retry}>{t("task-workspace.retry")}</Button>}
    </div>
    <StoryFlow story={story} task={task} summary={summary} />
  </>;
}

// Each connector lives in the gap between rows. The lines show which facts
// belong to the same matter, not inferred task dependencies or a forecast.
function Fork({ inward = false }: { inward?: boolean }) {
  return (
    <svg aria-hidden="true" viewBox="0 0 400 32" preserveAspectRatio="none"
      className={cx("block h-7 w-full text-accent-ink", inward && "rotate-180")} fill="none">
      <path d="M200 0 V7 Q200 15 190 15 H108 Q98 15 98 25 V32 M200 7 Q200 15 210 15 H292 Q302 15 302 25 V32"
        stroke="currentColor" strokeWidth="1.6" vectorEffect="non-scaling-stroke" />
      <circle cx="200" cy="14" r="3.5" fill="currentColor" />
    </svg>
  );
}

function Node({ name, title, icon, children, focus, dashed }: {
  name: string; title: string; icon: string; children: ReactNode; focus?: boolean; dashed?: boolean;
}) {
  return (
    <section data-map-node={name} className={cx("min-w-0 rounded-card border px-2.5 py-2 @md:px-3",
      focus ? "border-accent bg-accent-tint text-ink" : "border-line-strong bg-surface",
      dashed && "border-dashed")}>
      <h3 className={cx("mb-1 flex items-center gap-1.5 text-meta font-semibold", focus ? "text-accent-ink" : "text-ink")}>
        <Icon name={icon} size={15} className="shrink-0" />{title}
      </h3>
      {children}
    </section>
  );
}

// Keep long records inside their node, including on a phone. A visual excerpt
// is never substituted for the full text in the source or a decision action.
function Excerpt({ text }: { text: string }) {
  const [open, setOpen] = useState(false);
  const textId = useId();
  if (text.length <= 46 && !text.includes("\n")) return <p>{text}</p>;
  return <div className="flex min-w-0 flex-col">
    <p id={textId} className={cx("min-w-0 whitespace-pre-line [overflow-wrap:anywhere]", !open && "line-clamp-3")}>{text}</p>
    <DisclosureButton kind="full" open={open} onToggle={() => setOpen(!open)} controls={textId} className="mt-1 self-start" />
  </div>;
}

function Progress({ story }: { story: TodoServedStory }) {
  // The current decision has its own node. Do not repeat the same request
  // (including its internal routing reason) as a second progress update.
  const changes = [story.latest_change, story.latest_verified_change, story.latest_report]
    .filter((c): c is TodoStoryChange => !!c)
    .filter(c => !(c.code === "decision_asked" && c.event_id && c.event_id === story.pending_decision?.ask_id))
    .map(c => servedChangeClaim(c, story.current.delivery_state));
  const distinct = changes.filter((row, index) => changes.findIndex(c => c.id === row.id) === index);
  if (!distinct.length) return <p>{t("task-workspace.story_no_change")}</p>;
  return <ul className="space-y-2">{distinct.map(change =>
    <li key={change.id} className="min-w-0">
      <div className="flex flex-wrap items-center gap-x-1.5 text-submeta">
        <span className={change.confidence === "verified" ? "text-green" : "text-ink-2"}>
          {change.confidence === "verified" ? t("task-workspace.story_verified") : change.confidence === "reported" ?
            t("task-workspace.story_reported") : t("task-workspace.story_recorded")}
        </span>
        {change.at && <When className="text-ink-3" at={change.at} />}
      </div>
      <Excerpt text={change.text} />
      {change.evidence && <DisclosureSection className="text-meta"
        headerClassName="inline-flex items-center gap-1 text-accent-ink" header={t("task-workspace.story_evidence")}>
        {change.evidence}
      </DisclosureSection>}
    </li>)}</ul>;
}

function StoryFlow({ story, task, summary }: { story: TodoServedStory; task: WorkspaceSidebarTask; summary?: TaskSummary }) {
  const origin = story.origin;
  const ask = story.pending_decision?.ask;
  const background = origin?.reason?.trim() || ask?.background?.trim() || ask?.stands?.trim() ||
    origin?.request?.text?.trim() || origin?.trigger_title?.trim();
  const goal = story.goal?.known ? story.goal.text?.trim() : undefined;
  const criteria = story.criteria?.filter(c => c.state !== "dropped") ?? [];
  const question = ask?.headline || ask?.question || ask?.verdict;
  const waiting = taskWaitWords(summary?.wait) || task.waitReason;
  const blockers = story.blockers?.filter(b => !["resolved", "cancelled", "done"].includes(b.state)) ?? [];
  const cue = summary && taskDecisionCue(summary);
  const next = cue?.recheck ? t("task-workspace.story_check") : nextStep(story.next_action.action);
  const options = ask?.options?.filter(option => option.label?.trim()) ?? [];
  const pair = options.length === 2;
  const hasGoal = !!goal && goal !== task.title;
  return (
    <figure data-testid="tw-story-map" aria-label={t("task-workspace.story_map")}
      className="mt-3 min-w-0 text-meta leading-normal text-ink-2">
      <div className="grid grid-cols-2 gap-3">
        <Node name="background" icon="info" title={t("task-workspace.story_why")} dashed={!background || background === task.title}>
          <Excerpt text={background && background !== task.title ? background : t("task-workspace.story_no_background")} />
        </Node>
        <Node name="goal" icon="target" title={t("task-workspace.story_goal")} dashed>
          <Excerpt text={hasGoal ? goal : t("task-workspace.story_no_goal")} />
          {criteria.length > 0 && (
            <DisclosureSection
              className="mt-1"
              headerClassName="inline-flex items-center gap-1 text-meta text-accent-ink"
              header={t("task-workspace.story_criteria", { count: criteria.length })}
            >
              {criteria.map((criterion, i) => <div key={i} className="mt-2">
                <p>{criterion.criterion}</p>
                {criterion.state === "met" && <p className="text-submeta">{criterion.verification === "verified" ?
                  t("task-story.criterion_verified_short") : criterion.verification === "reported" ?
                    t("task-story.criterion_reported_met") : t("task-story.criterion_met_unknown")}</p>}
                {criterion.evidence_text && <p className="text-meta text-ink-2">{criterion.evidence_text}</p>}
              </div>)}
            </DisclosureSection>
          )}
        </Node>
      </div>
      <Fork inward />
      <div className="mx-auto w-full @md:w-5/6">
        <Node name="progress" icon="activity" title={t("task-workspace.story_progress")}>
          <Progress story={story} />
        </Node>
      </div>
      <div aria-hidden className="mx-auto h-4 w-px bg-accent-ink" />
      <Node name="issue" icon="alertCircle" title={t("task-workspace.story_issues")} focus={!!question || !!waiting || blockers.length > 0}>
        {cue?.check && <p className="mb-1 text-meta text-ink-2">{cue.check}</p>}
        {question && <Excerpt text={question} />}
        {ask?.cost_of_waiting && <Excerpt text={t("task-story.impact", { impact: ask.cost_of_waiting })} />}
        {waiting && waiting !== question && <Excerpt text={waiting} />}
        {!waiting && blockers.length > 0 && <p>{t("task-workspace.story_blockers", { count: blockers.length })}</p>}
        {!question && !waiting && !blockers.length && <p>{story.blockers_known ? t("task-workspace.story_none") : t("task-workspace.story_unknown")}</p>}
      </Node>
      {options.length > 0 && <div role="group" aria-label={t("task-workspace.story_options")}>
        {pair ? <Fork /> : (
          <svg aria-hidden="true" viewBox="0 0 100 20" className="block h-5 w-full text-accent-ink" preserveAspectRatio="none">
            <path d="M50 0 V4 Q50 10 47 10 H6 Q3 10 3 16 V20" fill="none" stroke="currentColor" strokeWidth="1.5" vectorEffect="non-scaling-stroke" />
          </svg>
        )}
        <div className={cx(pair && "grid grid-cols-2 gap-3")}>
          {options.map((option, i) => <div key={option.id ?? i} className={cx("relative min-w-0", !pair && "pl-[7%] pb-2 last:pb-0")}>
            {!pair && <svg aria-hidden="true" className="absolute inset-y-0 left-0 h-full w-[7%] text-accent-ink"
              viewBox="0 0 7 100" preserveAspectRatio="none">
              <path d={i === options.length - 1 ? "M3 0 V50 H7" : "M3 0 V100 M3 50 H7"}
                fill="none" stroke="currentColor" strokeWidth="1.5" vectorEffect="non-scaling-stroke" />
            </svg>}
            <div data-map-branch="" className="h-full min-w-0 rounded-card border border-line-strong bg-surface p-2.5">
              <div className="mb-1 flex items-start gap-1.5 font-semibold text-ink">
                <span className="grid size-5 shrink-0 place-items-center rounded-full bg-accent-tint text-submeta text-accent-ink">{i + 1}</span>
                <Excerpt text={option.label} />
              </div>
              <Excerpt text={option.leads_to || t("task-workspace.story_unknown")} />
            </div>
          </div>)}
        </div>
      </div>}
      <figcaption className="mt-3 flex items-start gap-2 rounded-control bg-field px-3 py-2.5">
        <Icon name="arrowRight" size={16} className="mt-0.5 shrink-0 text-accent-ink" />
        <p><strong className="mr-2 font-semibold text-ink">{t("task-workspace.story_next")}</strong>{next}</p>
      </figcaption>
    </figure>
  );
}

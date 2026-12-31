import {
  computePlanStartReadiness,
  ExecutionPermissionChoice,
  formatPermissionGuidanceText,
  planTaskIsDeferred,
  isOwnerConfirmablePreview,
  unverifiedPlanCopy,
  ownerConfirmModeForRow,
  parsePlanPermissionReview,
  type PlanPermissionReview,
  type PlanStartReadiness,
  permissionBlockedReasonKey,
  permissionModeKey,
  previewToOffer,
  previewToWireObject,
  resolveExecutionChoice,
  TaskPermissionPreview
} from '../core/ExecutionPermission';
import { IconActions } from '../design/IconActions';
import { Symbols } from '../design/Symbols';
import { RuleSuggestionBar } from './RuleSuggestionBar';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { draftTasksFromRawPlanTasks, planContentHash, supportsSecondOpinion } from '../core/CrossModelReview';
import type { SecondOpinionDraftTask } from '../core/CrossModelReview';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeSheetInset } from '../platform/NativeInsets';
import { parseRolePipelineStageKind } from '../models/TaskCoreWire';
import {
  parsePrerequisitePlanTaskRaw,
  parsePrerequisiteTodoRaw,
  resolveHandoffPrerequisites,
  type HandoffPrerequisiteCopy,
  type PrerequisitePlanTaskInput,
  type PrerequisiteTodoInput
} from '../core/HandoffPrerequisites';
import { ComposeListItemV2, ContentItemV2, OperateItemV2, OperateCheckV2, LengthMetrics } from '@kit.ArkUI';
import {
  PlanSettledCoveredTask,
  PlanSettledSummary,
  RowStepsChecklistItem,
  RowStepsChecklistStatus,
  RowStepsModel,
  RowStepsSubtask,
  StartFailureLineStrings,
  SupersededCopyStrings,
  SupersededTarget,
  UnstartedHandoffMeta,
  buildTodoRowSteps,
  resolvePlanUnstartedMeta,
  startFailureCardLine,
  summarizeSettledPlan
} from '../core/AssistantCardText';
import { ClientModel } from '../models/ClientModel';
import { AssistantFeedModel, PlanEditTask, resolveFeedPlan } from '../models/AssistantFeed';
import type { DispatchLink } from '../core/AssistantDispatch';
import { decodePlanDispatchBinding, dispatchBindingLabel, receiptDispatchLink } from '../core/AssistantDispatch';
import { ResourceRow, Wire } from '../models/Wire';
import { DisclosureChevron } from './Disclosure';
import { MarkdownText } from './MarkdownText';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { generateClientUuidV4 } from '../core/PinnedProgressModel';
import { TaskTrayRow } from '../models/AssistantTrays';
import { ButtonStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { fastTextHash } from '../core/StreamMarkdown';

// The Hub accepts bypassPermissions for writable task plans; read-only tasks
// are locked to plan mode and cannot be upgraded from this editor.
const PLAN_PERMISSIONS: string[] = ['bypassPermissions'];

@ComponentV2
export struct DispatchBindingLine {
  @Require @Param binding: string;
  @Param compact: boolean = false;

  build() {
    Text(this.binding)
      .fontSize(Tokens.typeSize('secondary', this.compact))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.secondary).width('100%')
  }
}

export function startFailureStrings(): StartFailureLineStrings {
  return {
    connectionLost: tr('w42b2_fail_cause_connection_lost'),
    offline: tr('w42b2_fail_cause_offline'),
    timedOut: tr('w42b2_fail_cause_timed_out'),
    notAllowed: tr('w42b2_fail_cause_not_allowed'),
    needsUpdate: tr('w42b2_fail_cause_needs_update'),
    didnTStart: tr('w42b2_plan_unstarted_failed'),
    didnTStartReason: tr('w42b2_plan_failed_reason'),
    didnTStartDetails: tr('w42b2_plan_failed_details')
  };
}

export function supersededCopyStrings(): SupersededCopyStrings {
  return {
    coveredByTitle: tr('w42b2_covered_by_title'),
    coveredByOther: tr('w42b2_covered_by_other')
  };
}

export function allFeedTodos(feed: AssistantFeedModel): Record<string, Object>[] {
  return feed.directoryTodos.length > 0 ? feed.directoryTodos : feed.todos;
}

export function dispatchTodo(feed: AssistantFeedModel, id: string): Record<string, Object> {
  return allFeedTodos(feed).find((todo: Record<string, Object>) => Wire.text(todo, 'id') === id) || {};
}
export function dispatchSession(model: ClientModel, feed: AssistantFeedModel, link: DispatchLink | undefined): ResourceRow | undefined {
  if (!link) return undefined;
  return model.sessions.find((row: ResourceRow): boolean => row.machine === link.machineId &&
    (row.session || row.id) === link.sessionId && (!row.group || row.group === model.profile.id) &&
    (!row.manager || row.manager === feed.owner));
}

@Builder
export function moreDotsGlyph(tint: ResourceColor) {
  Row({ space: 3.5 }) {
    ForEach([0, 1, 2], (_dot: number) => {
      Circle().width(4).height(4).fill(tint)
    }, (dot: number) => String(dot))
  }.accessibilityLevel('no')
}

export function assistantPlanId(item: Record<string, Object>): string {
  return Wire.text(item,'ref') || (Array.isArray(item['tasks']) && Wire.text(item,'state') ? Wire.text(item,'id') : '');
}

function planTaskPreview(feed: AssistantFeedModel, item: Record<string, Object>, index: number): TaskPermissionPreview | null {
  const raw = feed.planPermissionPreview(assistantPlanId(item));
  const review = Object.keys(raw).length > 0 ? parsePlanPermissionReview(raw) : null;
  if (!review || index < 0 || index >= review.permissions.length) return null;
  const p = review.permissions[index];
  if (!p.revision && !p.reason && !p.effective) return null;
  return p;
}

export function planExecutionChoice(model: ClientModel, feed: AssistantFeedModel, item: Record<string, Object>, index: number): ExecutionPermissionChoice | null {
  const preview = planTaskPreview(feed, item, index);
  if (!preview) return null;
  const machine = preview.machine;
  return resolveExecutionChoice(previewToOffer(preview), machine ? model.machineName(machine) || machine : '', '');
}

export interface PlanSummaryView {
  title: string;
  more: string;
  dispatch: string[];
  accessibilityText: string;
}

@Builder
export function planSummaryContent(summary: () => PlanSummaryView, environment: NativeEnvironment) {
  Row({ space: Tokens.inset }) {
    Stack({ alignContent: Alignment.Center }) {
      SymbolGlyph(Symbols.document).fontSize('18vp').fontColor([Colors.ai])
    }
      .width(34).height(34).borderRadius(Tokens.radiusControl)
      .backgroundColor(Colors.aiWash)
    Column({ space: Tokens.fine }) {
      Text(tr('assistant_feed_plan'))
        .fontSize(Tokens.typeSize('secondary', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Medium).fontColor(Colors.ai).width('100%')
      Text(summary().title)
        .fontSize(Tokens.typeSize('cardTitle', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
      if (summary().more) Text(summary().more)
        .fontSize(Tokens.typeSize('secondary', environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(Colors.secondary).width('100%')
      ForEach(summary().dispatch, (line: string) => {
        DispatchBindingLine({ binding: line, compact: environment.isCompactSlab })
      }, (line: string, index: number) => String(index) + ':' + line)
    }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    SymbolGlyph(Symbols.expand).fontSize(Tokens.cappedFontVp('secondary', environment.fontScale, environment.isCompactSlab)).fontColor([Colors.secondary])
  }.width('100%').alignItems(VerticalAlign.Center)
}

@ComponentV2
export struct AssistantPlanCard {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param item: Record<string, Object>;
  @Param active: boolean = false;
  @Param detailOnly: boolean = false;
  @Param summary: boolean = false;
  @Param actionsPinned: boolean = false;
  @BuilderParam detailButton?: (item: () => Record<string, Object>, summary: () => PlanSummaryView) => void;
  @BuilderParam editButton?: (item: Record<string, Object>) => void;
  @BuilderParam startButton?: (item: Record<string, Object>, label: () => string, enabled: () => boolean, startPlan: (id: string) => void) => void;
  @BuilderParam overlapAction?: (item: Record<string, Object>) => void;
  @BuilderParam permissionModes?: (item: Record<string, Object>, index: number) => void;
  @BuilderParam coveredTaskButton?: (notice: UnstartedHandoffMeta, task: Record<string, Object>, index: number) => void;
  @BuilderParam settledTaskButton?: (item: Record<string, Object>, cov: PlanSettledCoveredTask, idx: number) => void;
  @BuilderParam trayButtons?: (entry: TaskTrayRow, label: () => string, enabled: () => boolean, action: (kind: string) => void) => void;
  @Event onLink: (address: string) => void = () => {};
  @Event supersededTargetsMap: () => Map<string, SupersededTarget> = () => new Map<string, SupersededTarget>();
  @Local environment: NativeEnvironment = nativeEnvironment;

  // The pinned footer lives outside the scroller. Recheck the live tray scope on every tap.
  @Param footerEntry: TaskTrayRow | undefined = undefined;
  @Param trayOwner: string = '';
  @Event currentPinnedPlan: (owner: string) => TaskTrayRow | undefined = () => undefined;
  @Event onFooterHeight: (height: number) => void = () => {};

  private get pinnedTrayPlan(): TaskTrayRow | undefined {
    return this.currentPinnedPlan(this.trayOwner);
  }

  build() {
    if (this.footerEntry) {
      ForEach([this.footerEntry], (entry: TaskTrayRow) => {
        this.pinnedPlanActions(entry, this.trayOwner)
      }, (entry: TaskTrayRow) => this.trayOwner + '\u0000' + entry.id)
    } else if (this.summary) {
      ForEach([Wire.text(this.item, 'id') + '\u0000' + this.planId(this.item)], (_key: string) => {
        if (this.detailButton) this.detailButton((): Record<string, Object> => this.item, (): PlanSummaryView => this.summaryView)
      }, (key: string) => key)
    } else {
      ForEach([Wire.text(this.item, 'id') + '\u0000' + this.planId(this.item)], (_key: string) => {
        this.planCard(this.item, this.actionsPinned)
      }, (key: string) => key)
    }
  }

  private machineLabel(id: string): string { return id ? this.model.machineName(id) || id : ''; }

  private planId(item: Record<string, Object>): string {
    return assistantPlanId(item);
  }
  private plan(item: Record<string, Object>): Record<string, Object> {
    const id = this.planId(item);
    if (!id) return {};
    if (Array.isArray(item['tasks']) && Wire.text(item, 'state')) {
      return Wire.record(this.feed.plans[id] || item);
    }
    const plans = this.feed.plans as Record<string, Record<string, Object>>;
    const snapshot = resolveFeedPlan(item, plans, Wire.text(item, 'conversation', this.feed.conversationId));
    return snapshot && Wire.text(snapshot, 'id') === id ? snapshot : {};
  }
  private planTasks(item: Record<string, Object>): Record<string, Object>[] { return Wire.rows(this.plan(item), 'tasks'); }
  private planState(item: Record<string, Object>): string { return Wire.text(this.plan(item), 'state', 'unknown'); }
  private planReceiptAt(item: Record<string, Object>): string {
    return Wire.text(item, 'at') || Wire.text(this.plan(item), 'created_at');
  }
  private planDispatchLabel(task: Record<string, Object>, at: string): string {
    if (!at || Wire.bool(task, 'skipped') || Object.keys(Wire.object(task, 'covered_by')).length > 0) return '';
    const todo = dispatchTodo(this.feed, Wire.text(task, 'todo_id'));
    const link = receiptDispatchLink(todo, at);
    return dispatchBindingLabel(decodePlanDispatchBinding(task), this.model.collaborationRolesEnabled,
      link, dispatchSession(this.model, this.feed, link)?.readData(), this.model.collaborationRoleCatalog);
  }
  private planDispatchLines(item: Record<string, Object>): string[] {
    if (this.planState(item) !== 'started') return [];
    const tasks = this.planTasks(item);
    const at = this.planReceiptAt(item);
    const lines: string[] = [];
    for (const task of tasks) {
      const binding = this.planDispatchLabel(task, at);
      if (binding) lines.push(tasks.length === 1 ? binding : Wire.text(task, 'title', tr('assistant_feed_task')) + ' · ' + binding);
    }
    return lines;
  }
  private planIsPending(item: Record<string, Object>): boolean {
    return this.feed.planIsPendingStart(this.planId(item));
  }
  private planReviewFor(pid: string): PlanPermissionReview | null {
    const raw = this.feed.planPermissionPreview(pid);
    return Object.keys(raw).length > 0 ? parsePlanPermissionReview(raw) : null;
  }
  private planDeferredCount(item: Record<string, Object>): number {
    return this.planTasks(item).filter((t: Record<string, Object>) =>
      planTaskIsDeferred(t)
    ).length;
  }
  private planPipelineSummary(task: Record<string, Object>): string {
    const rp = Wire.object(task, 'role_pipeline');
    if (!Wire.bool(rp, 'enabled')) return '';
    const stages = Wire.rows(rp, 'stages');
    if (stages.length > 0) {
      const parts: string[] = [];
      for (let i = 0; i < stages.length; i++) {
        const s = stages[i];
        const rawKind = Wire.text(s, 'kind').trim().toLowerCase();
        const role = Wire.text(s, 'role').trim();
        if (rawKind) {
          const parsed = parseRolePipelineStageKind(rawKind);
          if (typeof parsed === 'string') {
            parts.push(tr('workflow_kind_' + parsed));
          } else if (role) {
            parts.push(role);
          } else if (parsed.unknown) {
            parts.push(parsed.unknown);
          }
        } else if (role) {
          parts.push(role);
        }
      }
      if (parts.length > 0) return parts.join(' › ');
    }
    return [tr('workflow_kind_investigate'), tr('workflow_kind_implement'), tr('workflow_kind_review')].join(' › ');
  }

  private planTaskExecChoice(item: Record<string, Object>, index: number): ExecutionPermissionChoice | null {
    return planExecutionChoice(this.model, this.feed, item, index);
  }
  private planTaskPreview(item: Record<string, Object>, index: number): TaskPermissionPreview | null {
    return planTaskPreview(this.feed, item, index);
  }
  private planReadinessFor(item: Record<string, Object>): PlanStartReadiness {
    const pid = this.planId(item);
    const review = this.planReviewFor(pid);
    return computePlanStartReadiness(review, this.planTasks(item).length, this.feed.planOwnerConfirmedFor(pid));
  }
  private planTaskOwnerConfirmed(item: Record<string, Object>, index: number): boolean {
    const p = this.planTaskPreview(item, index);
    if (!p || !isOwnerConfirmablePreview(p)) return false;
    return this.feed.planOwnerConfirmedFor(this.planId(item))[String(index)] === p.revision;
  }
  private planTaskConfirmModeLabel(item: Record<string, Object>, index: number): string {
    const p = this.planTaskPreview(item, index);
    if (!p) return '';
    const rawMode = ownerConfirmModeForRow(p);
    const key = permissionModeKey(rawMode);
    return key ? tr(key) : rawMode;
  }
  private planTaskMachineText(item: Record<string, Object>, index: number): string {
    const p = this.planTaskPreview(item, index);
    const machine = p ? (p.machine || '') : '';
    return this.machineLabel(machine) || machine || tr('assistant_feed_machine');
  }
  private canConfirmPlanTask(item: Record<string, Object>): boolean {
    const pid = this.planId(item);
    return this.feed.planCanStart(pid) && this.feed.planPermissionLoading[pid] !== true && !this.feed.planPermissionErrors[pid];
  }
  private confirm(item: Record<string, Object>, index: number): void {
    const p = this.planTaskPreview(item, index);
    if (!p || !isOwnerConfirmablePreview(p) || !this.canConfirmPlanTask(item)) return;
    const pid = this.planId(item);
    this.feed.setPlanOwnerConfirmed(pid, index, p.revision);
    if (this.planTasks(item).length === 1) {
      this.startReviewedPlan(pid, this.plan(item));
    }
  }
  private cancel(item: Record<string, Object>, index: number): void {
    const pid = this.planId(item);
    if (this.feed.planBusy(pid)) return;
    this.feed.setPlanOwnerConfirmed(pid, index, '');
  }
  private planReadyCount(item: Record<string, Object>): number {
    return this.planReadinessFor(item).readyCount;
  }
  private planBlockedCount(item: Record<string, Object>): number {
    return this.planReadinessFor(item).blockedCount;
  }
  private planAllBlocked(item: Record<string, Object>): boolean {
    return this.feed.supportsPlanPermissionPreview() && this.planReviewFor(this.planId(item)) !== null &&
      this.planReadinessFor(item).allBlocked;
  }
  private planStartButtonLabel(item: Record<string, Object>): string {
    const ready = this.planReadyCount(item);
    const blocked = this.planBlockedCount(item);
    if (this.feed.supportsPlanPermissionPreview() && this.planReviewFor(this.planId(item)) !== null && ready > 0 && blocked > 0) {
      return tr('perm_start_ready_only').replace('{n}', String(ready));
    }
    if (this.feed.planHasDeferredTasks(this.planId(item))) {
      return tr('perm_resume_button').replace('{n}', String(this.planDeferredCount(item)));
    }
    return tr('assistant_feed_start');
  }

  private trayPlanAction(entry:TaskTrayRow, owner:string, action:string): void {
    const visible=this.pinnedTrayPlan;
    if (!visible || owner!==this.trayOwner || visible.id!==entry.id ||
      Wire.text(visible.data,'conversation')!==Wire.text(entry.data,'conversation')) return;
    if (action==='edit' && this.feed.planCanEdit(entry.id)) this.feed.editPlan(entry.id);
    if (action==='start') this.startPlan(visible.id, visible.data);
    if (action==='dismiss' && this.feed.planCanDismiss(visible.id)) this.feed.dismissPlan(visible.id,JSON.stringify(visible.data));
  }
  private startPlan(pid: string, planData: Record<string, Object>): void {
    if (!this.feed.planCanStart(pid) || !Wire.rows(planData, 'tasks').length) return;
    if (this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview()) {
      this.startReviewedPlan(pid, planData);
    } else {
      void this.feed.startPlan(pid, this.feed.rememberPlan(pid), undefined, JSON.stringify(planData));
    }
  }
  private startReviewedPlan(pid: string, planData: Record<string, Object>): void {
    if (this.feed.planPermissionLoading[pid] === true || !!this.feed.planPermissionErrors[pid]) return;
    const review = this.planReviewFor(pid);
    if (!review) return;
    const tasks = Wire.rows(planData, 'tasks');
    if (tasks.length === 0) return;
    const readiness = computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(pid));
    if (readiness.allBlocked) return;
    const snapshot = review.permissions.map((entry: TaskPermissionPreview) => previewToWireObject(entry));
    const edits = this.feed.planPermissionTaskEdits(pid);
    const readyOnly = readiness.readyCount > 0 && readiness.blockedCount > 0;
    void this.feed.startPlan(pid, this.feed.rememberPlan(pid), edits, JSON.stringify(planData), snapshot, readyOnly, readiness.confirmedIndices);
  }
  private trayPlanAllBlocked(entry: TaskTrayRow): boolean {
    if (!(this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview())) return false;
    const review = this.planReviewFor(entry.id);
    if (review === null) return false;
    return computePlanStartReadiness(review, Wire.rows(entry.data, 'tasks').length, this.feed.planOwnerConfirmedFor(entry.id)).allBlocked;
  }
  private canStartPlan(pid: string, planData: Record<string, Object>): boolean {
    const tasks = Wire.rows(planData, 'tasks');
    if (!this.feed.planCanStart(pid) || tasks.length === 0) return false;
    if (!(this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview())) return true;
    if (this.feed.planPermissionLoading[pid] || this.feed.planPermissionErrors[pid]) return false;
    const review = this.planReviewFor(pid);
    if (review === null) return false;
    return !computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(pid)).allBlocked;
  }
  private trayPlanStartLabel(entry: TaskTrayRow): string {
    const tasks = Wire.rows(entry.data, 'tasks');
    if (this.feed.supportsPlanPermissionPreview && this.feed.supportsPlanPermissionPreview()) {
      const review = this.planReviewFor(entry.id);
      if (review !== null) {
        const readiness = computePlanStartReadiness(review, tasks.length, this.feed.planOwnerConfirmedFor(entry.id));
        if (readiness.readyCount > 0 && readiness.blockedCount > 0) {
          return tr('perm_start_ready_only').replace('{n}', String(readiness.readyCount));
        }
      }
    }
    if (this.feed.planHasDeferredTasks(entry.id)) {
      const deferredCount = tasks.filter((t: Record<string, Object>) =>
        planTaskIsDeferred(t)
      ).length;
      return tr('perm_resume_button').replace('{n}', String(deferredCount));
    }
    return tasks.length > 1 ? tr('tray_plan_start_many').replace('{count}', String(tasks.length)) : tr('tray_plan_start');
  }

  private planCardDraftTasks(item: Record<string, Object>): SecondOpinionDraftTask[] {
    return draftTasksFromRawPlanTasks(this.planTasks(item));
  }
  private planSummaryTitle(item: Record<string, Object>): string {
    const tasks = this.planTasks(item);
    return tasks.length > 0 ? Wire.text(tasks[0], 'title', tr('assistant_feed_plan_unavailable')) : tr('assistant_feed_plan_unavailable');
  }
  private planSummaryMore(item: Record<string, Object>): string {
    const count = this.planTasks(item).length;
    return count > 1 ? tr('assistant_detail_more_tasks') + ' ' + String(count - 1) : '';
  }
  private taskBrief(task: Record<string, Object>): Record<string, Object> { return Wire.object(task, 'brief'); }
  private taskGoal(task: Record<string, Object>): string {
    return Wire.text(this.taskBrief(task), 'goal') || Wire.text(task, 'goal');
  }
  private taskOutOfBounds(task: Record<string, Object>): string[] {
    const values = Wire.strings(this.taskBrief(task), 'out_of_bounds');
    return values.length ? values : Wire.strings(task, 'out_of_bounds');
  }
  private taskDoneWhen(task: Record<string, Object>): string[] {
    const brief = this.taskBrief(task);
    if (Wire.has(brief, 'criteria')) return Wire.strings(brief, 'criteria');
    const values = Wire.strings(brief, 'done_when');
    return values.length ? values : Wire.strings(task, 'done_when');
  }
  private taskBriefSource(task: Record<string, Object>): string[] {
    const brief = this.taskBrief(task), request = Wire.object(brief, 'request');
    return [Wire.text(request, 'text'), Wire.text(brief, 'handover'), Wire.text(brief, 'reason')]
      .filter((value: string) => !!value.trim());
  }

  private settledPlanSummary(item: Record<string, Object>): PlanSettledSummary {
    const planObj = this.plan(item);
    const taskCount = this.planTasks(item).length;
    const startedFormat = taskCount === 1 ? tr('assistant_feed_plan_started') + ' · 1' : tr('assistant_feed_plan_started') + ' · {count}';
    return summarizeSettledPlan({
      plan: planObj,
      todos: allFeedTodos(this.feed),
      views: this.feed.views,
      copy: {
        startedTasksFormat: startedFormat,
        coveredCountFormat: tr('w42b2_plan_covered_count'),
        coveredByTitle: tr('w42b2_covered_by_title'),
        coveredByOther: tr('w42b2_covered_by_other'),
        skippedText: tr('w42b2_plan_skipped')
      }
    });
  }

  private retry(item: Record<string, Object>, request: 'plan' | 'permissions'): void {
    const pid = this.planId(item);
    if (request === 'permissions') void this.feed.previewPlanPermissions(pid);
    else void this.feed.refreshPlan(pid);
  }

  private dismiss(item: Record<string, Object>): void {
    void this.feed.dismissPlan(this.planId(item), JSON.stringify(this.plan(item)));
  }

  @Computed get summaryView(): PlanSummaryView {
    const item = this.item;
    const settled = this.planState(item) === 'started' ? this.settledPlanSummary(item) : undefined;
    const title = this.planSummaryTitle(item);
    const more = this.planSummaryMore(item);
    const dispatch = this.planDispatchLines(item);
    return {
      title: settled && settled.dispatchedCount === 0 && settled.coveredTasks.length > 0 ? settled.headerText : title,
      more, dispatch,
      accessibilityText: [tr('assistant_detail_view_plan'), title, more, ...dispatch]
        .filter((line: string): boolean => !!line).join(' · ')
    };
  }

  @Local private menuExpanded: boolean = false;

  private toggleExpanded(): void {
    this.menuExpanded = !this.menuExpanded;
  }

  @Builder planMenu(item: Record<string, Object>) {
    Menu() {
      MenuItem({ content: tr('assistant_detail_dismiss_plan') })
        .enabled(this.feed.planCanDismiss(this.planId(item)))
        .onClick(() => this.dismiss(item))
    }
  }

  @Builder planCard(item: Record<string, Object>, actionsPinned:boolean = false) {
    Column({ space: Tokens.page }) {
      if (!Object.keys(this.plan(item)).length) {
        Text(tr('assistant_feed_plan_unavailable'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor($r('sys.color.font_secondary'))
      } else {
        if (!this.feed.planIsFresh(this.planId(item))) {
          if (this.feed.planLoading(this.planId(item))) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
          else Row({ space: Tokens.gap }) {
            Text(tr(this.feed.planActionError(this.planId(item)) || this.feed.error || 'assistant_detail_plan_refresh'))
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).layoutWeight(1)
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.retry(item, 'plan'))
          }.width('100%')
        }
        Row({ space: Tokens.gap }) {
          if (!this.detailOnly) Text(tr('assistant_feed_plan'))
            .fontSize(Tokens.typeSize('cardTitle', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('cardTitle'))
            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
            .fontWeight(FontWeight.Medium).layoutWeight(1)
          Text(tr('assistant_feed_plan_' + (['open', 'started', 'dismissed'].includes(this.planState(item)) ? this.planState(item) : 'unknown')))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor($r('sys.color.font_secondary'))
            .flexShrink(1).wordBreak(WordBreak.BREAK_WORD)
        }.width('100%').justifyContent(FlexAlign.End)
        ForEach(this.planTasks(item), (task: Record<string, Object>, index: number) => {
          this.plannedTask(item, task, index, this.planState(item) === 'started' ? this.planReceiptAt(item) : '')
        }, (task: Record<string, Object>, index: number) => this.planTaskKey(task, index) + ':' + this.planState(item) + ':' +
          this.planTaskPrerequisiteText(item, task, this.planState(item) === 'started' ? this.planReceiptAt(item) : ''))
        if (this.planState(item) === 'started') {
          this.planSettledSection(item)
        }
        if (this.planIsPending(item)) {
          if (this.feed.supportsPlanPermissionPreview() && !Object.keys(this.feed.planPermissionPreview(this.planId(item))).length &&
            !this.feed.planPermissionLoading[this.planId(item)] && !this.feed.planPermissionErrors[this.planId(item)]) {
            Button(tr('perm_preview_retry'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => this.retry(item, 'permissions'))
              .id('assistant.plan.perm.load')
          }
          if (this.feed.planPermissionLoading[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              LoadingProgress().width(Tokens.touch).height(Tokens.touch)
              Text(tr('perm_preview_checking'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary).layoutWeight(1).wordBreak(WordBreak.BREAK_WORD)
            }.width('100%')
          } else if (this.feed.planPermissionChanged[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              Text(tr('perm_changed_notice'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs).layoutWeight(1).wordBreak(WordBreak.BREAK_WORD)
              Button(tr('perm_preview_retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .onClick(() => this.retry(item, 'permissions'))
            }.width('100%').id('assistant.plan.perm.changed')
          } else if (this.feed.planPermissionErrors[this.planId(item)]) {
            Row({ space: Tokens.gap }) {
              Text(tr('perm_preview_failed'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.needs).layoutWeight(1).wordBreak(WordBreak.BREAK_WORD)
              Button(tr('perm_preview_retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .onClick(() => this.retry(item, 'permissions'))
            }.width('100%').id('assistant.plan.perm.error')
          }
          if (this.feed.planHasDeferredTasks(this.planId(item))) {
            Text(tr('perm_deferred_heading').replace('{n}', String(this.planDeferredCount(item))))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.needs).width('100%')
          }
          ComposeListItemV2({ contentItemV2: new ContentItemV2({ primaryText: tr('assistant_feed_remember') }),
            operateItemV2: new OperateItemV2({ checkbox: new OperateCheckV2({ isCheck: this.feed.rememberPlan(this.planId(item)),
              accessibilityText: tr('assistant_feed_remember'), onChange: (_checked: boolean) => this.feed.toggleRememberPlan(this.planId(item)) }) }) })
          if (!actionsPinned) Row({ space: Tokens.inset }) {
            if (this.editButton) this.editButton(item)
            Button({ type: ButtonType.Circle }) { moreDotsGlyph(Colors.link) }
              .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('more')).enabled(this.feed.planCanDismiss(this.planId(item)))
              .onClick(() => this.toggleExpanded())
              .bindMenu(this.menuExpanded, this.planMenu(item), { onDisappear: () => { this.menuExpanded = false; } })
              .id('assistant.plan.more')
            Text(this.planAllBlocked(item) ? tr('perm_all_blocked') : '')
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.danger).layoutWeight(1)
              .wordBreak(WordBreak.BREAK_WORD)
            if (this.startButton) {
              this.startButton(item, () => this.planStartButtonLabel(item), () => this.canStartPlan(this.planId(item), this.plan(item)),
                (id: string) => {
                  if (id === this.planId(this.item)) this.startPlan(id, this.plan(this.item));
                })
            }
          }.width('100%')
          if (Object.keys(Wire.object(this.plan(item), 'suggestion')).length > 0) {
            RuleSuggestionBar({
              model: this.model,
              rawSuggestion: Wire.object(this.plan(item), 'suggestion'),
              cardKey: 'plan|' + this.planId(item),
              manager: this.feed.owner,
              onSettled: () => { this.feed.refreshPlan(this.planId(item)); }
            })
          }
          if (supportsSecondOpinion(this.model.features) && this.planId(item)) {
            SecondOpinionPanel({
              model: this.model,
              kind: 'plan',
              planId: this.planId(item),
              planTasks: this.planCardDraftTasks(item),
              sendDraftTasks: false,
              currentHash: planContentHash(this.planId(item), this.planCardDraftTasks(item)),
              manager: this.feed.owner,
              readOnly: !this.active || !this.model.canApprove(),
              idPrefix: 'assistant.plan.second_opinion.' + this.planId(item)
            })
          }
        }
        if (this.feed.planActionError(this.planId(item)) && this.feed.planIsFresh(this.planId(item))) Row({ space: Tokens.gap }) {
          Text(this.feed.planActionMessage(this.planId(item)) || tr(this.feed.planActionError(this.planId(item))))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.needs).layoutWeight(1)
          if (this.overlapAction) this.overlapAction(item)
        }.width('100%')
      }
    }.width('100%').padding(Tokens.page).alignItems(HorizontalAlign.Start)
      .backgroundColor(Colors.canvas)
  }

  private planTaskKey(task: Record<string, Object>, index: number): string {
    return String(index) + ':' + Wire.text(task, 'id') + ':' + fastTextHash([
      Wire.text(task, 'title'),
      Wire.text(task, 'machine'),
      Wire.text(task, 'cwd'),
      String(Wire.bool(task, 'readonly')),
      Wire.text(task, 'permission'),
      Wire.text(task, 'why'),
      this.taskGoal(task),
      this.taskOutOfBounds(task).join('\u001f'),
      this.taskDoneWhen(task).join('\u001f'),
      this.taskBriefSource(task).join('\u001f'),
      Wire.text(task, 'launcher'),
      Wire.text(task, 'todo_id'),
      JSON.stringify(task['prerequisites']),
      JSON.stringify(task['after']),
      JSON.stringify(task['resolved']),
      JSON.stringify(task['dispatch']),
      JSON.stringify(task['covered_by']),
      String(planTaskIsDeferred(task)),
      String(Wire.bool(task, 'skipped')),
      Wire.text(task, 'prompt'),
      Wire.text(task, 'error')
    ].join('\u001e'));
  }

  private planTaskPrerequisiteText(item: Record<string, Object>, task: Record<string, Object>, receiptAt: string): string {
    if (!receiptAt || Wire.bool(task, 'skipped') || Object.keys(Wire.object(task, 'covered_by')).length > 0) return '';
    const todoId = Wire.text(task, 'todo_id');
    const todoRaw: Record<string, Object> = todoId ? dispatchTodo(this.feed, todoId) : Wire.payload([], []);
    if (Object.keys(todoRaw).length > 0) {
      if (receiptDispatchLink(todoRaw, receiptAt)) return '';
      const agents = Wire.rows(todoRaw, 'agents');
      for (const agent of agents) {
        if (Wire.text(agent, 'machine_id') && Wire.text(agent, 'session_id') && !Wire.text(agent, 'start_error')) return '';
      }
    }
    const siblings: PrerequisitePlanTaskInput[] = [];
    for (const row of this.planTasks(item)) {
      const parsed = parsePrerequisitePlanTaskRaw(row);
      if (parsed) siblings.push(parsed);
    }
    const loadedTodos: PrerequisiteTodoInput[] = [];
    for (const row of allFeedTodos(this.feed)) {
      const parsed = parsePrerequisiteTodoRaw(row);
      if (parsed) loadedTodos.push(parsed);
    }
    const copy: HandoffPrerequisiteCopy = {
      waitingStatus: tr('activity_waiting_prerequisites'),
      waitingForTemplate: tr('activity_waiting_for_prerequisites'),
      waitingForMoreTemplate: tr('activity_waiting_for_prerequisites_more'),
      listSeparator: tr('activity_list_separator')
    };
    const result = resolveHandoffPrerequisites(
      parsePrerequisiteTodoRaw(todoRaw),
      parsePrerequisitePlanTaskRaw(task),
      siblings,
      loadedTodos,
      copy
    );
    if (!result.waiting) return '';
    return result.detailLine ? result.statusText + ' · ' + result.detailLine : result.statusText;
  }

  @Builder plannedTask(item: Record<string, Object>, task: Record<string, Object>, index: number, receiptAt: string) {
    Column({ space: Tokens.page }) {
      Text((index + 1).toString() + '. ' + Wire.text(task, 'title', tr('assistant_feed_task')))
        .fontSize(Tokens.typeSize('pageTitle', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('pageTitle'))
        .maxFontScale(Tokens.typeMaxScale('pageTitle'))
        .fontFeature(Tokens.tabularNumerals)
        .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
      if (this.planDispatchLabel(task, receiptAt)) {
        DispatchBindingLine({ binding: this.planDispatchLabel(task, receiptAt), compact: this.environment.isCompactSlab })
      }
      if (this.planTaskPrerequisiteText(item, task, receiptAt)) {
        Text(this.planTaskPrerequisiteText(item, task, receiptAt))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
          .id('assistant.plan.task.prerequisites.' + String(index))
      }
      Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
        if (Wire.text(task, 'machine')) Text(this.machineLabel(Wire.text(task, 'machine')))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        if (Wire.text(task, 'cwd')) Text(Wire.text(task, 'cwd'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        if (Wire.bool(task, 'readonly')) Text(tr('read_only'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
        else if (Wire.text(task, 'permission')) Text(tr('assistant_feed_permission_' + Wire.text(task, 'permission')))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary')).constraintSize({ maxWidth: '100%' })
      }.width('100%')
      if (!Wire.bool(task, 'readonly') && this.planPipelineSummary(task)) {
        Text(this.planPipelineSummary(task))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
          .id('assistant.plan.task.pipeline.' + String(index))
      }
      if (Wire.text(task, 'why')) Text(Wire.text(task, 'why'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary')).width('100%')
      if (this.planTaskExecChoice(item, index)) {
        Column({ space: Tokens.spaceXxs }) {
          if (this.planTaskExecChoice(item, index)!.roleLabel) {
            Text(tr('perm_role_label') + ' · ' + this.planTaskExecChoice(item, index)!.roleLabel)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          if (this.planTaskExecChoice(item, index)!.runtimeLine) {
            Text(tr('perm_runtime_label') + ' · ' + this.planTaskExecChoice(item, index)!.runtimeLine)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          if (this.planTaskExecChoice(item, index)!.workspace) {
            Text(tr('perm_workspace_label') + ' · ' + this.planTaskExecChoice(item, index)!.workspace)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).width('100%')
          }
          Text(tr('perm_tool_permission') + ' · ' + (permissionModeKey(this.planTaskExecChoice(item, index)!.selectedMode) ? tr(permissionModeKey(this.planTaskExecChoice(item, index)!.selectedMode)) : this.planTaskExecChoice(item, index)!.selectedMode))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(this.planTaskExecChoice(item, index)!.isBlocked && !this.planTaskOwnerConfirmed(item, index) ? Colors.danger : Colors.ink)
            .width('100%')
          if (isOwnerConfirmablePreview(this.planTaskPreview(item, index))) {
            if (this.planTaskOwnerConfirmed(item, index)) {
              Row({ space: Tokens.spaceS }) {
                Text(tr('perm_unverified_confirmed_status').replace('{mode}', this.planTaskConfirmModeLabel(item, index)))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).layoutWeight(1).wordBreak(WordBreak.BREAK_WORD)
                Button(tr('undo'), { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
                  .id('plan.task.permission.confirm.undo')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.feed.planBusy(this.planId(item)))
                  .onClick(() => this.cancel(item, index))
              }.width('100%').alignItems(VerticalAlign.Center)
            } else {
              Column({ space: Tokens.spaceXs }) {
                Text(tr('perm_reason_unverified').replace('{machine}', this.planTaskMachineText(item, index)))
                  .id('plan.task.permission.blocked')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger).width('100%')
                Text(tr('perm_unverified_confirm_note'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).width('100%')
                Button(tr('perm_unverified_confirm_action').replace('{mode}', this.planTaskConfirmModeLabel(item, index)), {
                  type: ButtonType.Capsule,
                  buttonStyle: ButtonStyleMode.EMPHASIZED
                })
                  .id('plan.task.permission.confirm')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(this.canConfirmPlanTask(item))
                  .onClick(() => this.confirm(item, index))
              }.width('100%').alignItems(HorizontalAlign.Start)
            }
          } else if (this.planTaskPreview(item, index)?.reason === 'unverified' ||
            (this.planTaskExecChoice(item, index)!.isBlocked && permissionBlockedReasonKey(this.planTaskExecChoice(item, index)!.reason))) {
            Column({ space: Tokens.spaceXs }) {
              Text(this.planTaskPreview(item, index)?.reason === 'unverified'
                ? formatPermissionGuidanceText(
                  tr(unverifiedPlanCopy(this.planTaskPreview(item, index)!).why),
                  this.planTaskMachineText(item, index),
                  this.planTaskPreview(item, index)!.launcher
                )
                : tr(permissionBlockedReasonKey(this.planTaskExecChoice(item, index)!.reason)))
                .id('plan.task.permission.blocked.detail')
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.planTaskPreview(item, index)?.reason === 'unverified' ? Colors.working : Colors.danger)
                .width('100%')
              if (this.planTaskPreview(item, index)?.reason === 'unverified' &&
                unverifiedPlanCopy(this.planTaskPreview(item, index)!).detail) {
                Text(unverifiedPlanCopy(this.planTaskPreview(item, index)!).detail!)
                  .id('plan.task.permission.unverified_detail')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .wordBreak(WordBreak.BREAK_WORD)
                  .width('100%')
              }
              if (this.planTaskPreview(item, index)?.reason === 'unverified') {
                Text(tr(unverifiedPlanCopy(this.planTaskPreview(item, index)!).next).replace('{edit}', () => tr('edit')))
                  .id('plan.task.permission.next')
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).width('100%')
              }
            }.width('100%').alignItems(HorizontalAlign.Start)
          }
          if (this.permissionModes) this.permissionModes(item, index)
        }.width('100%').padding(Tokens.spaceS).backgroundColor(Colors.codeSurface).borderRadius(Tokens.radiusControl)
          .border({ width: Tokens.hairline, color: Colors.styleEdge || Colors.hairlineGlass, radius: Tokens.radiusControl })
      }
      if (this.taskGoal(task) || this.taskOutOfBounds(task).length || this.taskDoneWhen(task).length || this.taskBriefSource(task).length)
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (this.taskGoal(task)) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_goal'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ai).width('100%')
        Text(this.taskGoal(task))
          .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskOutOfBounds(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_out_of_bounds'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
        ForEach(this.taskOutOfBounds(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskDoneWhen(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_done_when'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
        ForEach(this.taskDoneWhen(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (this.taskBriefSource(task).length > 0) Column({ space: Tokens.fine }) {
        Text(tr('assistant_detail_brief'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
        ForEach(this.taskBriefSource(task), (value: string, valueIndex: number) =>
          Text(value)
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .width('100%'), (_value: string, valueIndex: number) => String(valueIndex))
      }.width('100%').alignItems(HorizontalAlign.Start)
      if (Wire.text(task, 'prompt') && (this.taskGoal(task) || this.taskOutOfBounds(task).length || this.taskDoneWhen(task).length || this.taskBriefSource(task).length))
        Divider().strokeWidth(Tokens.hairline).color(Colors.divider)
      if (Wire.text(task, 'prompt')) MarkdownText({ text: Wire.text(task, 'prompt'), onLink: (address: string) => this.onLink(address) })
      this.plannedTaskStatusSection(this.plannedTaskSettledNotice(task), task, index)
    }.width('100%').alignItems(HorizontalAlign.Start).padding({ top: Tokens.gap, bottom: Tokens.gap })
  }

  @Builder plannedTaskStatusSection(notice: UnstartedHandoffMeta, task: Record<string, Object>, index: number) {
    if (notice.kind === 'covered') {
      Row({ space: Tokens.spaceS }) {
        Text(notice.text)
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .layoutWeight(1)
        if (this.coveredTaskButton) this.coveredTaskButton(notice, task, index)
      }.width('100%').alignItems(VerticalAlign.Center)
    } else if (notice.kind === 'closed_early' || notice.kind === 'gone' || notice.kind === 'placement_wait') {
      Text(
        notice.kind === 'closed_early'
          ? tr('activity_closed')
          : notice.kind === 'gone'
            ? tr('activity_task_gone')
            : notice.text
      )
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
        .width('100%')
        .id('assistant.plan.task.settled.' + String(index))
    } else if (notice.kind === 'failed' || Wire.text(task, 'error')) {
      Text(
        notice.kind === 'failed' && notice.text
          ? notice.text
          : startFailureCardLine(
              Wire.text(task, 'error'),
              Boolean(Wire.text(task, 'todo_id')),
              startFailureStrings()
            )
      )
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.danger)
        .width('100%')
        .id('assistant.plan.task.failure.' + String(index))
    }
  }

  private plannedTaskSettledNotice(task: Record<string, Object>): UnstartedHandoffMeta {
    const tid = Wire.text(task, 'todo_id');
    const allTodos = allFeedTodos(this.feed);
    const todo = tid ? allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === tid) : undefined;
    const targets = this.supersededTargetsMap();
    return resolvePlanUnstartedMeta({
      task,
      todo: todo || null,
      view: (tid && this.feed.views[tid]) ? this.feed.views[tid] : null,
      supersededTarget: tid ? (targets.get(tid) || null) : null,
      titleOf: (id: string): string | undefined => {
        const hit = allTodos.find((t: Record<string, Object>) => Wire.text(t, 'id') === id);
        return hit ? Wire.text(hit, 'title') : undefined;
      },
      hasLoadedTodos: allTodos.length > 0,
      skippedText: tr('w42b2_plan_skipped'),
      supersededCopy: supersededCopyStrings(),
      failureStrings: startFailureStrings()
    });
  }

  private settledPlanCoveredTasks(item: Record<string, Object>): PlanSettledCoveredTask[] {
    return [...this.settledPlanSummary(item).coveredTasks];
  }

  @Builder planSettledSection(item: Record<string, Object>) {
    Column({ space: Tokens.spaceXs }) {
      Text(this.settledPlanSummary(item).headerText)
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary)
        .width('100%')
        .id('assistant.plan.settled.summary.' + this.planId(item))
      ForEach(this.settledPlanCoveredTasks(item), (cov: PlanSettledCoveredTask, idx: number) => {
        Row({ space: Tokens.spaceS }) {
          Column({ space: 2 }) {
            if (cov.taskTitle) {
              Text(cov.taskTitle)
                .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
            }
            Text(cov.text)
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          if (this.settledTaskButton) this.settledTaskButton(item, cov, idx)
        }.width('100%').alignItems(VerticalAlign.Center)
      }, (cov: PlanSettledCoveredTask, idx: number) => String(idx) + ':' + cov.taskTitle + ':' + cov.text)
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder pinnedPlanActions(entry:TaskTrayRow, owner:string) {
    Column() {
      Divider().strokeWidth(Tokens.hairline).color(Colors.divider).padding({left:12,right:12})
      if (this.trayPlanAllBlocked(entry)) {
        Text(tr('perm_all_blocked'))
          .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger).wordBreak(WordBreak.BREAK_WORD)
          .width('100%')
          .padding({ left: 16, right: 16, top: 6 })
      }
      if (this.trayButtons) {
        this.trayButtons(entry, () => this.trayPlanStartLabel(entry), () => this.canStartPlan(entry.id, entry.data),
          (action: string) => this.trayPlanAction(entry, owner, action))
      }
    }.width('100%').id('action-tray.plan-actions').onAreaChange((_before:Area,area:Area) => {
      this.onFooterHeight(Number(area.height));
    })
  }
}

function outlineAgents(todo: Record<string, Object>): Record<string, Object>[] {
  return Wire.rows(todo, 'agents').filter((agent: Record<string, Object>) =>
    !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at'));
}

function outlineSession(model: ClientModel, feed: AssistantFeedModel, agent: Record<string, Object>): ResourceRow | undefined {
  const machine = Wire.text(agent, 'machine_id'), id = Wire.text(agent, 'session_id');
  return model.sessions.find((row: ResourceRow) => row.manager === feed.owner && (!row.group || row.group === model.profile.id) &&
    row.machine === machine && (row.session || row.id) === id);
}

function outlineStatus(model: ClientModel, feed: AssistantFeedModel, todo: Record<string, Object>): string {
  if (Wire.text(todo, 'start_error')) return 'failed';
  if (Wire.text(todo, 'done_at') || Wire.bool(todo, 'done')) return 'done';
  for (const agent of outlineAgents(todo)) {
    if (Wire.text(agent, 'start_error')) continue;
    const session = outlineSession(model, feed, agent);
    if (session && ['needs_you', 'working', 'waiting', 'unread'].includes(session.state)) return session.state;
  }
  return 'not_started';
}

export function trayOutlineSteps(model: ClientModel, feed: AssistantFeedModel, entry: TaskTrayRow): RowStepsModel | undefined {
  if (entry.kind !== 'todo' || entry.bucket !== 'progress') return undefined;
  let lead: ResourceRow | undefined = undefined;
  for (const agent of outlineAgents(entry.data)) {
    lead = outlineSession(model, feed, agent);
    if (lead) break;
  }
  return buildTodoRowSteps({
    todo: entry.data,
    todos: allFeedTodos(feed),
    leadSession: lead?.data(),
    statusOf: (todo: Object): string => outlineStatus(model, feed, todo as Record<string, Object>),
    usageLimit: entry.status === 'usage_limit',
    labels: { stepFormat: tr('w42b2_row_step_count'), subtasksFormat: tr('w42b2_row_subtask_count') }
  });
}

@Builder
export function outlineOpenTaskContent(environment: NativeEnvironment) {
  Row({ space: Tokens.spaceXxs }) {
    Text(tr('card_action_open_task'))
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontWeight(FontWeight.Medium)
      .fontColor(Colors.secondary)
    DisclosureChevron({ open: false, tint: Colors.secondary, chevronSize: '11vp' })
  }
}

@Builder
export function planSubtaskContent(sub: RowStepsSubtask, stateLabel: string, environment: NativeEnvironment) {
  Row({ space: Tokens.spaceS }) {
    if (sub.state === 'done') {
      SymbolGlyph($r('sys.symbol.checkmark_circle_fill'))
        .fontSize('14vp')
        .fontColor([Colors.positive])
        .accessibilityLevel('no')
    } else {
      Circle()
        .width(7)
        .height(7)
        .fill(sub.state === 'needs_you' ? Colors.needsMark : sub.state === 'failed' ? Colors.danger : Colors.workingMark)
        .accessibilityLevel('no')
    }
    Text(sub.title)
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontColor(sub.state === 'done' ? Colors.secondary : Colors.ink)
      .decoration({ type: sub.state === 'done' ? TextDecorationType.LineThrough : TextDecorationType.None })
      .maxLines(1)
      .textOverflow({ overflow: TextOverflow.Ellipsis })
      .layoutWeight(1)
    Text(stateLabel)
      .fontSize(Tokens.typeSize('caption', environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontColor(Colors.secondary)
      .maxLines(1)
  }
  .width('100%')
  .constraintSize({ minHeight: Tokens.touch })
}

@ComponentV2
export struct AssistantPlanOutline {
  @Require @Param entry: TaskTrayRow;
  @Require @Param steps: RowStepsModel;
  @Param avatarAligned: boolean = false;
  @BuilderParam subtaskButton: (sub: RowStepsSubtask) => void;
  @BuilderParam openTaskButton: (entry: TaskTrayRow) => void;
  @Local environment: NativeEnvironment = nativeEnvironment;

  private stepLeftInset(): number {
    return this.avatarAligned ? 36 : 22;
  }

  private bodyLeftInset(): number {
    return this.avatarAligned ? 56 : 42;
  }

  private checklistStatusWord(status: RowStepsChecklistStatus): string {
    switch (status) {
      case 'done': return tr('w42b2_step_done');
      case 'in_progress': return tr('w42b2_step_in_progress');
      case 'skipped': return tr('w42b2_step_skipped');
      case 'failed': return tr('w42b2_step_failed');
      default: return tr('w42b2_step_pending');
    }
  }

  private stepsSubtasks(steps: RowStepsModel): RowStepsSubtask[] {
    return [...steps.subtasks];
  }

  private stepsChecklist(steps: RowStepsModel): RowStepsChecklistItem[] {
    return [...steps.checklist];
  }

  @Builder trayProgressStepsBody(entry: TaskTrayRow, steps: RowStepsModel) {
    Column({ space: Tokens.spaceXxs }) {
      ForEach(this.stepsSubtasks(steps), (sub: RowStepsSubtask) => {
        this.subtaskButton(sub)
      }, (sub: RowStepsSubtask) => sub.id + ':' + sub.state + ':' + sub.title)

      ForEach(this.stepsChecklist(steps), (item: RowStepsChecklistItem, idx: number) => {
        Row({ space: Tokens.spaceS }) {
          if (item.status === 'done') {
            SymbolGlyph($r('sys.symbol.checkmark_circle_fill'))
              .fontSize('14vp')
              .fontColor([Colors.positive])
              .accessibilityLevel('no')
          } else if (item.status === 'failed') {
            SymbolGlyph($r('sys.symbol.exclamationmark_circle_fill'))
              .fontSize('14vp')
              .fontColor([Colors.danger])
              .accessibilityLevel('no')
          } else {
            Circle()
              .width(7)
              .height(7)
              .fill(item.status === 'in_progress' ? Colors.workingMark : Colors.tertiary)
              .accessibilityLevel('no')
          }
          Text(item.text)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(
              item.status === 'failed'
                ? Colors.danger
                : item.status === 'in_progress'
                  ? Colors.ink
                  : Colors.secondary
            )
            .decoration({
              type: (item.status === 'done' || item.status === 'skipped')
                ? TextDecorationType.LineThrough
                : TextDecorationType.None
            })
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (item.status === 'failed' || item.status === 'skipped') {
            Text(this.checklistStatusWord(item.status))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
          }
        }
        .width('100%')
        .padding({ left: this.stepLeftInset(), right: 12, top: 4, bottom: 4 })
        .accessibilityGroup(true)
        .accessibilityText(item.text + ' · ' + this.checklistStatusWord(item.status))
        .id('action-tray.plan-step.' + entry.id + '.' + String(idx))
      }, (item: RowStepsChecklistItem, idx: number) => String(idx) + ':' + item.status + ':' + item.text)

      if (steps.original) {
        Row({ space: Tokens.spaceXs }) {
          Text(tr('w42b2_row_original'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.tertiary)
          Text(steps.original)
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .width('100%')
        .padding({ left: this.bodyLeftInset(), right: Tokens.page, top: 4, bottom: 4 })
        .accessibilityGroup(true)
        .id('action-tray.original.' + entry.id)
      }

      this.openTaskButton(entry)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding({ top: 2, bottom: 8 })
    .id('action-tray.row-steps.' + entry.id)
  }

  build() {
    this.trayProgressStepsBody(this.entry, this.steps)
  }
}

@ComponentV2
export struct AssistantPlanEditor {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Param active: boolean = false;
  @BuilderParam startEditedPlanButton: () => void;
  @Param editorReady: boolean = false;
  @Event onMachineChoice: (index: number, ids: string[], choice: number) => void = () => {};
  @Event onPermissionChoice: (index: number, modes: string[], choice: number) => void = () => {};
  @Local environment: NativeEnvironment = nativeEnvironment;
  @Local private editorInset: number = 0;
  private readonly editorNodeId: string = 'assistant.editor.' + generateClientUuidV4();

  @Monitor('editorReady', 'environment.safeBottomPx') editorBoundaryChanged(): void { this.measureEditor(); }
  private measureEditor(): void {
    if (!this.editorReady) return;
    const value = nativeSheetInset(this.getUIContext(), this.editorNodeId, this.environment.safeBottomPx);
    if (Math.abs(value - this.editorInset) > 0.1) this.editorInset = value;
  }

  private machineLabel(id: string): string { return id ? this.model.machineName(id) || id : ''; }

  private planEditDraftTasks(): SecondOpinionDraftTask[] {
    return this.feed.editTasks.map((task: PlanEditTask): SecondOpinionDraftTask => ({
      title: task.title,
      prompt: task.prompt,
      machine: task.machine,
      cwd: task.cwd,
      launcher: task.launcher,
      model: task.model,
      effort: task.effort,
      permission: task.permission,
      readonly: task.readonly
    }));
  }

  private planEditMachineIds(): string[] {
    const ids = this.model.machines.filter((row: ResourceRow) => Wire.text(row.data(), 'trust') !== 'pending' &&
      !Wire.bool(row.data(), 'pending') && !Wire.bool(row.data(), 'pending_confirm')).map((row: ResourceRow) => row.id).filter((id: string) => !!id);
    return ids;
  }

  @Builder editTask(task: PlanEditTask, index: number, ids: string[]) {
    Column({ space: Tokens.gap }) {
      if (this.feed.editTasks.length > 1) Text(tr('assistant_feed_task') + ' ' + String(index + 1))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontFeature(Tokens.tabularNumerals)
        .fontColor($r('sys.color.font_secondary'))
      TextInput({ text: task.title, placeholder: tr('title') })
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.feed.updateEditTask(index, 'title', value))
      if (ids.length > 0) {
        if (!ids.includes(task.machine)) Text(this.machineLabel(task.machine))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor($r('sys.color.font_secondary'))
        Select(ids.map((id: string): SelectOption => ({ value: this.machineLabel(id) })))
          .value(ids.includes(task.machine) ? this.machineLabel(task.machine) : '')
          .onSelect((choice: number) => this.onMachineChoice(index, ids, choice))
      } else {
        TextInput({ text: task.machine, placeholder: tr('assistant_feed_machine') })
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onChange((value: string) => this.feed.updateEditTask(index, 'machine', value))
      }
      TextInput({ text: task.cwd, placeholder: tr('assistant_feed_folder') })
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .onChange((value: string) => this.feed.updateEditTask(index, 'cwd', value))
      if (task.readonly) Text(tr('read_only'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('sys.color.font_secondary'))
      else Select(PLAN_PERMISSIONS.map((mode: string): SelectOption => ({ value: tr('assistant_feed_permission_' + mode) })))
        .value(tr('assistant_feed_permission_' + task.permission))
        .onSelect((choice: number) => this.onPermissionChoice(index, PLAN_PERMISSIONS, choice))
      TextArea({ text: task.prompt, placeholder: tr('assistant_feed_prompt') })
        .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .height(Tokens.inputExpanded)
        .onChange((value: string) => this.feed.updateEditTask(index, 'prompt', value))
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  build() {
    Column({ space: Tokens.page }) {
      Scroll() {
        Column({ space: Tokens.section }) {
          ForEach(this.feed.editTasks, (task: PlanEditTask, index: number) => this.editTask(task, index, this.planEditMachineIds()),
            (_task: PlanEditTask, index: number) => String(index))
          if (supportsSecondOpinion(this.model.features) && this.feed.editingPlanId) {
            SecondOpinionPanel({
              model: this.model,
              kind: 'plan',
              planId: this.feed.editingPlanId,
              planTasks: this.planEditDraftTasks(),
              sendDraftTasks: true,
              currentHash: planContentHash(this.feed.editingPlanId, this.planEditDraftTasks()),
              manager: this.feed.owner,
              readOnly: !this.active || !this.model.canApprove(),
              idPrefix: 'assistant.plan_editor.second_opinion.' + this.feed.editingPlanId
            })
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }.layoutWeight(1).width('100%').align(Alignment.TopStart)
      if (this.feed.error) Text(tr(this.feed.error))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger'))
      Row({ space: Tokens.gap }) {
        this.startEditedPlanButton()
      }.width('100%').justifyContent(FlexAlign.End)
    }.width('100%').height('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.page, bottom: this.editorInset + Tokens.page }).alignItems(HorizontalAlign.Start)
      .id(this.editorNodeId).onAreaChange(() => this.measureEditor())
  }
}

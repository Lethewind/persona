import { secondaryAction, secondaryActionKey, secondaryActions, secondaryPlacementLayout } from '../core/SecondaryPlacements';
import type { SecondaryAction } from '../core/SecondaryPlacements';
import type { NativePlacementActions, UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { SecondaryMore } from './SecondaryPlacementActions';
import {
  askHasExecutionOffer,
  ExecutionPermissionChoice,
  parseExecutionPermission,
  permissionBlockedReasonKey,
  permissionDescriptionKey,
  permissionModeKey,
  permissionSourceKey,
  resolveExecutionChoice
} from '../core/ExecutionPermission';
import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { i18n } from '@kit.LocalizationKit';
import {
  activeCoreTaskGates,
  blockerTargetStatusLabelKey,
  buildCoreTaskAcceptRequest,
  buildCoreTaskAddGateRequest,
  buildCoreTaskCreateRequest,
  buildCoreTaskDeleteRequest,
  buildCoreTaskDetailRequest,
  buildCoreTaskDoneCheckRequest,
  buildCoreTaskEditRequest,
  buildCoreTaskHandOffMessage,
  buildCoreTaskPipelineRequest,
  buildCoreTaskQuietRequest,
  buildCoreTaskRemoveGateRequest,
  buildCoreTaskRetryRequest,
  buildCoreTaskSatisfyGateRequest,
  buildCoreTaskSeenRequest,
  buildCoreTasksListRequest,
  buildHandOffToExistingAgentRequest,
  buildNewAgentHandOffRawJson,
  canSubmitBlockerInput,
  combineNewAgentHandOffNotes,
  CORE_TASKS_FILTER_STORAGE_KEY,
  CORE_TASKS_SEARCH_DEBOUNCE_MS,
  CORE_TASKS_TAB_FILTERS,
  coreTaskIdleCueKey,
  coreTaskLinkInHistory,
  coreTaskPhaseLabelKey,
  coreTaskPhaseTone,
  coreTaskWaitLabelKey,
  criterionObservedStateLabelKey,
  filterBlockerTaskCandidates,
  filterCoreTaskSummaries,
  findPRAuthReadFailure,
  formatCoreTaskStatusLabelKey,
  formatCoreTaskWaitSummary,
  formatPullRequestBlockerName,
  isTaskManagerOffline,
  isTaskNotFound,
  isTaskSearchUnavailable,
  isTasksContractsUnavailable,
  isTerminalCoreTaskPhase,
  mergeCoreTaskPages,
  normalizeRememberedCoreTasksFilter,
  offersCoreTaskHandOff,
  parseCoreTaskDetailResponse,
  parseCoreTasksListResponse,
  parseProgressEntryCount,
  parseRolePipelineDocument,
  projectCoreTaskCriterion,
  resolveProgressNoNewKey,
  resolveTasksCapability,
  safePullRequestBlockerUrl,
  shouldContinueCoreTaskPaging,
  supportsCoreTasksSearch,
  TASKS_KERNEL_GATE_KINDS
} from '../core/TasksKernel';
import type {
  CoreTasksTabFilter,
  PRAuthReadFailure,
  RolePipelineDocument,
  TasksKernelAgentRef,
  TasksKernelAskOption,
  TasksKernelCounts,
  TasksKernelCriterionItem,
  TasksKernelDecisionItem,
  TasksKernelDependentItem,
  TasksKernelDetailResponse,
  TasksKernelGateItem,
  TasksKernelGateKind,
  TasksKernelItemSummary,
  TasksKernelLinkItem,
  TasksKernelWaitPrerequisite
} from '../core/TasksKernel';
import { clientLocale } from '../core/ClientLocale';
import { formatTaskIdleSince, hasDistinctIdleReason } from '../core/TaskIdleReason';
import { formatWhen } from '../core/TimeRule';
import type { TodoDecision } from '../core/TodoDecisions';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Motion } from '../design/Motion';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { settingsV2StateStore } from '../models/SettingsV2State';
import { taskManagerEntries, TodoWorkspaceItem } from '../models/TodoWorkspace';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaEmptyState } from './PersonaEmptyState';
import { PersonaSkeleton } from './PersonaSkeleton';
import { displayView, viewPhase, viewReason, viewStatusKey } from '../models/AgentViews';
import { AgentCommunicationScopesCard } from './AgentCommunicationScopesCard';
import { CardLinksView } from './CardLinksView';
import { TaskPRAuthFailureNotice } from './DeliveryGateAuthNotice';
import { SecondOpinionPanel } from './SecondOpinionPanel';
import { TodoDecisionsSection } from './TodoDecisionsSection';
import { RolePipelineWorkflowCard } from './RolePipelineWorkflowCard';
import { decisionContentHash, supportsSecondOpinion } from '../core/CrossModelReview';
import type { SecondOpinionDecisionInput, SecondOpinionDecisionOption } from '../core/CrossModelReview';
import type { CardDeliverableInput, CardDeliverableLink } from '../core/CardLinks';
import { normalizeCardDeliverableLinks } from '../core/CardLinks';

const CORE_TASKS_PAGE_LIMIT: number = 50;

@ComponentV2
export struct CoreTasksView {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Local private findRevealed: boolean = false;
  @Local private revealedDeliverables: string = '';
  @Param visible: boolean = true;
  @Param createRevision: number = 0;
  @Param initialTaskId: string = '';
  @Param initialTaskManager: string = '';
  @Param directDetailOnly: boolean = false;
  @Event onTitle: (title: string) => void = (_title: string) => {};
  @Event onFallbackPersonal?: () => void;
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onHandOffNewAgent?: (taskRow: ResourceRow) => void;

  private coreTaskAskHash(d: TasksKernelDetailResponse): string {
    const ask = d.task.ask;
    if (!ask) return '';
    const options: SecondOpinionDecisionOption[] = ask.options.map((opt: TasksKernelAskOption): SecondOpinionDecisionOption => {
      const mapped: SecondOpinionDecisionOption = {
        label: opt.label,
        leads_to: opt.leads_to
      };
      return mapped;
    });
    const input: SecondOpinionDecisionInput = {
      todo_id: d.task.id,
      asked_at: ask.asked_at,
      title: d.task.title,
      question: ask.question,
      headline: ask.headline || '',
      detail: ask.detail || '',
      recommend: ask.recommend,
      why_owner: ask.why_owner || '',
      cost_of_waiting: ask.cost_of_waiting || '',
      options
    };
    return decisionContentHash(input);
  }

  private coreTaskAskRecord(d: TasksKernelDetailResponse): Record<string, Object> {
    const ask = d.task.ask;
    const rec: Record<string, Object> = {};
    if (!ask) return rec;
    rec['asked_at'] = ask.asked_at;
    rec['question'] = ask.question;
    rec['headline'] = ask.headline || '';
    rec['detail'] = ask.detail || '';
    rec['recommend'] = ask.recommend;
    rec['why_owner'] = ask.why_owner || '';
    rec['cost_of_waiting'] = ask.cost_of_waiting || '';
    rec['options'] = ask.options.map((opt: TasksKernelAskOption): Record<string, Object> =>
      Wire.payload(['label', 'leads_to'], [opt.label, opt.leads_to])
    );
    return rec;
  }

  private closeDetailSheet(): void {
    if (this.detailSheetOpen) {
      this.detailSheetDismissing = true;
      this.detailSheetOpen = false;
    }
    this.pendingDetailReopen = false;
  }

  private openTaskLink(address: string, manager: string): void {
    if (!address.trim()) return;
    this.closeDetailSheet();
    if (this.onScopedLink) {
      this.onScopedLink(address, manager);
      return;
    }
    this.onLink(address);
  }

  private taskPRAuthFailure(d: TasksKernelDetailResponse): PRAuthReadFailure | null {
    const assistantGate = Wire.text(settingsV2StateStore.assistantRaw, 'delivery_gate');
    return findPRAuthReadFailure(
      {
        done_at: d.task.done_at,
        cancelled_at: d.task.cancelled_at,
        phase: d.task.phase,
        delivery_gate: d.task.delivery_gate,
        delivery_verification: d.task.delivery_verification
      },
      assistantGate
    );
  }

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private paneWidth: number = 360;
  @Local private filter: CoreTasksTabFilter = 'active';
  @Local private query: string = '';
  @Local private hubQuery: string = '';
  @Local private loadedHubQuery: string = '';
  @Local private searchRefused: boolean = false;
  @Local private tasks: TasksKernelItemSummary[] = [];
  @Local private counts: TasksKernelCounts = { open: 0, closed: 0, needs_you: 0 };
  @Local private nextCursor: string = '';
  @Local private etag: string = '';
  @Local private revision: string = '';
  @Local private loading: boolean = false;
  @Local private loadingMore: boolean = false;
  @Local private refreshing: boolean = false;
  @Local private loadError: string = '';
  @Local private contractsUnavailable: boolean = false;
  @Local private managerOffline: boolean = false;

  @Local private selectedTaskId: string = '';
  @Local private selectedTaskManager: string = '';
  @Local private detail: TasksKernelDetailResponse | undefined = undefined;
  @Local private detailVersion: number = 0;
  @Local private rolePipeline: RolePipelineDocument | undefined = undefined;
  @Local private detailLoading: boolean = false;
  @Local private detailError: string = '';
  @Local private detailNotFound: boolean = false;
  @Local private detailSheetOpen: boolean = false;
  private detailSheetDismissing: boolean = false;
  private pendingDetailReopen: boolean = false;
  @Local private actionBusy: boolean = false;

  @Local private composerOpen: boolean = false;
  @Local private newTitle: string = '';
  @Local private newNotes: string = '';
  @Local private creating: boolean = false;
  @Local private handOffSheetOpen: boolean = false;
  @Local private handOffMode: 'new' | 'existing' = 'new';
  @Local private handOffInstruction: string = '';
  @Local private handOffSessionKey: string = '';
  @Local private handOffBusy: boolean = false;
  @Local private handOffError: string = '';
  @Local private blockerSheetOpen: boolean = false;
  @Local private blockerKind: TasksKernelGateKind = 'todo_done';
  @Local private blockerSearch: string = '';
  @Local private blockerTargetText: string = '';
  @Local private blockerLoadedTasks: TasksKernelItemSummary[] = [];
  @Local private blockerCandidatesLoading: boolean = false;
  @Local private blockerHasMore: boolean = false;
  @Local private blockerFoundTasks: TasksKernelItemSummary[] = [];
  @Local private blockerFoundQuery: string = '';
  @Local private blockerSubmitting: boolean = false;
  @Local private blockerError: string = '';

  private mounted: boolean = false;
  private lastScope: string = '';
  private listSeq: number = 0;
  private filterSeq: number = 0;
  private detailSeq: number = 0;
  private blockerLoadSeq: number = 0;
  private blockerSearchSeq: number = 0;
  private searchTimer: number = -1;
  private blockerSearchTimer: number = -1;
  private activeTextInputs: Set<string> = new Set<string>();

  private activeLocale(): string {
    const lang = (this.model.language || '').trim();
    if (lang && lang !== 'default') return clientLocale(lang);
    try {
      return clientLocale(i18n.System.getSystemLanguage());
    } catch (_) {
      return 'en';
    }
  }

  private setTextFieldFocused(fieldKey: string, focused: boolean): void {
    const hadFocus = this.activeTextInputs.size > 0;
    if (focused) this.activeTextInputs.add(fieldKey);
    else this.activeTextInputs.delete(fieldKey);
    const hasFocus = this.activeTextInputs.size > 0;
    if (!hadFocus && hasFocus) this.env.enterTextInput();
    else if (hadFocus && !hasFocus) this.env.leaveTextInput();
  }

  private clearTextInputsFocus(): void {
    if (this.activeTextInputs.size > 0) {
      this.activeTextInputs.clear();
      this.env.leaveTextInput();
    }
  }

  private criterionObservedStateText(observedState?: string): string {
    const clean = (observedState || '').trim();
    if (!clean) return '';
    const key = criterionObservedStateLabelKey(clean);
    return key ? tr(key) : clean;
  }

  private detailProgressEntryNumber(d: TasksKernelDetailResponse): number | undefined {
    const parsed = parseProgressEntryCount(d.progressView);
    return parsed !== undefined ? parsed : d.progressEntryCount;
  }

  private detailProgressNoNewText(d: TasksKernelDetailResponse): string {
    const entryCount = this.detailProgressEntryNumber(d);
    if (entryCount !== undefined) {
      return entryCount === 0 && !isTerminalCoreTaskPhase(d.task.phase) ? tr(resolveProgressNoNewKey()) : '';
    }
    if (d.roundsCount === 0 && !d.task.external_run && (!d.agents || d.agents.length === 0) && !isTerminalCoreTaskPhase(d.task.phase)) {
      return tr(resolveProgressNoNewKey());
    }
    return '';
  }

  private coreTaskAsTodoItem(d: TasksKernelDetailResponse): TodoWorkspaceItem {
    const item = new TodoWorkspaceItem();
    item.id = d.task.id;
    item.title = d.task.title;
    item.notes = d.task.notes;
    item.manager = d.task.manager;
    item.updatedAt = d.task.updated_at;
    item.doneAt = d.task.done_at;
    return item;
  }

  private coreTaskDecisionsForSection(d: TasksKernelDetailResponse): TodoDecision[] {
    return d.decisions.map((dec: TasksKernelDecisionItem): TodoDecision => ({
      id: dec.id,
      todoId: dec.todo_id || d.task.id,
      question: dec.question,
      choice: dec.choice,
      reason: dec.reason,
      source: dec.source || 'agent',
      sourceMachine: '',
      sourceSession: '',
      sourceMessage: '',
      supersedesId: '',
      supersededBy: dec.superseded_by,
      createdAt: dec.created_at,
      links: (dec.links || []).map((l: CardDeliverableLink) => l)
    }));
  }

  private liveAgentSessions(manager: string): ResourceRow[] {
    return this.model.sessions.filter((s: ResourceRow): boolean => {
      if (Wire.bool(s.data(), 'assistant')) return false;
      const st = (s.state || '').toLowerCase();
      if (!['working', 'idle', 'waiting', 'needs_you', 'running'].includes(st)) return false;
      if (s.group && this.model.profile.id && s.group !== this.model.profile.id) return false;
      if (manager && s.manager && s.manager !== manager) return false;
      return !!(s.machine && (s.session || s.id));
    });
  }

  private openHandOffSheet(): void {
    Haptics.tap();
    this.handOffMode = 'new';
    this.handOffInstruction = '';
    this.handOffSessionKey = '';
    this.handOffError = '';
    this.handOffSheetOpen = true;
  }

  private launchNewAgentForTask(d: TasksKernelDetailResponse): void {
    if (!this.canWriteTasks(d.task.manager)) return;
    this.setTextFieldFocused('handoff_instructions', false);
    const row = new ResourceRow(d.task.id, d.task.title, 'todo');
    const handOffNotes = combineNewAgentHandOffNotes(d.task.notes, this.handOffInstruction);
    row.manager = d.task.manager || this.activeManagerId();
    row.group = this.model.profile.id;
    row.detail = handOffNotes;
    row.raw = buildNewAgentHandOffRawJson(d.task.id, d.task.title, handOffNotes, row.manager);
    this.handOffSheetOpen = false;
    if (this.onHandOffNewAgent) {
      this.onHandOffNewAgent(row);
    }
  }

  private async submitExistingAgentHandOff(d: TasksKernelDetailResponse): Promise<void> {
    if (!this.canWriteTasks(d.task.manager)) return;
    if (this.handOffBusy || !this.handOffSessionKey) return;
    const target = this.liveAgentSessions(d.task.manager).find((s: ResourceRow) => s.key() === this.handOffSessionKey);
    if (!target) {
      this.handOffError = 'session_not_found';
      return;
    }
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = d.task.manager || this.activeManagerId();
    const clientMsgId = util.generateRandomUUID();
    const msgText = buildCoreTaskHandOffMessage(d.task.title, d.task.notes, this.handOffInstruction, tr('core_tasks_tab_tasks'));
    const req = buildHandOffToExistingAgentRequest(
      target.machine,
      target.session || target.id,
      d.task.id,
      msgText,
      clientMsgId,
      manager,
      owner.rosterDefaultId
    );
    this.handOffBusy = true;
    this.handOffError = '';
    try {
      await owner.repo().call(req.path, req.method, req.body, clientMsgId, undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      this.setTextFieldFocused('handoff_instructions', false);
      this.handOffSheetOpen = false;
      toastCenter.info(tr('core_tasks_handoff_sent'));
      if (this.directDetailOnly) {
        await this.loadTaskDetail(d.task.id, d.task.manager);
      } else {
        await Promise.all([
          this.loadList(true),
          this.loadTaskDetail(d.task.id, d.task.manager)
        ]);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        this.handOffError = err instanceof HttpFailure ? (err.userMessage || err.code || 'failed') : 'failed';
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        this.handOffBusy = false;
      }
    }
  }

  private coreTaskDetailDeliverables(d: TasksKernelDetailResponse): CardDeliverableLink[] {
    if (d.deliverableLinks && d.deliverableLinks.length > 0) {
      return d.deliverableLinks;
    }
    const rawInputs: CardDeliverableInput[] = d.links.map((item: TasksKernelLinkItem): CardDeliverableInput => ({
      label: item.label || item.kind,
      url: item.url,
      kind: item.kind
    }));
    return normalizeCardDeliverableLinks(rawInputs, [], d.task.id);
  }

  private openInitialTaskDetail(openSheetIfNeeded: boolean): void {
    if (!this.initialTaskId) return;
    const targetManager = this.initialTaskManager || this.activeManagerId();
    this.selectedTaskId = this.initialTaskId;
    this.selectedTaskManager = targetManager;
    void this.loadTaskDetail(this.initialTaskId, targetManager);
    if (openSheetIfNeeded && !this.directDetailOnly && !this.showSplitDetail) this.detailSheetOpen = true;
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.lastScope = this.model.scope();
    void this.restoreFilterAndLoad();
    this.openInitialTaskDetail(true);
  }

  private async restoreFilterAndLoad(): Promise<void> {
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const fSeq = ++this.filterSeq;
    if (owner.profile?.id && typeof owner.captureView === 'function') {
      try {
        const saved = await owner.captureView(CORE_TASKS_FILTER_STORAGE_KEY).read();
        if (!this.mounted || this.filterSeq !== fSeq || owner !== this.model || !owner.owns(gen, scope)) {
          return;
        }
        this.filter = normalizeRememberedCoreTasksFilter(saved);
      } catch (_) {
        if (!this.mounted || this.filterSeq !== fSeq || owner !== this.model || !owner.owns(gen, scope)) {
          return;
        }
      }
    }
    if (this.mounted && !this.directDetailOnly && this.filterSeq === fSeq && owner === this.model && owner.owns(gen, scope)) {
      void this.loadList(true);
    }
  }

  private clearSearchDebounce(): void {
    if (this.searchTimer !== -1) {
      clearTimeout(this.searchTimer);
      this.searchTimer = -1;
    }
  }

  private clearBlockerSearchDebounce(): void {
    if (this.blockerSearchTimer !== -1) {
      clearTimeout(this.blockerSearchTimer);
      this.blockerSearchTimer = -1;
    }
  }

  private rememberFilter(tab: CoreTasksTabFilter): void {
    if (this.model.profile?.id && typeof this.model.captureView === 'function') {
      void this.model.captureView(CORE_TASKS_FILTER_STORAGE_KEY).write(tab).catch(() => {});
    }
  }

  @Monitor('initialTaskId', 'initialTaskManager', 'directDetailOnly')
  onInitialTaskChanged(): void {
    if (!this.mounted || !this.initialTaskId) return;
    this.openInitialTaskDetail(true);
  }

  aboutToDisappear(): void {
    this.clearSearchDebounce();
    this.clearBlockerSearchDebounce();
    this.clearTextInputsFocus();
    this.mounted = false;
    this.filterSeq++;
    this.listSeq++;
    this.detailSeq++;
    this.blockerLoadSeq++;
    this.blockerSearchSeq++;
  }

  private resetScopeState(): void {
    this.clearSearchDebounce();
    this.clearBlockerSearchDebounce();
    this.filterSeq++;
    this.query = '';
    this.hubQuery = '';
    this.loadedHubQuery = '';
    this.searchRefused = false;
    this.tasks = [];
    this.counts = { open: 0, closed: 0, needs_you: 0 };
    this.nextCursor = '';
    this.etag = '';
    this.revision = '';
    this.loadingMore = false;
    this.refreshing = false;
    this.loadError = '';
    this.contractsUnavailable = false;
    this.managerOffline = false;
    this.selectedTaskId = '';
    this.selectedTaskManager = '';
    this.detail = undefined;
    this.rolePipeline = undefined;
    this.detailLoading = false;
    this.detailError = '';
    this.detailNotFound = false;
    this.detailSheetOpen = false;
    this.detailSheetDismissing = false;
    this.pendingDetailReopen = false;
    this.composerOpen = false;
    this.creating = false;
    this.handOffSheetOpen = false;
    this.handOffBusy = false;
    this.handOffError = '';
    this.blockerSheetOpen = false;
    this.blockerKind = 'todo_done';
    this.blockerSearch = '';
    this.blockerTargetText = '';
    this.blockerLoadedTasks = [];
    this.blockerCandidatesLoading = false;
    this.blockerHasMore = false;
    this.blockerFoundTasks = [];
    this.blockerFoundQuery = '';
    this.blockerSubmitting = false;
    this.blockerError = '';
    this.actionBusy = false;
    this.detailSeq++;
    this.blockerLoadSeq++;
    this.blockerSearchSeq++;
  }

  @Monitor('model.connected', 'model.profile', 'visible')
  onContextChanged(): void {
    if (!this.mounted || !this.visible) return;
    const currentScope = this.model.scope();
    if (currentScope !== this.lastScope) {
      this.lastScope = currentScope;
      this.resetScopeState();
      if (!this.directDetailOnly) {
        void this.restoreFilterAndLoad();
      }
      this.openInitialTaskDetail(false);
      return;
    }
    if (this.directDetailOnly && this.initialTaskId && !this.detail) {
      this.openInitialTaskDetail(false);
    } else if (!this.directDetailOnly) {
      void this.loadList(false);
    }
  }

  @Monitor('createRevision')
  onCreateRequested(): void {
    if (!this.mounted || !this.visible) return;
    if (!this.canWriteTasks()) return;
    Haptics.impactMedium();
    this.composerOpen = true;
  }

  @Computed get isCompact(): boolean {
    return this.env.isCompactSlab || Tokens.isCompactWidth(this.paneWidth);
  }

  @Computed get showSplitDetail(): boolean {
    return this.paneWidth >= 680;
  }

  private activeManagerId(): string {
    return (this.model.profile.manager || this.model.rosterDefaultId || '').trim();
  }

  private canWriteTasks(managerId: string = ''): boolean {
    return resolveTasksCapability({
      roster: taskManagerEntries(this.model),
      targetManager: managerId || this.activeManagerId()
    }).canWrite;
  }

  private searchOnHub(): boolean {
    return supportsCoreTasksSearch({
      roster: taskManagerEntries(this.model),
      targetManager: this.activeManagerId()
    });
  }

  private activeSearchWords(): string {
    return this.query.trim();
  }

  private isLoadedOnlySearch(): boolean {
    const words = this.activeSearchWords();
    return !!words && (!this.searchOnHub() || this.searchRefused);
  }

  private loadedInCurrentFilterCount(): number {
    return filterCoreTaskSummaries(this.tasks, this.filter, '').length;
  }

  private onQueryChanged(val: string): void {
    this.query = val;
    const words = val.trim();
    if (!words) {
      this.searchRefused = false;
    }
    this.clearSearchDebounce();
    if (!words || !this.searchOnHub() || this.searchRefused) {
      if (this.hubQuery) {
        this.hubQuery = '';
        void this.loadList(true);
      }
      return;
    }
    const targetWords = words;
    this.searchTimer = setTimeout(() => {
      this.searchTimer = -1;
      if (!this.mounted || this.activeSearchWords() !== targetWords || !this.searchOnHub() || this.searchRefused) {
        return;
      }
      if (this.hubQuery !== targetWords) {
        this.hubQuery = targetWords;
        void this.loadList(true);
      }
    }, CORE_TASKS_SEARCH_DEBOUNCE_MS);
  }

  private submitSearch(): void {
    const words = this.activeSearchWords();
    this.clearSearchDebounce();
    if (!words || !this.searchOnHub() || this.searchRefused) return;
    if (this.hubQuery !== words) {
      this.hubQuery = words;
      void this.loadList(true);
    }
  }

  private clearSearch(): void {
    this.onQueryChanged('');
  }

  private isSearchPending(): boolean {
    if (this.loadError) return false;
    const words = this.activeSearchWords();
    if (words && this.searchOnHub() && !this.searchRefused) {
      return this.searchTimer !== -1 || this.hubQuery !== words || this.loadedHubQuery !== words;
    }
    return this.loading && this.loadedHubQuery !== '';
  }

  @Computed get displayedTasks(): TasksKernelItemSummary[] {
    const words = this.activeSearchWords();
    const localQuery = this.loadedHubQuery && this.loadedHubQuery === words && !this.searchRefused ? '' : words;
    return filterCoreTaskSummaries(this.tasks, this.filter, localQuery);
  }

  private visibleTasks(): TasksKernelItemSummary[] {
    return this.displayedTasks;
  }

  private canLoadMore(): boolean {
    return shouldContinueCoreTaskPaging({
      filter: this.filter,
      tasks: this.tasks,
      counts: this.counts,
      nextCursor: this.nextCursor
    });
  }

  private filterCount(tab: CoreTasksTabFilter): number {
    if (tab === 'needs_you') return this.counts.needs_you;
    if (tab === 'closed') return this.counts.closed;
    return this.counts.open;
  }

  private filterLabel(tab: CoreTasksTabFilter): string {
    return tr('core_tasks_filter_' + tab);
  }

  private async loadList(resetCache: boolean): Promise<void> {
    if (!this.model.connected && !this.model.demo) {
      this.loadError = 'offline';
      this.loading = false;
      return;
    }
    const owner = this.model;
    const seq = ++this.listSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = this.activeManagerId();
    const activeHubQuery = !this.searchRefused ? this.hubQuery.trim() : '';
    const bypassEtag = resetCache || !!activeHubQuery;
    if (bypassEtag) {
      this.etag = '';
      this.nextCursor = '';
    }
    if (!this.tasks.length || bypassEtag) this.loading = true;
    this.loadError = '';
    this.contractsUnavailable = false;
    this.managerOffline = false;

    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      search: activeHubQuery || undefined,
      manager,
      etag: bypassEtag ? '' : this.etag
    });

    try {
      const repo = owner.repo();
      const res = await repo.callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers, this.etag, this.revision);
      if (!parsed.notModified) {
        this.tasks = parsed.tasks;
        this.counts = parsed.counts;
        this.nextCursor = parsed.next_cursor;
      }
      this.loadedHubQuery = activeHubQuery;
      if (!activeHubQuery && parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
      this.loading = false;
      this.refreshing = false;
    } catch (err) {
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.loading = false;
      this.refreshing = false;
      if (err instanceof HttpFailure) {
        if (isTaskSearchUnavailable(err.status, err.code) && (!!activeHubQuery || !!this.activeSearchWords())) {
          this.searchRefused = true;
          this.hubQuery = '';
          this.loadedHubQuery = '';
          this.loadError = '';
          void this.loadList(true);
          return;
        }
        if (isTasksContractsUnavailable(err.status, err.code)) {
          this.contractsUnavailable = true;
          this.loadError = 'core_tasks_unavailable';
          return;
        }
        if (isTaskManagerOffline(err.status, err.code)) {
          this.managerOffline = true;
          this.loadError = 'core_tasks_manager_offline';
          return;
        }
        this.loadError = err.code || 'failed';
      } else {
        this.loadError = 'failed';
      }
    }
  }

  private async loadMore(): Promise<void> {
    if (!this.nextCursor || this.loadingMore || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const seq = this.listSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const cursor = this.nextCursor;
    const activeHubQuery = !this.searchRefused ? this.hubQuery.trim() : '';
    const req = buildCoreTasksListRequest({
      filter: this.filter,
      limit: CORE_TASKS_PAGE_LIMIT,
      cursor,
      search: activeHubQuery || undefined,
      manager: this.activeManagerId()
    });
    this.loadingMore = true;
    try {
      const res = await owner.repo().callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers, this.etag, this.revision);
      if (!parsed.notModified) {
        this.tasks = mergeCoreTaskPages(this.tasks, parsed.tasks);
        this.counts = parsed.counts;
        this.nextCursor = parsed.next_cursor !== cursor ? parsed.next_cursor : '';
      }
      if (!activeHubQuery && parsed.etag) this.etag = parsed.etag;
      if (parsed.revision) this.revision = parsed.revision;
    } catch (err) {
      if (this.mounted && seq === this.listSeq && owner === this.model && owner.owns(gen, scope) &&
        err instanceof HttpFailure && isTaskSearchUnavailable(err.status, err.code) && (!!activeHubQuery || !!this.activeSearchWords())) {
        this.loadingMore = false;
        this.searchRefused = true;
        this.hubQuery = '';
        this.loadedHubQuery = '';
        this.loadError = '';
        void this.loadList(true);
        return;
      }
      // Keep already-loaded rows intact on paging error.
    } finally {
      if (this.mounted && seq === this.listSeq && owner === this.model && owner.owns(gen, scope)) {
        this.loadingMore = false;
      }
    }
  }

  private async openTask(task: TasksKernelItemSummary): Promise<void> {
    await this.openTaskById(task.id, task.manager || this.activeManagerId());
  }

  private async openTaskById(taskId: string, manager: string): Promise<void> {
    const cleanId = (taskId || '').trim();
    if (!cleanId) return;
    Haptics.selection();
    this.blockerSheetOpen = false;
    this.selectedTaskId = cleanId;
    this.selectedTaskManager = (manager || '').trim() || this.activeManagerId();
    if (!this.directDetailOnly && !this.showSplitDetail) {
      if (this.detailSheetDismissing) {
        this.pendingDetailReopen = true;
      } else {
        this.pendingDetailReopen = false;
        this.detailSheetOpen = true;
      }
    }
    await this.loadTaskDetail(cleanId, this.selectedTaskManager);
  }

  private blockerKindLabelKey(kind: TasksKernelGateKind): string {
    if (kind === 'pr_merged') return 'core_tasks_blocker_kind_pr';
    if (kind === 'manual_wait') return 'core_tasks_blocker_kind_manual';
    return 'core_tasks_blocker_kind_task';
  }

  private openAddBlockerSheet(d: TasksKernelDetailResponse): void {
    Haptics.tap();
    this.clearBlockerSearchDebounce();
    this.blockerKind = 'todo_done';
    this.blockerSearch = '';
    this.blockerTargetText = '';
    this.blockerError = '';
    this.blockerLoadedTasks = [];
    this.blockerHasMore = false;
    this.blockerFoundTasks = [];
    this.blockerFoundQuery = '';
    this.blockerSubmitting = false;
    this.blockerSheetOpen = true;
    void this.loadBlockerCandidates(d.task.manager);
  }

  private async loadBlockerCandidates(manager: string): Promise<void> {
    if (!this.model.connected && !this.model.demo) return;
    const owner = this.model;
    const seq = ++this.blockerLoadSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.blockerCandidatesLoading = true;
    const req = buildCoreTasksListRequest({
      filter: 'active',
      limit: 200,
      manager: manager || this.activeManagerId()
    });
    try {
      const res = await owner.repo().callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.blockerLoadSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers);
      if (!parsed.notModified) {
        this.blockerLoadedTasks = parsed.tasks;
        this.blockerHasMore = !!parsed.next_cursor;
      }
    } catch (_) {
      if (!this.mounted || seq !== this.blockerLoadSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.blockerLoadedTasks = [];
      this.blockerHasMore = true;
    } finally {
      if (this.mounted && seq === this.blockerLoadSeq && owner === this.model && owner.owns(gen, scope)) {
        this.blockerCandidatesLoading = false;
      }
    }
  }

  private onBlockerSearchChanged(val: string, manager: string): void {
    this.blockerSearch = val;
    this.clearBlockerSearchDebounce();
    const words = val.trim();
    if (!words) {
      this.blockerFoundTasks = [];
      this.blockerFoundQuery = '';
      return;
    }
    if (!this.blockerHasMore) return;
    const targetWords = words;
    const targetManager = manager || this.activeManagerId();
    this.blockerSearchTimer = setTimeout(() => {
      this.blockerSearchTimer = -1;
      if (!this.mounted || !this.blockerSheetOpen || this.blockerSearch.trim() !== targetWords) return;
      void this.searchBlockerCandidates(targetWords, targetManager);
    }, 250);
  }

  private async searchBlockerCandidates(words: string, manager: string): Promise<void> {
    if (!words || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const seq = ++this.blockerSearchSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTasksListRequest({
      filter: 'active',
      limit: 20,
      search: words,
      manager
    });
    try {
      const res = await owner.repo().callWithHeaders(req.path, req.method, {}, '', req.headers, true);
      if (!this.mounted || seq !== this.blockerSearchSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTasksListResponse(res.data, res.status, res.headers);
      if (!parsed.notModified) {
        this.blockerFoundTasks = parsed.tasks;
        this.blockerFoundQuery = words;
      }
    } catch (_) {
      // Older hubs that do not support remote task search keep the local title matches.
    }
  }

  private blockerTaskOptions(d: TasksKernelDetailResponse): TasksKernelItemSummary[] {
    const trimmed = this.blockerSearch.trim();
    return filterBlockerTaskCandidates({
      loaded: this.blockerLoadedTasks,
      found: this.blockerFoundQuery === trimmed ? this.blockerFoundTasks : [],
      query: trimmed,
      currentTaskId: d.task.id,
      activeGates: activeCoreTaskGates(d.gates)
    });
  }

  private async submitAddBlocker(
    d: TasksKernelDetailResponse,
    kind: TasksKernelGateKind,
    target: string
  ): Promise<void> {
    const cleanTarget = (target || '').trim();
    if (!cleanTarget || this.blockerSubmitting || (!this.model.connected && !this.model.demo)) return;
    if (!this.canWriteTasks(d.task.manager)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTaskAddGateRequest(d.task.id, { kind, target: cleanTarget }, d.task.manager);
    this.blockerSubmitting = true;
    this.blockerError = '';
    Haptics.tap();
    try {
      await owner.repo().call(req.path, req.method, req.body || {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      this.setTextFieldFocused('blocker_search', false);
      this.setTextFieldFocused('blocker_target', false);
      this.blockerSheetOpen = false;
      this.blockerTargetText = '';
      this.blockerSearch = '';
      toastCenter.success(tr('core_tasks_blocker_added'));
      if (this.directDetailOnly) {
        await this.loadTaskDetail(d.task.id, d.task.manager);
      } else {
        await Promise.all([
          this.loadList(true),
          this.loadTaskDetail(d.task.id, d.task.manager)
        ]);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        this.blockerError = err instanceof HttpFailure ? (err.code || 'failed') : 'failed';
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        this.blockerSubmitting = false;
      }
    }
  }

  private async markBlockerDone(d: TasksKernelDetailResponse, gate: TasksKernelGateItem): Promise<void> {
    if (gate.kind !== 'manual_wait') return;
    const t = d.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskSatisfyGateRequest(t.id, gate.id, t.manager);
    await this.runTaskMutation(req.path, req.method, {}, req.headers, t.id, t.manager, 'core_tasks_blocker_marked_done');
  }

  private async removeBlocker(d: TasksKernelDetailResponse, gate: TasksKernelGateItem): Promise<void> {
    const t = d.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskRemoveGateRequest(t.id, gate.id, t.manager);
    await this.runTaskMutation(req.path, req.method, {}, req.headers, t.id, t.manager, 'core_tasks_blocker_removed');
  }

  private async loadTaskDetail(taskId: string, manager: string): Promise<void> {
    if (!taskId || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const seq = ++this.detailSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.detailLoading = true;
    this.detailError = '';
    this.detailNotFound = false;
    if (this.detail?.task.id !== taskId) {
      this.rolePipeline = undefined;
    }

    const req = buildCoreTaskDetailRequest(taskId, manager);
    try {
      const raw = await owner.repo().call(req.path, req.method, {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || seq !== this.detailSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      const parsed = parseCoreTaskDetailResponse(raw);
      if (parsed) {
        this.detail = parsed;
        this.detailVersion += 1;
        if (parsed.task.title) {
          this.onTitle(parsed.task.title);
        }
        if (parsed.task.role_pipeline !== undefined) {
          void this.loadRolePipeline(parsed.task.id, parsed.task.manager, seq);
        } else {
          this.rolePipeline = undefined;
        }
      } else {
        this.detailError = 'failed';
      }
      this.detailLoading = false;
    } catch (err) {
      if (!this.mounted || seq !== this.detailSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.detailLoading = false;
      if (err instanceof HttpFailure) {
        if (isTaskNotFound(err.status, err.code)) {
          this.detailNotFound = true;
          this.detailError = 'core_tasks_not_found';
          if (this.directDetailOnly && this.onFallbackPersonal) {
            this.onFallbackPersonal();
          }
          return;
        }
        if (isTasksContractsUnavailable(err.status, err.code)) {
          this.detailError = 'core_tasks_unavailable';
          return;
        }
        this.detailError = err.code || 'failed';
      } else {
        this.detailError = 'failed';
      }
    }
  }

  private async loadRolePipeline(taskId: string, manager: string, expectedDetailSeq: number): Promise<void> {
    if (!taskId || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTaskPipelineRequest(taskId, manager);
    try {
      const raw = await owner.repo().call(req.path, req.method, {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || expectedDetailSeq !== this.detailSeq || owner !== this.model || !owner.owns(gen, scope)) return;
      this.rolePipeline = parseRolePipelineDocument(raw);
    } catch (_) {
      if (this.mounted && expectedDetailSeq === this.detailSeq && owner === this.model && owner.owns(gen, scope)) {
        this.rolePipeline = undefined;
      }
    }
  }

  private async createNewTask(): Promise<void> {
    const title = this.newTitle.trim();
    if (!title || this.creating || (!this.model.connected && !this.model.demo)) return;
    if (!this.canWriteTasks()) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const opId = util.generateRandomUUID();
    const req = buildCoreTaskCreateRequest(title, this.newNotes.trim(), this.activeManagerId(), opId);
    this.creating = true;
    Haptics.impactMedium();
    try {
      const reply = await owner.repo().call(req.path, req.method, req.body || {}, opId, undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      const taskObj = Wire.object(reply, 'task');
      const createdId = Wire.text(taskObj, 'id').trim();
      const createdMgr = Wire.text(taskObj, 'manager', this.activeManagerId()).trim();
      this.newTitle = '';
      this.newNotes = '';
      this.composerOpen = false;
      Haptics.success();
      toastCenter.success(tr('core_tasks_created'));
      await this.loadList(true);
      if (createdId && this.mounted && owner === this.model && owner.owns(gen, scope)) {
        this.selectedTaskId = createdId;
        this.selectedTaskManager = createdMgr;
        if (!this.showSplitDetail) this.detailSheetOpen = true;
        await this.loadTaskDetail(createdId, createdMgr);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.creating = false;
    }
  }

  private async toggleDone(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const nextDone = !isTerminalCoreTaskPhase(t.phase);
    const req = buildCoreTaskEditRequest(t.id, { done: nextDone }, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async toggleQuiet(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskQuietRequest(t.id, !t.quiet, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async markSeen(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskSeenRequest(t.id, true, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async runDoneCheck(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskDoneCheckRequest(t.id, true, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private async retryStart(detail: TasksKernelDetailResponse): Promise<void> {
    const t = detail.task;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskRetryRequest(t.id, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  @Local private execOverrides: Record<string, string> = {};
  @Local private execAdjusting: Record<string, boolean> = {};

  private execChoice(opt: TasksKernelAskOption): ExecutionPermissionChoice | null {
    const offer = parseExecutionPermission(opt.execution_permission);
    if (!offer) return null;
    const override = this.execOverrides[offer.revision] || '';
    return resolveExecutionChoice(offer, offer.machine, override);
  }

  private setExecOverride(revision: string, mode: string): void {
    const next: Record<string, string> = {};
    for (const k of Object.keys(this.execOverrides)) {
      if (k !== revision) next[k] = this.execOverrides[k];
    }
    if (mode) next[revision] = mode;
    this.execOverrides = next;
  }

  private toggleExecAdjust(revision: string): void {
    const next: Record<string, boolean> = {};
    for (const k of Object.keys(this.execAdjusting)) next[k] = this.execAdjusting[k];
    next[revision] = !next[revision];
    this.execAdjusting = next;
  }

  private async acceptRecommendation(
    detail: TasksKernelDetailResponse,
    option?: string,
    executionMode?: string,
    executionRevision?: string
  ): Promise<void> {
    const t = detail.task;
    const ask = t.ask;
    if (!ask || !ask.asked_at || this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const req = buildCoreTaskAcceptRequest(t.id, {
      asked_at: ask.asked_at,
      option,
      execution_mode: executionMode,
      execution_revision: executionRevision
    }, t.manager);
    await this.runTaskMutation(req.path, req.method, req.body || {}, req.headers, t.id, t.manager);
  }

  private confirmDeleteTask(detail: TasksKernelDetailResponse): void {
    const t = detail.task;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.getUIContext().showAlertDialog({
      title: tr('delete'),
      message: t.title,
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('delete'),
        action: () => {
          if (owner === this.model && owner.owns(gen, scope)) {
            void this.performDeleteTask(t.id, t.manager);
          }
        }
      }
    });
  }

  private async performDeleteTask(taskId: string, manager: string): Promise<void> {
    if (!this.canWriteTasks(manager)) return;
    if (this.actionBusy || (!this.model.connected && !this.model.demo)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const req = buildCoreTaskDeleteRequest(taskId, manager);
    this.actionBusy = true;
    try {
      await owner.repo().call(req.path, req.method, {}, '', undefined, false, undefined, false, undefined, req.headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      this.detail = undefined;
      this.selectedTaskId = '';
      this.selectedTaskManager = '';
      this.closeDetailSheet();
      if (!this.directDetailOnly) {
        await this.loadList(true);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.actionBusy = false;
    }
  }

  private async runTaskMutation(
    path: string,
    method: string,
    body: Record<string, Object>,
    headers: Record<string, string>,
    taskId: string,
    manager: string,
    successToastKey: string = ''
  ): Promise<void> {
    if (!this.canWriteTasks(manager)) return;
    const owner = this.model;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    this.actionBusy = true;
    Haptics.tap();
    try {
      await owner.repo().call(path, method, body, '', undefined, false, undefined, false, undefined, headers);
      if (!this.mounted || owner !== this.model || !owner.owns(gen, scope)) return;
      Haptics.success();
      if (successToastKey) {
        toastCenter.success(tr(successToastKey));
      }
      if (this.directDetailOnly) {
        await this.loadTaskDetail(taskId, manager);
      } else {
        await Promise.all([
          this.loadList(true),
          this.loadTaskDetail(taskId, manager)
        ]);
      }
    } catch (err) {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) {
        Haptics.error();
        toastCenter.error(trError(err instanceof HttpFailure ? err.code : 'failed'));
      }
    } finally {
      if (this.mounted && owner === this.model && owner.owns(gen, scope)) this.actionBusy = false;
    }
  }

  @Builder filterBar() {
    Flex({
      wrap: FlexWrap.Wrap,
      alignItems: ItemAlign.Center,
      alignContent: FlexAlign.Center,
      space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
    }) {
      ForEach(CORE_TASKS_TAB_FILTERS.slice(), (tab: CoreTasksTabFilter) => {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: Tokens.spaceXs }) {
            Text(this.filterLabel(tab))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(this.filter === tab ? FontWeight.Bold : FontWeight.Medium)
              .fontColor(this.filter === tab ? Colors.onAction : Colors.ink)
              .maxLines(1)
            Text(String(this.filterCount(tab)))
              .fontSize(Tokens.typeSize('label', this.isCompact))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .fontWeight(FontWeight.Bold)
              .fontColor(this.filter === tab ? Colors.onAction : Colors.secondary)
              .maxLines(1)
          }
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.filter === tab ? Colors.action : Colors.surface)
        .accessibilitySelected(this.filter === tab)
        .onClick(() => {
          if (this.filter === tab) return;
          Haptics.selection();
          this.filterSeq++;
          this.filter = tab;
          this.rememberFilter(tab);
          void this.loadList(true);
        })
        .id('core_tasks.filter.' + tab)
      }, (tab: CoreTasksTabFilter) => tab + ':' + String(this.filterCount(tab)))
    }
    .width('100%')
  }

  @Computed get boardPlacement(): NativePlacementActions {
    return secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'taskBoard');
  }

  @Monitor('boardPlacement')
  boardPlacementChanged(): void {
    if (this.boardPlacement.visibility.get('core/tasks.board-find') === 'hidden' && this.query) this.onQueryChanged('');
  }

  @Computed get taskPlacement(): NativePlacementActions {
    return secondaryPlacementLayout(this.model.publicPlacementRead, this.placementFormFactor, 'taskDetail');
  }

  private hasTaskDeliverables(d: TasksKernelDetailResponse): boolean {
    return this.taskPlacement.visibility.get('core/tasks.open-deliverables') !== 'hidden' &&
      (d.links.length > 0 || (d.deliverableLinks?.length ?? 0) > 0);
  }

  private canHandOff(d: TasksKernelDetailResponse): boolean {
    return offersCoreTaskHandOff(d.task.phase, d.task.done_at, d.agents);
  }

  private taskActionTarget(id: string, manager: string): string {
    return this.model.scope() + ':' + String(this.model.connectionGeneration()) + ':' + manager + ':' + id;
  }

  private taskActions(d: TasksKernelDetailResponse, placement: 'pinned' | 'more'): SecondaryAction[] {
    if (!this.canWriteTasks(d.task.manager)) return [];
    const identity = this.taskActionTarget(d.task.id, d.task.manager);
    const items: SecondaryAction[] = [];
    if (this.canHandOff(d)) items.push(secondaryAction('core/tasks.handoff', tr('core_tasks_hand_to_agent'),
      !this.actionBusy && !this.handOffBusy, identity));
    items.push(secondaryAction('core/tasks.done-check', tr(isTerminalCoreTaskPhase(d.task.phase) ? 'reopen' : 'todo_complete'),
      !this.actionBusy, identity));
    items.push(secondaryAction('core/tasks.quiet', tr(d.task.quiet ? 'core_tasks_unquiet' : 'core_tasks_quiet'),
      !this.actionBusy, identity));
    items.push(secondaryAction('core/tasks.delete', tr('delete'), !this.actionBusy, identity, undefined, true));
    return secondaryActions(this.taskPlacement, placement, items);
  }

  private runTaskAction(item: SecondaryAction, placement: 'pinned' | 'more'): void {
    const d = this.detail;
    if (!d || !this.visible || this.taskActionTarget(d.task.id, d.task.manager) !== item.identity) return;
    if (!this.taskActions(d, placement).some((current: SecondaryAction) =>
      current.enabled && secondaryActionKey(current) === secondaryActionKey(item))) return;
    switch (item.id) {
      case 'core/tasks.handoff': this.openHandOffSheet(); break;
      case 'core/tasks.done-check': void this.toggleDone(d); break;
      case 'core/tasks.quiet': void this.toggleQuiet(d); break;
      case 'core/tasks.delete': this.confirmDeleteTask(d); break;
    }
  }

  private taskButtonIsPrimary(item: SecondaryAction): boolean {
    return item.id === 'core/tasks.handoff' || (item.id === 'core/tasks.done-check' &&
      (!this.detail || !this.canHandOff(this.detail) || this.taskPlacement.visibility.get('core/tasks.handoff') !== 'pinned'));
  }

  @Builder taskPlacementButton(item: SecondaryAction, identity: string) {
    Button(item.label, { type: ButtonType.Capsule })
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
      .backgroundColor(item.danger ? Colors.dangerWash : this.taskButtonIsPrimary(item) ? Colors.action : Colors.control)
      .fontColor(item.danger ? Colors.danger : this.taskButtonIsPrimary(item) ? Colors.onAction : Colors.ink)
      .fontSize(Tokens.typeSize('caption', this.isCompact))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .enabled(item.enabled)
      .onClick(() => this.runTaskAction(item, 'pinned'))
      .id(identity)
  }

  private taskButtonIdentity(item: SecondaryAction): string {
    switch (item.id) {
      case 'core/tasks.handoff': return 'core_tasks.detail.hand_to_agent';
      case 'core/tasks.done-check': return 'core_tasks.detail.done';
      case 'core/tasks.quiet': return 'core_tasks.detail.quiet';
      default: return 'core_tasks.detail.delete';
    }
  }

  @Computed get taskPinnedActions(): SecondaryAction[] {
    return this.detail ? this.taskActions(this.detail, 'pinned') : [];
  }

  @Computed get taskMoreActions(): SecondaryAction[] {
    return this.detail ? this.taskActions(this.detail, 'more') : [];
  }

  private topTaskActions(): SecondaryAction[] {
    const actions = this.taskPinnedActions;
    return actions[actions.length - 1]?.id === 'core/tasks.delete' ? actions.slice(0, -1) : actions;
  }

  private finalTaskActions(): SecondaryAction[] {
    const actions = this.taskPinnedActions;
    return actions[actions.length - 1]?.id === 'core/tasks.delete' ? actions.slice(-1) : [];
  }

  @Builder taskRow(row: RepeatItem<TasksKernelItemSummary>) {
    Row() {
      Button({ type: ButtonType.Normal }) {
        Column({ space: Tokens.spaceXs }) {
          Row({ space: Tokens.spaceS }) {
            Text(row.item.title || row.item.id)
              .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(isTerminalCoreTaskPhase(row.item.phase) ? Colors.secondary : Colors.ink)
              .decoration({ type: isTerminalCoreTaskPhase(row.item.phase) ? TextDecorationType.LineThrough : TextDecorationType.None })
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .layoutWeight(1)
              .textAlign(TextAlign.Start)
            PersonaStatusPill({
              tone: coreTaskPhaseTone(row.item.phase),
              label: tr(formatCoreTaskStatusLabelKey(row.item))
            })
          }
          .width('100%')
          .alignItems(VerticalAlign.Top)

          if (row.item.wait) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph($r('sys.symbol.clock'))
                .fontSize('13vp')
                .fontColor([Colors.secondary])
                .accessibilityLevel('no')
              Text(formatCoreTaskWaitSummary(row.item.wait, (key: string) => tr(key)))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .layoutWeight(1)
            }
            .width('100%')
          } else if (hasDistinctIdleReason(row.item.phase, row.item.idle) || (row.item.phase === 'idle' && formatTaskIdleSince(row.item.idle, formatWhen, Date.now(), this.activeLocale()))) {
            Row({ space: Tokens.spaceXs }) {
              if (coreTaskIdleCueKey(row.item)) {
                Text(tr(coreTaskIdleCueKey(row.item) || ''))
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              if (formatTaskIdleSince(row.item.idle, formatWhen, Date.now(), this.activeLocale())) {
                Text(tr('core_tasks_idle_since').replace('{when}', formatTaskIdleSince(row.item.idle, formatWhen, Date.now(), this.activeLocale())))
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(Colors.tertiary)
                  .maxLines(1)
              }
            }
            .width('100%')
          }
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
        .padding(Tokens.spaceL)
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.controlBar })
      .padding(0)
      .backgroundColor(
        this.selectedTaskId === row.item.id && this.selectedTaskManager === row.item.manager
          ? Colors.selection
          : Colors.surface
      )
      .borderRadius(PhoneStyle.cardRadius)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: this.selectedTaskId === row.item.id && this.selectedTaskManager === row.item.manager
          ? Colors.link
          : PhoneStyle.cardBorder(this.env.dark),
        radius: PhoneStyle.cardRadius
      })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
      .layoutWeight(1)
      .onClick(() => {
        if (this.boardPlacement.visibility.get('core/tasks.open-detail') === 'pinned') void this.openTask(row.item);
      })
      .id('core_tasks.row.' + row.item.id)
      if (this.boardPlacement.visibility.get('core/tasks.open-detail') === 'more') {
        SecondaryMore({
          items: [secondaryAction('core/tasks.open-detail', tr('conversation_layout_open_task'), true, this.taskActionTarget(row.item.id, row.item.manager))],
          run: (item: SecondaryAction) => {
            const target = this.tasks.find((value: TasksKernelItemSummary) => this.taskActionTarget(value.id, value.manager) === item.identity);
            if (target && this.boardPlacement.visibility.get(item.id) === 'more') void this.openTask(target);
          }
        })
      }
    }.width('100%')
  }

  @Builder listPane() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        this.filterBar()
      }
      .width('100%')

      Row({ space: Tokens.spaceS }) {
        if (this.boardPlacement.visibility.get('core/tasks.board-find') === 'pinned' ||
          this.boardPlacement.visibility.get('core/tasks.board-find') === 'more' && (this.findRevealed || !!this.query)) {
          Search({ value: this.query, placeholder: tr('core_tasks_search_placeholder') })
          .layoutWeight(1)
          .constraintSize({ minHeight: Tokens.controlBar })
          .textFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .accessibilityText(tr('core_tasks_search_placeholder'))
          .onFocus(() => { this.setTextFieldFocused('search', true); })
          .onBlur(() => { this.setTextFieldFocused('search', false); })
          .onChange((val: string) => { this.onQueryChanged(val); })
          .onSubmit(() => { this.submitSearch(); })
          .id('core_tasks.search')
        }
        if (this.boardPlacement.visibility.get('core/tasks.board-find') === 'more') {
          SecondaryMore({
            items: [secondaryAction('core/tasks.board-find', tr('search'), true, '', this.findRevealed || !!this.query)],
            run: () => {
              if (this.boardPlacement.visibility.get('core/tasks.board-find') !== 'more') return;
              this.findRevealed = !(this.findRevealed || !!this.query);
              if (!this.findRevealed) this.onQueryChanged('');
            }
          })
        }

        Button({ type: ButtonType.Circle }) {
          SymbolGlyph(Symbols.refresh).fontSize(Tokens.symbolFont).fontColor([Colors.link])
        }
        .attributeModifier(ButtonStyles.chrome)
        .accessibilityText(tr('refresh'))
        .onClick(() => {
          Haptics.tap();
          void this.loadList(true);
        })
        .id('core_tasks.refresh')

        if (this.canWriteTasks()) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.plus).fontSize(Tokens.symbolFont).fontColor([Colors.link])
          }
          .attributeModifier(ButtonStyles.chrome)
          .accessibilityText(tr('create'))
          .onClick(() => {
            Haptics.impactMedium();
            this.composerOpen = true;
          })
          .id('core_tasks.add')
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      if (this.loadError) {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('16vp')
            .fontColor([Colors.danger])
            .accessibilityLevel('no')
          Text(trError(this.loadError))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.danger)
            .layoutWeight(1)
          Button(tr('retry'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.link)
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .onClick(() => { void this.loadList(true); })
            .id('core_tasks.retry')
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .id('core_tasks.error')
      }

      Refresh({ refreshing: $$this.refreshing }) {
        List({ space: Tokens.spaceS }) {
          if ((this.loading && (!this.tasks.length || (!this.activeSearchWords() && this.loadedHubQuery !== ''))) ||
              (!this.visibleTasks().length && this.isSearchPending())) {
            ListItem() {
              PersonaSkeleton({ variant: 'list_row', rows: 4, identity: 'core_tasks.skeleton' })
            }
          } else if (!this.visibleTasks().length) {
            ListItem() {
              Column({ space: Tokens.spaceS }) {
                PersonaEmptyState({
                  symbol: this.activeSearchWords() ? Symbols.search : $r('sys.symbol.list_checkmark'),
                  title: this.activeSearchWords()
                    ? tr('core_tasks_search_empty_title').replace('{query}', this.activeSearchWords())
                    : tr('core_tasks_empty_' + this.filter + '_title'),
                  message: this.activeSearchWords()
                    ? (this.isLoadedOnlySearch()
                      ? tr('core_tasks_search_empty_loaded_body')
                          .replace('{filter}', this.filterLabel(this.filter))
                          .replace('{count}', String(this.loadedInCurrentFilterCount()))
                      : tr('core_tasks_search_empty_hub_body')
                          .replace('{filter}', this.filterLabel(this.filter)))
                    : tr('core_tasks_empty_' + this.filter + '_body'),
                  actionLabel: this.activeSearchWords() ? tr('core_tasks_search_clear') : tr('refresh'),
                  identity: 'core_tasks.empty',
                  onAction: () => {
                    if (this.activeSearchWords()) this.clearSearch();
                    else void this.loadList(true);
                  }
                })
                if (this.activeSearchWords() && this.isLoadedOnlySearch() && this.canLoadMore()) {
                  Row() {
                    Button(this.loadingMore ? tr('loading') : tr('core_tasks_load_more'), { type: ButtonType.Capsule })
                      .constraintSize({ minWidth: 120, minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.link)
                      .fontSize(Tokens.typeSize('caption', this.isCompact))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .enabled(!this.loadingMore)
                      .onClick(() => { void this.loadMore(); })
                      .id('core_tasks.search.load_more')
                  }
                  .width('100%')
                  .justifyContent(FlexAlign.Center)
                }
              }
              .width('100%')
            }
          } else {
            Repeat<TasksKernelItemSummary>(this.displayedTasks)
              .each((row: RepeatItem<TasksKernelItemSummary>) => {
                ListItem() {
                  this.taskRow(row)
                }
              })
              .key((task: TasksKernelItemSummary): string => task.manager + '|' + task.id + '|' + task.phase + '|' + task.updated_at + '|' +
                (task.wait ? task.wait.kind + '|' + task.wait.reason + '|' +
                  (task.wait.blocked_by ? task.wait.blocked_by.map((p: TasksKernelWaitPrerequisite) => p.id + ':' + p.title).join(',') : '') : '') + '|' +
                (task.idle ? task.idle.reason + '|' + (task.idle.since || '') : ''))
              .virtualScroll({
                totalCount: this.displayedTasks.length,
                reusable: true
              })

            if (this.isLoadedOnlySearch()) {
              ListItem() {
                Text(tr('core_tasks_search_loaded_only').replace('{count}', String(this.loadedInCurrentFilterCount())))
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .fontFeature(Tokens.tabularNumerals)
                  .width('100%')
                  .textAlign(TextAlign.Center)
                  .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
                  .id('core_tasks.search.loaded_only')
              }
            }

            if (this.canLoadMore()) {
              ListItem() {
                Row() {
                  Button(this.loadingMore ? tr('loading') : tr('core_tasks_load_more'), { type: ButtonType.Capsule })
                    .constraintSize({ minWidth: 120, minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.link)
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.loadingMore)
                    .onClick(() => { void this.loadMore(); })
                    .id('core_tasks.load_more')
                }
                .width('100%')
                .justifyContent(FlexAlign.Center)
                .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
              }
            }
          }
        }
        .cachedCount(this.model.listCachedCount('core_tasks', this.env.activePaneCount))
        .width('100%')
        .height('100%')
      }
      .layoutWeight(1)
      .width('100%')
      .onRefreshing(() => {
        this.refreshing = true;
        void this.loadList(true);
      })
    }
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
  }

  @Computed get linkedSessions(): Map<string, ResourceRow> {
    const rows = new Map<string, ResourceRow>();
    const manager = this.detail?.task.manager || this.selectedTaskManager || this.activeManagerId();
    for (const row of this.model.sessions) {
      if (row.group && row.group !== this.model.profile.id) continue;
      if ((row.manager || this.model.profile.manager || this.model.rosterDefaultId) !== manager) continue;
      rows.set(row.machine + '\u0000' + (row.session || row.id), row);
    }
    return rows;
  }

  private linkedSession(agent: TasksKernelAgentRef): ResourceRow | undefined {
    return this.linkedSessions.get(agent.machine_id + '\u0000' + agent.session_id);
  }

  private linkedPhase(agent: TasksKernelAgentRef): string {
    const row = this.linkedSession(agent);
    if (!row) return '';
    const data = row.readData(), view = displayView(row);
    if (Wire.bool(data, 'archived') || Wire.text(data, 'closed_at') || viewReason(view) === 'not_running' ||
        ['offline', 'closed', 'stopped', 'ended', 'finished'].includes(row.state)) return 'offline';
    return viewPhase(view);
  }

  private linkedAgentLabel(agent: TasksKernelAgentRef, history: boolean): string {
    if (agent.released_at || agent.dismissed_at) return tr('core_tasks_agent_released');
    if (agent.start_error) return tr('failed');
    const row = this.linkedSession(agent);
    if (this.linkedPhase(agent) === 'offline') return tr('offline');
    if (row) return tr(viewStatusKey(displayView(row)));
    return tr(history ? 'wave44b_session_ended' : 'unknown');
  }

  @Computed get activeLinkedAgents(): TasksKernelAgentRef[] {
    return (this.detail?.agents || []).filter((ag: TasksKernelAgentRef) =>
      !coreTaskLinkInHistory(ag, !!this.detail?.task.done_at, this.linkedPhase(ag)));
  }

  @Computed get pastLinkedAgents(): TasksKernelAgentRef[] {
    return (this.detail?.agents || []).filter((ag: TasksKernelAgentRef) =>
      coreTaskLinkInHistory(ag, !!this.detail?.task.done_at, this.linkedPhase(ag)));
  }

  @Builder linkedAgentSection(agents: TasksKernelAgentRef[], history: boolean) {
    Column({ space: Tokens.spaceXs }) {
      Text(tr(history ? 'wave44b_past_sessions' : 'core_tasks_linked_agents'))
        .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
        .minFontScale(Tokens.typeMinScale('sectionHeader'))
        .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
        .fontWeight(600)
        .fontColor(Colors.secondary)
        .width('100%')
      ForEach(agents, (ag: TasksKernelAgentRef) => {
        Row({ space: Tokens.spaceS }) {
          Column({ space: Tokens.spaceXxs }) {
            Text(ag.title || ag.session_id)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .width('100%')
            if (ag.machine_id) {
              Text(ag.machine_id)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          PersonaStatusPill({
            tone: !history && this.linkedPhase(ag) === 'working' ? 'working' : 'neutral',
            label: this.linkedAgentLabel(ag, history)
          })
        }
        .width('100%')
        .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }, (ag: TasksKernelAgentRef) => [ag.machine_id, ag.session_id, ag.title, this.linkedAgentLabel(ag, history)].join('\u0000'))
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .id(history ? 'core_tasks.detail.past_agents' : 'core_tasks.detail.agents')
  }

  @Builder detailBody(d: TasksKernelDetailResponse) {
    Scroll() {
      Column({ space: Tokens.spaceM }) {
        Column({ space: Tokens.spaceS }) {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceXs) }
          }) {
            PersonaStatusPill({
              tone: coreTaskPhaseTone(d.task.phase),
              label: tr(formatCoreTaskStatusLabelKey(d.task))
            })
            if (d.task.quiet) {
              PersonaStatusPill({ tone: 'neutral', label: tr('core_tasks_quiet') })
            }
            if ((this.detailProgressEntryNumber(d) || 0) > 0) {
              PersonaStatusPill({ tone: 'neutral', label: String(this.detailProgressEntryNumber(d)) })
            }
            if (d.task.phase === 'idle' && formatTaskIdleSince(d.task.idle, formatWhen, Date.now(), this.activeLocale())) {
              Text(tr('core_tasks_idle_since').replace('{when}', formatTaskIdleSince(d.task.idle, formatWhen, Date.now(), this.activeLocale())))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
                .id('core_tasks.detail.idle_since')
            }
          }
          .width('100%')

          Text(d.task.title || d.task.id)
            .fontSize(Tokens.typeSize('pageTitle', this.isCompact))
            .minFontScale(Tokens.typeMinScale('pageTitle'))
            .maxFontScale(Tokens.typeMaxScale('pageTitle'))
            .fontWeight(FontWeight.Bold)
            .fontColor(Colors.ink)
            .width('100%')

          if (d.task.notes) {
            Text(d.task.notes)
              .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
              .minFontScale(Tokens.typeMinScale('bodyReading'))
              .maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.env.fontScale, this.isCompact))
              .fontColor(Colors.ink)
              .width('100%')
          } else {
            Text(tr('todo_detail_empty_notes'))
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          if (this.detailProgressNoNewText(d)) {
            Text(this.detailProgressNoNewText(d))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
              .id('core_tasks.detail.progress_none')
          }
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(PhoneStyle.cardRadius)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })

        if (d.task.wait || d.task.wait_state) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_waiting_section'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
            Text(
              formatCoreTaskWaitSummary(d.task.wait, (key: string) => tr(key)) ||
              d.task.wait_state?.reason ||
              d.task.wait_state?.waiting_on ||
              tr(coreTaskWaitLabelKey(d.task.wait?.kind))
            )
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (activeCoreTaskGates(d.gates).length > 0) {
          this.blockedBySection(d)
        }

        if (d.blocks && d.blocks.length > 0) {
          this.blocksSection(d)
        }

        if (d.task.ask) {
          Column({ space: Tokens.spaceS }) {
            Text(tr('core_tasks_waiting_you'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.needs)
              .width('100%')

            if (d.task.ask.headline) {
              Text(d.task.ask.headline)
                .fontSize(Tokens.typeSize('cardTitle', this.isCompact))
                .minFontScale(Tokens.typeMinScale('cardTitle'))
                .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
            }

            Text(d.task.ask.question || d.task.ask.verdict || d.task.ask.summary)
              .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .width('100%')

            if (d.task.ask.detail) {
              Text(d.task.ask.detail)
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
            }

            if (d.task.ask.options && d.task.ask.options.length > 0) {
              Column({ space: Tokens.spaceXs }) {
                ForEach(d.task.ask.options, (opt: TasksKernelAskOption) => {
                  Column({ space: Tokens.spaceXs }) {
                    Button({ type: ButtonType.Normal }) {
                      Column({ space: Tokens.spaceXxs }) {
                        Text(opt.label)
                          .fontSize(Tokens.typeSize('secondary', this.isCompact))
                          .minFontScale(Tokens.typeMinScale('secondary'))
                          .maxFontScale(Tokens.typeMaxScale('secondary'))
                          .fontWeight(opt.label === d.task.ask?.recommend ? FontWeight.Bold : FontWeight.Medium)
                          .fontColor(Colors.ink)
                          .width('100%')
                          .textAlign(TextAlign.Start)
                        if (opt.leads_to && !this.execChoice(opt)) {
                          Text(opt.leads_to)
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                        }
                      }
                      .width('100%')
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceS, bottom: Tokens.spaceS })
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(opt.label === d.task.ask?.recommend ? Colors.selection : Colors.surface)
                    .borderRadius(Tokens.radiusControl)
                    .enabled(!this.actionBusy && this.canWriteTasks(d.task.manager) && !(this.execChoice(opt)?.isBlocked))
                    .onClick(() => {
                      const exec = this.execChoice(opt);
                      void this.acceptRecommendation(d, opt.label, exec?.selectedMode, exec?.revision);
                    })
                    .id('core_tasks.detail.ask_option.' + opt.label)
                    if (this.execChoice(opt)) {
                      Column({ space: Tokens.spaceXxs }) {
                        if (this.execChoice(opt)!.roleLabel) {
                          Text(tr('perm_role_label') + ' · ' + this.execChoice(opt)!.roleLabel)
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary).width('100%')
                        }
                        if (this.execChoice(opt)!.runtimeLine) {
                          Text(tr('perm_runtime_label') + ' · ' + this.execChoice(opt)!.runtimeLine)
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary).width('100%')
                        }
                        if (this.execChoice(opt)!.workspace) {
                          Text(tr('perm_workspace_label') + ' · ' + this.execChoice(opt)!.workspace)
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary).width('100%')
                        }
                        Row({ space: Tokens.spaceS }) {
                          Text(tr('perm_tool_permission') + ' ' + (permissionModeKey(this.execChoice(opt)!.selectedMode) ? tr(permissionModeKey(this.execChoice(opt)!.selectedMode)) : this.execChoice(opt)!.selectedMode))
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(this.execChoice(opt)!.isBlocked ? Colors.danger : Colors.ink)
                            .layoutWeight(1)
                          if (this.execChoice(opt)!.canAdjust) {
                            Button(tr(this.execAdjusting[this.execChoice(opt)!.revision] ? 'perm_adjust_done' : 'perm_adjust_once'), { buttonStyle: ButtonStyleMode.TEXTUAL })
                              .fontSize(Tokens.typeSize('caption', this.isCompact))
                              .minFontScale(Tokens.typeMinScale('caption'))
                              .maxFontScale(Tokens.typeMaxScale('caption'))
                              .fontColor(Colors.link)
                              .onClick(() => this.toggleExecAdjust(this.execChoice(opt)!.revision))
                          }
                        }.width('100%')
                        Text(this.execChoice(opt)!.isAdjusted ? tr('perm_adjusted_once') : (permissionDescriptionKey(this.execChoice(opt)!.selectedMode) ? tr(permissionDescriptionKey(this.execChoice(opt)!.selectedMode)) : ''))
                          .fontSize(Tokens.typeSize('caption', this.isCompact))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .fontColor(Colors.secondary).width('100%')
                        if (permissionSourceKey(this.execChoice(opt)!.source) && !this.execChoice(opt)!.isAdjusted) {
                          Text(tr(permissionSourceKey(this.execChoice(opt)!.source)))
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary).width('100%')
                        }
                        if (this.execAdjusting[this.execChoice(opt)!.revision] && this.execChoice(opt)!.canAdjust) {
                          Row({ space: Tokens.spaceXs }) {
                            ForEach(this.execChoice(opt)!.allowedModes, (m: string) => {
                              Button(permissionModeKey(m) ? tr(permissionModeKey(m)) : m, { type: ButtonType.Capsule, buttonStyle: this.execChoice(opt)!.selectedMode === m ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL })
                                .fontSize(Tokens.typeSize('caption', this.isCompact))
                                .minFontScale(Tokens.typeMinScale('caption'))
                                .maxFontScale(Tokens.typeMaxScale('caption'))
                                .onClick(() => this.setExecOverride(this.execChoice(opt)!.revision, m === this.execChoice(opt)!.effectiveMode ? '' : m))
                            }, (m: string) => m)
                          }.width('100%')
                        }
                        if (this.execChoice(opt)!.isBlocked && permissionBlockedReasonKey(this.execChoice(opt)!.reason)) {
                          Text(tr(permissionBlockedReasonKey(this.execChoice(opt)!.reason)))
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.danger).width('100%')
                        }
                        if (this.execChoice(opt)!.isBlocked && this.execChoice(opt)!.canFallbackToDefault) {
                          Button(tr('perm_use_default_once'), { type: ButtonType.Capsule })
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .onClick(() => this.setExecOverride(this.execChoice(opt)!.revision, 'default'))
                        }
                      }.width('100%').padding(Tokens.spaceS).backgroundColor(Colors.surface).borderRadius(Tokens.radiusControl)
                    }
                  }.width('100%')
                }, (opt: TasksKernelAskOption) => opt.label + '|' + opt.leads_to)
              }
              .width('100%')
            }

            if (d.task.ask.links && d.task.ask.links.length > 0) {
              CardLinksView({
                links: d.task.ask.links,
                todoId: d.task.id,
                idPrefix: 'core_tasks.ask.link',
                compact: true,
                useSurfaceFill: true,
                onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
              })
            }

            if (this.canWriteTasks(d.task.manager)) {
              Flex({
                wrap: FlexWrap.Wrap,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
              }) {
                if (d.task.ask.recommend && !askHasExecutionOffer(d.task.ask as Object)) {
                  Button(tr('core_tasks_accept_recommend'), { type: ButtonType.Capsule })
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(Colors.action)
                    .fontColor(Colors.onAction)
                    .fontSize(Tokens.typeSize('caption', this.isCompact))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .enabled(!this.actionBusy)
                    .onClick(() => { void this.acceptRecommendation(d, d.task.ask?.recommend); })
                    .id('core_tasks.detail.accept')
                }
                Button(tr('core_tasks_done_check'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.link)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .enabled(!this.actionBusy)
                  .onClick(() => { void this.runDoneCheck(d); })
                  .id('core_tasks.detail.done_check')
              }
              .width('100%')
              if (!isTerminalCoreTaskPhase(d.task.phase) && supportsSecondOpinion(this.model.features)) {
                SecondOpinionPanel({
                  model: this.model,
                  kind: 'decision',
                  todoId: d.task.id,
                  decisionTitle: d.task.title,
                  decisionAsk: this.coreTaskAskRecord(d),
                  askedAt: d.task.ask.asked_at,
                  currentHash: this.coreTaskAskHash(d),
                  manager: d.task.manager,
                  idPrefix: 'core_tasks.second_opinion.' + d.task.id
                })
              }
            }
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.needsWash)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (d.task.external_run) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('core_tasks_external_run'))
              .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
              .minFontScale(Tokens.typeMinScale('sectionHeader'))
              .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
              .fontWeight(600)
              .fontColor(Colors.secondary)
            Text(d.task.external_run.source + ' · ' + d.task.external_run.status)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
            if (d.task.external_run.summary) {
              Text(d.task.external_run.summary)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }
            if (d.task.external_run.url) {
              Button(tr('open'), { type: ButtonType.Capsule })
                .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.openTaskLink(d.task.external_run?.url || '', d.task.manager); })
                .id('core_tasks.detail.external_url')
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        TodoDecisionsSection({
          model: this.model,
          todo: this.coreTaskAsTodoItem(d),
          editable: this.canWriteTasks(d.task.manager),
          titleKey: 'core_tasks_decisions_made',
          preloaded: this.coreTaskDecisionsForSection(d),
          onChanged: () => { void this.loadTaskDetail(d.task.id, d.task.manager); },
          onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
        })

        if (this.taskPRAuthFailure(d)) {
          TaskPRAuthFailureNotice({
            failure: this.taskPRAuthFailure(d)!,
            compact: this.isCompact
          })
        }

        if (this.rolePipeline) {
          RolePipelineWorkflowCard({
            pipeline: this.rolePipeline,
            summary: d.task.role_pipeline,
            taskRawPhase: d.task.rawPhase,
            compact: this.isCompact
          })
        }

        AgentCommunicationScopesCard({
          model: this.model, showSwitch: false, collapsible: true, todoId: d.task.id, managerOverride: d.task.manager || this.selectedTaskManager
        })
        if (this.activeLinkedAgents.length) this.linkedAgentSection(this.activeLinkedAgents, false)
        if (this.pastLinkedAgents.length) this.linkedAgentSection(this.pastLinkedAgents, true)

        if (this.hasTaskDeliverables(d) || d.criteriaCount > 0 || d.roundsCount > 0) {
          Column({ space: Tokens.spaceXs }) {
            if (d.criteriaCount > 0) {
              Text(tr('core_tasks_criteria_summary')
                .replace('{met}', String(d.criteriaMetCount))
                .replace('{total}', String(d.criteriaCount)))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
            if (d.criteria && d.criteria.length > 0) {
              ForEach(d.criteria, (crit: TasksKernelCriterionItem) => {
                this.criterionRow(crit, d.task.manager)
              }, (crit: TasksKernelCriterionItem) => crit.id + '|' + crit.state + '|' + String(crit.stale) + '|' + (crit.observed_at || ''))
              Text(tr('core_tasks_criterion_readonly_hint'))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.tertiary)
                .width('100%')
                .padding({ top: Tokens.spaceXxs })
            }
            if (d.roundsCount > 0) {
              Text(tr('core_tasks_rounds_summary').replace('{count}', String(d.roundsCount)))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.secondary)
            }
            if (this.hasTaskDeliverables(d) &&
              this.taskPlacement.visibility.get('core/tasks.open-deliverables') === 'more') {
              SecondaryMore({
                items: [secondaryAction('core/tasks.open-deliverables', tr('conversation_layout_task_links'), true,
                  this.taskActionTarget(d.task.id, d.task.manager), this.revealedDeliverables === this.taskActionTarget(d.task.id, d.task.manager))],
                run: (item: SecondaryAction) => {
                  if (!this.detail || this.taskActionTarget(this.detail.task.id, this.detail.task.manager) !== item.identity ||
                    this.taskPlacement.visibility.get(item.id) !== 'more') return;
                  this.revealedDeliverables = this.revealedDeliverables === item.identity ? '' : item.identity;
                }
              })
            }
            if (this.hasTaskDeliverables(d) &&
              (this.taskPlacement.visibility.get('core/tasks.open-deliverables') === 'pinned' ||
                this.taskPlacement.visibility.get('core/tasks.open-deliverables') === 'more' &&
                  this.revealedDeliverables === this.taskActionTarget(d.task.id, d.task.manager))) {
              CardLinksView({
                links: this.coreTaskDetailDeliverables(d),
                todoId: d.task.id,
                idPrefix: 'core_tasks.detail.link',
                compact: true,
                onLink: (address: string) => { this.openTaskLink(address, d.task.manager); }
              })
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }

        if (this.canWriteTasks(d.task.manager)) {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
          }) {
            ForEach(this.topTaskActions(), (item: SecondaryAction) => {
              this.taskPlacementButton(item, this.taskButtonIdentity(item))
            }, (item: SecondaryAction) => secondaryActionKey(item) + ':' + String(this.taskButtonIsPrimary(item)))

            if (activeCoreTaskGates(d.gates).length === 0 && !isTerminalCoreTaskPhase(d.task.phase)) {
              Button(tr('core_tasks_blocker_add'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.actionBusy)
                .onClick(() => { this.openAddBlockerSheet(d); })
                .id('core_tasks.detail.add_blocker')
            }

            Button(tr('core_tasks_mark_seen'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { void this.markSeen(d); })
              .id('core_tasks.detail.seen')

            if (d.task.start_error) {
              Button(tr('retry'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .fontColor(Colors.link)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .enabled(!this.actionBusy)
                .onClick(() => { void this.retryStart(d); })
                .id('core_tasks.detail.retry')
            }

            ForEach(this.finalTaskActions(), (item: SecondaryAction) => {
              this.taskPlacementButton(item, this.taskButtonIdentity(item))
            }, (item: SecondaryAction) => secondaryActionKey(item))
            SecondaryMore({ items: this.taskMoreActions, run: (item: SecondaryAction) => this.runTaskAction(item, 'more') })
          }
          .width('100%')
        }
      }
      .width('100%')
      .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.page, bottom: Tokens.section + Tokens.spaceL })
    }
    .width('100%')
    .layoutWeight(1)
    .id('core_tasks.detail.scroll')
  }

  @Builder detailPane() {
    Column({ space: 0 }) {
      if (this.detailLoading && !this.detail) {
        Column() {
          PersonaSkeleton({ variant: 'list_row', rows: 3, identity: 'core_tasks.detail.skeleton' })
        }
        .padding(Tokens.page)
        .width('100%')
      } else if (this.detailError) {
        PersonaEmptyState({
          symbol: $r('sys.symbol.exclamationmark_circle'),
          title: trError(this.detailError),
          message: '',
          actionLabel: this.detailNotFound ? '' : tr('retry'),
          identity: 'core_tasks.detail.error',
          onAction: () => {
            if (!this.detailNotFound) void this.loadTaskDetail(this.selectedTaskId, this.selectedTaskManager);
          }
        })
      } else if (this.detail) {
        ForEach([this.detail], (current: TasksKernelDetailResponse) => {
          this.detailBody(current)
        }, (current: TasksKernelDetailResponse) => current.task.id + '|' + String(this.detailVersion))
      } else {
        PersonaEmptyState({
          symbol: $r('sys.symbol.list_checkmark'),
          title: tr('core_tasks_empty_select_title'),
          message: tr('core_tasks_empty_select_body'),
          identity: 'core_tasks.detail.placeholder'
        })
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
  }

  @Builder detailSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: this.detail?.task.title || tr('core_tasks_tab_label'),
        closeIdentity: 'core_tasks.detail.close',
        showDivider: true,
        onClose: () => { this.closeDetailSheet(); }
      })
      Column() {
        this.detailPane()
      }
      .layoutWeight(1)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  @Builder blockerRow(gate: TasksKernelGateItem, d: TasksKernelDetailResponse, canWrite: boolean) {
    Column({ space: Tokens.spaceXs }) {
      if (gate.kind === 'todo_done') {
        if (gate.target_title) {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.spaceS }) {
              Text(gate.target_title)
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
                .maxLines(2)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .textAlign(TextAlign.Start)
                .layoutWeight(1)
              PersonaStatusPill({
                tone: gate.target_status === 'done' ? 'teal' : 'neutral',
                label: tr(blockerTargetStatusLabelKey(gate.target_status))
              })
              SymbolGlyph(Symbols.expand)
                .fontSize('13vp')
                .fontColor([Colors.tertiary])
                .accessibilityLevel('no')
            }
            .width('100%')
            .alignItems(VerticalAlign.Center)
          }
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .width('100%')
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
          .onClick(() => { void this.openTaskById(gate.target, d.task.manager); })
          .id('core_tasks.detail.blocker.task.' + gate.id)
        } else {
          Text(tr('core_tasks_blocker_task_missing'))
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
            .id('core_tasks.detail.blocker.missing.' + gate.id)
        }
      } else if (gate.kind === 'pr_merged') {
        Column({ space: Tokens.spaceXxs }) {
          if (safePullRequestBlockerUrl(gate.target)) {
            Button({ type: ButtonType.Normal }) {
              Row({ space: Tokens.spaceXs }) {
                Text(formatPullRequestBlockerName(gate.target))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.link)
                  .maxLines(2)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .textAlign(TextAlign.Start)
                  .layoutWeight(1)
                SymbolGlyph(Symbols.expand)
                  .fontSize('13vp')
                  .fontColor([Colors.tertiary])
                  .accessibilityLevel('no')
              }
              .width('100%')
              .alignItems(VerticalAlign.Center)
            }
            .buttonStyle(ButtonStyleMode.TEXTUAL)
            .width('100%')
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
            .onClick(() => { this.openTaskLink(safePullRequestBlockerUrl(gate.target), d.task.manager); })
            .id('core_tasks.detail.blocker.pr.' + gate.id)
          } else {
            Text(gate.target)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink)
              .width('100%')
          }
          Text(tr('core_tasks_blocker_pr_waits'))
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .width('100%')
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
      } else {
        Column({ space: Tokens.spaceXxs }) {
          Text(gate.target)
            .fontSize(Tokens.typeSize('secondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.ink)
            .width('100%')
          if (gate.kind === 'manual_wait') {
            Text(tr('core_tasks_blocker_manual_waits'))
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
        }
        .width('100%')
        .alignItems(HorizontalAlign.Start)
      }

      if (canWrite) {
        Flex({
          wrap: FlexWrap.Wrap,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          if (gate.kind === 'manual_wait') {
            Button(tr('core_tasks_blocker_mark_done'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.isCompact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .enabled(!this.actionBusy)
              .onClick(() => { void this.markBlockerDone(d, gate); })
              .id('core_tasks.detail.blocker.mark_done.' + gate.id)
          }
          Button(tr('core_tasks_blocker_remove'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.danger)
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .enabled(!this.actionBusy)
            .onClick(() => { void this.removeBlocker(d, gate); })
            .id('core_tasks.detail.blocker.remove.' + gate.id)
        }
        .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .id('core_tasks.detail.blocker.row.' + gate.id)
  }

  @Builder blockedBySection(d: TasksKernelDetailResponse) {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceS }) {
        Row({ space: Tokens.spaceXs }) {
          Text(tr('core_tasks_blocked_by_section'))
            .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
            .minFontScale(Tokens.typeMinScale('sectionHeader'))
            .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
            .fontWeight(600)
            .fontColor(Colors.secondary)
          Text(String(activeCoreTaskGates(d.gates).length))
            .fontSize(Tokens.typeSize('label', this.isCompact))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.tertiary)
        }
        .layoutWeight(1)
        .alignItems(VerticalAlign.Center)

        if (this.canWriteTasks(d.task.manager) &&
            !isTerminalCoreTaskPhase(d.task.phase)) {
          Button(tr('core_tasks_blocker_add'), { type: ButtonType.Capsule })
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.link)
            .fontSize(Tokens.typeSize('caption', this.isCompact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .enabled(!this.actionBusy)
            .onClick(() => { this.openAddBlockerSheet(d); })
            .id('core_tasks.detail.blockers.add')
        }
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      ForEach(activeCoreTaskGates(d.gates), (gate: TasksKernelGateItem) => {
        this.blockerRow(
          gate,
          d,
          this.canWriteTasks(d.task.manager)
        )
      }, (gate: TasksKernelGateItem) => gate.id + '|' + gate.kind + '|' + gate.state + '|' + (gate.target_title || '') + '|' + (gate.target_status || ''))
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .id('core_tasks.detail.blocked_by')
  }

  @Builder blocksSection(d: TasksKernelDetailResponse) {
    Column({ space: Tokens.spaceXs }) {
      Row({ space: Tokens.spaceXs }) {
        Text(tr('core_tasks_blocks_section'))
          .fontSize(Tokens.typeSize('sectionHeader', this.isCompact))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(600)
          .fontColor(Colors.secondary)
        Text(String(d.blocks.length))
          .fontSize(Tokens.typeSize('label', this.isCompact))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.tertiary)
      }
      .width('100%')
      .alignItems(VerticalAlign.Center)

      ForEach(d.blocks, (dep: TasksKernelDependentItem) => {
        Button({ type: ButtonType.Normal }) {
          Row({ space: Tokens.spaceS }) {
            Text(dep.title)
              .fontSize(Tokens.typeSize('secondary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.link)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .textAlign(TextAlign.Start)
              .layoutWeight(1)
            SymbolGlyph(Symbols.expand)
              .fontSize('13vp')
              .fontColor([Colors.tertiary])
              .accessibilityLevel('no')
          }
          .width('100%')
          .alignItems(VerticalAlign.Center)
        }
        .buttonStyle(ButtonStyleMode.TEXTUAL)
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
        .onClick(() => { void this.openTaskById(dep.id, d.task.manager); })
        .id('core_tasks.detail.blocks.task.' + dep.id)
      }, (dep: TasksKernelDependentItem) => dep.id + '|' + dep.title)

      Text(tr('core_tasks_blocks_hint'))
        .fontSize(Tokens.typeSize('caption', this.isCompact))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.tertiary)
        .width('100%')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .id('core_tasks.detail.blocks')
  }

  @Builder addBlockerSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('core_tasks_blocker_add'),
        closeIdentity: 'core_tasks.blocker.close',
        showDivider: true,
        onClose: () => { if (!this.blockerSubmitting) this.blockerSheetOpen = false; }
      })
      if (this.detail) {
        Scroll() {
          Column({ space: Tokens.spaceM }) {
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              ForEach(TASKS_KERNEL_GATE_KINDS.slice(), (kind: TasksKernelGateKind) => {
                Button(tr(this.blockerKindLabelKey(kind)), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(this.blockerKind === kind ? Colors.action : Colors.control)
                  .fontColor(this.blockerKind === kind ? Colors.onAction : Colors.ink)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .accessibilitySelected(this.blockerKind === kind)
                  .onClick(() => {
                    if (this.blockerKind === kind) return;
                    Haptics.selection();
                    this.blockerKind = kind;
                    this.blockerTargetText = '';
                    this.blockerError = '';
                  })
                  .id('core_tasks.blocker.kind.' + kind)
              }, (kind: TasksKernelGateKind) => kind + ':' + String(this.blockerKind === kind))
            }
            .width('100%')

            if (this.blockerError) {
              Text(trError(this.blockerError))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
                .id('core_tasks.blocker.error')
            }

            if (this.blockerKind === 'todo_done') {
              Search({ value: this.blockerSearch, placeholder: tr('core_tasks_blocker_search_placeholder') })
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlBar })
                .textFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
                .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.isCompact) })
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .accessibilityText(tr('core_tasks_blocker_search_placeholder'))
                .onFocus(() => { this.setTextFieldFocused('blocker_search', true); })
                .onBlur(() => { this.setTextFieldFocused('blocker_search', false); })
                .onChange((val: string) => {
                  if (this.detail) this.onBlockerSearchChanged(val, this.detail.task.manager);
                })
                .id('core_tasks.blocker.search')

              Text(tr('core_tasks_blocker_open_tasks_hint'))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')

              if (this.blockerCandidatesLoading && this.blockerTaskOptions(this.detail).length === 0) {
                Text(tr('core_tasks_blocker_search_loading'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
              } else if (this.blockerTaskOptions(this.detail).length === 0) {
                Text(tr('core_tasks_blocker_search_empty'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                  .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
                  .id('core_tasks.blocker.empty')
              } else {
                Column({ space: Tokens.spaceXs }) {
                  ForEach(this.blockerTaskOptions(this.detail), (candidate: TasksKernelItemSummary) => {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        Text(candidate.title)
                          .fontSize(Tokens.typeSize('secondary', this.isCompact))
                          .minFontScale(Tokens.typeMinScale('secondary'))
                          .maxFontScale(Tokens.typeMaxScale('secondary'))
                          .fontWeight(FontWeight.Medium)
                          .fontColor(Colors.ink)
                          .maxLines(2)
                          .textOverflow({ overflow: TextOverflow.Ellipsis })
                          .textAlign(TextAlign.Start)
                          .layoutWeight(1)
                        SymbolGlyph(Symbols.plus)
                          .fontSize('14vp')
                          .fontColor([Colors.link])
                          .accessibilityLevel('no')
                      }
                      .width('100%')
                      .padding(Tokens.spaceM)
                      .alignItems(VerticalAlign.Center)
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(Colors.surface)
                    .borderRadius(Tokens.radiusControl)
                    .enabled(!this.blockerSubmitting)
                    .onClick(() => {
                      if (this.detail) void this.submitAddBlocker(this.detail, 'todo_done', candidate.id);
                    })
                    .id('core_tasks.blocker.option.' + candidate.id)
                  }, (candidate: TasksKernelItemSummary) => candidate.manager + '|' + candidate.id + '|' + candidate.title)
                }
                .width('100%')
              }
            } else if (this.blockerKind === 'pr_merged') {
              TextInput({ text: this.blockerTargetText, placeholder: tr('core_tasks_blocker_pr_placeholder') })
                .type(InputType.URL)
                .width('100%')
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .onFocus(() => { this.setTextFieldFocused('blocker_target', true); })
                .onBlur(() => { this.setTextFieldFocused('blocker_target', false); })
                .onChange((val: string) => { this.blockerTargetText = val; })
                .onSubmit(() => {
                  if (this.detail && canSubmitBlockerInput('pr_merged', this.blockerTargetText)) {
                    void this.submitAddBlocker(this.detail, 'pr_merged', this.blockerTargetText);
                  }
                })
                .id('core_tasks.blocker.pr_input')

              Text(tr('core_tasks_blocker_pr_waits'))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              TextArea({ text: this.blockerTargetText, placeholder: tr('core_tasks_blocker_manual_placeholder') })
                .width('100%')
                .constraintSize({ minHeight: Tokens.inputExpanded })
                .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .onFocus(() => { this.setTextFieldFocused('blocker_target', true); })
                .onBlur(() => { this.setTextFieldFocused('blocker_target', false); })
                .onChange((val: string) => { this.blockerTargetText = val; })
                .id('core_tasks.blocker.manual_input')

              Text(tr('core_tasks_blocker_manual_waits'))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
                .width('100%')
            }

            if (this.blockerKind !== 'todo_done') {
              Flex({
                wrap: FlexWrap.Wrap,
                justifyContent: FlexAlign.End,
                alignItems: ItemAlign.Center,
                alignContent: FlexAlign.Center,
                space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
              }) {
                Button(tr('cancel'), { type: ButtonType.Capsule })
                  .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .enabled(!this.blockerSubmitting)
                  .onClick(() => { this.blockerSheetOpen = false; })
                  .id('core_tasks.blocker.cancel')

                Button(this.blockerSubmitting ? tr('loading') : tr('core_tasks_blocker_add_submit'), { type: ButtonType.Capsule })
                  .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                  .enabled(canSubmitBlockerInput(this.blockerKind, this.blockerTargetText) && !this.blockerSubmitting)
                  .onClick(() => {
                    if (this.detail) void this.submitAddBlocker(this.detail, this.blockerKind, this.blockerTargetText);
                  })
                  .id('core_tasks.blocker.submit')
              }
              .width('100%')
            }
          }
          .padding(Tokens.page)
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }
        .layoutWeight(1)
        .width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('core_tasks.blocker.sheet')
  }

  @Builder criterionRow(crit: TasksKernelCriterionItem, manager: string) {
    Column({ space: Tokens.spaceXxs }) {
      Row({ space: Tokens.spaceXs }) {
        PersonaStatusPill({
          tone: projectCoreTaskCriterion(crit).effectiveState === 'met'
            ? 'teal'
            : (projectCoreTaskCriterion(crit).effectiveState === 'expired' || projectCoreTaskCriterion(crit).effectiveState === 'failed'
              ? 'danger'
              : 'neutral'),
          label: tr(projectCoreTaskCriterion(crit).badgeKey)
        })
        Text(crit.criterion)
          .fontSize(Tokens.typeSize('secondary', this.isCompact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(projectCoreTaskCriterion(crit).effectiveState === 'dropped' ? Colors.tertiary : Colors.ink)
          .decoration({ type: projectCoreTaskCriterion(crit).effectiveState === 'dropped' ? TextDecorationType.LineThrough : TextDecorationType.None })
          .layoutWeight(1)
      }
      .width('100%')
      .alignItems(VerticalAlign.Top)

      if (crit.evidence) {
        Text(crit.evidence)
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
      if (crit.return_reason) {
        Text(crit.return_reason)
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
      }
      if (crit.observed_state) {
        Text(this.criterionObservedStateText(crit.observed_state))
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('core_tasks.criterion.observed_state.' + crit.id)
      }
      if (crit.observed_at) {
        Text(formatWhen(crit.observed_at, Date.now(), this.activeLocale())
          ? tr('core_tasks_criterion_observed').replace('{when}', formatWhen(crit.observed_at, Date.now(), this.activeLocale()))
          : tr('core_tasks_criterion_observation_old'))
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.tertiary)
          .width('100%')
      }
      if (crit.artifact_url) {
        Button(crit.artifact_label || crit.artifact_url, { type: ButtonType.Normal })
          .buttonStyle(ButtonStyleMode.TEXTUAL)
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('caption', this.isCompact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .onClick(() => { this.openTaskLink(crit.artifact_url || '', manager); })
      }
    }
    .width('100%')
    .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
    .alignItems(HorizontalAlign.Start)
    .id('core_tasks.criterion.' + crit.id)
  }

  @Builder handOffSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('core_tasks_handoff_title'),
        closeIdentity: 'core_tasks.handoff.close',
        showDivider: true,
        onClose: () => { if (!this.handOffBusy) this.handOffSheetOpen = false; }
      })
      if (this.detail) {
        Scroll() {
          Column({ space: Tokens.spaceL }) {
            Row({ space: Tokens.spaceXs }) {
              Button(tr('core_tasks_handoff_new_agent'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .layoutWeight(1)
                .backgroundColor(this.handOffMode === 'new' ? Colors.action : Colors.control)
                .fontColor(this.handOffMode === 'new' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.handOffMode = 'new'; })
                .id('core_tasks.handoff.mode.new')

              Button(tr('core_tasks_handoff_existing_agent'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .layoutWeight(1)
                .backgroundColor(this.handOffMode === 'existing' ? Colors.action : Colors.control)
                .fontColor(this.handOffMode === 'existing' ? Colors.onAction : Colors.ink)
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => { this.handOffMode = 'existing'; })
                .id('core_tasks.handoff.mode.existing')
            }
            .width('100%')

            if (this.handOffMode === 'new') {
              Text(tr('core_tasks_handoff_new_hint'))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
                .width('100%')
            } else {
              if (this.liveAgentSessions(this.detail.task.manager).length === 0) {
                Text(tr('core_tasks_handoff_existing_empty'))
                  .fontSize(Tokens.typeSize('secondary', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              } else {
                Column({ space: Tokens.spaceXs }) {
                  ForEach(this.liveAgentSessions(this.detail.task.manager), (sess: ResourceRow) => {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        Column({ space: Tokens.spaceXxs }) {
                          Text(sess.title || sess.id)
                            .fontSize(Tokens.typeSize('secondary', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('secondary'))
                            .maxFontScale(Tokens.typeMaxScale('secondary'))
                            .fontWeight(FontWeight.Medium)
                            .fontColor(Colors.ink)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                          Text(sess.machine + (sess.detail ? ' · ' + sess.detail : ''))
                            .fontSize(Tokens.typeSize('caption', this.isCompact))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.secondary)
                            .width('100%')
                            .textAlign(TextAlign.Start)
                        }
                        .layoutWeight(1)
                        .alignItems(HorizontalAlign.Start)
                        if (this.handOffSessionKey === sess.key()) {
                          SymbolGlyph(Symbols.check).fontSize('15vp').fontColor([Colors.link])
                        }
                      }
                      .width('100%')
                      .padding(Tokens.spaceM)
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(this.handOffSessionKey === sess.key() ? Colors.selection : Colors.surface)
                    .borderRadius(Tokens.radiusControl)
                    .onClick(() => { this.handOffSessionKey = sess.key(); })
                    .id('core_tasks.handoff.session.' + sess.id)
                  }, (sess: ResourceRow) => sess.key() + '|' + sess.title + '|' + sess.state)
                }
                .width('100%')
              }
            }

            Column({ space: Tokens.spaceXs }) {
              PersonaSectionLabel({ text: tr('core_tasks_handoff_instructions') })
              TextArea({ text: this.handOffInstruction, placeholder: tr('core_tasks_handoff_instructions_hint') })
                .width('100%')
                .height(96)
                .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .onFocus(() => { this.setTextFieldFocused('handoff_instructions', true); })
                .onBlur(() => { this.setTextFieldFocused('handoff_instructions', false); })
                .onChange((val: string) => { this.handOffInstruction = val; })
                .id('core_tasks.handoff.instructions')
            }
            .width('100%')

            Column({ space: Tokens.spaceXs }) {
              Text(tr('core_tasks_handoff_context_prefix').replace('{title}', this.detail.task.title || this.detail.task.id))
                .fontSize(Tokens.typeSize('secondary', this.isCompact))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.ink)
                .width('100%')
              if (this.detail.task.notes) {
                Text(this.detail.task.notes)
                  .fontSize(Tokens.typeSize('caption', this.isCompact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .maxLines(3)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusControl)

            if (this.handOffError) {
              Text(trError(this.handOffError))
                .fontSize(Tokens.typeSize('caption', this.isCompact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger)
                .width('100%')
            }

            Button(
              this.handOffBusy
                ? tr('loading')
                : tr(this.handOffMode === 'new' ? 'core_tasks_handoff_continue' : 'core_tasks_handoff_send'),
              { type: ButtonType.Capsule }
            )
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .backgroundColor(Colors.action)
              .fontColor(Colors.onAction)
              .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .enabled(!this.handOffBusy && (this.handOffMode === 'new' || !!this.handOffSessionKey))
              .onClick(() => {
                if (!this.detail) return;
                if (this.handOffMode === 'new') {
                  this.launchNewAgentForTask(this.detail);
                } else {
                  void this.submitExistingAgentHandOff(this.detail);
                }
              })
              .id('core_tasks.handoff.submit')
          }
          .padding(Tokens.page)
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }
        .layoutWeight(1)
        .width('100%')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('core_tasks.handoff.sheet')
  }

  @Builder createSheet() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('core_tasks_new_title'),
        closeIdentity: 'core_tasks.create.close',
        showDivider: true,
        onClose: () => { this.composerOpen = false; }
      })
      Column({ space: Tokens.spaceM }) {
        TextInput({ text: this.newTitle, placeholder: tr('core_tasks_new_title_placeholder') })
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('bodyUi', this.isCompact))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .onFocus(() => { this.setTextFieldFocused('create_title', true); })
          .onBlur(() => { this.setTextFieldFocused('create_title', false); })
          .onChange((val: string) => { this.newTitle = val; })
          .id('core_tasks.create.title')

        TextArea({ text: this.newNotes, placeholder: tr('core_tasks_new_notes_placeholder') })
          .constraintSize({ minHeight: Tokens.inputExpanded })
          .fontSize(Tokens.typeSize('bodyReading', this.isCompact))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .onFocus(() => { this.setTextFieldFocused('create_notes', true); })
          .onBlur(() => { this.setTextFieldFocused('create_notes', false); })
          .onChange((val: string) => { this.newNotes = val; })
          .id('core_tasks.create.notes')

        Flex({
          wrap: FlexWrap.Wrap,
          justifyContent: FlexAlign.End,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) }
        }) {
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick(() => { this.composerOpen = false; })
            .id('core_tasks.create.cancel')

          Button(tr('create'), { type: ButtonType.Capsule })
            .constraintSize({ minWidth: Tokens.controlBar, minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .backgroundColor(Colors.action)
            .fontColor(Colors.onAction)
            .fontSize(Tokens.typeSize('buttonPrimary', this.isCompact))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .enabled(!!this.newTitle.trim() && !this.creating)
            .onClick(() => { void this.createNewTask(); })
            .id('core_tasks.create.submit')
        }
        .width('100%')
      }
      .padding(Tokens.page)
      .width('100%')
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
  }

  build() {
    Stack() {
      if (this.directDetailOnly) {
        Column() {
          this.detailPane()
        }
        .width('100%')
        .height('100%')
      } else if (this.showSplitDetail) {
        Row({ space: 0 }) {
          Column() {
            this.listPane()
          }
          .width(Tokens.master)
          .height('100%')

          Divider().vertical(true).strokeWidth(Tokens.divider).color(Colors.divider)

          Column() {
            this.detailPane()
          }
          .layoutWeight(1)
          .height('100%')
        }
        .width('100%')
        .height('100%')
      } else {
        this.listPane()
      }

      Column().width(0).height(0)
        .bindSheet($$this.detailSheetOpen, this.detailSheet(), {
          detents: [SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onWillDismiss: (dismissSheetAction: DismissSheetAction) => {
            this.detailSheetDismissing = true;
            this.pendingDetailReopen = false;
            dismissSheetAction.dismiss();
          },
          onDisappear: () => {
            this.detailSheetDismissing = false;
            if (this.pendingDetailReopen) {
              this.pendingDetailReopen = false;
              this.detailSheetOpen = true;
            } else {
              this.detailSheetOpen = false;
            }
          }
        })

      Column().width(0).height(0)
        .bindSheet($$this.composerOpen, this.createSheet(), {
          detents: [SheetSize.MEDIUM, SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.setTextFieldFocused('create_title', false);
            this.setTextFieldFocused('create_notes', false);
            this.composerOpen = false;
          }
        })

      Column().width(0).height(0)
        .bindSheet($$this.handOffSheetOpen, this.handOffSheet(), {
          detents: [SheetSize.MEDIUM, SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.setTextFieldFocused('handoff_instructions', false);
            this.handOffSheetOpen = false;
          }
        })

      Column().width(0).height(0)
        .bindSheet($$this.blockerSheetOpen, this.addBlockerSheet(), {
          detents: [SheetSize.LARGE],
          dragBar: true,
          showClose: false,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => {
            this.clearBlockerSearchDebounce();
            this.setTextFieldFocused('blocker_search', false);
            this.setTextFieldFocused('blocker_target', false);
            this.blockerSheetOpen = false;
          }
        })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.grouped)
    .onAreaChange((_old: Area, area: Area) => {
      const w = Number(area.width);
      if (Number.isFinite(w) && w > 0 && Math.abs(w - this.paneWidth) > 0.5) {
        this.paneWidth = w;
      }
    })
    .id('core_tasks.root')
  }
}

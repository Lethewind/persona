import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { SupervisionRoleActivity } from './SupervisionRoleActivity';
import { resolveChatEntityNavigation } from '../models/SideSessions';
import type { AuditTime, BackgroundRound, UnifiedBackgroundGroup, UnifiedBackgroundSummaryView, UnifiedCategoryView } from '../core/BackgroundActivity';
import { activityFeedRound, auditTime, BackgroundExpansionGeneration, compareAuditTime, compareIsoNano, isServerBackgroundFold, maxIsoNano, normalizeTimestampToIso, selectStandaloneServerFolds, splitBackgroundRounds, summarizeInternalReviewGroup, unifiedBackgroundGroups, unifiedBackgroundSummary } from '../core/BackgroundActivity';
import { extractFeedPlansIndex, hydrateFeedItemsWithPlans, MAIN_FEED_TAIL_LIMIT, supportsFeedTail } from '../core/FeedTailProtocol';
import {
  parsePrerequisiteTodoRaw,
  resolveHandoffPrerequisites,
  type HandoffPrerequisiteCopy,
  type HandoffPrerequisiteResult,
  type PrerequisiteTodoInput
} from '../core/HandoffPrerequisites';
import type { BackgroundStallPresentation } from '../core/HomeTerminal';
import { resolveBackgroundStallPresentation } from '../core/HomeTerminal';
import type { TranscriptItem } from '../core/Domain';
import { i18n } from '@kit.LocalizationKit';
import { phoneWhenText } from '../core/PhoneDate';
import { isMeaningfulTime } from '../core/TimeRule';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { PhoneStyle } from '../design/PhoneStyle';
import { TodoWorkspacePage } from './TodoWorkspacePage';
import { Colors } from '../design/Colors';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { conversationFeedPath } from '../models/AssistantFeed';
import { BoundRow, reconcileBoundRows } from '../models/RowBinding';
import { ClientModel } from '../models/ClientModel';
import { TodoWorkspaceAgent, TodoWorkspaceItem, todoWorkspaceStatus } from '../models/TodoWorkspace';
import { TranscriptModel } from '../models/TranscriptModel';
import { ResourceRow, Wire } from '../models/Wire';
import { Motion } from '../design/Motion';
import { Haptics } from '../platform/Haptics';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { Disclosure, DisclosureChevron } from './Disclosure';

const VERDICT_LABELS = new Map<string, string>([
  ['accepted', 'phone_todo_row_accepted'],
  ['rework', 'phone_todo_review_rework'],
  ['needs_user', 'phone_todo_review_needs_user'],
  ['parked', 'todo_wait_kind_parked'],
  ['cancelled', 'phone_todo_row_cancelled']
]);

function verdictLabel(verdict: string, round: number): string {
  const key = verdict === 'rework' && !round ? 'todo_wait_blocker_changes_requested' : VERDICT_LABELS.get(verdict);
  return key ? tr(key).replace('{round}', String(round)) : '';
}

interface BackgroundRecord extends AuditTime {
  key: string;
  round?: BoundRow<BackgroundRound>;
  event?: BoundRow<Record<string, Object>>;
  reviewGroup?: BoundRow<BackgroundRound>[];
  reviewSummary?: string;
}

function reviewRound(body: Record<string, Object>): number {
  const round = Wire.number(body, 'round');
  return Number.isSafeInteger(round) && round > 0 ? round : 0;
}

function reviewLines(body: Record<string, Object>): string[] {
  const lines: string[] = [];
  if (Wire.text(body, 'by') === 'background') lines.push(tr('autonomy_role_background_supervisor'));
  const round = reviewRound(body), note = Wire.text(body, 'note').trim();
  if (round) lines.push(tr('core_tasks_rounds_summary').replace('{count}', String(round)));
  if (note) lines.push(note);
  for (const check of Wire.rows(body, 'checks')) {
    const criterion = Wire.text(check, 'criterion').trim(), evidence = Wire.text(check, 'evidence').trim();
    if (!criterion) continue;
    const met = check['met'];
    const key = met === true ? 'assistant_feed_check_met' : met === false ? 'assistant_feed_check_not_met' : 'assistant_detail_criterion_unknown';
    lines.push(criterion + ' · ' + tr(key) + (evidence ? '\n' + evidence : ''));
  }
  return lines;
}

function auditTitle(item: Record<string, Object>): string {
  const kind = Wire.text(item, 'kind').trim();
  if (kind === 'review') {
    const body = Wire.object(item, 'body');
    return verdictLabel(Wire.text(body, 'verdict'), reviewRound(body)) || tr('assistant_feed_review');
  }
  if (['plan', 'task', 'notice', 'message', 'routed', 'answered'].includes(kind)) return tr('w44c_audit_' + kind);
  const label = Wire.text(Wire.object(item, 'body'), 'label').trim();
  return label || kind || tr('activity_record');
}

function auditSummary(item: Record<string, Object>): string {
  const body = Wire.object(item, 'body');
  const kind = Wire.text(item, 'kind');
  if (kind === 'plan') {
    const tasks = Wire.rows(Wire.object(body, 'plan'), 'tasks');
    const titles = tasks.map((task: Record<string, Object>) => Wire.text(task, 'title')).filter(Boolean);
    if (titles.length) return titles.join(' · ');
  }
  if (kind === 'message') {
    const sent = Wire.text(body, 'sent');
    if (sent) return sent;
    if (Wire.text(body, 'sent_at')) return tr('assistant_feed_message_sent');
    const words = Wire.text(body, 'draft') || Wire.text(body, 'text');
    if (words) return words;
  }
  const lines = new Set<string>();
  for (const field of ['title', 'question', 'answer', 'summary', 'text', 'message', 'reason', 'status', 'state']) {
    const value = Wire.text(body, field).trim();
    if (value) lines.add(value);
    if (lines.size === 3) break;
  }
  return Array.from(lines).join(' · ');
}

@ComponentV2
export struct PhoneBackgroundActivity {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Require @Param row: ResourceRow;
  @Event onClose: () => void = () => {};

  @Event onOpen: (row: ResourceRow) => void = (_row: ResourceRow) => {};

  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onCreateAgent: (todo: ResourceRow) => void = (_todo: ResourceRow) => {};
  @Local taskSheet: boolean = false;
  @Local detailTask: ResourceRow | undefined = undefined;
  @Local detailTitle: string = '';

  @Local taskRows: ResourceRow[] = [];
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local rounds: BoundRow<BackgroundRound>[] = [];
  // Phase 4C: one coalesced heterogeneous summary row (total + category breakdown) and the
  // session-memory expansions of server scope="background" placeholders (never persisted).
  @Local unifiedSummary: UnifiedBackgroundSummaryView | undefined = undefined;
  @Local backgroundExpansions: Map<string, TranscriptItem[]> = new Map();
  // Server scope="background" folds that replace every loose round between owner messages and so
  // are stranded in the timeline (no activity row). They still need a lazy-expand entry (#35940).
  @Local standaloneServerFolds: TranscriptItem[] = [];
  private backgroundExpansionGeneration: BackgroundExpansionGeneration = new BackgroundExpansionGeneration();
  @Local feed: Record<string, Object>[] = [];
  @Local private eventRows: BoundRow<Record<string, Object>>[] = [];
  @Local opened: string[] = [];
  @Local more: boolean = false;
  @Local cursor: string = '';
  @Local busy: boolean = true;
  @Local private markingSeen: boolean = false;
  @Local private markSeenError: string = '';
  @Local error: string = '';
  @Local private stallTickNow: number = Date.now();

  private transcript: TranscriptModel | undefined = undefined;
  private owner: ClientModel | undefined = undefined;
  private manager: string = '';
  private feedTail: boolean = false;
  private feedCursors: Set<string> = new Set<string>();
  private ticket: number = 0;
  private generation: number = -1;
  private scope: string = '';
  private target: string = '';
  private stallTimer: number = -1;
  private markSeenToken: number = 0;
  private latestTranscriptItems: readonly TranscriptItem[] = [];
  private latestTranscriptMore: boolean = false;

  private current(ticket: number): boolean {
    if (this.ticket !== ticket || this.owner !== this.model || !this.model.owns(this.generation, this.scope)) return false;
    const main = this.model.mainActivityRow();
    return main !== undefined && this.model.target(main) === this.target && this.model.target(this.row) === this.target &&
      (main.manager || this.model.profile.manager) === this.manager && (this.row.manager || this.model.profile.manager) === this.manager;
  }

  @Monitor('model.collaborationRolesEnabled', 'model.mainBackgroundToNotificationsRev', 'model.pendingSignalsRev')
  rolesChanged(): void {
    if (!this.current(this.ticket)) return;
    if (this.transcript !== undefined) {
      this.reprojectTranscript(this.latestTranscriptItems, this.latestTranscriptMore);
    } else {
      void this.load();
    }
  }

  private mainDetachEnabled(): boolean {
    return this.model.mainBackgroundToNotificationsFor(this.manager);
  }

  private roundTimestamps(): string[] {
    const out: string[] = [];
    for (let i = 0; i < this.rounds.length; i++) {
      const items = this.rounds[i].value.items;
      let best: string | undefined;
      for (let j = 0; j < items.length; j++) {
        const rawTs = items[j].ts;
        const iso = (typeof rawTs === 'string' || typeof rawTs === 'number') ? normalizeTimestampToIso(rawTs) : undefined;
        if (iso) {
          best = maxIsoNano(best, iso);
        }
      }
      if (best) out.push(best);
    }
    return out;
  }

  private unseenCount(): number {
    if (!this.mainDetachEnabled()) return 0;
    const _rev = this.model.backgroundSeenRev;
    void _rev;
    const sid = this.row.session || this.row.id;
    return this.model.unseenMainBackgroundCount(sid, this.manager, this.roundTimestamps());
  }

  private latestRoundIso(): string {
    const list = this.roundTimestamps();
    let best = '';
    for (let i = 0; i < list.length; i++) {
      if (!best || compareIsoNano(list[i], best) > 0) best = list[i];
    }
    return best;
  }

  private markAllSeen(): void {
    const ticket = this.ticket;
    const sid = this.row.session || this.row.id;
    const latest = this.latestRoundIso();
    if (!this.current(ticket) || this.markingSeen || !sid || !latest || this.model.demo) return;
    this.markingSeen = true;
    this.markSeenError = '';
    const token = ++this.markSeenToken;
    void this.model.markBackgroundActivitySeen('main', latest, sid, this.manager)
      .then((ok: boolean): void => {
        if (this.current(ticket) && this.markSeenToken === token) {
          this.markSeenError = ok ? '' : 'failed';
        }
      })
      .catch((): void => {
        if (this.current(ticket) && this.markSeenToken === token) {
          this.markSeenError = 'failed';
        }
      })
      .finally((): void => {
        if (this.markSeenToken === token) {
          this.markingSeen = false;
        }
      });
  }

  private rolesEnabled(): boolean {
    return this.model.collaborationRolesEnabledFor(this.row.manager);
  }

  @Monitor('model', 'row', 'model.profile', 'model.connected', 'model.mainId', 'model.mainMachineId')
  accountChanged(): void { if (!this.current(this.ticket)) this.onClose(); }

  aboutToAppear(): void {
    this.model.setPlacementFormFactor(this.placementFormFactor);
    this.stallTickNow = Date.now();
    if (this.stallTimer !== -1) clearInterval(this.stallTimer);
    this.stallTimer = setInterval(() => {
      if (!this.model.isAppInForeground()) return;
      const now = Date.now();
      let needsSecondTick = false;
      let needsMinuteTick = false;
      for (const entry of this.feed) {
        if (!this.isActiveDispatchStage(entry)) continue;
        for (const ag of this.agents(entry)) {
          const pres = this.dispatchStallPresentation(entry, ag);
          if (!pres) continue;
          if (!pres.stalled && pres.activeElapsed) needsSecondTick = true;
          else if (pres.stalled) needsMinuteTick = true;
        }
      }
      if (needsSecondTick || (needsMinuteTick && now - this.stallTickNow >= 60000)) {
        this.stallTickNow = now;
      }
    }, 1000);
    this.load();
  }
  aboutToDisappear(): void {
    this.ticket++;
    this.markSeenToken++;
    this.markingSeen = false;
    this.markSeenError = '';
    this.owner = undefined;
    this.transcript?.close();
    this.transcript = undefined;
    this.latestTranscriptItems = [];
    if (this.stallTimer !== -1) {
      clearInterval(this.stallTimer);
      this.stallTimer = -1;
    }
  }

  private reprojectTranscript(items: readonly TranscriptItem[], more: boolean): void {
    this.latestTranscriptItems = items;
    this.latestTranscriptMore = more;
    const actual = this.model.mainActivityRow();
    const baseRunning = actual?.state === 'working' || actual?.state === 'running' || Wire.bool(actual?.data() || {}, 'working');
    const running = this.mainDetachEnabled() ? (baseRunning || !!this.transcript?.liveActive) : baseRunning;
    const activeSignals = this.mainDetachEnabled()
      ? this.model.activePendingSignalsFor(this.row)
      : undefined;
    const projection = splitBackgroundRounds(items, running, this.rolesEnabled(), this.mainDetachEnabled(), activeSignals);
    const next = Array.from(projection.rounds);
    this.rounds = reconcileBoundRows(this.rounds, next, (round: BackgroundRound) => round.id,
      this.model, this.model, this.scope, this.scope);
    // Heterogeneous coalescing across the whole loaded tail: one summary with a category tally.
    const groups = unifiedBackgroundGroups(items, running);
    this.unifiedSummary = unifiedBackgroundSummary(groups);
    // Server folds stranded outside managed rounds still need a reachable lazy-expand entry.
    const renderedFoldIds = new Set<string>();
    for (const round of projection.rounds) {
      for (const item of round.items) {
        if (item.kind === 'fold') renderedFoldIds.add(item.id);
      }
    }
    this.standaloneServerFolds = selectStandaloneServerFolds(items, groups, renderedFoldIds);
    this.more = more;
  }

  private async load(): Promise<void> {
    const ticket = ++this.ticket;
    this.markSeenToken++;
    this.transcript?.close(); this.transcript = undefined;
    this.owner = this.model;
    this.generation = this.model.connectionGeneration(); this.scope = this.model.scope(); this.target = this.model.target(this.row);
    this.manager = this.row.manager || this.model.profile.manager;
    const manager = this.model.managers.find((row: ResourceRow): boolean => row.id === this.manager);
    this.feedTail = supportsFeedTail(manager?.data());
    this.feedCursors.clear();
    this.latestTranscriptItems = [];
    this.latestTranscriptMore = false;
    this.taskRows = this.model.todos;
    this.busy = true; this.markingSeen = false; this.markSeenError = ''; this.error = ''; this.more = false; this.cursor = ''; this.feed = []; this.eventRows = []; this.rounds = []; this.opened = [];
    this.unifiedSummary = undefined; this.backgroundExpansions = new Map();
    this.standaloneServerFolds = []; this.backgroundExpansionGeneration.reset();
    try {
      this.transcript = this.model.readActivityTranscript(this.row, (items: readonly TranscriptItem[], more: boolean): void => {
        if (!this.current(ticket)) return;
        // A transcript-file replacement can reuse session/seq/fold ids. Drop stale rendered
        // expansions at the model's history-generation boundary (the model cache clears too).
        if (this.backgroundExpansionGeneration.observe(this.transcript?.historyGeneration)) {
          this.backgroundExpansions = new Map();
        }
        this.reprojectTranscript(items, more);
      }, (error: Error): void => { if (this.current(ticket)) this.error = error.message; });
      await Promise.all([this.transcript?.open(), this.openFeed(ticket), this.readTasks(ticket)]);
    } catch (error) {
      if (this.current(ticket)) this.error = (error as Error).message || 'failed';
    } finally { if (this.current(ticket)) this.busy = false; }
  }

  private async readTasks(ticket: number): Promise<void> {
    if (!this.model.connected || this.model.demo) return;
    const rows = await this.model.refreshTodosSnapshot(true);
    if (!this.current(ticket)) return;
    this.taskRows = rows;
    if (this.latestTranscriptItems.length > 0 && this.mainDetachEnabled()) {
      this.reprojectTranscript(this.latestTranscriptItems, this.latestTranscriptMore);
    }
  }

  private async openFeed(ticket: number): Promise<void> {
    await this.readFeed(ticket, '');
    // Older managers scan forward in pages of 500. Read one continuation on open, never the whole history.
    if (this.current(ticket) && !this.feedTail && this.cursor) await this.readFeed(ticket, this.cursor);
  }

  private async readFeed(ticket: number, cursor: string): Promise<void> {
    if (!this.model.connected || this.model.demo || !this.current(ticket)) return;
    const conversation = this.row.id, manager = this.manager, repo = this.model.repo();
    const path = this.feedTail ? conversationFeedPath(conversation, manager, '', '', cursor ?
      { olderCursor: cursor, plansRef: true } : { tail: MAIN_FEED_TAIL_LIMIT, plansRef: true }) : conversationFeedPath(conversation, manager, cursor);
    let observedPlanSeq = this.model.currentPlanAuthoritySeq();
    let page = await repo.call(path);
    if (!this.current(ticket)) return;
    // Even an exhausted tail has a string older_cursor. Plans and watermarks also occur on non-tail responses.
    if (this.feedTail && !cursor && typeof page['older_cursor'] !== 'string') {
      this.feedTail = false;
      if (typeof page['next_cursor'] !== 'string') {
        // A manager that ignored tail may have sent an unpaged response. Establish a real forward boundary.
        observedPlanSeq = this.model.currentPlanAuthoritySeq();
        page = await repo.call(conversationFeedPath(conversation, manager));
        if (!this.current(ticket)) return;
      }
    }
    const items = new Map<string, Record<string, Object>>();
    for (const item of this.feed) items.set(Wire.text(item, 'id'), item);
    for (const item of Wire.rows(page, 'items')) {
      if (Wire.text(item, 'conversation', conversation) !== conversation || Wire.text(item, 'manager', manager) !== manager) continue;
      const id = Wire.text(item, 'id');
      if (id && (!cursor || !items.has(id))) items.set(id, item);
    }
    const planIndex = extractFeedPlansIndex(page);
    if (Object.keys(planIndex).length > 0) {
      this.model.recordFeedPlans(conversation, planIndex, this.manager, observedPlanSeq);
      if (this.latestTranscriptItems.length > 0 && this.mainDetachEnabled()) {
        this.reprojectTranscript(this.latestTranscriptItems, this.latestTranscriptMore);
      }
    }
    this.feed = hydrateFeedItemsWithPlans(Array.from(items.values()), planIndex, conversation)
      .sort((left: Record<string, Object>, right: Record<string, Object>): number => {
        const leftTime = auditTime(Wire.text(left, 'at'));
        const rightTime = auditTime(Wire.text(right, 'at'));
        const timeOrder = compareAuditTime(leftTime, rightTime);
        if (timeOrder !== 0) return timeOrder;
        const leftId = Wire.text(left, 'id'), rightId = Wire.text(right, 'id');
        return leftId === rightId ? 0 : leftId < rightId ? -1 : 1;
      });
    this.eventRows = reconcileBoundRows(this.eventRows, this.feed, (item: Record<string, Object>) => Wire.text(item, 'id'),
      this.model, this.model, this.scope, this.scope);
    if (cursor) this.feedCursors.add(cursor);
    const next = Wire.text(page, this.feedTail ? 'older_cursor' : 'next_cursor');
    this.cursor = next && !this.feedCursors.has(next) ? next : '';
  }

  private async older(): Promise<void> {
    if (this.busy) return;
    this.busy = true; this.error = '';
    const ticket = this.ticket;
    try {
      if (this.more) await this.transcript?.older();
      if (this.current(ticket) && this.cursor) await this.readFeed(ticket, this.cursor);
    } catch (error) { if (this.current(ticket)) this.error = (error as Error).message || 'failed'; }
    finally { if (this.current(ticket)) this.busy = false; }
  }

  private toggle(key: string): void {
    Haptics.tap();
    const opening = !this.opened.includes(key);
    Motion.run(this.getUIContext(), Motion.layout(nativeEnvironment.reduceMotion), () => {
      this.opened = opening ? this.opened.concat([key]) : this.opened.filter((id: string) => id !== key);
    });
    if (opening && key.startsWith('work:')) {
      const round = this.rounds.find((binding: BoundRow<BackgroundRound>) => 'work:' + binding.value.id === key);
      if (round) this.readFoldedWork(round.value, key, this.ticket);
    }
  }

  private async readFoldedWork(round: BackgroundRound, key: string, ticket: number): Promise<void> {
    try {
      for (const item of round.items) {
        if (!this.current(ticket) || !this.opened.includes(key)) return;
        if (item.kind === 'fold') await this.transcript?.unfold(item.id);
      }
    } catch (error) { if (this.current(ticket)) this.error = (error as Error).message; }
  }

  @Computed get records(): BackgroundRecord[] {
    const records: BackgroundRecord[] = this.rounds.map((round: BoundRow<BackgroundRound>): BackgroundRecord => {
      let latest = round.value.start;
      for (const item of round.value.items) {
        const stamp = item.ts;
        if (typeof stamp !== 'string' && typeof stamp !== 'number') continue;
        const time = auditTime(stamp);
        if (isMeaningfulTime(time.at) && (!isMeaningfulTime(latest.at) || compareAuditTime(time, latest) > 0)) latest = time;
      }
      return { key: round.key, at: latest.at, nanosWithinMs: latest.nanosWithinMs, round };
    });
    const rounds = this.rounds.map((binding: BoundRow<BackgroundRound>) => binding.value);
    for (const binding of this.eventRows) {
      const event = binding.value, kind = Wire.text(event, 'kind'), time = auditTime(Wire.text(event, 'at'));
      if (kind === 'routed' && Wire.text(Wire.object(event, 'body'), 'from') !== 'assistant' &&
          !activityFeedRound(rounds, kind, time)) continue;
      records.push({ key: binding.key, at: time.at, nanosWithinMs: time.nanosWithinMs, event: binding });
    }
    const sorted = records.sort((left: BackgroundRecord, right: BackgroundRecord): number => {
      const leftTime: AuditTime = isMeaningfulTime(left.at) ? left : { at: 0, nanosWithinMs: 0 };
      const rightTime: AuditTime = isMeaningfulTime(right.at) ? right : { at: 0, nanosWithinMs: 0 };
      const timeOrder = compareAuditTime(rightTime, leftTime);
      if (timeOrder !== 0) return timeOrder;
      if (left.event && right.event) {
        const leftId = Wire.text(left.event.value, 'id'), rightId = Wire.text(right.event.value, 'id');
        if (leftId !== rightId) return rightId < leftId ? -1 : 1;
      }
      return 0;
    });

    const coalesced: BackgroundRecord[] = [];
    let i = 0;
    while (i < sorted.length) {
      const first = sorted[i];
      if (first.round && first.round.value.internalCardReviewSource) {
        const group: BackgroundRecord[] = [first];
        let j = i + 1;
        while (j < sorted.length) {
          const next = sorted[j];
          if (!next.round || !next.round.value.internalCardReviewSource) break;
          group.push(next);
          j++;
        }
        if (group.length >= 2) {
          const sources: string[] = [];
          const boundRounds: BoundRow<BackgroundRound>[] = [];
          for (const g of group) {
            const r = g.round!;
            boundRounds.push(r);
            const src = r.value.internalCardReviewSource || '';
            if (src) sources.push(src);
          }
          const summary = summarizeInternalReviewGroup(sources, boundRounds.length);
          const summaryText = tr(summary.key)
            .replace('{count}', String(summary.count))
            .replace('{source}', summary.source);
          coalesced.push({
            key: 'review-group:' + first.key,
            at: first.at,
            nanosWithinMs: first.nanosWithinMs,
            reviewGroup: boundRounds,
            reviewSummary: summaryText
          });
          i = j;
          continue;
        }
      }
      coalesced.push(first);
      i++;
    }
    return coalesced;
  }

  private auditWhen(at: string | number): string {
    const locale = this.model.language && this.model.language !== 'default' ? this.model.language : i18n.System.getSystemLanguage();
    return phoneWhenText(at, Date.now(), locale);
  }

  @Builder auditRecord(item: Record<string, Object>, at: number) {
    Column({ space: Tokens.spaceXs }) {
      Text(auditTitle(item))
        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontColor(Colors.ink)
      if (auditSummary(item)) {
        Text(auditSummary(item)).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink)
      }
      if (this.auditWhen(at)) {
        Text(this.auditWhen(at)).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
      }
      if (['task', 'routed', 'answered'].includes(Wire.text(item, 'kind'))) {
        this.disclosure(tr('w44c_event_details'), 'event-details:' + Wire.text(item, 'id'), 'activity.event.details.' + Wire.text(item, 'id'))
        if (this.opened.includes('event-details:' + Wire.text(item, 'id'))) this.feedRow(item)
      } else if (Wire.text(item, 'kind') === 'review' && reviewLines(Wire.object(item, 'body')).length) {
        this.disclosure(tr('w44c_event_details'), 'event-details:' + Wire.text(item, 'id'), 'activity.event.details.' + Wire.text(item, 'id'))
        if (this.opened.includes('event-details:' + Wire.text(item, 'id'))) {
          ForEach(reviewLines(Wire.object(item, 'body')), (line: string) => {
            Text(line).width('100%').textAlign(TextAlign.Start)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.ink)
          }, (_line: string, index: number): string => String(index))
        }
      }
    }.width('100%').padding(Tokens.inset).alignItems(HorizontalAlign.Start)
      .backgroundColor(Colors.surface).borderRadius(Tokens.radiusCard)
  }

  private transcriptLabel(item: TranscriptItem): string {
    if (item.kind !== 'tool_use') return item.text || '';
    const input = Wire.object(Wire.record(item as Object), 'tool_input');
    return Wire.text(input, 'description') || Wire.text(input, 'text') || String(item.tool_name || '');
  }

  private changeFold(item: TranscriptItem): void {
    if (isServerBackgroundFold(item)) { void this.expandBackgroundFold(item); return; }
    const ticket = this.ticket;
    this.transcript?.unfold(item.id).catch((error: Error): void => { if (this.current(ticket)) this.error = error.message; });
  }

  // Server scope="background" placeholders use the on-demand `from_seq..through_seq&fold_work=1`
  // path and stay in session memory keyed by fold id (never the persistent history cache). Repeated
  // taps continue a `more === true` page.
  private async expandBackgroundFold(item: TranscriptItem): Promise<void> {
    const ticket = this.ticket;
    try {
      const expansion = await this.transcript?.expandBackgroundFold(item.id);
      if (!this.current(ticket) || !expansion) return;
      const next = new Map(this.backgroundExpansions);
      next.set(item.id, expansion.items.slice());
      this.backgroundExpansions = next;
    } catch (error) { if (this.current(ticket)) this.error = (error as Error).message; }
  }

  private backgroundExpansionItems(foldId: string): TranscriptItem[] {
    return this.backgroundExpansions.get(foldId) ?? [];
  }

  private task(item: Record<string, Object>): ResourceRow | undefined {
    const id = Wire.text(item, 'ref');
    const owner = this.row.manager || this.model.profile.manager;
    return this.taskRows.find((row: ResourceRow) => row.id === id && (!row.manager || row.manager === owner) &&
      (!row.group || row.group === this.row.group || row.group === this.model.profile.id));
  }

  private taskTitle(item: Record<string, Object>): string {
    return this.task(item)?.title || Wire.text(Wire.object(item, 'body'), 'title') || tr('activity_task');
  }

  private agents(item: Record<string, Object>): TodoWorkspaceAgent[] {
    const raw = this.task(item)?.data();
    if (!raw) return [];
    const agents = Wire.rows(raw, 'agents').map((agent: Record<string, Object>) => new TodoWorkspaceAgent(agent))
      .filter((agent: TodoWorkspaceAgent) => agent.machineId && agent.sessionId && !agent.startError);
    if (!agents.length) return [];
    // The hub can later attach another Agent. Only the Agents linked together at this handoff belong on its card.
    const times = agents.map((agent: TodoWorkspaceAgent) => Date.parse(agent.linkedAt));
    if (times.some((at: number) => !Number.isFinite(at))) return agents.filter((_agent: TodoWorkspaceAgent, i: number) => !Number.isFinite(times[i]));
    const first = Math.min(...times);
    return agents.filter((_agent: TodoWorkspaceAgent, i: number) => times[i] - first <= 120000);
  }

  private listed(agent: TodoWorkspaceAgent): ResourceRow | undefined {
    const owner = this.row.manager || this.model.profile.manager;
    return this.model.sessions.find((session: ResourceRow) => session.manager === owner &&
      session.machine === agent.machineId && (session.session || session.id) === agent.sessionId);
  }

  private follow(item: Record<string, Object>, agent?: TodoWorkspaceAgent): void {
    const task = this.task(item);
    if (!this.current(this.ticket) || !task) return;
    if (!agent) {
      this.detailTask = task; this.detailTitle = task.title; this.taskSheet = true;
      return;
    }
    const current = this.agents(item).find((row: TodoWorkspaceAgent) =>
      row.machineId === agent.machineId && row.sessionId === agent.sessionId);
    if (!current) return;
    const existing = this.listed(current);
    if (existing) { this.onOpen(existing); return; }
    const row = new ResourceRow(current.sessionId, current.title || task.title, 'session');
    row.machine = current.machineId; row.session = current.sessionId; row.manager = task.manager || this.model.profile.manager;
    row.group = task.group || this.row.group; row.path = current.cwd; row.raw = current.raw;
    this.onOpen(row);
  }

  private titleFor(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    return (agent ? this.listed(agent)?.title.trim() || agent.title.trim() : '') || this.taskTitle(item);
  }

  private badge(item: Record<string, Object>): string {
    const wake = Wire.text(Wire.object(item, 'body'), 'wake');
    return tr('activity_handoff_' + (['active', 'resumed', 'continuation'].includes(wake) ? wake : 'new'));
  }

  private prerequisiteCopy(): HandoffPrerequisiteCopy {
    return {
      waitingStatus: tr('activity_waiting_prerequisites'),
      waitingForTemplate: tr('activity_waiting_for_prerequisites'),
      waitingForMoreTemplate: tr('activity_waiting_for_prerequisites_more'),
      listSeparator: tr('activity_list_separator')
    };
  }

  private prerequisiteState(item: Record<string, Object>, agent?: TodoWorkspaceAgent): HandoffPrerequisiteResult {
    const empty: HandoffPrerequisiteResult = {
      hadPrerequisites: false,
      waiting: false,
      titles: [],
      statusText: '',
      detailLine: ''
    };
    if (agent) return empty;
    const task = this.task(item);
    if (!task) return empty;
    const todo = new TodoWorkspaceItem(task.data(), task.manager);
    if (todo.startError || todo.doneAt || todo.cancelledAt) return empty;
    const owner = this.row.manager || this.model.profile.manager;
    const loaded: PrerequisiteTodoInput[] = [];
    const seen = new Set<string>();
    const addRows = (rows: readonly ResourceRow[]): void => {
      for (const row of rows) {
        if (!row.id || seen.has(row.id)) continue;
        if (row.manager && row.manager !== owner) continue;
        if (row.group && row.group !== this.row.group && row.group !== this.model.profile.id) continue;
        const parsed = parsePrerequisiteTodoRaw(row.data());
        if (parsed) {
          seen.add(row.id);
          loaded.push(parsed);
        }
      }
    };
    addRows(this.taskRows);
    addRows(this.model.todos);
    return resolveHandoffPrerequisites(todo, undefined, [], loaded, this.prerequisiteCopy());
  }

  private status(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    const task = this.task(item);
    if (!task) return tr('activity_task_gone');
    const todo = new TodoWorkspaceItem(task.data(), task.manager);
    if (todo.startError) return tr('activity_start_failed');
    if (!agent) {
      if (todo.doneAt || todo.cancelledAt) return tr('activity_closed');
      const prereq = this.prerequisiteState(item, agent);
      if (prereq.waiting) return prereq.statusText;
      return tr('activity_starting_agent');
    }
    const stage = todoWorkspaceStatus(todo, this.model.sessions);
    const session = this.listed(agent);
    if (!session || Wire.bool(session.data(), 'starting')) return tr('activity_starting');
    return tr(['needs_you', 'working'].includes(stage) ? stage : 'todo_state_' + stage);
  }

  private activityTime(agent: TodoWorkspaceAgent): string {
    const row = this.listed(agent);
    const data = row?.data() || {};
    const at = Wire.text(data, 'activity_at') || Wire.text(data, 'updated_at');
    return this.auditWhen(at) || tr('activity_no_motion');
  }

  private isActiveDispatchStage(item: Record<string, Object>): boolean {
    const task = this.task(item);
    if (!task) return false;
    const todo = new TodoWorkspaceItem(task.data(), task.manager);
    if (todo.doneAt) return false;
    const stage = todoWorkspaceStatus(todo, this.model.sessions);
    return stage !== 'done' && stage !== 'cancelled';
  }

  private dispatchStallPresentation(item: Record<string, Object>, agent?: TodoWorkspaceAgent): BackgroundStallPresentation | undefined {
    if (!agent || !this.isActiveDispatchStage(item)) return undefined;
    const row = this.listed(agent);
    if (!row) return undefined;
    const pres = resolveBackgroundStallPresentation(row.data(), this.stallTickNow);
    if (!pres.stalled && !pres.activeElapsed) return undefined;
    return pres;
  }

  private dispatchStallText(item: Record<string, Object>, agent?: TodoWorkspaceAgent): string {
    const pres = this.dispatchStallPresentation(item, agent);
    if (!pres) return '';
    if (pres.stalled && pres.quiet) {
      return tr(pres.quiet.key).replace('{n}', String(pres.quiet.value));
    }
    return pres.activeElapsed;
  }

  @Builder disclosure(label: string, key: string, identity: string) {
    Disclosure({
      open: this.opened.includes(key),
      label: label,
      tint: Colors.secondary,
      compact: false,
      fullWidth: true,
      viewId: identity,
      onToggle: () => this.toggle(key)
    })
  }

  private unifiedSummaryLabel(): string {
    const summary = this.unifiedSummary;
    if (!summary || summary.total <= 0) return tr('activity_record');
    return tr('bg_unified_summary').replace('{count}', String(summary.total));
  }

  // One compact coalesced row for every heterogeneous background contribution in the loaded tail.
  // Expanding it reveals the ordered category tally; the individual audit records remain below.
  @Builder unifiedSummaryRow() {
    if (this.unifiedSummary && this.unifiedSummary.total > 0) {
      Column({ space: 8 }) {
        this.disclosure(this.unifiedSummaryLabel(), 'unified-background', 'unified-background-summary')
        if (this.opened.includes('unified-background')) {
          Column({ space: 6 }) {
            ForEach(this.unifiedSummary.categories.slice(), (category: UnifiedCategoryView) => {
              Row() {
                Text(tr(category.labelKey))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary).layoutWeight(1)
                Text(String(category.count))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals).fontColor(Colors.activity)
              }.width('100%')
            }, (category: UnifiedCategoryView) => category.kind)
          }.width('100%').padding({ left: Tokens.spaceM, right: Tokens.spaceM }).alignItems(HorizontalAlign.Start)
        }
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
  }

  // Server `scope="background"` folds that replaced every loose round between owner messages have
  // no activity row (`splitBackgroundRounds` parks them in the timeline). Render their lazy-expand
  // entry here with the drawer's governed Disclosure primitive (the same one every other expandable
  // row uses) so the on-demand range loader stays reachable in that common top-level case (#35940).
  @Builder standaloneServerFoldRows() {
    ForEach(this.standaloneServerFolds, (fold: TranscriptItem) => {
      Column({ space: 4 }) {
        Disclosure({
          open: this.backgroundExpansionItems(fold.id).length > 0,
          label: tr('activity_expand'),
          tint: Colors.secondary,
          compact: false,
          fullWidth: true,
          viewId: 'activity.fold.' + fold.id,
          onToggle: (): void => this.changeFold(fold)
        })
        ForEach(this.backgroundExpansionItems(fold.id), (expanded: TranscriptItem) => {
          if (this.transcriptLabel(expanded)) {
            Text(this.transcriptLabel(expanded)).width('100%')
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.ink).textAlign(TextAlign.Start)
          }
        }, (expanded: TranscriptItem) => expanded.id)
      }.width('100%').alignItems(HorizontalAlign.Start)
    }, (fold: TranscriptItem) => fold.id)
  }

  @Builder dispatch(item: Record<string, Object>, agent?: TodoWorkspaceAgent, disambiguate: boolean = false) {
    Button({ type: ButtonType.Normal }) {
      Row({ space: 12 }) {
        Stack({ alignContent: Alignment.Center }) {
          PhoneOutlineIcon({name:'dispatchToAgent',color:Colors.ink})
        }.width(32).height(32).backgroundColor($r('app.color.activity_icon_well')).borderRadius(16).accessibilityLevel('no')
        Column({ space: 4 }) {
          Row({ space: 6 }) {
            Text(this.titleFor(item, agent))
              .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
            if (!this.prerequisiteState(item, agent).waiting) {
              Text(this.badge(item))
                .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('badge'))
                .maxFontScale(Tokens.typeMaxScale('badge'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Wire.text(Wire.object(item, 'body'), 'wake') === 'active' ? Colors.ink : Colors.surface)
                .backgroundColor(Wire.text(Wire.object(item, 'body'), 'wake') === 'active' ? Color.Transparent : Colors.ink)
                .padding({ left: 6, right: 6, top: 1, bottom: 1 }).border({ width: 0.5, color: Colors.ink, radius: 10 }).maxLines(1).id('dispatch.badge')
            }
          }.width('100%')
          Row({ space: 4 }) {
            if (agent) {
              Text(this.activityTime(agent) + ' ·')
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontFeature(Tokens.tabularNumerals)
                .fontColor(Colors.tertiary).maxLines(1)
              WorkingArcSpinner({ diameter: 12, tint: Colors.workingMark, surface: Color.Transparent, showCoreDot: false })
            }
            Text(this.status(item, agent))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary).maxLines(2)
          }
          if (this.prerequisiteState(item, agent).detailLine) {
            Text(this.prerequisiteState(item, agent).detailLine)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .id('dispatch.prerequisites.' + Wire.text(item, 'ref'))
          }
          if (this.dispatchStallText(item, agent)) {
            Text(this.dispatchStallText(item, agent))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(this.dispatchStallPresentation(item, agent)?.stalled ? Colors.working : Colors.secondary)
              .maxLines(1)
              .id('dispatch.stall.' + Wire.text(item, 'ref'))
          }
        }.alignItems(HorizontalAlign.Start).layoutWeight(1)
        if (this.task(item)) { SymbolGlyph($r('sys.symbol.arrow_up_right')).fontSize('13vp').fontColor([Colors.secondary]).accessibilityLevel('no') }
      }.width('100%').padding(12).constraintSize({ minHeight: 64 })
    }.width('100%').padding(0).backgroundColor(Colors.styleCard || $r('app.color.activity_task_card')).border({ width: 0.5, color: $r('app.color.activity_card_edge'), radius: 15 })
      .accessibilityText([this.titleFor(item, agent), this.status(item, agent), this.prerequisiteState(item, agent).detailLine]
        .filter((part: string): boolean => !!part).join(' · '))
      .enabled(!!this.task(item)).onClick(() => this.follow(item, agent))
      .id('dispatch.task.' + Wire.text(item, 'ref') + (disambiguate && agent ? '.' + agent.sessionId : ''))
  }

  @Builder answered(item: Record<string, Object>) {
    Column({ space: 6 }) {
      Button({ type: ButtonType.Capsule }) {
        Row({ space: 6 }) {
          DisclosureChevron({ open: this.opened.includes(Wire.text(item, 'id')), tint: Colors.secondary, chevronSize: '10vp' })
          SymbolGlyph(Symbols.check).fontSize('12vp').fontColor([Colors.secondary])
          Text(this.taskTitle(item) + ' · ' + (Wire.text(Wire.object(item, 'body'), 'answer') || tr('activity_answered')))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
        }.padding({ left: 11, right: 11, top: 5, bottom: 5 }).constraintSize({ minHeight: 28 })
      }.padding(0).backgroundColor($r('app.color.activity_answer_chip')).constraintSize({ maxWidth: '100%' })
        .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
        .accessibilityText(this.taskTitle(item) + ' · ' + tr('activity_answered'))
        .accessibilitySelected(this.opened.includes(Wire.text(item,'id'))).onClick(() => this.toggle(Wire.text(item, 'id')))
        .id('answered-line.' + Wire.text(item, 'id'))
      if (this.opened.includes(Wire.text(item, 'id'))) {
        Column({ space: 6 }) {
          Text(Wire.text(Wire.object(item, 'body'), 'question')).fontColor(Colors.ink)
            .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontWeight(FontWeight.Medium)
          Text(Wire.text(Wire.object(item, 'body'), 'answer')).fontColor(Colors.secondary)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
          if (Wire.text(Wire.object(item, 'body'), 'reason')) {
            Text(Wire.text(Wire.object(item, 'body'), 'reason')).fontColor(Colors.secondary)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
          }
        }.width('100%').padding(12).alignItems(HorizontalAlign.Start).backgroundColor($r('app.color.activity_answer_chip')).borderRadius(14)
          .id('answered-detail.' + Wire.text(item, 'id'))
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder routed(item: Record<string, Object>) {
    Column({ space: 4 }) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: 4 }) {
          Text(Wire.text(Wire.object(item, 'body'), 'from') === 'assistant' ? 'Persona →' : tr('activity_me') + ' →')
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
          Text('@' + this.taskTitle(item))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.padding(0).backgroundColor(Color.Transparent)
        .constraintSize({ minHeight: Tokens.controlBar })
        .accessibilityText(this.taskTitle(item)).enabled(!!this.task(item)).onClick(() => this.follow(item))
        .id('activity.routed.task.' + Wire.text(item, 'id'))
      Text(Wire.text(Wire.object(item, 'body'), 'text')).width('100%').textAlign(TextAlign.Start)
        .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .fontColor(Colors.ink).padding({ left: 16, right: 16, top: 12, bottom: 12 }).backgroundColor($r('app.color.activity_exchange_fill')).borderRadius(17)
        .id('exchange.text.' + Wire.text(item, 'id'))
    }.width('100%').padding({ right: 32 }).alignItems(HorizontalAlign.Start).id('exchange.routed.' + Wire.text(item, 'id'))
  }

  @Builder feedRow(item: Record<string, Object>) {
    if (Wire.text(item, 'kind') === 'task') {
      if (this.agents(item).length) {
        Column({ space: 8 }) {
          ForEach(this.agents(item), (agent: TodoWorkspaceAgent) => { this.dispatch(item, agent, this.agents(item).length > 1) },
            (agent: TodoWorkspaceAgent) => agent.machineId + ':' + agent.sessionId)
        }.width('100%')
      } else { this.dispatch(item) }
    } else if (Wire.text(item, 'kind') === 'routed') { this.routed(item) }
    else if (Wire.text(item, 'kind') === 'answered') { this.answered(item) }
  }

  private recordOutcome(round: BackgroundRound): string {
    const summary = round.summary;
    if (!summary) return '';
    const label = verdictLabel(summary.verdict || '', summary.round || 0);
    return label ? label + ' · ' + summary.text : summary.text;
  }

  private recordLabel(round: BackgroundRound): string {
    const outcome = this.recordOutcome(round);
    if (!outcome) return round.sourceTitle || tr('activity_record');
    const source = round.sourceTitle || (round.sourceKind === 'notice' ? tr('activity_task_notice') : '');
    const label = round.sourceKind === 'supervision'
      ? '@' + (source || tr('chat_forward_source_supervision')).replace(/^@/, '') : source;
    return label ? label + ' · ' + outcome : outcome;
  }

  @Builder reviewGroupRecord(record: BackgroundRecord) {
    Column({ space: 12 }) {
      this.disclosure(record.reviewSummary || '', record.key, 'internal-review-group')
      if (this.auditWhen(record.at)) {
        Text(this.auditWhen(record.at)).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
      }
      if (this.opened.includes(record.key) && record.reviewGroup) {
        Column({ space: 12 }) {
          ForEach(record.reviewGroup, (binding: BoundRow<BackgroundRound>) => {
            this.activity(binding, record.at)
          }, (binding: BoundRow<BackgroundRound>) => binding.key)
        }.width('100%').padding({ left: Tokens.spaceM }).alignItems(HorizontalAlign.Start)
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder activity(binding: BoundRow<BackgroundRound>, at: number) {
    Column({ space: 16 }) {
      if (binding.value.supervisionActivity && this.rolesEnabled()) {
        SupervisionRoleActivity({
          activity: binding.value.supervisionActivity!, model: this.model, row: this.row, identity: binding.value.id,
          outcome: this.recordOutcome(binding.value), open: this.opened.includes(binding.value.id),
          onToggle: (): void => this.toggle(binding.value.id),
          onLink: (address: string): void => {
            if (!this.current(this.ticket) || !this.rolesEnabled()) return;
            const owner = this.row.manager || this.model.profile.manager;
            const navigation = resolveChatEntityNavigation(address, this.model, owner);
            if (navigation.row) this.onOpen(navigation.row);
            else if (this.onScopedLink) this.onScopedLink(address, owner);
            else this.onLink(address);
          }
        })
      } else {
        this.disclosure(this.recordLabel(binding.value), binding.value.id, 'supervision-record')
      }
      if (this.auditWhen(at)) {
        Text(this.auditWhen(at)).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
      }
      if (this.opened.includes(binding.value.id)) {
        if (!binding.value.supervisionActivity || !this.rolesEnabled()) {
          Column({ space: 6 }) {
            Text(tr('activity_input'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
            Text(binding.value.items[0].text || '').width('100%')
              .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyReading'))
              .maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .fontColor(Colors.ink)
          }.width('100%').padding(12).alignItems(HorizontalAlign.Start).backgroundColor($r('app.color.activity_answer_chip')).borderRadius(14).id('supervision-input')
        }
        this.disclosure(tr('work_summary'), 'work:' + binding.value.id, 'work-head')
        if (this.opened.includes('work:' + binding.value.id)) {
          ForEach(binding.value.items.slice(1), (item: TranscriptItem) => {
            if (item.kind === 'fold') {
              Column({ space: 4 }) {
                Button(tr('activity_expand'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .accessibilityText(tr('activity_expand')).onClick(() => this.changeFold(item)).id('activity.fold.' + item.id)
                if (isServerBackgroundFold(item)) {
                  ForEach(this.backgroundExpansionItems(item.id), (expanded: TranscriptItem) => {
                    if (this.transcriptLabel(expanded)) {
                      Text(this.transcriptLabel(expanded)).width('100%')
                        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('secondary'))
                        .maxFontScale(Tokens.typeMaxScale('secondary'))
                        .fontColor(Colors.ink).textAlign(TextAlign.Start)
                    }
                  }, (expanded: TranscriptItem) => expanded.id)
                }
              }.width('100%').alignItems(HorizontalAlign.Start)
            } else if (this.transcriptLabel(item)) {
              Text(this.transcriptLabel(item)).width('100%')
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.ink).textAlign(TextAlign.Start)
            }
          }, (item: TranscriptItem) => item.id)
        }
      }

    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder taskDetail() {
    if (this.detailTask) {
      Column() {
        PersonaSheetHeader({
          title: this.detailTitle,
          closeIdentity: 'activity.task.close',
          onClose: () => { this.taskSheet = false; }
        })
        TodoWorkspacePage({ model: this.model, placementFormFactor: this.placementFormFactor, row: this.detailTask, list: false, visible: this.taskSheet,
          onTitle: (title: string) => { this.detailTitle = title; },
          onOpen: (row: ResourceRow) => { this.taskSheet = false; this.onOpen(row); },
          onOpenResource: (row: ResourceRow) => { this.taskSheet = false; this.onOpen(row); },
          onLink: (address: string) => this.onLink(address),
          onScopedLink: (address: string, manager: string) => { if (this.onScopedLink) { this.onScopedLink(address, manager); } else { this.onLink(address); } },
          onCreateAgent: (row: ResourceRow) => { this.taskSheet = false; this.onCreateAgent(row); } })
      }.width('100%').height('100%').backgroundColor(Colors.sheetBackground).id('activity.task.page')
    }
  }

  build() {
    Column() {
      Row().width(60).height(4).borderRadius(2).backgroundColor($r('app.color.activity_grabber')).margin({ top: 5, bottom: 4 }).accessibilityLevel('no')
      PersonaSheetHeader({
        title: tr('background_activity'),
        subtitle: this.unseenCount() > 0 && !this.model.demo
          ? tr('background_activity_unseen_badge').replace('{count}', String(this.unseenCount()))
          : '',
        closeIdentity: 'activity.close',
        trailingLabel: this.unseenCount() > 0 && !this.model.demo
          ? (this.markingSeen ? tr('sending') : tr('background_activity_mark_seen'))
          : '',
        trailingIdentity: 'activity.mark_seen',
        onClose: () => this.onClose(),
        onTrailing: () => this.markAllSeen()
      })
      if (this.markSeenError) {
        Text(trError(this.markSeenError))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).padding(12)
      }
      if (this.error) {
        Text(trError(this.error))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).padding(12)
        Button(tr('retry'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .accessibilityText(tr('retry')).onClick(() => this.load()).id('activity.retry')
      }
      if (!this.records.length && this.busy) {
        Blank()
        LoadingProgress().width(32).height(32)
        Blank()
      } else if (!this.records.length && !this.more && !this.cursor && !this.error) {
        Blank()
        SymbolGlyph($r('sys.symbol.clock')).fontSize('38vp').fontColor([Colors.secondary])
        Text(tr('activity_empty'))
          .fontSize(Tokens.typeSize('pageTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('pageTitle'))
          .maxFontScale(Tokens.typeMaxScale('pageTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).margin({ top: 10 })
        Text(tr('activity_empty_detail'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).margin({ top: 6 }).id('background-activity-empty')
        Blank()
      } else {
        List({ space: 16 }) {
          if (this.unifiedSummary && this.unifiedSummary.total > 0) {
            ListItem() {
              this.unifiedSummaryRow()
            }
          }
          if (this.standaloneServerFolds.length > 0) {
            ListItem() {
              this.standaloneServerFoldRows()
            }
          }
          Repeat<BackgroundRecord>(this.records)
            .each((row: RepeatItem<BackgroundRecord>) => {
              ListItem() {
                if (row.item.reviewGroup) this.reviewGroupRecord(row.item)
                else if (row.item.round) this.activity(row.item.round, row.item.at)
                else if (row.item.event) this.auditRecord(row.item.event.value, row.item.at)
              }
            })
            .template('review', (row: RepeatItem<BackgroundRecord>) => {
              ListItem() {
                if (row.item.reviewGroup) this.reviewGroupRecord(row.item)
              }
            })
            .template('round', (row: RepeatItem<BackgroundRecord>) => {
              ListItem() {
                if (row.item.round) this.activity(row.item.round, row.item.at)
              }
            })
            .template('audit', (row: RepeatItem<BackgroundRecord>) => {
              ListItem() {
                if (row.item.event) this.auditRecord(row.item.event.value, row.item.at)
              }
            })
            .templateId((record: BackgroundRecord): string =>
              record.reviewGroup ? 'review' : (record.round ? 'round' : 'audit'))
            .key((record: BackgroundRecord): string => record.key)
            .virtualScroll({
              totalCount: this.records.length,
              reusable: false
            })
          if (this.more || this.cursor) {
            ListItem() {
              Button(tr('load_more'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .accessibilityText(tr('load_more')).enabled(!this.busy).onClick(() => this.older()).id('activity.older')
            }
          }
        }.width('100%').layoutWeight(1).scrollBar(BarState.Off)
          .edgeEffect(EdgeEffect.Spring, { alwaysEnabled: true })
          .padding({ left: 16, right: 16, top: 12, bottom: 82 })
          .cachedCount(this.model.listCachedCount('background_activity', this.env.activePaneCount))
          .id('activity.scroll')
      }
    }.width('100%').height('100%').backgroundColor(Colors.stylePage || $r('app.color.activity_sheet_fill')).id('background-activity-page')
      .bindSheet($$this.taskSheet, this.taskDetail(), { height: SheetSize.LARGE, dragBar: true, showClose: false,
        onDisappear: () => { this.taskSheet = false; this.detailTask = undefined; } })
  }
}

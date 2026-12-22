import { ConversationRecap } from './ConversationRecap';
import type { AgentReadingHeader } from '../models/AgentReadingHeader';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { AgentEventLine } from './AgentEventLine';
import { AgentEventDisplay } from '../core/AgentEvents';
import type { WorkInspectionStep } from '../core/Domain';
import { NextStepCard } from './NextStepCard';
import { ConversationPlanCard } from './ConversationPlanCard';
import type { ConversationPlan } from '../core/ConversationPlan';
import { SessionRevision } from '../models/SessionRevision';
import type { TailDisclosureState } from '../core/RewindEdit';
import { RewoundTailRow } from './BranchHistoryViews';
import { BeautifulSendStatus } from './BeautifulSendStatus';
import { BeautifulSendStatusAccessory } from './BeautifulUI';
import { AssistantCards } from './AssistantCards';
import { DelegatedCard } from './DelegateViews';
import type { DelegatedAnswer } from '../core/DelegateDecisions';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { ClientModel } from '../models/ClientModel';
import { ChatMessage, ResourceRow } from '../models/Wire';
import type { ModelChangePoint } from '../core/EngineSwitch';
import { ModelChangeDivider } from './ModelChangeDivider';
import { refusalDividerReason } from '../core/ModelFallback';
import { CardReplyAttachedList } from './CardReplyNote';
import type { CardReplyPlacementItem } from '../core/CardReplyPlace';
import { PersonaEmptyState } from './PersonaEmptyState';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { Colors } from '../design/Colors';
import type { EdgeScrubMark } from '../core/EdgeScrub';
import { ChatEdgeScrubOverlay } from './ChatEdgeScrubOverlay';
import { NativeHandPreference } from '../platform/NativeHandPreference';
import { ConversationLine, ConversationTranscriptReading } from '../models/ConversationTranscriptReading';

const EMPTY_AGENT_EVENT: AgentEventDisplay = { label: '', title: '', body: '', meta: '', tone: 'normal' };
@ComponentV2
struct ChatSendStatus {
  @Require @Param phase: string;
  @Require @Param reduced: boolean;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local lit: boolean = false;
  build() {
    Row({space:12}) {
      Row({space:4}) {
        ForEach([0,1,2], (index: number): void => {
          Circle().width(7).height(7).fill(Colors.interfaceAccent)
            .opacity(this.reduced ? .35+.325*index : this.lit ? 1 : .35)
            .animation(this.reduced ? undefined : { duration:600, delay:index*110, curve:Curve.EaseInOut, iterations:-1, playMode:PlayMode.Alternate })
        }, (index:number): string => String(index))
      }
      Text(tr('chat_feedback_'+this.phase))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
    }.width('100%').padding({left:Tokens.page,right:Tokens.page,top:2,bottom:3})
      .accessibilityGroup(true).accessibilityText(tr('chat_feedback_'+this.phase)).id('chat.sendFeedback.'+this.phase)
      .onAppear((): void => { this.lit = true; })
  }
}

@ComponentV2
export struct ConversationTranscriptList {
  @Require @Param model: ClientModel;
  @Require @Param feed: AssistantFeedModel;
  @Require @Param reading: ConversationTranscriptReading;
  @Require @Param lines: ConversationLine[];
  @Require @Param environment: NativeEnvironment;
  @Require @Param active: boolean;
  @Require @Param viewingHistory: boolean;
  @Require @Param legacyInterface: boolean;
  @Require @Param photoOpen: boolean;
  @Require @Param revisions: SessionRevision;
  @Require @Param tailDisclosure: TailDisclosureState | null;
  @Require @Param firstUnreadLineId: string;
  @Require @Param sessionIssue: AgentEventDisplay | undefined;
  @Require @Param issueEchoId: string;
  @Require @Param handPref: NativeHandPreference;
  @Require @Param edgeScrubMarks: EdgeScrubMark[];
  @Require @Param readingHeader: AgentReadingHeader | undefined;
  @Require @Param headerOwner: string;
  @Event onOpenCard: (itemId: string, kind: string) => void = (): void => {};
  @Event onOpenResource: (row: ResourceRow) => void = (): void => {};
  @Event onLink: (address: string) => void = (): void => {};
  @Event forwardScopedLink: (address: string, manager: string) => void = (): void => {};
  @Event showWelcome: () => boolean = (): boolean => false;
  @Event isCodexWaiting: () => boolean = (): boolean => false;
  @Event codexWaitingComputer: () => string = (): string => '';
  @Event selectedNextStep: (message: ChatMessage) => string = (): string => '';
  @Event canSendNextStep: () => boolean = (): boolean => false;
  @Event useNextStep: (message: ChatMessage, label: string) => Promise<void> = (): Promise<void> => Promise.resolve();
  @Event dismissNextStep: (message: ChatMessage) => void = (): void => {};
  @Event cardReplyAttached: (lineId: string) => readonly CardReplyPlacementItem[] = (): readonly CardReplyPlacementItem[] => [];
  @Event jumpToEdgeMark: (mark: EdgeScrubMark) => void = (): void => {};
  @Event onPreviewMark: (mark: EdgeScrubMark) => void = (): void => {};
  @Event onPickBranch: () => void = (): void => {};
  @Event onReanswer: (answer: DelegatedAnswer) => void = (): void => {};
  @BuilderParam notice: () => void;
  @BuilderParam welcome: () => void;
  @BuilderParam history: () => void;
  @BuilderParam latest: () => void;
  @BuilderParam unreadSeparatorRow: () => void;
  @BuilderParam message: (entry: RepeatItem<ConversationLine>) => void;
  @BuilderParam questionCard: (entry: RepeatItem<ConversationLine>) => void;
  @BuilderParam workBody: (entry: RepeatItem<ConversationLine>) => void;
  @BuilderParam processHeader: (entry: RepeatItem<ConversationLine>) => void;

  private modelChangeReasonLabel(point: ModelChangePoint): string {
    return refusalDividerReason(
      point.hasRefusal === true,
      point.refusalCategory,
      point.standaloneRefusalOnly === true,
      tr
    );
  }

  private planRunning(plan: ConversationPlan, pinned: boolean = false): boolean {
    if (!this.model.turnWorking()) return false;
    if (!plan.sourceId || pinned) return true;
    const origin = this.model.messages.find((message: ChatMessage): boolean => message.work?.inspectionSteps.some((step: WorkInspectionStep): boolean => step.id === plan.sourceId) === true);
    return origin?.work?.latestExchange === true && origin.work.running;
  }
  private lineTemplateId(line: ConversationLine): string {
    if (this.firstUnreadLineId && line.id === this.firstUnreadLineId) return 'unread_wrapped';
    if (line.modelChange) return 'model_change';
    if (line.processReply) return 'process_reply';
    if (line.message?.nextStep) return 'next_step';
    if (line.plan) return 'plan';
    if (line.continuation) return 'continuation';
    if (line.message?.role === 'recap') return 'recap';
    if (line.message) {
      if (line.message.engineSwitch) return 'message_engine_switch';
      if (line.message.role === 'user') return 'message_user';
      if (line.message.role === 'work' || !!line.message.work) return 'message_work';
      if (!!line.message.event) return 'message_event';
      return 'message';
    }
    if (line.card) return 'card';
    if (line.decision) return 'decision';
    return 'other';
  }

  @Builder transcriptList() {
    List({ scroller: this.reading.scroller }) {
      if (this.model.selected.kind === 'session' && this.model.chatHistoryLoading && !this.model.transcriptHistoryReady &&
        !this.lines.length && !this.model.error && !this.model.itemsPageError) ListItem() {
        Text(tr('loading')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary).padding(Tokens.page).id('chat.history.loading')
      }
      ListItem() { this.notice() }
      if (this.model.selected.kind === 'conversation' || (this.model.selected.kind === 'session' && !this.lines.length &&
        !this.model.chatHistoryLoading && !this.model.error && !this.model.itemsPageError && !this.reading.readingFailed &&
        this.isCodexWaiting())) ListItem() {
        if (this.model.selected.kind === 'conversation') {
          if (this.showWelcome()) {
            this.welcome()
          } else if (!this.viewingHistory) AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow): void => this.onOpenResource(row), dockOnly: true, onOpenCard: (itemId: string, kind: string): void => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow): void => this.onOpenResource(row),
            onOpenTodo: (row: ResourceRow): void => this.onOpenResource(row), onOpenInbox: (row: ResourceRow): void => this.onOpenResource(row), onLink: (address: string): void => this.onLink(address), onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager) })
        } else {
          PersonaEmptyState({
            symbol: $r('sys.symbol.computer'), title: tr('codex_waiting_empty_title').replace('{computer}', (): string => this.codexWaitingComputer()),
            message: tr('codex_waiting_empty_hint'), compact: true, identity: 'chat.codex_waiting'
          })
        }
      }
      ListItem() { this.history() }
      Repeat(this.lines)
        .each((entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (this.firstUnreadLineId && entry.item.id === this.firstUnreadLineId) this.unreadSeparatorRow()
              if (entry.item.modelChange) {
                ModelChangeDivider({
                  rawFrom: entry.item.modelChange!.from,
                  rawTo: entry.item.modelChange!.to,
                  identity: entry.item.id,
                  reason: this.modelChangeReasonLabel(entry.item.modelChange!),
                  standaloneRefusal: entry.item.modelChange!.standaloneRefusalOnly === true
                })
              } else if (entry.item.processReply) this.processHeader(entry)
              else if (entry.item.message?.nextStep) {
                NextStepCard({ proposal: entry.item.message!.nextStep!, selected: this.selectedNextStep(entry.item.message!), choicesEnabled: this.canSendNextStep(),
                  choose: (label: string): void => { void this.useNextStep(entry.item.message!, label); },
                  dismiss: (): void => this.dismissNextStep(entry.item.message!) })
              } else if (entry.item.plan) {
                ConversationPlanCard({ plan: entry.item.plan!, scope: entry.item.id, active: this.active, running: this.planRunning(entry.item.plan!, entry.item.planPinned),
                  note: entry.item.planPinned ? tr('plan_before_last_message') : '',
                  onExpansion: (open: boolean): void => this.reading.setPlanReading(entry.item.id, open),
                  hold: (change: () => void): void => this.reading.holdWorkReading(change),
                  read: (plan: ConversationPlan, valid: () => boolean): Promise<ConversationPlan | undefined> => this.model.readPlanDetails(plan, valid) })
              } else if (entry.item.continuation) {
                Column() { this.workBody(entry) }.width('100%').padding({left:Tokens.page,right:Tokens.page})
              } else if (entry.item.message?.role === 'recap') {
                ConversationRecap({ model:this.model, message:entry.item.message!, active:this.active,
                  onSheetChange:(shown:boolean): void => this.readingHeader?.overlay(this.headerOwner,'recap',shown), onLink:(address:string): void => this.onLink(address) })
              } else if (entry.item.message) {
                this.message(entry)
              }
              else if (entry.item.card) {
                AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow): void => this.onOpenResource(row), item: entry.item.card, onOpenCard: (itemId: string, kind: string): void => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow): void => this.onOpenResource(row),
                  onOpenTodo: (row: ResourceRow): void => this.onOpenResource(row), onOpenInbox: (row: ResourceRow): void => this.onOpenResource(row), onLink: (address: string): void => this.onLink(address), onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager) })
                if (this.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.cardReplyAttached(entry.item.id), cardId: entry.item.id })
              }
              else if (entry.item.decision) this.questionCard(entry)
            }.width('100%')
          }.padding({ left: entry.item.message && !entry.item.message.nextStep ? 0 : Tokens.page, right: entry.item.message && !entry.item.message.nextStep ? 0 : Tokens.page }).margin({bottom:entry.item.processReply || entry.item.joinsNext ? 0 : Tokens.fine}).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        })
        .template('message', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              this.message(entry)
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 8 })
        .template('message_user', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              this.message(entry)
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 6 })
        .template('message_work', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              this.message(entry)
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 6 })
        .template('message_event', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              this.message(entry)
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 3 })
        .template('message_engine_switch', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              this.message(entry)
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .template('continuation', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              Column() { this.workBody(entry) }.width('100%').padding({ left: Tokens.page, right: Tokens.page })
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 4 })
        .template('process_reply', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.processReply) this.processHeader(entry)
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: 0 }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 4 })
        .template('plan', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.plan) {
                ConversationPlanCard({ plan: entry.item.plan!, scope: entry.item.id, active: this.active, running: this.planRunning(entry.item.plan!, entry.item.planPinned),
                  note: entry.item.planPinned ? tr('plan_before_last_message') : '',
                  onExpansion: (open: boolean): void => this.reading.setPlanReading(entry.item.id, open),
                  hold: (change: () => void): void => this.reading.holdWorkReading(change),
                  read: (plan: ConversationPlan, valid: () => boolean): Promise<ConversationPlan | undefined> => this.model.readPlanDetails(plan, valid) })
              }
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .template('next_step', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.message?.nextStep) {
                NextStepCard({ proposal: entry.item.message!.nextStep!, selected: this.selectedNextStep(entry.item.message!), choicesEnabled: this.canSendNextStep(),
                  choose: (label: string): void => { void this.useNextStep(entry.item.message!, label); },
                  dismiss: (): void => this.dismissNextStep(entry.item.message!) })
              }
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .template('recap', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.message) {
                ConversationRecap({ model: this.model, message: entry.item.message!, active: this.active,
                  onSheetChange: (shown: boolean): void => this.readingHeader?.overlay(this.headerOwner, 'recap', shown), onLink: (address: string): void => this.onLink(address) })
              }
            }.width('100%')
          }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .template('card', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.card) AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow): void => this.onOpenResource(row), item: entry.item.card, onOpenCard: (itemId: string, kind: string): void => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow): void => this.onOpenResource(row),
                onOpenTodo: (row: ResourceRow): void => this.onOpenResource(row), onOpenInbox: (row: ResourceRow): void => this.onOpenResource(row), onLink: (address: string): void => this.onLink(address), onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager) })
              if (this.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.cardReplyAttached(entry.item.id), cardId: entry.item.id })
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 4 })
        .template('decision', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.decision) this.questionCard(entry)
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .template('model_change', (entry: RepeatItem<ConversationLine>): void => {
          ListItem() {
            Column() {
              if (entry.item.modelChange) {
                ModelChangeDivider({
                  rawFrom: entry.item.modelChange!.from,
                  rawTo: entry.item.modelChange!.to,
                  identity: entry.item.id,
                  reason: this.modelChangeReasonLabel(entry.item.modelChange!),
                  standaloneRefusal: entry.item.modelChange!.standaloneRefusalOnly === true
                })
              }
            }.width('100%')
          }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
            .onSizeChange((): void => this.reading.followReading())
        }, { cachedCount: 2 })
        .templateId((line: ConversationLine): string => this.lineTemplateId(line))
        .key((line: ConversationLine): string => line.id)
        .virtualScroll({
          totalCount: this.lines.length,
          reusable: true,
          memoryOptimizationStrategy: RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION
        })
      if (!this.viewingHistory && this.tailDisclosure !== null && this.tailDisclosure.count > 0) ListItem() {
        RewoundTailRow({
          count: this.tailDisclosure?.count ?? 0,
          enabledState: !this.revisions.branchLoading && this.revisions.editState === 'idle',
          rowId: 'chat.branch.tail_disclosure',
          onOpen: (): void => {
            if (this.model.tailBranches.length > 1) {
              this.onPickBranch();
            } else {
              const firstBranchId = this.tailDisclosure?.branch_ids?.[0];
              if (firstBranchId) void this.revisions.openTailBranch(firstBranchId);
            }
          }
        })
      }
      if (this.active && !this.viewingHistory && this.model.sendFeedbackPhase()) ListItem() {
        Row({ space: 0 }) {
          Column() {
            if (this.model.style === 'beautiful') BeautifulSendStatus({phase:this.model.sendFeedbackPhase(),workHeader:this.model.sendFeedbackWorkHeader()})
            else ChatSendStatus({phase:this.model.sendFeedbackPhase(),reduced:this.environment.reduceMotion})
          }.layoutWeight(1)
          if (this.model.style === 'beautiful') {
            BeautifulSendStatusAccessory({
              workHeader: this.model.sendFeedbackWorkHeader(),
              showLoader: this.model.sendFeedbackPhase() !== 'queued',
              startedAt: this.model.sendFeedbackStartedAt(),
              active: this.active
            })
          }
        }.width('100%').alignItems(VerticalAlign.Center)
      }
      if (!this.viewingHistory && this.model.delegatedForSelected().length > 0) {
        ForEach(this.model.delegatedForSelected(), (answer: DelegatedAnswer): void => {
          ListItem() {
            DelegatedCard({
              answer: answer,
              reanswered: this.model.reansweredFor(answer.id),
              onChangeAnswer: (): void => this.onReanswer(answer),
              onDismiss: (): void => { this.model.dropDelegated(answer.id); },
              onLink: (address: string): void => this.onLink(address), onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager)
            }).padding({ left: Tokens.page, right: Tokens.page, top: 4, bottom: 4 })
          }.id('chat.delegated.' + answer.interactionId)
        }, (answer: DelegatedAnswer): string => answer.id + ':' + String(this.model.delegatedRevision))
      }
      if (!this.viewingHistory && this.sessionIssue && !this.issueEchoId) ListItem() {
        AgentEventLine({ event: this.sessionIssue ?? EMPTY_AGENT_EVENT, identity: this.model.target() + (this.sessionIssue?.label ?? '') })
      }.padding({ left: Tokens.page, right: Tokens.page }).id('chat.turn.issue')
    }.cachedCount(this.model.listCachedCount('transcript', this.environment.activePaneCount)).contentEndOffset(this.reading.transcriptEndInset()).width('100%').height('100%').id('chat.transcript')
      .onAreaChange((_old: Area, area: Area): void => this.reading.transcriptViewportChanged(Number(area.height)))
      .maintainVisibleContentPosition(!this.reading.atEnd || this.photoOpen)
      .onScrollStart((): void => this.reading.startScroll())
      .onWillScroll((offset: number, _state: ScrollState, source: ScrollSource): void => { this.reading.userScroll(offset, source); this.reading.pullHistory(offset); })
      .onReachStart((): void => this.reading.reachedEarliest())
      .onScrollIndex((start: number, end: number): void => this.reading.visibleRangeChanged(start, end))
      .onDidScroll((): void => this.reading.sampleDragAnchor())
      .onReachEnd((): void => this.reading.reachedLatest())
      .onScrollStop((): void => this.reading.finishScroll())
  }

  @Builder readingContent() {
    Stack({ alignContent: this.handPref.effectiveSide === 'left' ? Alignment.BottomStart : Alignment.BottomEnd }) {
      this.transcriptList()
      if (this.active && this.edgeScrubMarks.length >= 2) {
        ChatEdgeScrubOverlay({ marks: this.edgeScrubMarks, viewportHeight: this.reading.transcriptHeight, side: this.handPref.effectiveSide,
          timelineHighlightsEnabled: this.model.timelineHighlights, activeLineIndex: Math.max(-1, this.reading.firstVisibleIndex - this.reading.readingPrefix()),
          onJump: (mark: EdgeScrubMark): void => this.jumpToEdgeMark(mark),
          onPreviewMark: (mark: EdgeScrubMark): void => this.onPreviewMark(mark) })
      }
      if (!this.legacyInterface && !Colors.stylePage) {
        Row()
          .width('100%')
          .height(22)
          .linearGradient({
            direction: GradientDirection.Bottom,
            colors: [
              [Colors.canvasFogStart, 0],
              [Colors.canvasFogEnd, 1]
            ]
          })
          .hitTestBehavior(HitTestMode.None)
          .accessibilityLevel('no')
          .id('chat.footer.fog')
      }
      this.latest()
    }.width('100%').height('100%')
  }

  build() {
    this.readingContent()
  }
}

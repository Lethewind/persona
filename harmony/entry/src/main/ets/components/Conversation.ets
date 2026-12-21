import { ComposerAttachmentChoiceList, ComposerAttachmentChoicesMenu, ComposerAttachmentLauncher,
  ComposerChoice, composerAttachmentChoices, ComposerPinnedTools, separateReferenceChoices } from './ConversationComposerTools';
import type { ComposerAttachmentSurface } from './ConversationComposerTools';
import { ConversationMessageFooter, ReplyTranslationMenuOptions, translationActionLabel } from './ConversationMessageFooter';
import type { MessageActionChoice } from './ConversationMessageFooter';
import { inputMethod } from '@kit.IMEKit';
import { KeyCode } from '@kit.InputKit';
import { uniformTypeDescriptor } from '@kit.ArkData';
import { PhoneComposerGlow } from './PhoneComposerGlow';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { PhoneChatPickBar, PhoneChatForwardTray, PhoneForwardSentCard } from './PhoneChatForward';
import { SessionComposerModeChip } from './SessionComposerModeChip';
import { ComposerSize, restingComposerSize, ComposerReadingSize, composerReadingSize, composerTypeSample, CompactDraftRoom, compactDraftRoom } from '../core/ComposerSize';
import { PhoneMessageLift, PhoneMessageLiftHost, PhoneLiftPresentation } from './PhoneMessageLift';
import { MessageLiftFrame } from '../core/MessageLift';
import { ConversationRecap } from './ConversationRecap';
import { AssistantWelcome } from './AssistantWelcome';
import { agentBrand, agentBrandColor } from '../design/AgentBrand';
import { ComposerIdentity, sessionComposerIdentity } from '../core/ComposerIdentity';
import { composerModelVariant } from '../core/ConversationPlacements';
import { decisionHost, ShellPlacements } from '../core/ShellHosts';
import type { DecisionHost } from '../core/ShellHosts';
import { nativeActionOrder } from '../core/UIPlacementProjection';
import type { NativePlacementActions, UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { SavedPromptShortcuts } from './SavedPromptShortcuts';
import { answerableHere, messageSentTime, pendingDesktopProposal, waitsOnClaudeDesktop } from '../core/ConversationMetadata';
import { awaitingApprovalStepIds } from '../core/ApprovalWait';
import type { DesktopSessionProposal } from '../core/ConversationMetadata';
import { deviceLookQuoteInk, DeviceLookColorSet } from '../core/DeviceLook';
import { ConversationMarkdownCache, parseMarkdown, markdownInlineText, structuredBubble } from '../core/Markdown';
import { ToolGlyph } from '../design/ToolGlyph';
import { IconActions } from '../design/IconActions';
import { Theme, UIContext, UIObserver, SymbolGlyphModifier, FoldSplitContainer, HoverModeStatus, FrameCallback, LengthMetrics, window, promptAction } from '@kit.ArkUI';
import { ComposerOverlayWorkspace, ComposerOverlaySession } from '../models/ComposerOverlayWorkspace';
import { composerPopupLayout, ComposerPopupLayout } from '../core/ComposerPopupLayout';
import { util } from '@kit.ArkTS';
import type { AgentReadingHeader } from '../models/AgentReadingHeader';
import { i18n } from '@kit.LocalizationKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { isQuestionAnswerUnread, questionEntryKey } from '../core/QuestionReads';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import { nativeMessageTheme } from '../design/LookTheme';
import { AssistantMessage } from './AssistantMessage';
import { AgentEventLine } from './AgentEventLine';
import { agentEventDisplay, AgentEventDisplay, eventClock, recordedDuration, sessionIssueDisplay } from '../core/AgentEvents';
import { transcriptRecord } from '../core/Domain';
import type { JsonObject, ToolInspectionStep, TranscriptItem, ToolTurnProjection, WorkInspectionStep } from '../core/Domain';
import { SessionLinks } from './SessionLinks';
import { NextStepCard } from './NextStepCard';
import { ConversationPlanCard } from './ConversationPlanCard';
import { onlyPlanUpdates, planPinned, planPosition } from '../core/ConversationPlan';
import type { ConversationPlan } from '../core/ConversationPlan';
import { ConversationWork } from './ConversationWork';
import { pasteboard } from '@kit.BasicServicesKit';
import { SessionRevision, SessionRevisionOutcome } from '../models/SessionRevision';
import type { SessionRevisionRestore } from '../core/SessionRevision';
import { blockReasonToStringKey } from '../core/RewindEdit';
import type { BranchBannerState, BranchGroupMeta, BranchSwitcherState, RewindEligibility, TailDisclosureState } from '../core/RewindEdit';
import { ConversationRevisionLease, restoreAcknowledgedSessionDraft } from '../core/ConversationRevisionLease';
import { insertMentionTrigger } from '../core/MentionMenu';
import type { MentionGroupKind, MentionRowItem } from '../core/MentionMenu';
import { MentionMenuModel } from '../models/MentionMenuModel';
import { MentionDraftChips, MentionHistorySources } from './MentionReferences';
import { MentionMenuOverlay } from './MentionMenuOverlay';
import { computeContextUsage } from '../core/ContextUsage';
import type { UnifiedContextUsage } from '../core/ContextUsage';
import { ContextUsagePill, contextLocations } from './ContextUsageGauge';
import type { ContextLine } from './ContextUsageGauge';
import { InPlaceEditBubble } from './InPlaceEditBubble';
import { BranchHistorySheet, BranchSwitcherPill, HistoryBranchBanner, HistoryReadOnlyComposer, RewoundTailRow } from './BranchHistoryViews';
import { TranscriptImage } from './TranscriptImage';
import { BeautifulSendStatus } from './BeautifulSendStatus';
import { BeautifulElapsedTimer, BeautifulSendStatusAccessory, PixelLoader } from './BeautifulUI';
import { ConversationPhotoViewer } from './ConversationPhotoViewer';
import { ImageAnnotationEditor } from './ImageAnnotationEditor';
import { buildDemoAnnotationSamplePng } from '../core/ImageAnnotation';
import {
  conversationImageEntries,
  conversationImageKey,
  attachmentFileName,
  messageAttachmentImages,
  transcriptItemSourceMachine,
  transcriptItemImageVersion
} from '../core/MessageImageGallery';
import type { MessageImageGalleryEntry, LoadedMessageImage, ConversationPhotoRequest } from '../core/MessageImageGallery';
import { MarkdownText } from './MarkdownText';
import { offersReplyTranslation, ttsLocaleForTarget } from '../core/ReplyTranslation';
import { replyTranslationStore, ReplyTranslationEntry, ReplyTranslationStore } from '../models/ReplyTranslationStore';
import { AssistantCards } from './AssistantCards';
import { canDirectSendSuggestion, ComposerSuggestionChip, extractSessionSuggestions } from '../core/NextSuggestions';
import { DecisionPager } from '../models/DecisionPager';
import { QuestionWorkspace, QuestionSheet } from '../models/QuestionWorkspace';
import { InteractionDecisionForm } from './InteractionDecisionForm';
import { ConversationQuestionCard } from './QuestionContextCard';
import { AgentPendingCards } from './AgentPendingCards';
import { ReanswerSession } from '../models/InteractionHistory';
import { DelegatedCard, ReanswerSheet } from './DelegateViews';
import type { DelegatedAnswer } from '../core/DelegateDecisions';
import { AssistantFeedModel, resolveFeedPlan } from '../models/AssistantFeed';
import { directStartFeedIds } from '../core/AssistantDispatch';
import { ChatAttachments, ChatAttachment } from '../models/ChatAttachments';
import { AttachmentStrip } from './AttachmentStrip';
import { common } from '@kit.AbilityKit';
import { previewAttachment } from '../platform/NativePreview';
import { mergeConversationTimeline, reconcileTimelineRows, TimelineMessage, TimelineCard, TimelinePositionIndex } from '../core/ConversationTimeline';
import { ClientModel } from '../models/ClientModel';
import { ChatMessage, Decision, ResourceRow, Wire } from '../models/Wire';
import { EngineStretchesLoader } from '../models/EngineStretches';
import { SideSessionRow, SideSessionsState, collectSidesForTarget, resolveChatEntityNavigation, sideQuestionTabsStore } from '../models/SideSessions';
import { ComposerQuoteBarRow, SideQuestionTabsBar } from './SideQuestionTabs';
import { pointerAllowsFocusRestore } from '../core/SideChat';
import type { PointerInputSource, SideQuestionQuote } from '../core/SideChat';
import type { ModelChangeCandidateLine, ModelChangePoint, RefusalFallbackMeta } from '../core/EngineSwitch';
import { markModelChanges } from '../core/EngineSwitch';
import { shouldUseSideSplitPane } from '../core/SideFold';
import { isAssistantConversation, pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { EngineSwitchDivider, ModelChangeDivider } from './ModelChangeDivider';
import { AskOnSideSheetContent, SideSessionPage, SideSessionsSheet } from './SideSessionsViews';
import { AssistantModelSheet } from './AssistantModelSheet';
import { isHandoverTaskFeedItem, lineSummaryViewKey } from '../core/PinnedProgressModel';
import { MessagePictureBlock } from './MessagePictureBlock';
import { ReplyFileRows } from './ReplyFileRows';
import { Disclosure, DisclosureChevron } from './Disclosure';
import { InlinePasteOffer, resolveInlinePasteOffer } from '../core/ComposerPastePrompt';
import { clipboardOfferWatcher, NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { refusalDividerReason } from '../core/ModelFallback';
import { ReplyModelLabel } from './ReplyModelLabel';
import { contextMeter } from '../core/ModelDisplay';
import { ReplyCostSheet } from './ReplyCostSheet';
import { ConversationComposerPasteSlot } from './ConversationComposerPasteSlot';
import { ConversationSpaceCategoriesStrip } from './ConversationSpaceCategoriesStrip';
import { ConversationDesktopWaitCard } from './ConversationDesktopWaitCard';
import { ConversationDocScannerSheet } from './ConversationDocScannerSheet';
import { ConversationArchivedBanner } from './ConversationArchivedBanner';
import { ConversationAsideProvenanceBanner } from './ConversationAsideProvenanceBanner';
import { BackgroundTasksBlockerBanner, ConversationFallbackSlot, PromptCacheExpiryBanner } from './ConversationFallbackSlot';
import { CardReplyAttachedList, CardReplyOutboxLabel, CardReplyReceiptRow } from './CardReplyNote';
import { extractFeedViewId, placeCardReplies } from '../core/CardReplyPlace';
import type { CardReplyPlacementItem, CardReplyPlacementPlan, CardReplyTimelineEntry } from '../core/CardReplyPlace';
import { QuoteBarView } from './QuoteBarView';
import { splitSentQuotes } from '../core/SentQuotes';
import type { SentQuotesSplit } from '../core/SentQuotes';
import { SideRequestLabel } from './SideRequestLabel';
import { ConversationCompactionPill } from './ConversationCompactionPill';
import { codexWaitingComputerName, isCodexWaitingSession } from '../core/CodexWaiting';
import { PersonaEmptyState } from './PersonaEmptyState';
import {
  collectMissingReplyCatalogIds,
  computeMessageExchangeUsages,
  executeInlinePasteAction,
  fetchCatalogPricesForIds,
  resolveEffectiveReplyUsage
} from '../models/ConversationWave38Support';
import { Tokens } from '../design/Tokens';
import { CraftDualShadowUnderlay, CraftSpecularTopRim, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Colors } from '../design/Colors';
import { matchingSlashCommands as slashMatches, SlashCommandChoice, SlashContext } from '../core/SlashCommands';
import { sessionModeAvailable } from '../models/SessionModes';
import { Symbols } from '../design/Symbols';
import { ButtonStyles } from '../design/Controls';
import { nativeSheetInset } from '../platform/NativeInsets';
import { ContextPicker } from './ContextPicker';
import type { ClientViewLease } from '../models/ClientModel';
import { AutoEarlierFillBudget, DirectionReadingCoordinator, DirectionReadingMemory, measuredReadingBoundary, readingAnchorIndex, readingSizeClassChanges } from '../core/ConversationReading';
import type { ReadingAnchor, ReadingBoundary, RelatedReadingPosition } from '../core/ConversationReading';
import { workingTurnLabel } from '../core/PhoneDate';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { Haptics } from '../platform/Haptics';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { TurnChangesCard } from './WorkStepsCard';
import { CloseoutCard } from './CloseoutCard';
import { shownSessionCloseout, stripCloseoutBlock } from '../core/Closeout';
import { WorkflowCallCard, WorkflowSection, SubagentCard, CollaborationRoleRow, ChildSessionCard } from './WorkflowSubagentCards';
import { ChildCard, ChildRowInput, PlacementMessage, childCardsOf, placeChildCards } from '../core/ChildCards';
import { buildSubagentPayload, parseSessionSubagents, parseSessionWorkflows, shownWorkflows, workflowRunId } from '../core/WorkflowCards';
import type { SubagentItem, WorkflowRun } from '../core/WorkflowCards';
import { BotmuxExternalTriggerBanner, BotmuxMessagesView } from './BotmuxMessagesView';
import { extractBotmuxRepliesFromWork, hidesBotmuxSentinel, isBotmuxSessionData, parseBotmuxExternalTrigger } from '../core/BotmuxPresentation';
import type { BotmuxExternalTrigger, BotmuxSyntheticReply } from '../core/BotmuxPresentation';
import { canReviewTurnChanges, routeTurnReview } from '../core/TurnChanges';
import type { TurnChangedFile, TurnChangeSet } from '../core/WorkPresentation';
import { evaluateBubbleFold } from '../core/BubbleFold';
import type { BubbleFoldDecision } from '../core/BubbleFold';
import { buildEdgeScrubMarks } from '../core/EdgeScrub';
import type { EdgeScrubMark, EdgeScrubSourceLine } from '../core/EdgeScrub';
import { ChatEdgeScrubOverlay } from './ChatEdgeScrubOverlay';
import { ImportantTurnsSheet } from './ImportantTurnsSheet';
import type { HighlightTurnItem } from '../core/TimelineHighlights';
import { TimelineHighlightsStore, type HighlightJumpHost } from '../models/TimelineHighlightsStore';
import { composerQueueRow, RelayDelivery, relayDeliveryKey } from '../models/RelayDelivery';
import { extractComposerQueue, hasVisibleComposerQueue } from '../core/ComposerQueue';
import type { ComposerQueueState } from '../core/ComposerQueue';
import { ComposerTopStrip, showRelayNotice } from './ComposerTopStrip';
import { isVerifiedStarSource } from '../core/StarredMessages';
import type { StarredSource } from '../core/StarredMessages';
import { starredStore, StarredStore } from '../models/StarredStore';
import { toastCenter } from '../models/ToastCenter';
import { SessionReviewMenuState } from '../models/SessionReviewMenuState';
import { SessionActionsChooserList, SessionActionsMenu, sessionActionsChooserHeights } from './SessionReviewMenu';
import {
  formatCrossPaneComposerSnippet,
  formatCrossPaneDropChipLabel
} from '../core/DragDropPayload';
import type { CrossPaneDropPayload } from '../core/DragDropPayload';
import {
  ConversationDictationButton,
  ConversationTalkCapsuleStrip,
  ConversationTalkModeControl,
  ConversationVoiceCoordinator,
  ConversationVoiceHost,
  ConversationVoiceStartButton
} from './ConversationVoiceHost';
import { CollapsedFieldHoldController, ComposerHoldHint } from './ComposerTalkCapsule';
import type { ComposerFieldHoldCallbacks } from './ComposerTalkCapsule';
import {
  DiagnosticLineLike,
  ExchangeReplyUsageLookup,
  ModelListPrice,
  ReplyTokenUsage,
  SessionContextDiagnostic,
  chatTrace,
  collectReplyModelCatalogIds,
  extractSessionContextDiagnostic,
  findAdjacentUserTurnIndex,
  findFirstUnreadLineIndex,
  replyUsageFooterLabel
} from '../core/ChatDiagnostics';
import { nativeHandPreference, NativeHandPreference } from '../platform/NativeHandPreference';
import { nativeReadAloud, NativeReadAloudController } from '../platform/NativeReadAloud';
import { nativeHarmonyShare } from '../platform/NativeHarmonyShare';
import {
  ConversationClaudeTakeoverPanel,
  ConversationHeldStatusRow,
  ConversationItemsLoadErrorBanner,
  ConversationOfflineQueueHost,
  ConversationSuggestionChipsBar,
  ConversationTurnReviewHost
} from './ConversationInteractionHost';
import {
  conversationDropChipKey,
  conversationDropChipSymbol,
  presentConversationAnnotationDialog,
  presentConversationPhotoDialog,
  runConversationComposerDrop,
  runConversationConfirmRewind,
  runConversationCreateTodoFromSelection,
  runConversationEditMessageAsNew,
  runConversationForkClaudeFallback,
  runConversationMutateQueued,
  runConversationOcr,
  runConversationQueueSendNow,
  runConversationSlashSubmit,
  runConversationSyncHarmonyShare,
  runConversationTakeOver,
  runConversationTakeOverClaude,
  runConversationTakeOverContinue,
  runConversationToggleMessageStar,
  showConversationClaudeForkFallbackDialog,
  stripConversationDroppedSnippet
} from './ConversationControllers';
import { buildConversationSharePayload } from '../core/HarmonySharePayload';
import { NativeVisionTools } from '../platform/NativeVisionTools';
const EMPTY_AGENT_EVENT: AgentEventDisplay = { label: '', title: '', body: '', meta: '', tone: 'normal' };
class ConversationFrame extends FrameCallback {
  private action: () => void;
  constructor(action: () => void) { super(); this.action = action; }
  onFrame(_time: number): void { this.action(); }
}
interface ComposerAttachmentContinuation {
  session: ComposerOverlaySession;
  owner: string;
}

class ComposerActionIntent {
  readonly owner: string; readonly preserveInput: boolean; readonly previous: number;
  request: number = -1;
  constructor(owner: string, preserveInput: boolean, previous: number) { this.owner = owner; this.preserveInput = preserveInput; this.previous = previous; }
}

@ComponentV2
struct MessageSurface {
  @Param own: boolean = false;
  @Param agentPrompt: boolean = false;
  @Param personaReply: boolean = false;
  @Param agentTranscript: boolean = false;
  @Param structured: boolean = false;
  @Param text: string = '';
  @Param maximum: number = Tokens.readingMax;
  @Param sourceId: string = '';
  @Param timeHint: string = '';
  @Event onTime: () => void = () => {};
  @BuilderParam content: () => void;
  @Local fill: ResourceColor = Color.Transparent;
  @Local private env: NativeEnvironment = nativeEnvironment;
  onWillApplyTheme(theme: Theme): void { this.fill = theme.colors.compBackgroundPrimary; }
  private surfaceFill(): ResourceColor {
    if (this.own) return this.fill;
    if (this.personaReply) {
      if (Colors.styleCard) return Colors.styleCard;
      return Colors.messageSurfaceOwn;
    }
    return Color.Transparent;
  }
  @Computed get structuredWidth(): number {
    if (!this.text.startsWith('>') || this.text.length > 256 || nativeEnvironment.fontScale <= 0) return this.maximum;
    const blocks = parseMarkdown(this.text);
    const ui = this.getUIContext();
    let width = 0;
    for (const block of blocks) {
      const quoted = block.kind === 'quote';
      const paragraph = quoted && block.children.length === 1 ? block.children[0] : block;
      if (paragraph.kind !== 'paragraph' || paragraph.inlines.some(node => node.kind !== 'text')) return this.maximum;
      const size = Tokens.userBody + 'fp';
      for (const line of markdownInlineText(paragraph.inlines).split('\n')) {
        width = Math.max(width, ui.px2vp(ui.getMeasureUtils().measureText({textContent:line, fontSize:size})));
      }
    }
    return Math.min(this.maximum, Math.ceil(width) + 2 * Tokens.inset + 2);
  }
  @Builder surface() {
    Column() { this.content() }.width(this.own ? (this.structured ? this.structuredWidth : undefined) : '100%').constraintSize({ maxWidth: this.maximum })
      .padding(this.agentPrompt ? { left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.inset } :
        this.personaReply ? { left: 16, right: 16, top: 12, bottom: 12 } :
          this.own ? { left: Tokens.inset, right: Tokens.inset, top: 10, bottom: 10 } : 0)
      .backgroundColor(this.surfaceFill())
      .borderRadius(this.own || this.personaReply ? Tokens.bubble : 0)
      .border(!this.agentTranscript && (this.own || this.personaReply) ? { width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.bubble } : { width: 0 })
      .shadow(this.personaReply ? PhoneStyle.cardElevation(this.env.dark) : { radius: 0, color: Color.Transparent })
      .clip(this.own).id(this.sourceId)
  }
  build() {
    if (this.timeHint) {
      Column() { this.surface() }.onClick(() => this.onTime()).accessibilityDescription(this.timeHint)
    } else { this.surface() }
  }
}

@ComponentV2
struct ChatSendStatus {
  @Require @Param phase: string;
  @Require @Param reduced: boolean;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local lit: boolean = false;
  build() {
    Row({space:12}) {
      Row({space:4}) {
        ForEach([0,1,2], (index:number) => {
          Circle().width(7).height(7).fill(Colors.interfaceAccent)
            .opacity(this.reduced ? .35+.325*index : this.lit ? 1 : .35)
            .animation(this.reduced ? undefined : { duration:600, delay:index*110, curve:Curve.EaseInOut, iterations:-1, playMode:PlayMode.Alternate })
        }, (index:number) => String(index))
      }
      Text(tr('chat_feedback_'+this.phase))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary)
    }.width('100%').padding({left:Tokens.page,right:Tokens.page,top:2,bottom:3})
      .accessibilityGroup(true).accessibilityText(tr('chat_feedback_'+this.phase)).id('chat.sendFeedback.'+this.phase)
      .onAppear(() => { this.lit = true; })
  }
}

@ComponentV2
struct RunningTurnLabel {
  @Require @Param start: number;
  @Require @Param active: boolean;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local now: number = Date.now();
  private visible: boolean = false;
  private timer: number = -1;
  @Monitor('active', 'start') syncClock(): void {
    if (this.timer !== -1) { clearInterval(this.timer); this.timer = -1; }
    if (!this.visible || !this.active || this.start <= 0) return;
    this.now = Date.now();
    this.timer = setInterval(() => { this.now = Date.now(); }, 1000);
  }
  aboutToDisappear(): void { this.visible = false; this.syncClock(); }
  build() {
    Text(workingTurnLabel(this.start, this.now, tr))
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontFeature(Tokens.tabularNumerals)
      .fontColor(Colors.secondary)
      .onVisibleAreaChange([0,1], (shown: boolean, ratio: number) => {
        const visible = shown && ratio > 0;
        if (this.visible !== visible) { this.visible = visible; this.syncClock(); }
      })
  }
}

interface ReadingTailPosition {
  index: number;
  id: string;
  scale: number;
  fromViewportBottom: number;
  rowHeight: number;
  distance: number;
  count: number;
  lastId: string;
}

interface MeasuredReadingRow {
  line: ConversationLine;
  height: number;
  atNewest?: number;
  count?: number;
  tail?: ConversationLine;
}

interface ReadingFrameOrigin {
  scale: number;
  width: number;
  epoch: number;
  rows: Map<number, MeasuredReadingRow>;
}

// Long disclosures participate in the transcript's own virtual list. Only nearby batches acquire ArkUI nodes.
const workBatchSize: number = 6;
// A failed history page is read again on the next pull at the top, but not more often than this.
const historyRetryMs: number = 3000;
const inlineWorkLimit: number = 18;
class ConversationLine {
  workBatch?: WorkInspectionStep[];
  continuation: boolean = false;
  joinsNext: boolean = false;
  id: string;
  readingId: string;
  message: ChatMessage | undefined;
  card: Record<string, Object> | undefined;
  decision: Decision | undefined;
  plan?: ConversationPlan;
  /** The plan stays under the newest content because the owner wrote after it (planPinned). */
  planPinned: boolean = false;
  processReply?: ChatMessage;
  modelChange?: ModelChangePoint;
  cardReplyAttachedKey: string = '';
  cardReplyReceiptKey: string = '';
  summaryViewKey: string = '';
  static same(a: ConversationLine, b: ConversationLine): boolean {
    return a.workBatch === b.workBatch && a.joinsNext === b.joinsNext && a.message === b.message && a.card === b.card && a.decision === b.decision && a.plan === b.plan && a.planPinned === b.planPinned &&
      a.processReply === b.processReply && a.hasProcess === b.hasProcess && a.soleProcessGroup === b.soleProcessGroup && a.modelChange === b.modelChange &&
      a.cardReplyAttachedKey === b.cardReplyAttachedKey && a.cardReplyReceiptKey === b.cardReplyReceiptKey && a.summaryViewKey === b.summaryViewKey;
  }
  hasProcess: boolean = false;
  soleProcessGroup: boolean = false;
  constructor(id: string, message?: ChatMessage, card?: Record<string, Object>, decision?: Decision) {
    this.id = id; this.readingId = message ? 'message:' + (message.itemId || message.id) : id; this.message = message; this.card = card; this.decision = decision;
  }
}

@ComponentV2
export struct Conversation {
  @Require @Param model: ClientModel;
  @Param placementFormFactor: UIPlacementFormFactor = 'compact';
  @Param liftHost: PhoneMessageLiftHost = new PhoneMessageLiftHost();
  @Param readingHeader:AgentReadingHeader | undefined=undefined;
  @Param headerOwner:string='';
  @Param forwardState: PhoneChatForward = new PhoneChatForward();
  @Event onForwardOrigin: (row:ResourceRow, item:string) => void = () => {};
  @Param active: boolean = true;
  @Param searchHitId: string = '';
  @Param searchPresented: boolean = false;
  @Param decisionTool: string | undefined = undefined;
  @Param showContextMenu: boolean = false;
  @Param actionItems: SheetInfo[] = [];
  @Param actionsVisible: boolean = false;
  @Param actionsRequest: number = 0;
  @Event onOpenTriage: () => void = () => {};
  @Event onOpenVoiceSettings: (page: string, row: ResourceRow) => void = (_page: string, _row: ResourceRow): void => {};
  @Event onPlace: (name: string) => void = () => {};
  @Event onOpenComputer: (row: ResourceRow) => void = () => {};
  @Event onOpenInChatScreen: (row: ResourceRow) => void = () => {};
  @Event onShowActions: () => void = () => {};
  @Event onHideActions: (request: number) => void = () => {};
  @Param askSideRequest: number = 0;
  @Param assistantModelRequest: number = 0;
  @Param importantTurnsRequest: number = 0;
  @Param sessionReviewMenu: SessionReviewMenuState = new SessionReviewMenuState();
  @Local private engineStretches: EngineStretchesLoader = new EngineStretchesLoader();
  @Local private askSideOpen: boolean = false;
  @Local private sideListOpen: boolean = false;
  @Local private sideSheetOpen: boolean = false;
  @Local private activeSideRow: ResourceRow | undefined = undefined;
  @Local private activeSideTabId: string = '';
  @Local private pendingSideRow: ResourceRow | undefined = undefined;
  private latestPointerSource: PointerInputSource = 'unknown';
  @Local private assistantModelSheetOpen: boolean = false;
  @Local private assistantModelSwitchMode: boolean = false;
  @Local private importantTurnsOpen: boolean = false;
  @Local private highlightsStore: TimelineHighlightsStore = new TimelineHighlightsStore();
  @Local private modeMenuRequest: number = 0;
  @Local private dictationRequest: number = 0;
  private attachmentContinuation?: ComposerAttachmentContinuation;
  private sideContextTarget: string = '';
  private handledAskSideRequest: number = 0;
  private handledAssistantModelRequest: number = 0;
  private handledImportantTurnsRequest: number = 0;
  @Event admission: () => boolean = (): boolean => true;
  @Event onOpenCard: (itemId: string, kind: string) => void = () => {};
  @Event onLongDraftHeader: (floating: boolean) => void = () => {};
  @Event onPrimaryStop: (shown: boolean) => void = () => {};
  @Event onOpenFile: (path: string) => void = () => {};
  @Event onOpenTerminal: () => void = () => {};
  @Event onLink: (address: string) => void = () => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  private forwardScopedLink(address: string, manager: string): void { this.handleChatLink(address, manager); }
  private handleChatLink(address: string, manager: string = ''): void {
    const nav = resolveChatEntityNavigation(address, this.model, manager, (kind: string): string => tr(kind === 'todo' ? 'todos' : kind === 'knowledge' ? 'knowledge' : kind === 'conversation' ? 'main_chat' : 'agents'));
    if (nav.action === 'jump_message' && nav.itemId) {
      if (!this.usesSideSplitPane && this.sideSheetOpen) this.sideSheetOpen = false;
      const idx = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'message', nav.itemId);
      void this.highlightsStore.jumpToTurn(this.jumpHost(), nav.itemId, idx, idx >= 0 ? (this.lines[idx].message?.at || 0) : 0);
      return;
    }
    if (nav.action === 'open_resource' && nav.row) { this.onOpenResource(nav.row); return; }
    if (this.onScopedLink) this.onScopedLink(address, manager || this.model.selected.manager || this.model.profile.manager); else this.onLink(address);
  }
  @Event onRelated: (row: ResourceRow, anchor?: RelatedReadingPosition) => void = () => {};
  @Event takeReturnAnchor: () => RelatedReadingPosition | undefined = () => undefined;
  private relationAnchor: ReadingAnchor | undefined;
  private relationLoading: boolean = false;
  @Event onOpenResource: (row: ResourceRow) => void = () => {};
  @Local feed: AssistantFeedModel = new AssistantFeedModel();
  @Local look: DeviceLook = deviceLook;
  @Local attachments: ChatAttachments = new ChatAttachments();
  @Local sending: boolean = false;
  @Local takingOver: boolean = false;
  @Local private dropHighlighted: boolean = false;
  @Local private droppedRefChips: CrossPaneDropPayload[] = [];
  private droppedRefSnippets: Map<string, string> = new Map();
  private droppedChipsTargetKey: string = '';
  private inlineTextInputActive: boolean = false;
  private pageTextInputActive: boolean = false;
  @Local private voiceHost: ConversationVoiceCoordinator = new ConversationVoiceCoordinator();
  @Local private fieldPressPressed: boolean = false;
  private fieldHoldCtrl: CollapsedFieldHoldController = new CollapsedFieldHoldController();
  @Local private handPref: NativeHandPreference = nativeHandPreference;
  @Local private readAloud: NativeReadAloudController = nativeReadAloud;
  @Local private translationStore: ReplyTranslationStore = replyTranslationStore;
  @Local private docScannerSheet: boolean = false;
  private docScannerOwner: ClientModel | undefined = undefined;
  private docScannerGeneration: number = 0;
  private docScannerScope: string = '';
  private docScannerTarget: string = '';
  private harmonyShareProviderId: string = 'conversation:' + util.generateRandomUUID();
  @Local revisions: SessionRevision = new SessionRevision();
  @Local revisionResult: string = '';
  @Local revisionCacheError: string = '';
  @Local viewingHistory: boolean = false;
  @Local branchBanner: BranchBannerState | null = null;
  @Local branchPartial: boolean = false;
  @Local branchSwitchers: Record<string, BranchSwitcherState> = {};
  @Local tailDisclosure: TailDisclosureState | null = null;
  @Local private branchPickerOpen: boolean = false;
  @Local private branchPickerGroup: BranchGroupMeta | undefined = undefined;
  @Local private mentionMenu: MentionMenuModel = new MentionMenuModel();
  private revisionKey: string = '';
  private revisionVersion: number = -1;
  private revisionContextKey: string = '';
  private revisionVisibilityRevision: number = 0;
  private revisionMenuLease: ConversationRevisionLease | undefined = undefined;
  private attachmentKey: string = '';
  private mounted: boolean = false;
  private focusTimer: number = -1;
  @Local lines: ConversationLine[] = [];
  private photoDialog: promptAction.DialogController | undefined;
  private annotationDialog: promptAction.DialogController | undefined;
  private annotationDialogId: number = -1;
  private annotationUiContext: UIContext | undefined = undefined;
  @Local photoOpen: boolean = false;
  @Local imageGallery: MessageImageGalleryEntry[] = [];
  private imageIndices: Map<string, number> = new Map();
  private feedKey: string = '';
  private feedTimer: number = -1;
  @Local expanded: string[] = [];
  @Local private unfoldedBubbles: string[] = [];
  @Local private cardReplyPlan: CardReplyPlacementPlan = placeCardReplies([]);
  private quoteSplitCache: WeakMap<ChatMessage, SentQuotesSplit> = new WeakMap<ChatMessage, SentQuotesSplit>();
  private lastBranchMessages: ChatMessage[] = [];
  private lastBranchFeed: Record<string, Object>[] = [];
  private lastBranchBanner: BranchBannerState | null = null;
  private lastBranchSwitchers: Record<string, BranchSwitcherState> = {};
  private linesPosVersion: number = 0;
  private readonly lineIndexCache: TimelinePositionIndex = new TimelinePositionIndex();
  @Monitor('model.withdrawnNoticeId') private withdrawnToastChanged(): void {
    const id = this.model.withdrawnNoticeId;
    if (!id) return;
    if (this.model.withdrawnNoticeText) toastCenter.show(this.model.withdrawnNoticeText, 'info');
    const imgs = this.model.withdrawnRestoreImages.slice(), owner = this.model, target = owner.target();
    const gen = owner.connectionGeneration(), scope = owner.scope();
    this.model.clearWithdrawnNotice(id);
    if (imgs.length > 0 && owner.isChat()) void this.restoreWithdrawnAttachments(owner, target, gen, scope, imgs);
  }
  private async restoreWithdrawnAttachments(owner: ClientModel, target: string, gen: number, scope: string, imgs: readonly string[]): Promise<void> {
    for (let i = 0; i < imgs.length; i++) {
      if (!this.mounted || this.model !== owner || !owner.owns(gen, scope) || owner.target() !== target || !owner.isChat()) return;
      const sep = imgs[i].indexOf('\n'), mime = sep > 0 ? imgs[i].slice(0, sep) : 'image/jpeg';
      const b64 = sep >= 0 ? imgs[i].slice(sep + 1) : imgs[i];
      if (!b64) continue;
      try {
        const bytes = new util.Base64Helper().decodeSync(b64);
        await this.attachments.attachAnnotatedImageBytes(bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength), mime, 'restored-' + (i + 1) + '.' + (mime === 'image/png' ? 'png' : 'jpg'));
      } catch (_) {}
    }
  }
  @Local private replyCostSheetOpen: boolean = false;
  @Local private replyCostTarget: ChatMessage | undefined = undefined;
  @Local private replyCostPricesRevision: number = 0;
  private replyCostPrices: Map<string, ModelListPrice | null> = new Map();
  private replyCostFetching: Set<string> = new Set();
  private replyUsageLookup: ExchangeReplyUsageLookup | null = null;
  @Local private clipboardOffer: NativeClipboardOfferWatcher = clipboardOfferWatcher;
  @Local private turnReviewOpen: boolean = false;
  @Local private turnReviewChanges: TurnChangeSet | undefined = undefined;
  @Local private turnReviewTargetPath: string = '';
  @Local timeMessageId: string = '';
  @Local workReady: boolean = false;
  private workTarget: string = '';
  private shownPlanReport: string = '';
  private readingPlan: string = '';
  private beforePlan: string = '';
  private workView: ClientViewLease | undefined;
  private scroller: Scroller = new Scroller();
  private readingLease: ClientViewLease | undefined;
  private readingKey: string = '';
  private readingEpoch: number = 0;
  private readingRestoring: boolean = true;
  private readingAnchorReady: boolean = false;
  private readingFetching: boolean = false;
  @Local readingLoading: boolean = false;
  private readingMotion: number = 0;
  private typeChange: number = 0;
  private tailPosition: ReadingTailPosition | undefined;
  private measuredRows: Map<number, MeasuredReadingRow> = new Map();
  private measuredScale: number = -1;
  private measuredWidth: number = -1;
  private precedingRows: Map<number, MeasuredReadingRow> = new Map();
  private precedingScale: number = -1;
  private lastReadingFrame: ReadingFrameOrigin | undefined;
  private priorReadingFrame: ReadingFrameOrigin | undefined;
  private scrollingByHand: boolean = false;
  private lastDragSample: number = 0;
  private lastManualAnchor: ReadingAnchor | undefined = undefined;
  private manuallyReading: boolean = false;
  private selectedReadingLine: string = '';
  private readingMenuLine: string = '';
  private ownedLift: PhoneLiftPresentation | undefined;
  @Local liftOpen: boolean = false;
  @Local liftMessage: ChatMessage | undefined;
  @Local liftFrame: MessageLiftFrame | undefined;
  @Local liftSelectOnOpen: boolean = false;
  private liftGeneration: number = -1;
  private liftScope: string = '';
  private readingCursors: Set<string> = new Set();
  @Local readingFailed: boolean = false;
  private inspectingWork: boolean = false;
  private inspectionRevision: number = 0;
  @Local openProcesses: string[] = [];
  @Local closedSoloGroups: string[] = [];
  private processRevision: number = 0;
  private documents: ConversationMarkdownCache = new ConversationMarkdownCache();
  private workBatches: WeakMap<ToolTurnProjection, WorkInspectionStep[][]> = new WeakMap();
  private hiddenProcessAnchors: Map<string, string> = new Map();
  private firstVisibleIndex: number = 0;
  private lastVisibleIndex: number = -1;
  private searchedHit: string = '';
  private seekingHit: string = '';
  private searchHighlightTimer: number = -1;
  @Local highlightedLine: string = '';
  private hitScope(): string {
    return JSON.stringify([this.model.scope(),this.model.connectionGeneration(),this.model.target(),this.searchHitId,this.decisionTool]);
  }
  private findSearchLine(hit:string): number {
    const direct = this.lines.findIndex((line:ConversationLine) => !!line.message &&
      (line.message.id === hit || line.message.itemId === hit || (line.message.role === 'recap' && line.message.recaps.some((recap) => recap.id === hit))));
    if (direct >= 0) return direct;
    return this.lines.findIndex((line:ConversationLine) => {
      return line.message?.work?.events.some((item: TranscriptItem) => item.id === hit) === true;
    });
  }
  private clearSearchHighlight(): void {
    if (this.searchHighlightTimer !== -1) clearTimeout(this.searchHighlightTimer);
    this.searchHighlightTimer = -1; this.highlightedLine = '';
  }
  @Monitor('searchHitId','decisionTool') requestedHitChanged(): void {
    this.searchedHit = ''; this.seekingHit = ''; this.clearSearchHighlight(); this.scheduleReading();
  }
  private async seekSearchHit(key:string): Promise<void> {
    if (this.seekingHit === key) return;
    this.lastManualAnchor = undefined;
    const owner = this.model, source = this.decisionTool, epoch = this.readingEpoch, motion = this.readingMotion;
    let hit = this.searchHitId;
    const current = (): boolean => this.active && this.model === owner && this.seekingHit === key &&
      epoch === this.readingEpoch && this.hitScope() === key && this.readingMotion === motion;
    this.seekingHit = key;
    try {
      for (let page = 0; page <= 6 && current(); page++) {
        if (source !== undefined) hit = owner.decisionSourceMessage(source);
        const index = hit ? this.findSearchLine(hit) : -1;
        if (index >= 0) {
          const line = this.lines[index];
          this.readingRestoring = false;
          this.getUIContext().postFrameCallback(new ConversationFrame(() => {
            if (!this.active || this.model !== owner || epoch !== this.readingEpoch || this.hitScope() !== key || this.readingMotion !== motion) return;
            const visible = this.findSearchLine(hit);
            if (visible < 0) return;
            this.clearSearchHighlight(); this.readingRestoring = false; this.atEnd = false;
            this.scroller.scrollToIndex(visible + this.readingPrefix(), false, ScrollAlign.CENTER);
            this.highlightedLine = line.id;
            this.searchHighlightTimer = setTimeout(() => { this.highlightedLine = ''; this.searchHighlightTimer = -1; }, 2600);
          }));
          return;
        }
        if (source === '' || page === 6 || !owner.hasMoreMessages || !owner.connected || !await owner.loadOlder()) break;
        if (current()) this.syncTimeline();
      }
    } catch (_) { /* Leave this conversation readable when more history is unavailable. */ } finally {
      if (current() && source !== undefined && (!hit || this.findSearchLine(hit) < 0)) {
        this.scroller.scrollEdge(Edge.Bottom); this.atEnd = true; this.readingRestoring = false;
      }
      if (this.seekingHit === key) {
        this.seekingHit = ''; this.searchedHit = key;
        if (this.readingRestoring && this.findSearchLine(hit) < 0) this.scheduleReading();
      }
    }
  }
  private anchor: ReadingAnchor = { id: '', offset: 0, atEnd: true };
  private showWelcome(): boolean {
    return this.model.selected.kind === 'conversation' && this.active && this.model.connected && this.model.transcriptHistoryReady &&
      this.model.itemsAnchored && !this.model.itemsPageError &&
      !this.viewingHistory && this.tailDisclosure === null &&
      !this.model.hasMoreMessages && !this.lines.length && !this.model.error && !this.feed.error;
  }
  private welcomeCanAsk(): boolean {
    return this.composerAvailable() && !this.model.draftLoading && !this.model.draft && !this.model.sourceContext &&
      !this.attachments.busy && !this.attachments.attachments.length && !this.sending;
  }
  private resumeHistory?: () => void;
  private timelinePending: boolean = false;
  private autoPageCursor: number = -1;
  private autoEarlierBudget: AutoEarlierFillBudget = new AutoEarlierFillBudget();
  private revealOlder: boolean = false;
  @Local earlierFailed: boolean = false;
  private earlierFailedAt: number = 0;
  private userScrolling: boolean = false;
  private followEpoch: number = -1;
  private tailMarker: string = '';
  @Local unseenLatest: boolean = false;
  // The feed notice and Load more rows are always in the list, empty when unused. A notice or the control coming and
  // going would otherwise shift every row index, and the list keeps indices, not content (docs/lessons/harmony.md).
  private readingPrefix(): number {
    return (this.model.selected.kind === 'conversation' ? 1 : 0) + 2;
  }
  private readingGuard: DirectionReadingCoordinator = new DirectionReadingCoordinator();
  private saveReading(): void { const lease = this.readingLease; if (!this.readingRestoring) this.readingGuard.save(this.lastManualAnchor || this.anchor, (p: string) => { if (lease?.valid()) lease.write(p).catch(() => {}); }); }
  @Local dismissedNextStep: string = '';
  @Local answeredNextStepId: string = '';
  @Local nextStepAnswer: string = '';
  @Local nextStepStateReady: boolean = false;
  private selectedNextStep(message: ChatMessage): string {
    return message.nextStep?.selected || (message.id === this.answeredNextStepId ? this.nextStepAnswer : '');
  }
  private nextStepCurrent(message: ChatMessage): boolean {
    return this.sendCurrent() && !this.selectedNextStep(message) && this.dismissedNextStep !== message.id && message.ownerTarget === this.model.target() &&
      this.model.messages.some((row: ChatMessage) => row.id === message.id && !!row.nextStep &&
        JSON.stringify(row.nextStep) === JSON.stringify(message.nextStep));
  }
  private dismissNextStep(message: ChatMessage): void {
    if (!this.nextStepCurrent(message)) return;
    this.dismissedNextStep = message.id;
    this.syncTimeline();
    void this.model.captureView('next-step:' + this.model.target()).write(message.id).catch(() => {});
  }
  private canSendNextStep(): boolean {
    return this.nextStepStateReady && !this.sending && !this.model.draftLoading && !this.model.decision && this.model.canSend() &&
      !['pending', 'unknown'].includes(this.model.operationState);
  }
  private async useNextStep(message: ChatMessage, label: string): Promise<void> {
    if (!this.canSendNextStep() || !this.nextStepCurrent(message)) return;
    const model = this.model, owner = this.composerOwnerKey(), epoch = this.readingEpoch;
    const current = (): boolean => this.model === model && this.composerOwnerKey() === owner &&
      this.readingEpoch === epoch && this.nextStepCurrent(message);
    this.sending = true;
    try {
      if (await model.send(current, label) && current()) {
        this.answeredNextStepId = message.id; this.nextStepAnswer = label;
        void model.captureView('next-step:' + model.target()).write(JSON.stringify({id:message.id,answer:label})).catch(() => {});
      }
    } catch (error) { if (current()) model.reportError(error as Error); }
    finally { this.sending = false; }
  }
  private syncReading(): void {
    const key = JSON.stringify([this.model.scope(), this.model.target()]);
    if (!this.active || this.readingKey === key) return;
    this.voiceHost?.reset();
    this.saveReading();
    this.manuallyReading = false; this.selectedReadingLine = ''; this.lastManualAnchor = undefined;
    this.documents.clear();
    if (this.resumeHistory) this.releaseHistoryRendering();
    const epoch = ++this.readingEpoch;
    this.readingKey = key;
    this.inspectionRevision++; this.inspectingWork = false; this.readingPlan = ''; this.beforePlan = '';
    this.followEpoch = -1; this.userScrolling = false; this.scrollingByHand = false; this.unseenLatest = false; this.tailMarker = '';
    const position = this.takeReturnAnchor();
    this.relationAnchor = position;
    this.relationLoading = false;
    this.openProcesses = position?.openProcesses || [];
    this.expanded = position?.expandedTools || [];
    this.closedSoloGroups = position?.closedSoloGroups || [];
    this.hiddenProcessAnchors.clear();
    this.autoPageCursor = -1; this.autoEarlierBudget.reset(); this.earlierFailed = false; this.readingLoading = false; this.revealOlder = false;
    this.retirePhoto();
    this.timeMessageId = '';
    this.branchPickerOpen = false;
    this.branchPickerGroup = undefined;
    this.mentionMenu?.close();
    this.atEnd = true; this.firstVisibleIndex = 0; this.lastVisibleIndex = 0;
    this.dismissedNextStep = ''; this.answeredNextStepId = ''; this.nextStepAnswer = ''; this.nextStepStateReady = false;
    const saved = this.model.captureView('next-step:' + this.model.target());
    const current = (): boolean => saved.valid() && this.readingEpoch === epoch && this.readingKey === key;
    void saved.read().then((value: string) => {
      if (!value || !current() || this.dismissedNextStep) return;
      if (value.startsWith('{')) {
        const record = Wire.parse(value);
        this.answeredNextStepId = Wire.text(record,'id'); this.nextStepAnswer = Wire.text(record,'answer');
      } else this.dismissedNextStep = value;
      this.syncTimeline();
    }).catch(() => {}).finally(() => { if (current()) this.nextStepStateReady = true; });
    this.readingLease = undefined; this.readingCursors.clear(); this.readingFetching = false;
    this.readingAnchorReady = true; this.readingFailed = false; this.readingRestoring = false; this.readingGuard.reset();
    if (this.model.selected.kind === 'conversation') {
      const start = this.readingGuard.begin(key, DirectionReadingMemory.key(this.model.scope(), this.model.profile.manager || '', this.model.target()), !!(this.searchHitId || this.decisionTool !== undefined), DirectionReadingCoordinator.parseClearFloor(this.model.selected.data()['clear_floor_seq']), this.model.transcriptHistory());
      if (start.remembered) { this.anchor = start.remembered; this.atEnd = start.remembered.atEnd; if (start.remembered.id && !start.remembered.atEnd) this.lastManualAnchor = start.remembered; } else if (start.cancelled) { this.anchor = { id: '', offset: 0, atEnd: true }; this.lastManualAnchor = undefined; this.atEnd = true; }
      const lease = this.model.captureView('reading:' + this.model.target());
      this.readingLease = lease; this.readingCursors.clear(); this.readingFetching = false; this.readingRestoring = true; this.readingAnchorReady = false; this.readingFailed = false;
      lease.read().then((value: string) => {
        if (epoch !== this.readingEpoch || key !== this.readingKey || !lease.valid()) return;
        const loaded = this.readingGuard.applyLoaded(key, value, start.remembered, DirectionReadingCoordinator.parseClearFloor(this.model.selected.data()['clear_floor_seq']), this.model.transcriptHistory(), start.hasMemory);
        this.anchor = loaded.anchor; this.atEnd = loaded.anchor.atEnd; this.readingAnchorReady = true; this.lastManualAnchor = loaded.anchor.id && !loaded.anchor.atEnd ? loaded.anchor : undefined; this.scheduleReading();
      }).catch(() => {
        if (epoch !== this.readingEpoch || key !== this.readingKey || !lease.valid()) return;
        this.readingFailed = true;
        if (this.searchHitId || this.decisionTool !== undefined) this.scheduleReading();
      });
    } else if (this.searchHitId || this.decisionTool !== undefined) this.scheduleReading();
    else if (this.relationAnchor) this.atEnd = false;
    else this.followReading();
  }
  private scheduleReading(): void {
    const epoch = this.readingEpoch;
    this.getUIContext().postFrameCallback(new ConversationFrame(() => { if (epoch === this.readingEpoch && this.active) this.restoreReading(); }));
  }
  private async restoreReading(): Promise<void> {
    if (this.active && (this.searchHitId || this.decisionTool !== undefined) && this.searchedHit !== this.hitScope()) {
      if ((this.readingAnchorReady || this.readingFailed) && this.model.transcriptHistoryReady) await this.seekSearchHit(this.hitScope());
      return;
    }
    if (!this.active || !this.readingRestoring || !this.readingAnchorReady || this.readingFetching || this.readingFailed) return;
    if (this.model.selected.kind === 'conversation' && this.feedKey && !this.feed.hasLoaded && !this.feed.feedUnavailable) return;
    if (this.showWelcome()) { this.scroller.scrollEdge(Edge.Top); this.readingRestoring = false; return; }
    if (this.anchor.atEnd || !this.anchor.id) { this.scroller.scrollEdge(Edge.Bottom); this.readingRestoring = false; return; }
    const index = readingAnchorIndex(this.lines.map((line: ConversationLine) => line.readingId), this.anchor);
    if (index >= 0) {
      this.scroller.scrollToIndex(index + this.readingPrefix(), false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-this.anchor.offset) });
      this.atEnd = false; this.readingRestoring = false; return;
    }
    if (!this.model.hasMoreMessages && !this.feed.nextCursor) {
      if (!this.model.transcriptHistoryReady || !this.model.connected || this.feed.error) return;
      if (this.lines.length > 0) { this.scroller.scrollToIndex(this.readingPrefix(), false, ScrollAlign.START); this.readingRestoring = false; this.atEnd = false; }
      return;
    }
    if (this.feed.nextCursor) {
      if (this.readingCursors.has(this.feed.nextCursor)) { this.readingFailed = true; return; }
      this.readingCursors.add(this.feed.nextCursor);
    }
    const epoch = this.readingEpoch, before = this.readingProgress();
    this.readingFetching = true;
    try {
      const results = await Promise.all([this.model.hasMoreMessages ? this.model.loadOlder() : Promise.resolve(true), this.feed.nextCursor ? this.feed.loadMore() : Promise.resolve(true)]);
      if (epoch !== this.readingEpoch || !this.active) return;
      const after = this.readingProgress();
      if (before === after || results.some((ok: boolean) => ok === false)) this.readingFailed = true;
    } finally { if (epoch === this.readingEpoch) { this.readingFetching = false; if (!this.readingFailed) this.scheduleReading(); } }
  }
  @Monitor('model.chatHistoryLoading') chatHistoryLoaded(): void {
    if (!this.model.chatHistoryLoading) this.restoreRelationAnchor();
  }
  private restoreRelationAnchor(): void {
    const anchor = this.relationAnchor;
    if (!anchor || !this.active || this.relationLoading || this.model.chatHistoryLoading) return;
    const epoch = this.readingEpoch;
    this.atEnd = false;
    const current = (): boolean => this.active && epoch === this.readingEpoch && this.relationAnchor === anchor;
    const visibleId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
    const found = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', visibleId) >= 0;
    if (!found && !this.model.transcriptHistoryReady) return;
    if (!found && this.model.connected && this.model.hasMoreMessages) {
      const before = this.model.oldestTranscriptSeq;
      this.relationLoading = true;
      this.model.loadOlder().then((ok: boolean) => {
        if (!current()) return;
        if (!ok || before === this.model.oldestTranscriptSeq) this.jumpToLatest();
      }).finally(() => {
        if (epoch !== this.readingEpoch) return;
        this.relationLoading = false;
        if (current()) this.syncTimeline();
      });
      return;
    }
    if (!found) { this.jumpToLatest(); return; }
    this.relationLoading = true;
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (epoch !== this.readingEpoch) return;
      if (!current()) { this.relationLoading = false; return; }
      const targetId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
      const target = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', targetId);
      if (target < 0) { this.relationLoading = false; this.restoreRelationAnchor(); return; }
      const wantedY = targetId === anchor.id ? anchor.offset : 0;
      this.scroller.scrollToIndex(target + this.readingPrefix(), false, ScrollAlign.START,
        {extraOffset:LengthMetrics.vp(targetId === anchor.id ? -anchor.offset : 0)});
      // Virtual rows before the target can still have estimated heights at scrollToIndex.
      // Once it is laid out, correct its measured position without overriding a new gesture.
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (epoch !== this.readingEpoch) return;
        this.relationLoading = false;
        if (!current()) return;
        this.relationAnchor = undefined;
        const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', targetId);
        if (index < 0) return;
        try {
          const rect = this.scroller.getItemRect(index + this.readingPrefix());
          const delta = rect.y - wantedY;
          if (rect.height > 0 && Number.isFinite(delta) && Math.abs(delta) > 0.5) this.scroller.scrollBy(0, delta);
        } catch (_) { /* The list may have detached before the layout callback. */ }
      }));
    }));
  }
  private relatedReadingPosition(): RelatedReadingPosition | undefined {
    const anchor = this.atEnd ? undefined : this.visibleReadingAnchor();
    if (!anchor) return undefined;
    return {id:anchor.id, offset:anchor.offset, atEnd:anchor.atEnd, openProcesses:this.openProcesses.slice(),
      expandedTools:this.expanded.slice(), closedSoloGroups:this.closedSoloGroups.slice()};
  }
  private readingProgress(): string { return JSON.stringify([this.model.transcriptItems().map((item) => item.id), this.model.hasMoreMessages, this.feed.nextCursor]); }
  private visibleReadingAnchor(): ReadingAnchor | undefined {
    const prefix = this.readingPrefix(), index = Math.max(prefix, this.firstVisibleIndex), line = this.lines[index - prefix];
    if (!line) return undefined;
    try {
      const rect = this.scroller.getItemRect(index);
      if (Number.isFinite(rect.y) && Number.isFinite(rect.height) && rect.height > 0) return { id: line.readingId, offset: rect.y, atEnd: false };
    } catch (_) {}
    return undefined;
  }
  private async loadEarlier(manual: boolean = true): Promise<void> {
    if (!this.active || !this.model.connected) return; if (manual) this.autoEarlierBudget.reset();
    if (this.readingLoading) { if (manual) this.revealOlder = true; return; }
    const anchor = this.visibleReadingAnchor(), known = new Set(this.lines.map(line => line.readingId));
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const epoch = this.readingEpoch, key = this.readingKey, motion = this.readingMotion;
    const valid = (): boolean => this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target &&
      this.readingEpoch === epoch && this.readingKey === key && this.readingMotion === motion;
    this.atEnd = false; this.readingLoading = true; this.earlierFailed = false; this.revealOlder = manual;
    try {
      let boundary = 0;
      do {
        const before = owner.oldestTranscriptSeq, cursor = this.feed.nextCursor;
        const results = await Promise.all([owner.hasMoreMessages ? owner.loadOlder() : Promise.resolve(true),
          cursor ? this.feed.loadMore() : Promise.resolve(true)]);
        if (!valid()) return;
        // A gesture keeps its momentum: the older rows go in when it settles, above the row the reader is on (finishScroll).
        if (this.userScrolling && !this.revealOlder) this.timelinePending = true;
        else { this.syncTimeline(); boundary = this.lines.findIndex(line => known.has(line.readingId)); }
        const stalled = owner.oldestTranscriptSeq === before && this.feed.nextCursor === cursor;
        this.earlierFailed = results.some(ok => !ok) || (stalled && boundary === 0 && (owner.hasMoreMessages || !!this.feed.nextCursor));
        if (this.earlierFailed) this.earlierFailedAt = Date.now();
        if (boundary !== 0 || !this.revealOlder || this.earlierFailed) break;
      } while (owner.hasMoreMessages || this.feed.nextCursor);
      if (!valid()) return;
      const reveal = this.revealOlder && boundary > 0;
      let destination: ReadingAnchor | undefined = anchor;
      if (reveal) {
        let index = boundary - 1;
        for (let i = index; i >= 0; i--) {
          if (this.lines[i].message?.role === 'user') { index = i; break; }
        }
        destination = { id:this.lines[index].readingId, offset:0, atEnd:false };
      }
      if (destination && (reveal || !this.userScrolling)) {
        const focus = destination;
        this.getUIContext().postFrameCallback(new ConversationFrame(() => {
          if (!valid()) return;
          const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', focus.id);
          if (index < 0) return;
          this.scroller.scrollToIndex(index + this.readingPrefix(), false, ScrollAlign.START, { extraOffset:LengthMetrics.vp(-focus.offset) });
        }));
      }
    } finally { if (epoch === this.readingEpoch) { this.readingLoading = false; this.revealOlder = false; } }
  }
  private retryReading(): void {
    if (!this.readingAnchorReady) { this.readingKey = ''; this.syncReading(); }
    else { this.readingCursors.clear(); this.readingFailed = false; this.scheduleReading(); }
  }
  private recordReading(start: number): void {
    if (!this.active || this.readingRestoring) return;
    // A growing or newly laid out Agent transcript can be off the bottom before the pending scroll runs.
    // Only a user gesture or an explicit navigation target detaches it from the latest output.
    if (this.model.selected.kind !== 'session') this.atEnd = this.scroller.isAtEnd();
    this.updateJumpAvailability();
    const prefix = this.readingPrefix(), index = Math.max(prefix, start), line = this.lines[index - prefix];
    if (!line) return;
    try {
      const rectangle = this.scroller.getItemRect(index);
      this.anchor = { id: line.readingId, offset: rectangle.y, atEnd: this.atEnd };
      if (this.scrollingByHand) this.lastManualAnchor = this.atEnd ? undefined : { id: line.readingId, offset: rectangle.y, atEnd: false };
    } catch (_) {}
  }
  private trackScrollMotion(offset: number, source: ScrollSource): void {
    if (!offset || source === ScrollSource.SCROLLER || source === ScrollSource.SCROLLER_ANIMATION || source === ScrollSource.EDGE_EFFECT) return;
    if (source === ScrollSource.DRAG && (this.fieldFocused || (this.environment?.keyboardHeightPx || 0) > 0) && !this.draftEditorOpen) {
      this.inlineField?.stopEditing();
    }
    if (this.readingHeader && this.headerOwner && this.active && !this.readingRestoring && this.admission()) {
      const drag=source===ScrollSource.DRAG || source===ScrollSource.SCROLL_BAR || source===ScrollSource.OTHER_USER_INPUT;
      if (drag || source===ScrollSource.FLING || source===ScrollSource.SCROLL_BAR_FLING)
        this.readingHeader.scroll(this.headerOwner,offset,!drag);
    }
    this.readingMotion++; this.scrollingByHand = true;
    if (this.searchHitId && this.seekingHit) this.readingRestoring = false;
  }
  private sampleDragAnchor(): void {
    if (!this.scrollingByHand) return;
    const now = Date.now();
    if (now - this.lastDragSample < 100) return;
    this.lastDragSample = now;
    this.recordReading(this.firstVisibleIndex);
  }

  private finishReadingMotion(): void {
    if (!this.scrollingByHand) return;
    this.scrollingByHand = false;
    if (!this.active || this.readingRestoring) return;
    // The disappearing composer can resize the list during navigation. Persist the last position the reader chose.
    this.lastManualAnchor = this.scroller.isAtEnd() ? undefined : this.visibleReadingAnchor();
    this.manuallyReading = this.lastManualAnchor !== undefined;
    if (this.readingHeader && this.headerOwner && this.admission()) {
      let near=this.scroller.isAtEnd();
      const last=this.readingPrefix()+this.lines.length-1;
      if (!near && last>=0 && this.lastVisibleIndex>=last) {
        const row=this.scroller.getItemRect(last);
        near=row.height>0 && row.y+row.height+this.transcriptEndInset()-this.transcriptHeight<40;
      }
      this.readingHeader.settle(this.headerOwner,near);
    }
  }
  private selectReadingText(line: string, selected: boolean): void {
    if (selected) this.selectedReadingLine = line;
    else if (this.selectedReadingLine === line) this.selectedReadingLine = '';
    if (this.readingHeader && this.headerOwner) this.readingOverlayChanged();
  }
  private keepSelectedReadingVisible(next: number, change: number): boolean {
    const selected = this.selectedReadingLine, owner = this.model;
    if (!selected || !this.active || !this.mounted || !this.admission() || owner.selected.kind !== 'session' ||
      !owner.isForegroundChat() || this.readingRestoring || this.fieldFocused || this.draftEditorOpen || this.searchPresented ||
      this.actionsVisible || this.environment.keyboardHeightPx || this.transcriptHeight <= 0) return false;
    const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', selected);
    if (index < 0) return false;
    const listIndex = this.readingPrefix()+index, before = this.scroller.getItemRect(listIndex);
    const top = Math.max(0,before.y), bottom = Math.min(this.transcriptHeight,before.y+before.height);
    if (before.height <= 0 || bottom <= top) return false;
    const focus = (top+bottom)/2, fraction = (focus-before.y)/before.height;
    const generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target(), motion = this.readingMotion;
    const valid = (): boolean => this.active && this.mounted && this.admission() && this.typeChange === change && this.readingMotion === motion &&
      this.environment.fontScale === next && this.model === owner && owner.owns(generation,scope) && owner.target() === target &&
      this.lines[index]?.id === selected && (!this.selectedReadingLine || this.selectedReadingLine === selected) &&
      !this.fieldFocused && !this.draftEditorOpen && !this.searchPresented && !this.actionsVisible && !this.environment.keyboardHeightPx;
    const context = this.getUIContext(), observer = context.getUIObserver();
    const afterLayout = (): void => {
      observer.off('didLayout',afterLayout);
      if (!valid()) return;
      const realign = (): void => {
        if (!valid()) return;
        const row = this.scroller.getItemRect(this.readingPrefix()+index);
        if (row.height <= 0) return;
        const point = row.y+fraction*row.height;
        if (point < 0 || point > this.transcriptHeight) this.scroller.scrollBy(0,point-Math.min(focus,this.transcriptHeight));
      };
      const row = this.scroller.getItemRect(this.readingPrefix()+index);
      if (row.height <= 0) {
        this.scroller.scrollToIndex(this.readingPrefix()+index,false,ScrollAlign.START,{ extraOffset:LengthMetrics.vp(-top) });
      }
      context.postFrameCallback(new ConversationFrame(realign));
    };
    observer.on('didLayout',afterLayout);
    return true;
  }
  private canReflowManualHistory(): boolean {
    return this.mounted && this.active && this.admission() && this.model.selected.kind === 'session' && this.model.isForegroundChat() &&
      this.manuallyReading && !!this.lastManualAnchor && this.jumpAvailable && !this.atEnd && !this.scrollingByHand && !this.readingRestoring && !this.readingLoading &&
      !this.searchPresented && !this.searchHitId && !this.seekingHit && !this.highlightedLine && this.decisionTool === undefined &&
      !this.selectedReadingLine && !this.readingMenuLine && !this.fieldFocused && !this.draftEditorOpen &&
      this.selectionStart === this.selectionEnd && !this.environment.keyboardHeightPx && !this.model.draftLoading && !this.model.draft &&
      !this.model.sourceContext && !this.attachments.attachments.length && !this.attachmentSheet && !this.chooser.session && !this.actionsVisible;
  }
  @Monitor('environment.fontScale') readingTextSizeChanged(change: IMonitor): void {
    const size = change.value<number>('environment.fontScale');
    if (size) this.reflowReadingSize(size.before, size.now);
  }
  private transcriptEndInset(): number {
    if (!this.lines.length) return 0;
    if (this.model.selected.kind === 'session') return 44;
    // On iPhone the newest briefing card rests 40 pt above the pinned decision dock.
    // Keep that space in the scrolling list so older messages can still reach the dock.
    const phoneDock = this.assistantDockVisible && this.availableWidth > 0 && this.availableWidth < 600;
    return this.model.selected.kind === 'conversation' && phoneDock ? 32 + Tokens.gap : 0;
  }
  private sampleVisibleReadingRows(): void {
    if (!this.active || this.model.selected.kind !== 'session' || this.transcriptHeight <= 0 || !this.lines.length) return;
    const scale = this.environment.fontScale, width = this.availableWidth;
    if (width !== this.measuredWidth) {
      this.measuredRows.clear(); this.precedingRows.clear();
      this.measuredScale = scale; this.measuredWidth = width; this.precedingScale = -1;
    } else if (scale !== this.measuredScale) {
      const previous = this.measuredRows;
      this.measuredRows = scale === this.precedingScale ? this.precedingRows : new Map<number, MeasuredReadingRow>();
      this.precedingRows = previous; this.precedingScale = this.measuredScale; this.measuredScale = scale;
    }
    const prefix = this.readingPrefix();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(this.lines.length-1,this.lastVisibleIndex-prefix);
    const keepAhead = Math.max(32,(last-first+1)*4);
    this.measuredRows.forEach((_v: MeasuredReadingRow, index: number): void => {
      if (index < first || index > last+keepAhead) this.measuredRows.delete(index);
    });
    try {
      const count = this.lines.length, tail = this.lines[count-1], end = this.scroller.getItemRect(prefix+count-1);
      const aligned = end.height > 0 && Math.abs(end.y+end.height+this.transcriptEndInset()-this.transcriptHeight) < 0.67;
      for (let index = first; index <= last; index++) {
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height <= 0) continue;
        const line = this.lines[index], previous = this.measuredRows.get(index);
        const retained = previous?.line === line && previous.tail === tail && previous.count === count &&
          Math.abs(previous.height-rect.height) < 0.67 ? previous.atNewest : undefined;
        this.measuredRows.set(index,{ line: line, height: rect.height, count: count, tail: tail,
          atNewest: aligned ? rect.y-this.transcriptHeight : retained });
      }
    } catch (_) { /* A row may leave the measured native viewport before the callback. */ }
  }
  private captureReadingFrame(scale: number, distance: number): void {
    if (this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return;
    const count = this.lines.length, prefix = this.readingPrefix(), rows = new Map<number,MeasuredReadingRow>();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(count-1,this.lastVisibleIndex-prefix);
    try {
      for (let index = first; index <= last; index++) {
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height > 0) rows.set(index,{ line:this.lines[index], height:rect.height, count:count,
          tail:this.lines[count-1], atNewest:rect.y-this.transcriptHeight-distance });
      }
    } catch (_) { return; }
    if (!rows.size) return;
    if (this.lastReadingFrame?.scale !== scale) this.priorReadingFrame = this.lastReadingFrame;
    this.lastReadingFrame = { scale:scale,width:this.availableWidth,epoch:this.readingEpoch,rows:rows };
  }
  private readingFrameForSize(scale: number): ReadingFrameOrigin | undefined {
    if (this.lastReadingFrame?.scale === scale) return this.lastReadingFrame;
    return this.priorReadingFrame?.scale === scale ? this.priorReadingFrame : undefined;
  }
  private measuredDistanceFromNewest(scale: number, reference?: ReadingFrameOrigin): number | undefined {
    if (reference ? reference.scale !== scale || reference.width !== this.availableWidth || reference.epoch !== this.readingEpoch :
      this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return undefined;
    const count = this.lines.length, prefix = this.readingPrefix();
    const first = Math.max(0,this.firstVisibleIndex-prefix), last = Math.min(count-1,this.lastVisibleIndex-prefix);
    const rows = reference ? reference.rows : this.measuredRows;
    let distance: number | undefined;
    try {
      for (let index = first; index <= last; index++) {
        const saved = rows.get(index);
        if (saved?.atNewest === undefined || saved.line !== this.lines[index] || saved.count !== count || saved.tail !== this.lines[count-1]) continue;
        const rect = this.scroller.getItemRect(prefix+index);
        if (rect.height <= 0 || Math.abs(rect.height-saved.height) >= 0.67) continue;
        const measured = Math.max(0,rect.y-this.transcriptHeight-saved.atNewest);
        if (distance !== undefined && Math.abs(measured-distance) > 0.67) return undefined;
        distance = measured;
      }
    } catch (_) { return undefined; }
    return distance;
  }
  private readingBoundary(scale: number, requested: number = -1, reference?: ReadingFrameOrigin): ReadingBoundary | undefined {
    if (this.measuredScale !== scale || this.measuredWidth !== this.availableWidth) return undefined;
    const prefix = this.readingPrefix(), last = Math.min(this.lines.length-1,this.lastVisibleIndex-prefix);
    if (last < 0) return undefined;
    try {
      if (requested === this.lines.length) {
        const physical = (reference ? this.measuredDistanceFromNewest(scale,reference) : undefined) ?? this.measuredDistanceFromNewest(scale);
        if (physical !== undefined) return { nextIndex: requested, fromBottom: physical-this.transcriptEndInset() };
      }
      if (requested >= 0 && requested < this.lines.length) {
        const destination = this.scroller.getItemRect(prefix+requested);
        if (destination.height > 0) return { nextIndex: requested, fromBottom: destination.y-this.transcriptHeight };
        if (requested <= last) return undefined;
      }
      const rect = this.scroller.getItemRect(prefix+last);
      if (rect.height <= 0) return undefined;
      return measuredReadingBoundary(last,rect.y+rect.height,this.transcriptHeight,Tokens.gap,this.lines.length,
        (index: number): number => {
          const row = this.measuredRows.get(index);
          return row && row.line === this.lines[index] ? row.height : 0;
        },requested);
    } catch (_) { return undefined; }
  }
  private distanceFromTranscriptEnd(scale: number): number {
    if (this.transcriptHeight <= 0 || !this.lines.length) return -1;
    try {
      const end = this.scroller.getItemRect(this.readingPrefix()+this.lines.length-1);
      if (end.height > 0 && Number.isFinite(end.y)) {
        return Math.max(0,end.y+end.height+this.transcriptEndInset()-this.transcriptHeight);
      }
      const physical = this.measuredDistanceFromNewest(scale);
      if (physical !== undefined) return physical;
      const prior = this.tailPosition;
      if (prior && prior.scale === scale && prior.count === this.lines.length && this.lines[prior.count-1]?.readingId === prior.lastId &&
        this.lines[prior.index]?.readingId === prior.id) {
        const row = this.scroller.getItemRect(this.readingPrefix()+prior.index);
        if (row.height > 0 && Math.abs(row.height-prior.rowHeight) < 0.5) {
          return Math.max(0,prior.distance + row.y-this.transcriptHeight-prior.fromViewportBottom);
        }
      }
      // contentSize excludes the content end inset. The offset and the native viewport are both in vp.
      const distance = this.scroller.contentSize().height + this.transcriptEndInset() -
        this.scroller.currentOffset().yOffset - this.transcriptHeight;
      return Number.isFinite(distance) ? Math.max(0,distance) : -1;
    } catch (_) { return -1; }
  }
  private rememberTailPosition(known: number = -1): void {
    this.sampleVisibleReadingRows();
    if (!this.active || this.readingRestoring || this.model.selected.kind !== 'session' || !this.lines.length ||
      this.transcriptHeight <= 0 || known < 0 && !this.scrollingByHand && !this.atEnd) return;
    try {
      const scale = this.environment.fontScale;
      const distance = known >= 0 ? known : this.distanceFromTranscriptEnd(scale);
      if (distance < 0) return;
      const prefix = this.readingPrefix(), index = Math.min(this.lines.length-1,Math.max(0,Math.floor((this.firstVisibleIndex+this.lastVisibleIndex)/2)-prefix));
      const row = this.scroller.getItemRect(prefix+index);
      if (row.height > 0) this.tailPosition = { index:index,id:this.lines[index].readingId,scale:scale,
        fromViewportBottom:row.y-this.transcriptHeight,rowHeight:row.height,distance:distance,
        count:this.lines.length,lastId:this.lines[this.lines.length-1].readingId };
    } catch (_) { /* A row can leave the measured area before the scroll callback runs. */ }
  }
  private settleReadingBoundary(index: number, expected: number, scale: number, current: () => boolean, reference?: ReadingFrameOrigin): void {
    let previous = NaN, stable = 0, frames = 0, corrections = 0;
    const inspect = (): void => {
      if (!current()) return;
      this.sampleVisibleReadingRows();
      const measured = this.readingBoundary(scale,index,reference);
      const position = measured ? measured.fromBottom : NaN;
      stable = Math.abs(position-previous) < 0.35 ? stable+1 : 0;
      previous = position; frames++;
      if (frames < 10 && stable < 2) {
        this.getUIContext().postFrameCallback(new ConversationFrame(inspect)); return;
      }
      // An estimated native scroll offset can already equal the request while real rows still lie elsewhere.
      // A correction uses only the measured row geometry for this width, type size and transcript.
      if (measured && Math.abs(position-expected) > 0.67 && corrections < 2) {
        this.scroller.scrollBy(0,position-expected); corrections++; previous = NaN; stable = 0; frames = 0;
        this.getUIContext().postFrameCallback(new ConversationFrame(inspect)); return;
      }
      this.lastManualAnchor = this.visibleReadingAnchor() || this.lastManualAnchor;
      if (index === this.lines.length) this.rememberTailPosition(Math.max(0,(measured ? position : expected)+this.transcriptEndInset()));
    };
    this.getUIContext().postFrameCallback(new ConversationFrame(inspect));
  }
  private reflowReadingSize(before: number, next: number): void {
    const change = ++this.typeChange;
    if (before === next || this.keepSelectedReadingVisible(next,change) || !this.canReflowManualHistory()) return;
    const crossesClass = readingSizeClassChanges(before, next);
    const range = crossesClass ? undefined : this.readingBoundary(before);
    const boundary = range && range.nextIndex < this.lines.length ? range : undefined;
    const oldFrame = this.readingFrameForSize(before);
    const observed = !crossesClass && !boundary && oldFrame ? this.measuredDistanceFromNewest(before,oldFrame) : undefined;
    const distance = crossesClass || boundary ? 0 : observed ??
      (range ? Math.max(0,range.fromBottom+this.transcriptEndInset()) : this.distanceFromTranscriptEnd(before));
    if (distance < 0) return;
    const reference = this.readingFrameForSize(next);
    // Preserve the measured positions before the type change. After returning to a size, native estimates for
    // off-screen row heights may still be stale even while these same visible rows are correctly placed.
    if (observed !== undefined || range?.nextIndex === this.lines.length) this.captureReadingFrame(before,distance);
    const epoch = this.readingEpoch, motion = this.readingMotion, target = this.model.target();
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const count = this.lines.length, last = this.lines[count-1];
    const current = (): boolean => change === this.typeChange && this.readingEpoch === epoch &&
      this.readingMotion === motion && this.environment.fontScale === next && this.model.owns(generation,scope) &&
      this.model.target() === target && this.lines.length === count && this.lines[count-1] === last &&
      this.canReflowManualHistory();
    const observer = this.getUIContext().getUIObserver();
    const afterLayout = (): void => {
      observer.off('didLayout', afterLayout);
      if (!current()) return;
      if (crossesClass) { this.jumpToLatest(); return; }
      let previousExtent = -1, previousViewport = -1, stableFrames = 0, remaining = 12;
      const afterResize = (): void => {
        if (!current()) return;
        const extent = this.scroller.contentSize().height, viewport = this.transcriptHeight;
        stableFrames = Math.abs(extent-previousExtent) < 0.1 && Math.abs(viewport-previousViewport) < 0.1 ? stableFrames+1 : 0;
        previousExtent = extent; previousViewport = viewport;
        if (stableFrames < 2 && --remaining > 0) {
          this.getUIContext().postFrameCallback(new ConversationFrame(afterResize));
          return;
        }
        // The inverted iPhone transcript keeps the distance from its newest row within a size class.
        // Native end alignment recalculates the off-screen tail without materializing an entire long history.
        if (boundary) {
          this.tailPosition = undefined;
          this.scroller.scrollToIndex(this.readingPrefix()+boundary.nextIndex,false,ScrollAlign.START,
            { extraOffset:LengthMetrics.vp(-(viewport+boundary.fromBottom)) });
        } else {
          this.scroller.scrollToIndex(this.readingPrefix()+count-1,false,ScrollAlign.END,{ extraOffset:LengthMetrics.vp(-distance) });
        }
        this.settleReadingBoundary(boundary ? boundary.nextIndex : count,
          boundary ? boundary.fromBottom : distance-this.transcriptEndInset(),next,current,reference);
      };
      this.getUIContext().postFrameCallback(new ConversationFrame(afterResize));
    };
    observer.on('didLayout', afterLayout);
  }
  private approachHistory(start: number): void {
    if (start < this.firstVisibleIndex) this.pageHistory(start);
  }
  /** At the top, a pull reads the next page even when the list did not move; a failed page is read again. */
  private pullHistory(offset: number): void {
    if (offset < 0 && this.firstVisibleIndex < this.readingPrefix()) { this.autoEarlierBudget.rearmForGesture(); this.pageHistory(this.firstVisibleIndex); }
  }
  private reachedEarliest(): void {
    if (this.userScrolling) { this.autoEarlierBudget.rearmForGesture(); this.pageHistory(this.firstVisibleIndex); }
  }
  /** Read the next older page as the reader nears the top. Each page is read once, unless its read failed. */
  private pageHistory(start: number): void {
    const cursor = this.model.oldestTranscriptSeq;
    const retry = this.earlierFailed && Date.now() - this.earlierFailedAt >= historyRetryMs;
    if (this.model.selected.kind !== 'session' || !this.userScrolling || this.atEnd ||
      this.readingLoading || !this.model.hasMoreMessages || cursor <= 0 || (this.autoPageCursor === cursor && !retry) ||
      start > this.readingPrefix() + 5 || !this.autoEarlierBudget.allowAutoFill()) return;
    this.autoPageCursor = cursor;
    void this.loadEarlier(false);
  }
  @Local atEnd: boolean = true;
  @Local jumpAvailable: boolean = false;
  @Local private latestPressed: boolean = false;
  @Local private sendPressed: boolean = false;
  private transcriptHeight: number = 0;
  private lastKeyboardHeightPx: number = 0;
  @Monitor('environment.keyboardHeightPx')
  private keyboardHeightChanged(): void {
    const next = this.environment.keyboardHeightPx;
    const prev = this.lastKeyboardHeightPx;
    this.lastKeyboardHeightPx = next;
    if (next === prev || !this.active || this.readingRestoring || this.showWelcome()) return;
    if (next > 0 && this.atEnd) {
      this.atEnd = true;
      this.anchor.atEnd = true;
      const epoch = this.readingEpoch, motion = this.readingMotion;
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (!this.active || this.readingEpoch !== epoch || this.readingRestoring || this.showWelcome()) return;
        if (this.atEnd && this.readingMotion === motion) {
          Motion.run(this.getUIContext(), Motion.keyboard(this.environment), () => {
            this.scroller.scrollEdge(Edge.Bottom);
          });
        }
      }));
    }
  }
  private transcriptViewportChanged(height:number):void {
    if (!Number.isFinite(height) || height <= 0 || Math.abs(height-this.transcriptHeight) < 0.1) return;
    this.transcriptHeight = height;
    if (this.active && !this.readingRestoring) this.timelinePositionChanged();
  }
  private updateJumpAvailability(): void {
    if (this.atEnd || !this.lines.length || this.transcriptHeight <= 0) {
      this.jumpAvailable = false;
      return;
    }
    const index = this.readingPrefix() + this.lines.length - 1;
    if (this.lastVisibleIndex < index) {
      this.jumpAvailable = this.lastVisibleIndex >= 0;
      return;
    }
    // A visible last row can be taller than the viewport. iPhone allows a 100pt
    // glance above the latest reply before the arrow appears.
    try {
      const last = this.scroller.getItemRect(index);
      this.jumpAvailable = last.height > 0 && last.y + last.height - this.transcriptHeight > 100;
    } catch (_) { /* The row can leave the viewport between the index and geometry callbacks. */ }
  }
  private userScroll(offset: number, source: ScrollSource): void {
    if (!offset || ![ScrollSource.DRAG, ScrollSource.FLING, ScrollSource.OTHER_USER_INPUT,
      ScrollSource.SCROLL_BAR, ScrollSource.SCROLL_BAR_FLING].includes(source)) return;
    this.trackScrollMotion(offset, source);
    this.userScrolling = true;
    this.relationAnchor = undefined;
    if (offset < 0) this.atEnd = false; else this.autoEarlierBudget.observeUserScroll(offset);
    if (!this.atEnd && !this.resumeHistory) this.trackHistoryRendering(this.lastVisibleIndex);
  }
  private reachedLatest(): void {
    if (!this.active || this.relationAnchor || this.photoOpen || !this.scroller.isAtEnd()) return;
    this.atEnd = true; this.unseenLatest = false;
  }
  private jumpToLatest(): void {
    this.relationAnchor = undefined;
    if (this.readingHeader && this.headerOwner) this.readingHeader.overlay(this.headerOwner,'jump',false);
    this.readingMotion++; this.inspectionRevision++; this.inspectingWork = false; this.userScrolling = false;
    this.tailPosition = undefined; this.scrollingByHand = false; this.lastManualAnchor = undefined; this.jumpAvailable = false;
    if (this.anchor) this.anchor.atEnd = true;
    this.followEpoch = -1;
    this.atEnd = true; this.unseenLatest = false;
    if (this.resumeHistory) this.releaseHistoryRendering();
    if (this.timelinePending) this.syncTimeline();
    if (this.readingPlan) this.setPlanReading(this.readingPlan, false);
    this.scroller.scrollEdge(Edge.Bottom);
    this.followReading();
  }
  private smoothJumpToLatest(): void {
    Haptics.tap();
    this.jumpToLatest();
  }
  @Monitor('questions.shown','attachmentSheet','draftEditorOpen','modeMenuOpen','searchPresented','fieldFocused','headerOwner')
  readingOverlayChanged():void {
    this.readingHeader?.overlay(this.headerOwner,'chat-editor',this.questions.shown || this.attachmentSheet || this.draftEditorOpen ||
      this.modeMenuOpen || this.searchPresented || this.fieldFocused || !!this.selectedReadingLine);
  }
  private releaseHistoryRendering(): void {
    const resume = this.resumeHistory;
    this.resumeHistory = undefined;
    resume?.();
  }
  private trackHistoryRendering(last: number): void {
    const hold = this.active && this.userScrolling && !this.atEnd &&
      this.model.selected.kind === 'session' && (this.scrollingByHand || last < this.readingPrefix() + this.lines.length - 1);
    if (hold && !this.resumeHistory) this.resumeHistory = this.model.holdHistoryRendering();
    else if (!hold && this.resumeHistory) this.releaseHistoryRendering();
  }
  private finishScroll(): void {
    if (this.userScrolling) this.reachedLatest();
    if (this.scrollingByHand) {
      this.recordReading(this.firstVisibleIndex);
      this.rememberTailPosition();
    }
    this.lastDragSample = 0;
    this.finishReadingMotion();
    this.userScrolling = false;
    if (this.resumeHistory) this.releaseHistoryRendering();
    if (this.timelinePending) this.syncTimeline();
    this.tailLayoutChanged();
  }
  private tailLayoutChanged(): void {
    if (this.active && this.atEnd && !this.userScrolling && !this.scroller.isAtEnd()) this.followReading();
  }
  @Local availableHeight: number = 800;
  @Local availableWidth: number = 360;
  @Local environment: NativeEnvironment = nativeEnvironment;
  // Keep native input, IME composition and transcript nodes stable for this view.
  // Re-entering the conversation may sample a newly available native capability.
  private useNativeHover: boolean = nativeEnvironment.nativeHoverAvailable;
  @Local controlsHeight: number = 80;
  private controlsScroller: Scroller = new Scroller();
  @Local measuredDecision: string = '';
  @Local fieldFocused: boolean = false;
  @Local draftEditorOpen: boolean = false;
  @Local modeMenuOpen:boolean=false;
  @Local draftEditorFocused: boolean = false;
  private inlineField: TextAreaController = new TextAreaController();
  @Local private inlineDraftLines: number = 1;
  private inlineLayoutObserver?: UIObserver;
  private readonly readInlineLayout = (): void => {
    if (!this.fieldFocused || this.draftEditorOpen || !this.active) return;
    const count = this.inlineField.getTextContentLineCount();
    if (Number.isFinite(count) && count >= 0) {
      const lines = Math.max(1, Math.min(7, count));
      if (lines !== this.inlineDraftLines) this.inlineDraftLines = lines;
    }
  };
  private setComposerTextInputFocus(page: boolean, focused: boolean): void {
    if (page) {
      if (this.pageTextInputActive === focused) return;
      this.pageTextInputActive = focused;
    } else {
      if (this.inlineTextInputActive === focused) return;
      this.inlineTextInputActive = focused;
      this.clipboardOffer.setInlineComposerFocus(focused);
    }
    if (focused) this.environment.enterTextInput();
    else this.environment.leaveTextInput();
  }
  private focusInlineEditor(): void {
    this.fieldFocused = true;
    if (!this.inlineLayoutObserver) {
      // Nested conversation pages share the accessibility id. Read only this focused
      // controller after the window's layout; never select a text field by that shared id.
      this.inlineLayoutObserver = this.getUIContext().getUIObserver();
      this.inlineLayoutObserver.on('didLayout', this.readInlineLayout);
    }
    this.readInlineLayout();
  }
  private releaseInlineLayout(): void {
    this.inlineLayoutObserver?.off('didLayout', this.readInlineLayout);
    this.inlineLayoutObserver = undefined;
  }
  private composingReturn: boolean = false;
  private allowLineBreak: boolean = false;
  private returnKeyMode: string = '';
  private modifierRevision: number = 0;
  private returnDispatching: boolean = false;
  private inputRevision: number = 0;
  private pageField: TextAreaController = new TextAreaController();
  private draftEditorOwner: string = '';
  private selectionStart: number = 0;
  private selectionEnd: number = 0;
  private parkedStart: number = 0;
  private parkedEnd: number = 0;
  private refocusInline: boolean = false;
  @Local editorDismissed: boolean = false;
  private editorController: TextAreaController = new TextAreaController();
  private dismissEditor(): void {
    if (!this.fieldFocused) return;
    this.editorDismissed = true;
    this.editorController.stopEditing();
    this.getUIContext().getFocusController().clearFocus();
    this.fieldFocused = false;
  }
  @Local composerWidth: number = 360;
  @Local composerFrameWidth: number = 0;
  @Local composerFrameHeight: number = 0;
  @Local private queueSendNowTarget: string = '';
  @Local private relayDelivery: RelayDelivery = new RelayDelivery();
  @Local private starred: StarredStore = starredStore;
  @Local decisionPager: DecisionPager = new DecisionPager();
  @Local questions: QuestionWorkspace = new QuestionWorkspace();
  @Local questionInset: number = 0;
  @Local private reanswerOpen: boolean = false;
  @Local private reanswerTarget: ReanswerSession | undefined = undefined;
  private questionNodeId: string = 'chat.question.' + util.generateRandomUUID();
  private questionLayoutReady: boolean = false;
  private presentedQuestion: QuestionSheet | undefined;
  @Local chooser: ComposerOverlayWorkspace = new ComposerOverlayWorkspace();
  @Local chooserItems: ComposerChoice[] = [];
  @Local chooserHeights: number[] = [];
  private actionIntent: ComposerActionIntent | undefined;
  @Local editorLeft: number = 0;
  @Local editorTop: number = 0;
  @Local editorWidth: number = 0;
  @Local editorHeight: number = 0;
  @Local contentTop: number = 0;
  private editorAnchorId: string = 'chat.editor.' + util.generateRandomUUID();
  @Local attachmentSheet: boolean = false;
  @Local contextKind: string = '';
  @Local attachmentInset: number = 0;
  private attachmentNodeId: string = 'chat.attachment.' + util.generateRandomUUID();
  private attachmentLayoutReady: boolean = false;
  @Computed get restingSize(): ComposerSize { return restingComposerSize(this.environment.fontScale, this.environment.isCompactSlab); }
  private composerActionSize(): number { return this.composerAvailable() ? this.restingSize.target : Tokens.touch; }
  private inlineKeyboardAction(): boolean { return this.fieldFocused || this.environment.keyboardHeightPx > 0; }
  private leftActionWidth(size: number): number { return this.orderedComposerTools.length ? 0 : size; }
  private hasInlineDictation(): boolean {
    return !this.orderedComposerTools.length && this.composerPinned('module/voice/dictation');
  }
  private hasInlineDraftExpand(): boolean {
    return !this.orderedComposerTools.length && this.composerPinned('core/composer.expand') && this.offersDraftEditor();
  }
  private hasComposerAction(): boolean {
    return this.sending || !!this.model.draft.trim() || this.attachments.attachments.length > 0 || !!this.model.sourceContext || this.primaryStop();
  }
  private trailingActionWidth(size: number): number {
    const explicitlyExpanded = this.fieldFocused || this.modeMenuOpen || this.model.draft.length > 0 ||
      this.attachments.attachments.length > 0 || !!this.model.sourceContext;
    const micWidth = !this.hasInlineDictation() ||
      (this.voiceHost?.talkMode && !explicitlyExpanded && this.composerAvailable()) ? 0 : size;
    return micWidth + (this.hasComposerAction() ? Tokens.touch : 0);
  }
  private expandedComposer(): boolean {
    if (this.fieldFocused || this.modeMenuOpen || (!this.editorDismissed && this.model.draft.length > 0) ||
      this.attachments.attachments.length > 0 || !!this.model.sourceContext) return true;
    const candidate = this.environment.keyboardHeightPx === 0 && this.composerAvailable() ? this.restingSize.target : Tokens.touch;
    const leading = this.leftActionWidth(candidate);
    const available = this.composerWidth - leading - this.trailingActionWidth(candidate) - (leading ? 2 : 1) * Tokens.gap;
    return available < Tokens.minimumInput;
  }
  private restingComposer(): boolean {
    return this.environment.keyboardHeightPx === 0 && !this.expandedComposer() && this.composerAvailable();
  }
  private readonly composerStroke: number = 0.7;
  private restingStrokePx(): number {
    return Math.max(1, Math.round(this.getUIContext().vp2px(this.composerStroke)));
  }
  private composerPadding(): Padding {
    if (!this.restingComposer() && !this.expandedComposer()) return { left: 5, right: 5, top: 3, bottom: 3 };
    // ArkUI lays out the border and padding separately. Round their combined
    // 4vp / 2vp insets once so the stroke cannot cost either edge a device pixel.
    const ui = this.getUIContext(), stroke = this.restingStrokePx();
    const side = String(Math.max(0, Math.round(ui.vp2px(Tokens.fine)) - stroke)) + 'px';
    const end = String(Math.max(0, Math.round(ui.vp2px(this.expandedComposer() ? Tokens.gap : 2)) - stroke)) + 'px';
    return { left: side, right: side, top: this.expandedComposer() ? 0 : end, bottom: end };
  }
  @Computed get compactDraftSpace(): CompactDraftRoom | undefined {
    const env = this.environment;
    if (!env.isFullScreen || !env.windowWidthPx || !env.windowHeightPx || !env.safeBottomPx) return undefined;
    const ui = this.getUIContext(), height = ui.px2vp(env.windowHeightPx);
    return compactDraftRoom(ui.px2vp(env.windowWidthPx),height,this.availableWidth,ui.px2vp(env.safeTopPx),
      Math.max(0,height-ui.px2vp(env.safeBottomPx)),ui.px2vp(env.keyboardHeightPx),env.isFullScreen,env.nativeHoverAvailable);
  }
  private stackedAgentDraft(): boolean {
    return this.active && !!this.model.draft && !!this.model.decision && this.model.selected.kind === 'session' &&
      this.model.pendingDecisions.length > 1 && !this.attachments.attachments.length && !this.model.sourceContext;
  }
  private preferredCardSpace(room: CompactDraftRoom): number {
    return this.environment.keyboardHeightPx > 0 ? 44 : room.page / 2;
  }
  private sharedDraftLimit(room: CompactDraftRoom): number {
    // One unit of list remains. The count has an 8vp gap below it. From the
    // card viewport to the field are 12vp of group spacing and 16vp of text inset.
    const fixed = 1 + this.agentCountHeight + Tokens.gap + Tokens.inset + Tokens.page + this.composerActionSize() + Tokens.page;
    return Math.max(this.readingSize.height(1), room.visible - fixed - this.preferredCardSpace(room));
  }
  @Computed get floatsDraftHeader(): boolean {
    if (!this.stackedAgentDraft() || !this.compactDraftSpace) return false;
    return this.readingSize.height(Math.min(6,this.visibleDraftLines)) > this.sharedDraftLimit(this.compactDraftSpace);
  }
  private announcedFloatingHeader: boolean = false;
  @Monitor('floatsDraftHeader') publishDraftHeader(): void {
    const next = this.floatsDraftHeader;
    if (next !== this.announcedFloatingHeader) { this.announcedFloatingHeader = next; this.onLongDraftHeader(next); }
  }
  private controlsPadding(): Padding {
    const resting = this.restingComposer(), side = resting || this.expandedComposer() ? Tokens.inset : Tokens.page;
    const space = this.expandedComposer() || this.assistantDockVisible && resting ? this.compactDraftSpace : undefined;
    const stack = space && this.stackedAgentDraft();
    // The native Agent tray has two units of bottom padding when its keyboard is closed.
    const top = stack ? Math.max(0, Tokens.fine - (this.environment.keyboardHeightPx > 0 ? 0 : 2) -
      this.getUIContext().px2vp(this.restingStrokePx())) : Tokens.gap;
    return { left: side, right: side, top: top, bottom: (resting || this.expandedComposer() ? Tokens.gap : Tokens.footer) + (space?.bottomLift ?? 0) };
  }
  private verticalActions(): boolean {
    // The tools are icon buttons with vp touch targets. Only wrap when their actual slots cannot fit.
    if (this.composerWidth < Tokens.composerNarrowActions) return true;
    const middle = this.composerColumns() - this.leftColumns() - this.sendColumns();
    return this.expandedComposer() && middle * this.composerWidth / this.composerColumns() < Tokens.page;
  }
  // The native grid keeps one editor mounted in both layouts. Pixel columns place each
  // control at its measured target even when it is wider than one twelfth of a phone.
  private composerColumns(): number { return Math.max(1, Math.round(this.getUIContext().vp2px(this.composerWidth))); }
  private sendColumns(): number {
    const size = this.composerActionSize();
    const trailing = this.trailingActionWidth(size);
    if (!this.expandedComposer() && trailing <= 0) return 0;
    const width = this.expandedComposer() ? Tokens.fine + (this.hasInlineDictation() ? size : 0) + (this.hasComposerAction() ? Tokens.fine + size : 0) :
      trailing + Tokens.gap;
    return Math.ceil(width * this.composerColumns() / this.composerWidth);
  }
  private leftColumns(): number {
    const size = this.composerActionSize(), leading = this.leftActionWidth(size);
    const width = this.expandedComposer() ? Tokens.fine + leading + (this.inlineKeyboardAction() ? size + (leading ? Tokens.fine : 0) : 0) :
      leading + (leading ? Tokens.gap : 0);
    return Math.ceil(width * this.composerColumns() / this.composerWidth);
  }
  private primaryStop(): boolean {
    return !this.model.draft.trim() && !this.attachments.attachments.length && this.composerAvailable() &&
      !this.model.hasSendableContext() && this.model.canStop();
  }
  @Computed get stopActionVisible(): boolean { return this.active && this.primaryStop(); }
  @Monitor('stopActionVisible')
  primaryStopChanged(): void { this.onPrimaryStop(this.stopActionVisible); }
  private maxControlsHeight(): number {
    // The shell already resizes this view to the top of the IME.
    if (this.environment.keyboardHeightPx > 0) return this.availableHeight;
    if (this.assistantDockVisible && this.model.selected.kind==='conversation') return this.availableHeight;
    if (!this.model.decision) return this.availableHeight*0.8;
    if (this.model.selected.kind === 'session') return this.availableHeight;
    const half = this.availableHeight * Tokens.decisionFraction;
    return this.model.decision.kind === 'question' ? Math.max(half, this.availableHeight - 72) : half;
  }
  @Local agentComposerHeight: number = 0;
  @Local private assistantFooterHeight: number = 0;
  @Local private assistantDockVisible: boolean = false;
  private mainDockSpace():number {
    const row=this.model.selected, env=this.environment, ui=this.getUIContext();
    if (!this.model.mainId || row.kind!=='conversation' || row.id!==this.model.mainId ||
      this.model.mainMachineId && row.machine!==this.model.mainMachineId ||
      row.group && row.group!==this.model.profile.id || row.manager && row.manager!==this.model.profile.manager ||
      !env.isFullScreen || env.nativeHoverAvailable || env.keyboardHeightPx>0) return -1;
    const width=ui.px2vp(env.windowWidthPx), height=ui.px2vp(env.windowHeightPx);
    if (!(width>0 && width<600 && height>=600 && height>width && this.availableHeight>0 && this.contentTop>0)) return -1;
    const paneTop=(env.safeBottomPx>0 ? ui.px2vp(env.safeBottomPx) : height)-this.availableHeight;
    const safeHeaderTop=Math.max(Tokens.compactStatusInset,ui.px2vp(env.safeTopPx)+Tokens.gap);
    // AssistantTopBar reserves 70 points below the safe area. Ark navigation
    // already took most of this space before offering the conversation its pane.
    const header = Math.max(0,70-Math.max(0,paneTop-safeHeaderTop));
    if (this.model.decision) {
      const fallbackAction = this.showContextMenu && !this.composerAvailable() ? Tokens.touch + Tokens.gap : 0;
      return this.availableHeight - header - Tokens.footer - fallbackAction;
    }
    if (this.assistantFooterHeight <= 0) return -1;
    return this.availableHeight - header - Number(this.controlsPadding().bottom) - this.assistantFooterHeight - Tokens.gap;
  }
  @Local agentCountHeight: number = 0;
  private agentCardsRoom(): number {
    if (this.floatsDraftHeader && this.compactDraftSpace) return this.preferredCardSpace(this.compactDraftSpace);
    const ui=this.getUIContext(), keyboard=this.environment.keyboardHeightPx>0;
    let visibleBody=this.availableHeight, page=this.availableHeight;
    const windowName=ui.getWindowName();
    if (windowName) {
      try {
        const owner=window.findWindow(windowName), rect=owner.getWindowProperties().windowRect;
        const height=ui.px2vp(rect.height), width=ui.px2vp(rect.width), origin=ui.px2vp(rect.top);
        const topInset=Math.max(0,ui.px2vp(this.environment.safeTopPx));
        const bottomInset=this.environment.safeBottomPx>0 ? Math.max(0,ui.px2vp(rect.top+rect.height-this.environment.safeBottomPx)) : 0;
        const bottom=origin+height-Math.max(bottomInset,ui.px2vp(this.environment.keyboardHeightPx));
        // The Ark navigation header is outside Conversation. Its visible body already starts below that header.
        visibleBody=Math.max(0,Math.min(this.availableHeight,bottom-this.contentTop));
        const compact=owner.getWindowStatus()===window.WindowStatusType.FULL_SCREEN && !this.environment.nativeHoverAvailable &&
          width<600 && height>width && Math.abs(width-this.availableWidth)<2;
        if (compact) {
          // The compact phone chat's half-page budget includes its header and excludes its safe areas.
          // Larger native cutouts and navigation indicators still take precedence.
          page=height-Math.max(Tokens.compactStatusInset,topInset)-Math.max(34,bottomInset);
        } else page=visibleBody;
      } catch (_) { /* Before the window attaches, use the measured conversation pane. */ }
    }
    const composer=Math.max(this.agentComposerHeight,this.restingSize.target+Tokens.footer);
    const cards=this.model.pendingDecisions, loneQuestion=cards.length<=1 && this.model.decision?.kind==='question';
    const countRoom=cards.length>1 ? this.agentCountHeight+Tokens.gap : 0;
    const remaining=visibleBody-composer-Tokens.gap-countRoom;
    const floor=Tokens.gap+1, half=page/2;
    const cap=keyboard ? remaining-floor : loneQuestion ? Math.max(half,remaining-72-floor) : half;
    return Math.max(0,Math.min(remaining,Math.max(44,cap)));
  }
  private inlineEditorMaxHeight(): number {
    if (!this.expandedComposer()) return this.composerActionSize();
    if (this.floatsDraftHeader && this.compactDraftSpace) return this.sharedDraftLimit(this.compactDraftSpace);
    const line = this.readingSize.advance;
    const actions = this.composerActionSize() * (this.verticalActions() ? 2 : 1);
    // Include the outer spacing and both borders before the first native measurement.
    // After layout this also reserves the measured quote, attachment strip and Persona task dock.
    // Session requests have a separate scroll viewport that yields room to the composer.
    // Counting the cards in its own overhead makes an oversized editor shrink and grow on successive layouts.
    const height = this.model.decision && this.model.selected.kind === 'session' ? this.agentComposerHeight : this.controlsHeight;
    const chrome = Math.max(actions + Tokens.gap + Tokens.footer + 8, this.editorHeight > 0 ? height - this.editorHeight : 0);
    const room = Math.max(this.readingSize.height(1), this.maxControlsHeight() - chrome - Tokens.page);
    const lines = Math.max(1, Math.min(6, Math.floor(room / line)));
    return this.readingSize.height(lines);
  }
  private revealOverflowingActions(): void {
    // A long attachment error or a short split window can be taller than even a one-line editor.
    if (this.active && this.fieldFocused && !this.draftEditorOpen && this.environment.keyboardHeightPx > 0 &&
      this.controlsHeight > this.maxControlsHeight() + 1) this.controlsScroller.scrollEdge(Edge.Bottom);
  }
  private measureAttachment(): void {
    if (!this.attachmentLayoutReady) return;
    const inset = nativeSheetInset(this.getUIContext(), this.attachmentNodeId, this.environment.safeBottomPx);
    if (Math.abs(inset - this.attachmentInset) > 0.1) this.attachmentInset = inset;
  }
  @Monitor('environment.safeBottomPx') safeBottomChanged(): void { this.measureAttachment(); this.measureQuestion(); this.measurePageSheet(); }
  private async selectContext(row: ResourceRow): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (this.sending || !this.attachmentSheet || !this.active) return;
    this.sending = true;
    try {
      if (await this.model.addDraftContext(row, target, generation, scope) && this.active && this.model.owns(generation, scope) && this.model.target() === target) this.attachmentSheet = false;
    } finally { this.sending = false; }
  }
  private chooserLayout(): ComposerPopupLayout {
    const heights = this.chooser.session?.kind === 'actions' ? sessionActionsChooserHeights(this.chooserHeights, this.sessionReviewMenu, this.model, this.environment.fontScale) : (this.chooserHeights.length ? this.chooserHeights : [Tokens.input]), context = this.getUIContext();
    const naturalHeight = context.px2vp(heights.reduce((sum: number, value: number) => sum + Math.round(context.vp2px(value)), 0) + Math.max(0, heights.length - 1) * Math.round(context.vp2px(Tokens.divider)));
    return composerPopupLayout({ left: this.editorLeft, top: this.editorTop, width: this.editorWidth, height: this.editorHeight },
      { width: this.getUIContext().px2vp(this.environment.windowWidthPx) || this.availableWidth,
        top: this.getUIContext().px2vp(this.environment.safeTopPx), bottom: this.contentTop + this.availableHeight },
      Math.max(...heights), naturalHeight, this.environment.fontScale,
      { ordinaryWidth: Tokens.popupWidth, maximumWidth: Tokens.readingMax, margin: Tokens.page });
  }
  private preserveInput(event: ClickEvent): boolean { return this.fieldFocused && event.source === SourceType.TouchScreen; }
  @Computed get shellPlacements(): ShellPlacements {
    return new ShellPlacements(this.model.publicPlacementRead, this.placementFormFactor);
  }
  @Computed get composerPlacements(): NativePlacementActions {
    return this.shellPlacements.composer(this.look.hiddenChatTools);
  }
  private composerPinned(id: string): boolean { return this.composerPlacements.visibility.get(id) === 'pinned'; }
  private composerMore(id: string): boolean { return this.composerPlacements.visibility.get(id) === 'more'; }
  private canShowDictation(): boolean { return !this.voiceHost.talkMode || this.expandedComposer() || !this.composerAvailable(); }
  @Computed get orderedComposerTools(): string[] {
    const native = ['core/composer.open-attachments', 'core/composer.model', 'module/voice/dictation', 'core/composer.expand'];
    const ids = native.concat(['core/composer.attach-local', 'core/composer.reference-file', 'core/composer.reference-session'])
      .filter((id: string) => this.composerPinned(id));
    const ordered = nativeActionOrder(ids, this.composerPlacements);
    // The original controls stay in their native slots unless a pin or order needs more room.
    return ids.some((id: string, index: number) => !native.includes(id) || id !== ordered[index]) ? ordered : [];
  }
  private composerModelAvailable(): boolean {
    if (this.model.decision) return false;
    if (this.isAssistantConversationRow()) return pickerAvailable(true, this.model.features);
    const identity = this.sessionIdentity;
    return this.model.selected.kind === 'session' && !!(identity.model || identity.effort || identity.speed ||
      this.model.features.includes('engine_switch') || this.model.features.includes('launcher_switch'));
  }
  private assignChooser(session: ComposerOverlaySession, surface: ComposerAttachmentSurface = 'tools'): void {
    this.chooserItems = session.kind === 'attachments' ?
      composerAttachmentChoices(session, surface, this.composerPlacements,
        this.composerMore('core/composer.model') && this.composerModelAvailable(),
        this.composerMore('core/composer.expand') && this.offersDraftEditor(), this.canShowDictation()) :
      this.actionItems.map((item: SheetInfo, index: number) => new ComposerChoice(session, String(index), item.title, undefined, item.action));
    if (session.kind === 'attachments' && surface === 'tools' && this.showContextMenu) {
      this.chooserItems = this.chooserItems.concat([new ComposerChoice(session, 'actions', tr('more'), Symbols.apps)]);
    }
    if (!this.chooserItems.length && session.kind === 'attachments') this.chooser.retire();
    this.chooserHeights = this.chooserItems.map(() => Tokens.input * Math.max(1, this.environment.fontScale));
  }
  private openAttachmentChooser(event: ClickEvent, surface: ComposerAttachmentSurface = 'tools'): void {
    this.openComposerChooser(this.preserveInput(event), surface);
  }
  private openComposerChooser(preserveInput: boolean, surface: ComposerAttachmentSurface): void {
    if (!this.composerAvailable() || this.sending || this.attachments.busy || this.model.draftLoading) return;
    this.actionIntent = undefined;
    this.attachmentContinuation = undefined;
    this.contextKind = ''; this.attachmentSheet = false;
    const session = this.chooser.open(this.model, this.active, 'attachments', 0, preserveInput);
    if (session) this.assignChooser(session, surface);
  }
  private composerOwnerKey(): string { return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.target()]); }
  private composerAvailable(): boolean {
    return this.active && !this.viewingHistory && (!this.model.decision || this.model.selected.kind === 'session' && !this.model.decisionBlocksMessage()) && this.model.canCompose();
  }
  private requestComposerActions(preserveInput: boolean): void {
    if (!this.composerAvailable() || !this.showContextMenu || this.nativeChooser('actions')) return;
    this.actionIntent = new ComposerActionIntent(this.composerOwnerKey(), preserveInput, this.actionsRequest);
    this.onShowActions();
  }
  private openFallbackActions(): void { if (!this.active || !this.showContextMenu || this.composerAvailable()) return; this.actionIntent = undefined; this.chooser.retire(); this.onShowActions(); }
  @Monitor('active', 'model.profile', 'model.selected', 'model.selected.raw', 'model.sessions', 'model.connected', 'model.decision', 'actionsVisible', 'actionsRequest', 'showContextMenu')
  chooserContextChanged(): void { this.syncChooser(); this.sessionReviewMenu.onContext(this.model, this.active && this.actionsVisible); }
  private syncChooser(): void {
    if (!this.composerAvailable()) {
      const previous = this.chooser.session, intent = this.actionIntent; this.actionIntent = undefined; this.chooser.retire();
      this.attachmentContinuation = undefined;
      this.attachmentSheet = false; this.contextKind = '';
      if (previous?.kind === 'actions') this.onHideActions(previous.request);
      if (intent && intent.owner === this.composerOwnerKey() && this.actionsVisible) this.onHideActions(this.actionsRequest);
      return;
    }
    if (!this.showContextMenu) {
      const previous = this.chooser.session, intent = this.actionIntent; this.actionIntent = undefined;
      if (previous?.kind === 'actions') { this.chooser.retire(); this.onHideActions(previous.request); }
      if (intent && intent.owner === this.composerOwnerKey() && this.actionsVisible) this.onHideActions(this.actionsRequest);
    }
    this.chooser.sync(this.model, true);
    const current = this.chooser.session;
    if (current?.kind === 'actions' && (!this.actionsVisible || current.request !== this.actionsRequest)) this.closeChooser(current);
    const intent = this.actionIntent;
    if (!intent) return;
    if (!this.actionsVisible || intent.owner !== this.composerOwnerKey()) { this.actionIntent = undefined; return; }
    if (intent.request < 0) { if (intent.previous === this.actionsRequest) return; intent.request = this.actionsRequest; }
    if (intent.request !== this.actionsRequest) { this.actionIntent = undefined; return; }
    if (this.chooser.shown && this.chooser.session) { this.closeChooser(this.chooser.session); }
    if (this.chooser.presenting) return;
    const session = this.chooser.open(this.model, true, 'actions', intent.request, intent.preserveInput);
    if (session) { this.assignChooser(session); this.actionIntent = undefined; }
  }
  private closeChooser(session: ComposerOverlaySession): void {
    if (this.chooser.close(session) && session.kind === 'actions') this.onHideActions(session.request);
  }
  private finishChooser(session: ComposerOverlaySession): void {
    const finished = this.chooser.finish(session);
    if (finished && session.kind === 'actions') this.onHideActions(session.request);
    const continuation = this.attachmentContinuation;
    if (continuation?.session === session) {
      this.attachmentContinuation = undefined;
      if (finished && continuation.owner === this.composerOwnerKey() && this.composerMore('core/composer.open-attachments')) {
        this.openComposerChooser(session.preserveInput, 'attachment-submenu');
      }
    }
    this.syncChooser();
  }
  private chooseItem(choice: ComposerChoice): void {
    const session = choice.session;
    if (!this.composerAvailable()) { this.chooser.retire(); return; }
    this.chooser.sync(this.model, true);
    if (session.owner !== this.model || !this.chooser.current(session) || session.kind === 'actions' && (!this.actionsVisible || session.request !== this.actionsRequest)) return;
    if (session.kind === 'actions') { this.closeChooser(session); choice.action?.(); return; }
    if (!this.itemEnabled(choice)) return;
    if (choice.key === 'open-attachments') this.attachmentContinuation = { session, owner: this.composerOwnerKey() };
    this.closeChooser(session);
    if (choice.key === 'actions') this.requestComposerActions(session.preserveInput);
    else if (choice.key === 'ask_side') { this.askSideOpen = true; }
    else if (choice.key === 'photos') this.attachments.choosePhotos();
    else if (choice.key === 'files') this.attachments.chooseFiles();
    else if (choice.key === 'demo_annotate') { this.openDemoAnnotateEditor(); }
    else if (choice.key === 'mention') { this.triggerMentionInput(separateReferenceChoices(this.composerPlacements) ? ['roles', 'directions', 'workspaces'] : undefined); }
    else if (choice.key === 'core/composer.reference-file') this.triggerMentionInput(['files']);
    else if (choice.key === 'core/composer.reference-session') this.triggerMentionInput(['sessions']);
    else if (choice.key === 'core/composer.model') this.modeMenuRequest++;
    else if (choice.key === 'module/voice/dictation') this.dictationRequest++;
    else if (choice.key === 'core/composer.expand') this.expandDraftEditor();
    else if (choice.key === 'open-attachments') return;
    else if (choice.key === 'ocr') { void this.runComposerOcr(); }
    else if (choice.key === 'doc_scan') { this.openDocScanner(); }
    else if (['knowledge', 'todo', 'inbox'].includes(choice.key)) { this.contextKind = choice.key; this.attachmentSheet = true; }
  }
  private itemEnabled(choice: ComposerChoice): boolean {
    if (choice.session.kind === 'attachments' && choice.key !== 'actions' && !choice.placed(this.composerPlacements)) return false;
    if (choice.key === 'module/voice/dictation' && !this.canShowDictation()) return false;
    const local = ['photos', 'files', 'ocr', 'doc_scan', 'mention', 'demo_annotate', 'ask_side', 'open-attachments',
      'core/composer.model', 'core/composer.expand', 'module/voice/dictation'].includes(choice.key);
    return this.composerAvailable() && choice.session.owner === this.model &&
      this.chooser.current(choice.session, choice.session.kind === 'attachments' && !local);
  }
  private nativeChooser(kind: string): boolean { const session = this.chooser.session; return this.chooser.shown && session?.kind === kind && !session.preserveInput; }
  private recordChooserHeight(choice: ComposerChoice, index: number, height: number): void {
    if (!this.chooser.current(choice.session) || this.chooserItems[index] !== choice || !Number.isFinite(height) || height <= 0 || Math.abs(height - this.chooserHeights[index]) <= 0.5) return;
    const next = this.chooserHeights.slice(); next[index] = height; this.chooserHeights = next;
  }
  private attachmentMenuOptions(): MenuOptions {
    const session = this.chooser.session;
    return { onWillAppear: () => { if (session) this.chooser.begin(session); }, onDidDisappear: () => { if (session) this.finishChooser(session); } };
  }
  private actionContextMenuOptions(): ContextMenuOptions {
    const session = this.chooser.session;
    return { preview: MenuPreviewMode.IMAGE,
      onWillAppear: () => { if (session) this.chooser.begin(session); },
      onDidDisappear: () => { if (session) this.finishChooser(session); } };
  }
  private chooserPopupOptions(): CustomPopupOptions {
    const session = this.chooser.session, layout = this.chooserLayout();
    return { builder: (): void => this.chooserContent(), focusable: false, mask: true, autoCancel: true,
      placement: layout.side === 'left' ? Placement.LeftTop : layout.side === 'right' ? Placement.RightTop : layout.side === 'below' ? Placement.BottomLeft : Placement.TopLeft,
      keyboardAvoidMode: KeyboardAvoidMode.DEFAULT, avoidTarget: AvoidanceMode.AVOID_AROUND_TARGET,
      onStateChange: (event: PopupStateChangeParam): void => { if (!session) return; if (event.isVisible) this.chooser.begin(session); else this.finishChooser(session); },
      onWillDismiss: (action: DismissPopupAction): void => { if (session) this.closeChooser(session); action.dismiss(); } };
  }
  @Builder chooserContent() {
    if (this.chooser.session?.kind === 'actions') {
      SessionActionsChooserList({ model: this.model, reviewMenu: this.sessionReviewMenu, actionItems: this.actionItems, widthVp: this.chooserLayout().width, maxHeightVp: this.chooserLayout().maximumHeight, onDismiss: (): void => { if (this.chooser.session) this.closeChooser(this.chooser.session); } })
    } else ComposerAttachmentChoiceList({
      choices: this.chooserItems, widthVp: this.chooserLayout().width, heightVp: this.chooserLayout().maximumHeight,
      isChoiceEnabled: (choice: ComposerChoice) => this.itemEnabled(choice), choose: (choice: ComposerChoice) => this.chooseItem(choice),
      onHeight: (choice: ComposerChoice, index: number, height: number) => this.recordChooserHeight(choice, index, height)
    })
  }
  @Builder attachmentNativeMenu() {
    if (this.chooser.session?.kind === 'actions') {
      SessionActionsMenu({ model: this.model, reviewMenu: this.sessionReviewMenu, actionItems: this.actionItems, actionsRequest: this.actionsRequest })
    } else ComposerAttachmentChoicesMenu({ choices: this.chooserItems,
      isChoiceEnabled: (choice: ComposerChoice) => this.itemEnabled(choice), choose: (choice: ComposerChoice) => this.chooseItem(choice) })
  }
  @Builder attachmentContent() {
    Column() {
      if (this.contextKind) ContextPicker({ model: this.model, kind: this.contextKind, active: this.active && this.attachmentSheet,
        onSelect: (row: ResourceRow) => this.selectContext(row), onRetired: () => this.attachmentSheet = false })
    }.width('100%').height('100%').padding({ bottom: this.attachmentInset + Tokens.page }).id(this.attachmentNodeId)
      .onAreaChange(() => this.measureAttachment())
  }

  @Local foldContainerHeight: number = 0;
  private ordinarySplitRatio(): number {
    const firstMeasure = this.model.decision && this.measuredDecision !== this.model.decision.id;
    const secondary = firstMeasure ? this.maxControlsHeight() : Math.max(1, Math.min(this.controlsHeight, this.maxControlsHeight()));
    return Math.max(1, (this.foldContainerHeight || this.availableHeight) - secondary) / secondary;
  }
  @Monitor('model.messages', 'model.transcriptHistoryReady', 'model.tailBranches') messagesChanged(): void {
    this.syncRevision(); this.refreshFeed();
    if (this.userScrolling && !this.atEnd && this.active && this.model.selected.kind === 'session' &&
      this.lastVisibleIndex < this.readingPrefix() + this.lines.length - 1) {
      this.timelinePending = true;
      return;
    }
    this.syncTimeline(); this.timelinePositionChanged();
  }
  @Monitor('revisions.branchRevision', 'revisions.editState', 'revisions.editItemId', 'revisions.editOptimisticText')
  revisionViewChanged(): void {
    this.syncTimeline();
  }
  @Monitor('engineStretches.revision', 'model.collaborationRolesEnabled')
  engineStretchesChanged(): void {
    this.syncTimeline();
  }
  @Monitor('askSideRequest')
  askSideTriggered(): void {
    if (this.askSideRequest > this.handledAskSideRequest) {
      this.handledAskSideRequest = this.askSideRequest;
      if (this.active && this.model.canAskOnTheSide(this.model.selected)) {
        this.askSideOpen = true;
      }
    }
  }
  private isAssistantConversationRow(): boolean {
    const selected = this.model.selected;
    const isMain = !!this.model.mainId && (selected.id === this.model.mainId || selected.session === this.model.mainId);
    return isAssistantConversation(selected.kind === 'conversation', isMain, Wire.bool(selected.data(), 'assistant'));
  }
  @Monitor('assistantModelRequest')
  assistantModelTriggered(): void {
    if (this.assistantModelRequest > this.handledAssistantModelRequest) {
      this.handledAssistantModelRequest = this.assistantModelRequest;
      if (this.active && this.isAssistantConversationRow() && pickerAvailable(true, this.model.features)) {
        this.assistantModelSwitchMode = false;
        this.assistantModelSheetOpen = true;
      }
    }
  }
  @Monitor('importantTurnsRequest') importantTurnsTriggered(): void {
    if (this.importantTurnsRequest <= this.handledImportantTurnsRequest) return;
    this.handledImportantTurnsRequest = this.importantTurnsRequest;
    if (this.active && this.model.isChat() && this.model.timelineHighlights === true) { this.importantTurnsOpen = true; this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, true); }
  }
  @Monitor('active', 'model.selected', 'model.connected', 'model.timelineHighlights') timelineHighlightsScopeChanged(): void {
    if (this.model.timelineHighlights !== true && this.importantTurnsOpen) this.importantTurnsOpen = false;
    this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, false);
  }
  @Monitor('model.starredRevision') timelineHighlightsStarredChanged(): void { this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, true); }
  @Monitor('model.timelineHighlightsRevision') timelineHighlightsServerEvent(): void {
    const conv = this.model.timelineHighlightsEventConversation, sid = this.model.selected.session || this.model.selected.id;
    if (!conv || conv === sid) this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, true);
  }
  @Monitor('model.messages', 'model.pendingDecisions') timelineHighlightsActivityChanged(): void { this.highlightsStore.onActivityChanged(this.model, () => this.active, () => this.mounted); }
  @Monitor('model.sideLanding')
  sideLandingChanged(): void {
    this.consumeSideLanding();
  }
  private observePointerSource(source: SourceType, tool: SourceTool = SourceTool.Unknown): void {
    if (tool === SourceTool.Pen) this.latestPointerSource = 'pen';
    else if (tool === SourceTool.MOUSE || source === SourceType.Mouse) this.latestPointerSource = 'mouse';
    else if (source === SourceType.TouchScreen || tool === SourceTool.Finger) this.latestPointerSource = 'touch';
  }
  private shouldAutoRestoreFocus(): boolean { return pointerAllowsFocusRestore(this.latestPointerSource, true); }
  private openSideQuestionTab(quote?: SideQuestionQuote, initialQuestion: string = ''): void {
    if (!this.model.canAskOnTheSide(this.model.selected)) return;
    this.activeSideTabId = sideQuestionTabsStore.openNewDraftTab(this.model, this.model.selected, quote, initialQuestion);
    this.activeSideRow = undefined; this.sideSheetOpen = !this.usesSideSplitPane;
  }
  private openSelectionSideQuestion(text: string, from: string, itemId: string = ''): void {
    if (!this.model.canAskOnTheSide(this.model.selected)) return;
    this.activeSideTabId = sideQuestionTabsStore.openSelectionTab(this.model, this.model.selected, text, from, this.isAssistantConversationRow(), itemId, tr('persona'));
    this.activeSideRow = undefined; this.sideSheetOpen = !this.usesSideSplitPane;
  }
  private consumeSideLanding(): void {
    const landing = this.model.sideLanding;
    if (!this.active || !landing) return;
    const sel = this.model.selected;
    if (landing.parentKey === sel.key() || (landing.parentKey && landing.parentKey === (sel.session || sel.id))) {
      this.model.sideLanding = undefined; this.activeSideRow = landing.sideRow;
      this.activeSideTabId = sideQuestionTabsStore.rememberLiveTab(this.model, sel, landing.sideRow);
      this.sideSheetOpen = !this.usesSideSplitPane;
    }
  }
  @Computed get sideSessionsState(): SideSessionsState {
    if (this.model.selected.kind === 'session' && !this.model.features.includes('sessions_side_fold')) return new SideSessionsState();
    return collectSidesForTarget(this.model.selected, this.model.sessions, this.model.conversations);
  }
  private shownSideSession(): string { const s = this.activeSideRow; return s && (this.sideSheetOpen || this.usesSideSplitPane) ? (s.session || s.id) : ''; }
  @Computed get usesSideSplitPane(): boolean {
    return (!!this.activeSideRow || !!this.activeSideTabId) && shouldUseSideSplitPane(this.environment.foldPosture, this.availableWidth || this.environment.windowWidthVp);
  }
  private slashContext(): SlashContext {
    const sel = this.model.selected, data: Record<string, Object> = sel.kind === 'session' ? sel.data() : {};
    const machine = this.model.machines.find((m: ResourceRow) => m.id === sel.machine), md: Record<string, Object> = machine ? machine.data() : {};
    return { assistant: this.isAssistantConversationRow(), assistantPicker: pickerAvailable(true, this.model.features),
      session: sel.kind === 'session', features: this.model.features, canAskSide: this.model.canAskOnTheSide(sel),
      permissions: sessionModeAvailable(sel, 'permission_mode'), data, state: sel.state || Wire.text(data, 'status'),
      machineOnline: Wire.bool(md, 'online'), machineClear: Wire.text(md, 'session_clear') };
  }
  private matchingSlashCommands(): SlashCommandChoice[] { return slashMatches(this.slashContext(), this.model.draft); }
  private executeSlashCommand(cmd: SlashCommandChoice): void {
    this.model.updateDraft(cmd.action === 'insert' ? cmd.text : '');
    if (cmd.action === 'insert') return;
    if (cmd.action === 'btw') { this.openSideQuestionTab(); return; }
    if (cmd.action === 'clear') { this.confirmClearSession(); return; }
    if (cmd.action !== 'permissions' && this.isAssistantConversationRow() && pickerAvailable(true, this.model.features)) {
      this.assistantModelSwitchMode = cmd.action === 'switch';
      this.assistantModelSheetOpen = true;
      return;
    }
    if (this.model.selected.kind !== 'session') return;
    this.modeMenuRequest++;
    this.requestFocusSafely('chat.composer.mode');
  }
  /** `/clear` forgets the Agent's earlier context, so it asks first (web cmd_clear_confirm). */
  private confirmClearSession(): void {
    const owner = this.model, row = owner.selected, key = row.key();
    this.getUIContext().showAlertDialog({ title: tr('slash_clear_confirm_title'), message: tr('slash_clear_confirm'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('slash_clear_action'), fontColor: Colors.danger, action: () => {
        if (this.model === owner && owner.selected.key() === key) void owner.clearSession(row);
      } } });
  }
  private tryHandleSlashSubmit(draftText: string): boolean {
    return runConversationSlashSubmit({
      active: this.active,
      model: this.model,
      usesSideSplitPane: this.usesSideSplitPane,
      isAssistantConversationRow: (): boolean => this.isAssistantConversationRow(),
      slashContext: (): SlashContext => this.slashContext(),
      executeSlashCommand: (local: SlashCommandChoice): void => this.executeSlashCommand(local),
      setActiveSide: (created: ResourceRow, tabId: string): void => {
        this.activeSideRow = created;
        this.activeSideTabId = tabId;
        this.sideSheetOpen = !this.usesSideSplitPane;
      },
      openSideQuestionTab: (quote?: SideQuestionQuote, btw?: string): void => this.openSideQuestionTab(quote, btw),
      openAssistantModelSheet: (switchMode: boolean): void => {
        this.assistantModelSwitchMode = switchMode;
        this.assistantModelSheetOpen = true;
      },
      openSessionModeMenu: (): void => {
        this.modeMenuRequest++;
        this.requestFocusSafely('chat.composer.mode');
      }
    }, draftText);
  }
  @Monitor('feed.items', 'feed.plans', 'feed.hasLoaded', 'feed.feedUnavailable', 'feed.views', 'feed.viewBlocks', 'feed.todos') feedChanged(): void { this.syncTimeline(); this.timelinePositionChanged(); }
  @Monitor('active', 'model.selected', 'model.connected') feedContextChanged(): void {
    this.turnReviewOpen = false;
    this.turnReviewChanges = undefined;
    this.turnReviewTargetPath = '';
    const nextTarget = this.model.selected.id ? this.model.target() : '';
    if (nextTarget !== this.sideContextTarget) {
      this.sideContextTarget = nextTarget;
      this.activeSideRow = undefined;
      this.activeSideTabId = '';
      this.pendingSideRow = undefined;
      this.sideSheetOpen = false;
      this.sideListOpen = false;
      this.askSideOpen = false;
      this.assistantModelSheetOpen = false;
    }
    if (this.active) {
      this.syncReading();
      if (this.model.selected.kind === 'session') {
        this.engineStretches?.sync(this.model, this.model.selected);
      } else {
        this.engineStretches?.dispose();
      }
      if (typeof this.consumeSideLanding === 'function') this.consumeSideLanding();
    } else {
      this.readingMotion++; this.readingEpoch++; this.readingKey = '';
      this.activeSideRow = undefined;
      this.activeSideTabId = '';
      this.pendingSideRow = undefined;
      this.askSideOpen = false;
      this.sideListOpen = false;
      this.sideSheetOpen = false;
      this.assistantModelSheetOpen = false;
      if (this.resumeHistory) this.releaseHistoryRendering();
    }
    this.syncFeed(); this.syncAttachments(); this.syncRevision();
  }
  @Monitor('active', 'model.selected', 'model.connected') harmonyShareContextChanged(): void {
    this.syncHarmonyShare();
    if (this.docScannerSheet && (!this.active || this.model !== this.docScannerOwner ||
      this.model.connectionGeneration() !== this.docScannerGeneration ||
      this.model.scope() !== this.docScannerScope || this.model.target() !== this.docScannerTarget)) {
      this.docScannerSheet = false;
    }
  }
  @Monitor('model.decision') decisionChanged(): void { this.measuredDecision = ''; this.refreshFeed(); this.scheduleReading(); }
  @Monitor('active', 'model.selected', 'model.profile', 'model.connected', 'model.personaQuestions')
  questionsContextChanged(): void {
    if (this.reanswerOpen && (!this.active || !this.reanswerTarget?.matches(this.model))) this.reanswerOpen = false;
    if (this.liftOpen && !this.currentLift()) this.closeOwnedLift();
    this.questions.sync(this.model, this.active);
  }
  @Monitor('model.personaQuestions') personaQuestionsChanged(): void {
    this.syncTimeline(); this.refreshFeed();
    this.timelinePositionChanged();
  }
  private timelinePositionChanged(): void {
    if (this.readingRestoring || this.searchHitId && this.searchedHit !== this.hitScope()) { this.scheduleReading(); return; }
    if (!this.active || this.showWelcome()) return;
    const epoch = this.readingEpoch, motion = this.readingMotion, follow = this.atEnd;
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (!this.active || this.readingEpoch !== epoch || this.readingRestoring || this.showWelcome()) return;
      if (follow && this.atEnd && this.readingMotion === motion) this.scroller.scrollEdge(Edge.Bottom);
      else this.updateJumpAvailability();
    }));
  }
  private holdWorkReading(change: () => void): void {
    const anchor = this.active ? this.visibleReadingAnchor() : undefined;
    if (!anchor) { change(); return; }
    const epoch = this.readingEpoch, motion = this.readingMotion, ticket = ++this.inspectionRevision;
    this.inspectingWork = true;
    change();
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (ticket !== this.inspectionRevision) return;
      this.inspectingWork = false;
      if (!this.active || epoch !== this.readingEpoch || motion !== this.readingMotion) return;
      const visibleId = this.hiddenProcessAnchors.get(anchor.id) || anchor.id;
      const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', visibleId);
      if (index < 0) return;
      const nativeIndex = this.readingPrefix() + index;
      try {
        const rect = this.scroller.getItemRect(nativeIndex);
        if (!rect.height || Math.abs(rect.y - anchor.offset) > Tokens.hairline) {
          this.scroller.scrollToIndex(nativeIndex, false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-anchor.offset) });
        }
      } catch (_) { /* The destination can disappear between measuring the row and the layout callback. */ }
    }));
  }
  private followReading(): void {
    if (this.relationAnchor || !this.active || !this.atEnd || this.userScrolling || this.inspectingWork || this.photoOpen || this.followEpoch === this.readingEpoch) return;
    const epoch = this.readingEpoch, inspection = this.inspectionRevision;
    this.followEpoch = epoch;
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (this.followEpoch === epoch) this.followEpoch = -1;
      if (epoch === this.readingEpoch && inspection === this.inspectionRevision && !this.inspectingWork && !this.userScrolling && !this.photoOpen && this.active && this.atEnd) this.scroller.scrollEdge(Edge.Bottom);
    }));
  }
  private syncFeed(): void {
    if (!this.active || !this.model.connected || this.model.selected.kind !== 'conversation') {
      if (this.feedTimer !== -1) clearTimeout(this.feedTimer); this.feedTimer = -1;
      this.feed.close(); this.feedKey = ''; this.syncTimeline(); return;
    }
    const key = JSON.stringify([this.model.connectionGeneration(), this.model.target()]);
    if (key === this.feedKey) return;
    this.feedKey = key; this.feed.open(this.model, this.model.selected).catch(() => { if (this.feedKey === key) this.feed.error = 'failed'; });
  }
  private refreshFeed(): void {
    if (!this.active || !this.feedKey || this.feedTimer !== -1) return;
    this.feedTimer = setTimeout(() => { this.feedTimer = -1; if (this.active && this.feedKey) this.feed.refresh(); }, 200);
  }
  private syncAttachments(): void {
    if (!this.active) this.attachmentSheet = false;
    if (!this.active && this.attachments.picking && !this.model.demo && this.model.isChat() && this.attachmentKey === this.model.target()) return;
    if (!this.active || !this.model.isChat()) {
      this.retireAnnotation();
      this.attachmentKey = '';
      this.attachments.close();
      return;
    }
    // System pickers may pause the ability and reconnect its transport; the local draft keeps its owner.
    const key = this.model.target(); if (key === this.attachmentKey) return;
    this.retireAnnotation();
    const host = this.getUIContext().getHostContext(); if (!host) return;
    this.attachmentKey = key;
    if (this.model.demo) {
      this.attachments.openDemo(this.model, host as common.UIAbilityContext, this.model.selected);
      return;
    }
    const row = this.model.selected; this.attachments.busy = true;
    this.model.restoreLocalDelivery().then(async (): Promise<void> => {
      if (!this.active || this.attachmentKey !== key || this.model.target() !== key) return;
      await this.attachments.open(this.model, host as common.UIAbilityContext, row);
    }).catch(() => { if (this.attachmentKey === key) { this.attachments.errorKey = 'chat_attachment_storage_unavailable'; this.attachments.busy = true; } });
  }
  private primaryActionKey(): string {
    if (this.primaryStop()) return 'stop';
    if (this.model.stopPending() || this.sending || this.model.operationState === 'pending') return 'pending';
    return this.model.operationState === 'unknown' ? 'result_unknown' : 'send';
  }
  @Computed get readingSize(): ComposerReadingSize { return composerReadingSize(this.environment.fontScale); }
  @Computed get draftTracking(): number {
    const ui = this.getUIContext(), size = this.readingSize;
    const nativeWidth = ui.px2vp(ui.getMeasureUtils().measureText({ textContent: composerTypeSample, fontSize: String(size.points) + 'vp' }));
    return Math.min(0, (size.sampleWidth - nativeWidth) / composerTypeSample.length);
  }
  private nativeDraftLines(width: number): number {
    const ui = this.getUIContext(), text = this.model.draft;
    if (!text) return 1;
    let offset = -1;
    for (let breaks = 0; breaks < 6; breaks++) {
      offset = text.indexOf('\n', offset + 1);
      if (offset < 0) break;
      if (breaks === 5) return 7;
    }
    const value = text.endsWith('\n') ? text + ' ' : text;
    const metrics = ui.getMeasureUtils().measureTextSize({ textContent: value, constraintWidth: String(Math.max(1, width)) + 'vp',
      fontSize: String(this.readingSize.points) + 'vp', lineHeight: String(this.readingSize.advance) + 'vp',
      letterSpacing: String(this.draftTracking) + 'vp', maxLines: 7, wordBreak: WordBreak.BREAK_WORD });
    return Math.max(1, Math.min(7, Math.round(ui.px2vp(Number(metrics.height)) / this.readingSize.advance)));
  }
  @Computed get unreservedDraftLines(): number { return this.fieldFocused || this.draftEditorOpen ? this.inlineDraftLines : this.nativeDraftLines(this.composerWidth - 2 * Tokens.inset); }
  private offersDraftEditor(): boolean {
    if (this.fieldFocused || this.draftEditorOpen) return true;
    const text = this.model.draft;
    return !!text && (text.includes('\n') || this.unreservedDraftLines >= 6);
  }
  @Computed get visibleDraftLines(): number {
    // The focused editor already lays out committed text and IME previews at the reserved width.
    if (this.fieldFocused || this.draftEditorOpen) return this.inlineDraftLines;
    if (!this.hasInlineDraftExpand()) return this.unreservedDraftLines;
    return this.nativeDraftLines(this.composerWidth - 2 * Tokens.inset - this.restingSize.target);
  }
  private expandedFieldHeight(): number {
    return Math.min(this.inlineEditorMaxHeight(), this.readingSize.height(this.visibleDraftLines));
  }
  private draftEditorCurrent(): boolean {
    return !!this.draftEditorOwner && this.sendCurrent() && this.composerAvailable() &&
      this.draftEditorOwner === this.composerOwnerKey();
  }
  private rememberSelection(start: number, end: number): void {
    if (start >= 0 && end >= start) { this.selectionStart = start; this.selectionEnd = end; }
  }
  private parkSelection(): void { this.parkedStart = this.selectionStart; this.parkedEnd = this.selectionEnd; }
  private restoreSelection(field: TextAreaController): void {
    const length = this.model.draft.length;
    field.setTextSelection(Math.min(this.parkedStart, length), Math.min(this.parkedEnd, length));
  }
  private finishPageInput(): void { this.parkSelection(); this.pageField.stopEditing(); }
  private expandDraftEditor(): void {
    if (!this.sendCurrent() || !this.composerAvailable() || this.sending || this.model.draftLoading) return;
    this.draftEditorOwner = this.composerOwnerKey();
    this.refocusInline = this.fieldFocused;
    this.parkSelection();
    this.inlineField.stopEditing();
    this.draftEditorOpen = true;
  }
  private clearFocusTimer(): void {
    if (this.focusTimer !== -1) {
      clearTimeout(this.focusTimer);
      this.focusTimer = -1;
    }
  }
  private requestFocusSafely(id: string, delayMs: number = 0): void {
    this.clearFocusTimer();
    if (delayMs > 0) {
      this.focusTimer = setTimeout(() => {
        this.focusTimer = -1;
        if (!this.mounted || !this.active || !this.admission()) return;
        try { this.getUIContext().getFocusController().requestFocus(id); } catch (_) {}
      }, delayMs);
      return;
    }
    try { this.getUIContext().getFocusController().requestFocus(id); } catch (_) {}
  }
  private focusDraftPage(): void {
    const owner = this.draftEditorOwner;
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (this.draftEditorOpen && this.draftEditorOwner === owner && this.draftEditorCurrent()) {
        this.requestFocusSafely('chat.editor.input');
        this.restoreSelection(this.pageField);
      }
    }));
  }
  private draftPageGone(): void {
    const owner = this.draftEditorOwner;
    const focus = this.refocusInline && this.draftEditorCurrent();
    this.draftEditorFocused = false; this.refocusInline = false; this.draftEditorOwner = '';
    if (focus) this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (!this.draftEditorOpen && this.sendCurrent() && this.composerAvailable() && owner === this.composerOwnerKey()) {
        this.requestFocusSafely('chat.input');
        this.restoreSelection(this.inlineField);
      }
    }));
  }
  @Monitor('active', 'model.selected', 'model.profile', 'model.connected', 'model.decision')
  draftEditorContextChanged(): void {
    if (this.draftEditorOpen && !this.draftEditorCurrent()) { this.refocusInline = false; this.draftEditorOpen = false; }
  }
  private canOfflineStageTextDraft(): boolean {
    return !this.model.connected && !this.model.demo && this.model.isChat() && this.model.canCompose() &&
      !this.model.decisionBlocksMessage() && !this.attachments.busy && !this.model.draftLoading &&
      !this.attachments.attachments.length && !this.model.sourceContext && this.model.draft.trim().length > 0 &&
      this.model.operationState !== 'pending' && this.model.operationState !== 'unknown';
  }
  private primaryEnabled(): boolean {
    const preparing = typeof this.attachments.hasPreparing === 'function' && this.attachments.hasPreparing();
    const onlineReady = this.model.canSend() && !this.model.stopPending() && !this.sending &&
      !this.attachments.busy && !preparing && !this.model.draftLoading &&
      (this.model.draft.trim().length > 0 || this.attachments.attachments.length > 0 || this.model.hasSendableContext()) &&
      this.model.operationState !== 'pending' && this.model.operationState !== 'unknown';
    const offlineOptInReady = this.model.offlineQueueOptIn && !this.sending && this.canOfflineStageTextDraft();
    return this.sendCurrent() && (this.primaryStop() || onlineReady || offlineOptInReady);
  }
  private sendCurrent(): boolean { return this.mounted && this.active && this.admission(); }
  private async sendDraft(): Promise<void> {
    if (typeof this.attachments.hasPreparing === 'function' && this.attachments.hasPreparing()) {
      toastCenter.info(tr('chat_preparing_images'));
      return;
    }
    if (!this.sendCurrent() || this.sending || this.attachments.busy) return;
    if (!this.model.connected && this.model.offlineQueueOptIn && this.canOfflineStageTextDraft()) {
      await this.model.queueOfflineMessage(this.model.draft, false);
      return;
    }
    if (!this.model.canSend()) return;
    if (!this.attachments.attachments.length && !this.model.sourceContext && this.tryHandleSlashSubmit(this.model.draft)) {
      return;
    }
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target(), draft = owner.draft, context = owner.sourceContext;
    const current = (): boolean => this.sendCurrent() && this.model === owner && owner.owns(generation, scope) && owner.target() === target;
    if (!this.attachments.attachments.length) {
      const sent = await owner.send(current);
      if (sent && owner.demo && current() && typeof owner.refresh === 'function') void owner.refresh();
      return;
    }
    if (owner.demo) {
      const names = this.attachments.attachments.map((item: ChatAttachment) => item.name).join(', ');
      const messageText = draft.trim() ? owner.prepareMessageText(draft, 'chat_context_image_note') : '[' + tr('annotate') + ': ' + names + ']';
      const sent = await owner.send(current, messageText);
      if (sent && current()) {
        this.attachments.clearDemo();
        owner.sourceContext = '';
        owner.updateDraft('');
        if (typeof owner.refresh === 'function') void owner.refresh();
      }
      return;
    }
    this.sending = true;
    try {
      const hasImage=this.attachments.attachments.some((item:ChatAttachment)=>item.kind==='image');
      const attachmentNote=hasImage ? 'chat_context_image_note' : 'chat_context_files_note';
      const prepared = await this.attachments.prepareSend(owner.prepareMessageText(draft,attachmentNote), current);
      const sent = await owner.sendPrepared(prepared, draft, context, current);
      if (sent && current() && prepared.overflowNoticeKey) {
        this.getUIContext().getPromptAction().showToast({ message: tr(prepared.overflowNoticeKey) });
      }
    } catch (error) { if (current()) this.attachments.errorKey = error instanceof Error && error.message.startsWith('chat_attachment_') ? error.message : 'chat_attachment_send_failed'; }
    finally { this.sending = false; }
  }
  private async preview(item: ChatAttachment): Promise<void> {
    if (this.model.demo && item.kind === 'image') {
      this.editAttachmentImage(item.id);
      return;
    }
    const host = this.getUIContext().getHostContext(), key = this.attachmentKey; if (!host) return;
    try { await previewAttachment(host as common.UIAbilityContext, item.localPath, item.name, item.mime); }
    catch (_) { if (key === this.attachmentKey) this.attachments.errorKey = 'preview_unavailable'; }
  }
  private syncRevision(): void {
    this.starred.configure(this.model);
    this.mentionMenu.syncOwner(this.model, this.active && this.composerAvailable() && !this.draftEditorOpen);
    if (!this.active || !this.model.connected || !this.model.isChat()) {
      if (this.revisionContextKey) this.invalidateRevisionMenuContext();
      this.revisionContextKey = '';
      this.revisions.hide(); this.revisionKey = ''; return;
    }
    const key = JSON.stringify([this.model.connectionGeneration(), this.model.scope(), this.model.target()]);
    if (key !== this.revisionContextKey) {
      this.revisionContextKey = key;
      this.invalidateRevisionMenuContext();
    }
    if (key !== this.revisionKey) {
      this.revisionKey = key; this.revisionResult = ''; this.revisionCacheError = '';
      this.revisions.open(this.model, this.model.selected, this.model.transcriptItems(), true, this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    } else if (this.revisionVersion !== this.model.transcriptVersion) {
      this.revisions.updateItems(this.model.transcriptItems(), this.model.transcriptHistory(), this.model.tailBranches);
      this.revisionVersion = this.model.transcriptVersion;
    }
  }
  @Monitor('model.collaborationRolesEnabled', 'model.collaborationRoleCatalog', 'model.collaborationRoleLoading', 'model.viewerRole',
    'model.sidebarConfig', 'model.conversations', 'model.sessions', 'model.directorySessions')
  collaborationMentionsChanged(): void {
    this.mentionMenu.syncRoleCandidates();
  }
  private messageEligibility(message: ChatMessage): RewindEligibility {
    const empty: RewindEligibility = {
      showEditAction: false,
      actionLabel: 'none',
      canEditInPlace: false,
      canRewind: false,
      canRewindCode: false,
      blockReason: null,
      confirmNotice: null,
    };
    if (this.viewingHistory || message.historical || message.role !== 'user' || !message.itemId ||
      message.ownerTarget !== this.model.target() || message.held || message.failed ||
      (message.localOperation && message.deliveryState !== 'done')) {
      return empty;
    }
    return this.revisions.eligibility(message.itemId);
  }
  private switcherForMessage(message: ChatMessage): BranchSwitcherState | undefined {
    const key = message.itemId || message.id;
    return key ? this.branchSwitchers[key] : undefined;
  }
  private startInPlaceEdit(message: ChatMessage): void {
    this.closeOwnedLift();
    if (!message.itemId || message.ownerTarget !== this.model.target()) return;
    const elig = this.messageEligibility(message);
    if (elig.actionLabel === 'edit_as_new') {
      this.editMessageAsNew(message);
      return;
    }
    if (!elig.canEditInPlace) {
      const reasonKey = blockReasonToStringKey(elig.blockReason) || 'session_revision_unsupported';
      toastCenter.error(trError(reasonKey));
      return;
    }
    Haptics.tap();
    this.revisionResult = '';
    this.revisionCacheError = '';
    if (this.revisions.beginEdit(message.itemId, message.text)) {
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (this.active && this.revisions.editState === 'editing') {
          this.requestFocusSafely('chat.inline_edit.input');
        }
      }));
    }
  }
  private editMessageAsNew(message: ChatMessage): void {
    this.closeOwnedLift();
    runConversationEditMessageAsNew(
      this.getUIContext(),
      this.model,
      message,
      (): boolean => this.active && this.admission(),
      (): void => {
        this.getUIContext().postFrameCallback(new ConversationFrame(() => {
          if (this.active && this.admission()) this.requestFocusSafely('chat.input');
        }));
      },
      (): void => { this.revisionCacheError = 'cache_unavailable'; }
    );
  }
  private async submitInPlaceEdit(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const ok = await this.revisions.submitEdit();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch(() => {});
    }
  }
  private async retryInPlaceEditSend(): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const ok = await this.revisions.retryEditSend();
    if (ok && this.active && this.model === owner && owner.owns(generation, scope) && owner.target() === target) {
      Haptics.success();
      owner.loadChat(owner.selected).catch(() => {});
    }
  }
  private inlineEditNoticeText(): string {
    const isAssistant = this.revisions.editConfirmNotice === 'assistant_baseline' ||
      this.isAssistantConversationRow();
    const count = this.revisions.editTurnsAfter;
    const baseKey = isAssistant
      ? (count > 0 ? 'edit_notice_assistant_turns' : 'edit_notice_assistant_single')
      : (count > 0 ? 'edit_notice_agent_turns' : 'edit_notice_agent_single');
    let text = tr(baseKey).replace('{count}', String(count));
    if (this.revisions.editHiddenBackgroundTurns > 0) {
      text += ' ' + tr('edit_notice_hidden_turns').replace('{count}', String(this.revisions.editHiddenBackgroundTurns));
    }
    return text;
  }
  private cloneMessageWithText(source: ChatMessage, text: string): ChatMessage {
    const copy = new ChatMessage(source.id, source.role, text);
    copy.recaps = source.recaps; copy.terminalRecap = source.terminalRecap; copy.at = source.at; copy.work = source.work;
    copy.toolCount = source.toolCount; copy.thoughtCount = source.thoughtCount; copy.imageId = source.imageId; copy.imageIds = source.imageIds;
    copy.taskBrief = source.taskBrief; copy.userTextClipped = source.userTextClipped; copy.narration = source.narration; copy.queued = source.queued;
    copy.event = source.event; copy.turnChanges = source.turnChanges; copy.turnDuration = source.turnDuration; copy.turnMilliseconds = source.turnMilliseconds;
    copy.processIds = source.processIds; copy.leadIds = source.leadIds; copy.partialProcess = source.partialProcess; copy.liveSummary = source.liveSummary;
    copy.providerRetry = source.providerRetry; copy.nextStep = source.nextStep; copy.itemId = source.itemId; copy.textLang = source.textLang;
    copy.sourceFingerprint = source.sourceFingerprint; copy.ownerTarget = source.ownerTarget; copy.imagePaths = source.imagePaths; copy.filePaths = source.filePaths;
    copy.running = source.running; copy.failed = source.failed; copy.deliveryState = source.deliveryState; copy.held = source.held;
    copy.localOperation = source.localOperation; copy.localImageCount = source.localImageCount; copy.source = source.source;
    copy.branchGroup = source.branchGroup; copy.beforeCompact = source.beforeCompact; copy.retiredSegment = source.retiredSegment;
    copy.historical = source.historical; copy.raw = source.raw;
    return copy;
  }
  private invalidateRevisionMenuContext(): void { this.revisionVisibilityRevision++; this.revisionMenuLease = undefined; }
  private captureRevisionMenuLease(message: ChatMessage): void {
    this.revisionMenuLease = undefined;
    const id = message.itemId, target = this.model.target(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    if (!id || message.ownerTarget !== target || !this.active || !this.model.connected || !this.model.isChat() ||
      !this.model.owns(generation, scope) || !this.revisions.isCurrent()) return;
    const fingerprint = this.revisions.fingerprint(id);
    if (!fingerprint || (!this.revisions.canFork(id) && !this.revisions.canRewind(id))) return;
    this.revisionMenuLease = new ConversationRevisionLease(this.model, generation, scope, target, this.revisionVisibilityRevision,
      id, fingerprint, message.ownerTarget);
  }
  private revisionOwnerCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.owns(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, message.ownerTarget, currentSession);
  }
  private revisionLeaseCurrent(lease: ConversationRevisionLease, message: ChatMessage): boolean {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const currentSession = this.revisions.isCurrent() && this.model.owns(lease.generation, lease.scope);
    return lease.matches(this.model, this.active, this.model.connected, this.model.demo, generation, scope, target,
      this.revisionVisibilityRevision, message.itemId, this.revisions.fingerprint(lease.itemId), message.ownerTarget, currentSession);
  }
  private takeRevisionMenuLease(message: ChatMessage): ConversationRevisionLease | undefined {
    const lease = this.revisionMenuLease;
    this.revisionMenuLease = undefined;
    return lease && this.revisionLeaseCurrent(lease, message) ? lease : undefined;
  }
  private openForkConfirmation(message: ChatMessage): void {
    const lease = this.takeRevisionMenuLease(message);
    if (lease) this.confirmFork(message, lease);
  }
  private openRewindConfirmation(message: ChatMessage, restore: SessionRevisionRestore): void {
    const lease = this.takeRevisionMenuLease(message);
    if (lease) this.confirmRewind(message, restore, lease);
  }
  private confirmFork(message: ChatMessage, lease: ConversationRevisionLease): void {
    const id = lease.itemId, fingerprint = lease.fingerprint;
    if (!this.revisionLeaseCurrent(lease, message) || !this.revisions.canFork(id)) return;
    this.getUIContext().showAlertDialog({ title: tr('branch_chat'), message: this.model.selected.title + '\n' + this.model.machineName(this.model.selected.machine),
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('branch_chat'), action: () => {
        if (!this.revisionLeaseCurrent(lease, message) || !this.revisions.canFork(id)) return;
        this.revisions.fork(id, fingerprint).then((row: ResourceRow | undefined) => {
          if (row && this.revisionOwnerCurrent(lease, message)) this.onOpenResource(row);
        });
      } } });
  }
  private confirmRewind(message: ChatMessage, restore: SessionRevisionRestore, lease: ConversationRevisionLease): void {
    runConversationConfirmRewind({
      uiContext: this.getUIContext(),
      model: this.model,
      revisions: this.revisions,
      isAssistantConversationRow: (): boolean => this.isAssistantConversationRow(),
      revisionLeaseCurrent: (l: ConversationRevisionLease, m: ChatMessage): boolean => this.revisionLeaseCurrent(l, m),
      clearRevisionNotices: (): void => { this.revisionResult = ''; this.revisionCacheError = ''; },
      onRewindFinished: (outcome: SessionRevisionOutcome, l: ConversationRevisionLease, m: ChatMessage): Promise<void> =>
        this.rewindFinished(outcome, l, m)
    }, message, restore, lease);
  }
  private async rewindFinished(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    if (!this.revisionOwnerCurrent(lease, message) || outcome.state !== 'done') return;
    this.revisionResult = outcome.codeRestored ? 'rewind_code_done' : 'rewind_chat_done';
    if (!outcome.inputCleared) this.revisionResult = 'rewind_input_kept';
    else if (outcome.canFillDraft) {
      await this.restoreRevisionDraft(outcome, lease, message);
      if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch(() => {});
      return;
    }
    else if (outcome.draftUnchanged && outcome.prompt) {
      this.getUIContext().showAlertDialog({ title: tr('restore_draft'), message: tr('replace_draft'), primaryButton: { value: tr('cancel'), action: () => {
        if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch(() => {});
      } }, secondaryButton: { value: tr('confirm'), action: () => {
        void this.finishRewindDraftConfirmation(outcome, lease, message);
      } } });
      return;
    }
    if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch(() => {});
  }
  private async restoreRevisionDraft(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    await restoreAcknowledgedSessionDraft(this.model, outcome, (): boolean => this.revisionOwnerCurrent(lease, message), (): void => {
      this.revisionCacheError = 'cache_unavailable';
    });
  }
  private async finishRewindDraftConfirmation(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    if (this.revisionOwnerCurrent(lease, message)) await this.restoreRevisionDraft(outcome, lease, message);
    if (this.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch(() => {});
  }
  private async copyMessage(message: ChatMessage, text?: string): Promise<void> {
    if (message.ownerTarget !== this.model.target()) return;
    const payload = text !== undefined ? text : this.copyTextForMessage(message);
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    try { await pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, payload)); }
    catch (_) { if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'failed'; }
  }
  private isTranslationCandidate(message: ChatMessage): boolean {
    return message.role === 'assistant' && !message.narration && !!message.text.trim() &&
      !this.isStreamingMessage(message) && message.ownerTarget === this.model.target();
  }
  private translationEntry(message: ChatMessage): ReplyTranslationEntry | undefined {
    if (!this.isTranslationCandidate(message)) return undefined;
    return this.translationStore.entryFor(
      this.model.scope(),
      message.id,
      message.text,
      this.model.replyTranslationTarget(),
      this.viewingHistory || message.historical
    );
  }
  private offersInlineTranslateButton(message: ChatMessage): boolean {
    if (!this.isTranslationCandidate(message)) return false;
    const entry = this.translationEntry(message);
    if (entry && (entry.shown || entry.running || !!entry.error)) return true;
    return offersReplyTranslation(message.textLang, this.model.replyTranslationTarget());
  }
  private renderedMessageText(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) {
      return entry.inPlace ? entry.translatedMarkdown() : entry.bilingualMarkdown();
    }
    if (this.showsCloseoutCard && message.role === 'assistant' && !message.narration && message.id === this.lastAssistantLineId) {
      return stripCloseoutBlock(message.text);
    }
    return message.text;
  }
  private extractsTranslationSlots(message: ChatMessage): boolean {
    const entry = this.translationEntry(message);
    return !!(entry && entry.visible && !entry.inPlace);
  }
  private copyTextForMessage(message: ChatMessage): string {
    const entry = this.translationEntry(message);
    if (entry && entry.visible) return entry.copiedText();
    return message.text;
  }
  private toggleMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.toggleReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  private retryMessageTranslation(message: ChatMessage): void {
    if (!this.isTranslationCandidate(message)) return;
    Haptics.tap();
    this.model.retryReplyTranslation(
      message.id,
      message.text,
      this.viewingHistory || message.historical
    );
  }
  private readAloudTranslationArticleId(message: ChatMessage): string {
    return (message.itemId || message.id) + ':tr';
  }
  private isReadingTranslation(message: ChatMessage): boolean {
    return this.readAloud.active && this.readAloud.activeArticleId === this.readAloudTranslationArticleId(message);
  }
  private readAloudTranslation(message: ChatMessage): void {
    const entry = this.translationEntry(message);
    if (!entry || !entry.hasSpeakableText) return;
    const articleId = this.readAloudTranslationArticleId(message);
    if (this.readAloud.active && this.readAloud.activeArticleId === articleId) {
      void this.readAloud.stop();
      return;
    }
    const text = entry.speakableText();
    if (!text.trim()) return;
    Haptics.tap();
    const locale = ttsLocaleForTarget(entry.target, text);
    void this.readAloudText(text, this.model.selected.title || tr('persona'), articleId, locale);
  }
  private messageMenuBuilder(entry: RepeatItem<ConversationLine>): CustomBuilder {
    return (): void => { const message = entry.item.message; if (message) this.messageMenu(message, entry); };
  }
  @Monitor('model', 'model.connected', 'model.features', 'model.starredRevision') syncStarredScope(): void {
    this.starred.configure(this.model);
  }
  private starSourceFor(message: ChatMessage): StarredSource | undefined {
    const row = this.model.selected;
    const machine = row.machine;
    const session = row.session || row.id;
    const itemId = message.itemId || message.id;
    if (!machine || !session || !itemId || message.ownerTarget !== this.model.target()) return undefined;
    if (message.role !== 'user' && message.role !== 'assistant') return undefined;
    if (message.held || message.failed || (message.localOperation && message.deliveryState !== 'done')) return undefined;
    const conversation = row.kind === 'conversation' ? 'assistant' : 'agent';
    const source: StarredSource = {
      machine_id: machine,
      session_id: session,
      item_id: itemId,
      conversation: conversation,
      source_fingerprint: message.sourceFingerprint || undefined
    };
    return isVerifiedStarSource(source) ? source : undefined;
  }
  private canStarMessage(message: ChatMessage): boolean {
    if (!this.active || !this.model.connected || !this.model.isChat()) return false;
    if (!this.starred.canWriteFor(this.model)) return false;
    if (!message.text.trim()) return false;
    return this.starSourceFor(message) !== undefined;
  }
  private isMessageStarred(message: ChatMessage): boolean {
    const _rev = this.starred.indexRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isStarred(this.model, source);
  }
  private isStarPending(message: ChatMessage): boolean {
    const _rev = this.starred.pendingRevision;
    const source = this.starSourceFor(message);
    if (!source) return false;
    return this.starred.isPending(this.model, source);
  }
  private async toggleMessageStar(message: ChatMessage): Promise<void> {
    if (!this.canStarMessage(message)) return;
    const source = this.starSourceFor(message);
    if (!source) return;
    await runConversationToggleMessageStar(this.model, this.starred, source, message, this.composerAgentName());
  }
  @Computed get messagePlacements(): NativePlacementActions {
    return this.shellPlacements.messages(this.look.hiddenChatTools);
  }
  private messageMore(id: string): boolean { return this.messagePlacements.visibility.get(id) === 'more'; }
  private messagePinned(id: string): boolean { return this.messagePlacements.visibility.get(id) === 'pinned'; }
  private canForwardMessage(message: ChatMessage): boolean {
    return !this.viewingHistory && !message.historical && this.model.connected && this.forwardState.isEligible(this.model, message);
  }
  private canSelectMessageText(message: ChatMessage): boolean {
    return (message.role === 'user' || message.role === 'assistant') && !!message.text.trim() && !message.held && !message.failed &&
      (!message.localOperation || message.deliveryState === 'done') &&
      !(this.revisions.editState === 'editing' && this.revisions.editItemId === message.itemId);
  }
  private canUseMessageRevision(message: ChatMessage): boolean {
    return !this.viewingHistory && !message.historical && !!message.itemId && message.ownerTarget === this.model.target();
  }
  private messageAction(message: ChatMessage, id: string): MessageActionChoice | undefined {
    switch (id) {
      case 'core/message.copy':
        return message.text ? { id, label: tr('copy'), enabled: true } : undefined;
      case 'core/message.use-as-context':
        return message.text ? { id, label: tr('use_as_context'), enabled: true } : undefined;
      case 'core/message.ask-on-side':
        return message.text.trim() && this.model.canAskOnTheSide(this.model.selected) ?
          { id, label: tr('side_question_action'), symbol: Symbols.persona, enabled: true } : undefined;
      case 'core/message.send-to-main':
        return message.role === 'assistant' && message.text.trim() && this.model.sideParentRow() ?
          { id, label: tr('side_send_to_main'), symbol: $r('sys.symbol.arrowshape_turn_up_left'), enabled: true } : undefined;
      case 'read-aloud':
        return message.role === 'assistant' && message.text.trim() ? {
          id, label: tr(this.readAloud.active && this.readAloud.activeArticleId === (message.itemId || message.id) ? 'read_aloud_stop' : 'read_aloud'),
          symbol: $r('sys.symbol.speaker_wave_2'), enabled: true,
        } : undefined;
      case 'core/message.translate':
        return this.isTranslationCandidate(message) ? {
          id, label: translationActionLabel(this.translationEntry(message)), symbol: $r('sys.symbol.translate'), enabled: true,
        } : undefined;
      case 'core/message.turn-usage':
        return message.role === 'assistant' && this.effectiveReplyUsage(message) !== null ?
          { id, label: tr('reply_cost_title'), enabled: true } : undefined;
      case 'core/message.edit': {
        if (this.viewingHistory || message.historical) return undefined;
        const label = this.liftEditLabelKey(message);
        return label ? { id, label: tr(label), symbol: Symbols.edit, enabled: this.liftEditEnabled(message) } : undefined;
      }
      case 'core/message.star':
        return !this.viewingHistory && !message.historical && this.canStarMessage(message) ? {
          id, label: tr(this.isMessageStarred(message) ? 'unstar_message' : 'star_message'),
          symbol: this.isMessageStarred(message) ? $r('sys.symbol.star_fill') : $r('sys.symbol.star'),
          enabled: !this.isStarPending(message),
        } : undefined;
      case 'core/message.fork':
        return this.canUseMessageRevision(message) && this.revisions.canFork(message.itemId) ?
          { id, label: tr('branch_chat'), enabled: true } : undefined;
      case 'core/message.rewind-conversation': {
        if (!this.canUseMessageRevision(message)) return undefined;
        const enabled = this.revisions.canRewind(message.itemId);
        const reason = this.messageEligibility(message).blockReason;
        return enabled || reason === 'before_compact' || reason === 'retired_segment' ?
          { id, label: tr('rewind_to_here'), enabled } : undefined;
      }
      case 'core/message.rewind-code':
        return this.canUseMessageRevision(message) && this.revisions.canRewind(message.itemId) &&
          this.revisions.canRewindCode(message.itemId) ? { id, label: tr('rewind_code_chat'), enabled: true } : undefined;
      case 'core/message.quote':
        return this.canSelectMessageText(message) ? { id, label: tr('chat_lift_quote'), enabled: true } : undefined;
      case 'core/message.select-text':
        return this.canSelectMessageText(message) ? { id, label: tr('chat_lift_select'), enabled: true } : undefined;
      case 'core/message.forward':
        return this.canForwardMessage(message) ? { id, label: tr('chat_forward_action'), enabled: true } : undefined;
      default:
        return undefined;
    }
  }
  private runMessageAction(message: ChatMessage, id: string, entry?: RepeatItem<ConversationLine>, pinned: boolean = false): void {
    if (!this.active || message.ownerTarget !== this.model.target()) return;
    const offered = pinned ? this.messagePlacements.visibility.get(id) === 'pinned' :
      id === 'core/message.translate' ? this.showMenuTranslation(message) : this.messageMore(id);
    if (!offered || !this.messageAction(message, id)?.enabled) return;
    if (pinned && (id === 'core/message.fork' || id.startsWith('core/message.rewind-'))) this.captureRevisionMenuLease(message);
    switch (id) {
      case 'core/message.copy': void this.copyMessage(message); break;
      case 'core/message.use-as-context': void this.model.useMessageContext(message); break;
      case 'core/message.ask-on-side':
        this.openSelectionSideQuestion(this.copyTextForMessage(message), message.role === 'user' ? tr('chat_lift_me') :
          (this.model.selected.title || this.composerAgentName()), message.itemId || message.id); break;
      case 'core/message.send-to-main': this.quoteSideReply(message); break;
      case 'read-aloud': this.readMessageAloud(message); break;
      case 'core/message.translate': this.toggleMessageTranslation(message); break;
      case 'core/message.turn-usage': this.openReplyCost(message); break;
      case 'core/message.edit': this.startInPlaceEdit(message); break;
      case 'core/message.star': void this.toggleMessageStar(message); break;
      case 'core/message.fork': this.openForkConfirmation(message); break;
      case 'core/message.rewind-conversation': this.openRewindConfirmation(message, 'conversation'); break;
      case 'core/message.rewind-code': this.openRewindConfirmation(message, 'code_and_conversation'); break;
      case 'core/message.quote': this.quoteSelectionFromMessage(message, this.copyTextForMessage(message)); break;
      case 'core/message.select-text':
        if (entry) this.showLift(entry, undefined, true);
        break;
      case 'core/message.forward': this.forwardState.startForward(this.model, message); break;
    }
  }
  private showMenuTranslation(message: ChatMessage): boolean {
    const id = 'core/message.translate';
    return this.messageMore(id) || this.messagePinned(id) &&
      (!this.messagePlacements.edited.has(id) || !this.offersInlineTranslateButton(message));
  }
  private messageMenuIds(message: ChatMessage, lifted: boolean): string[] {
    const ids = ['core/message.copy', 'core/message.use-as-context', 'core/message.ask-on-side', 'core/message.send-to-main', 'core/message.translate',
      'read-aloud', 'core/message.edit', 'core/message.star', 'core/message.fork', 'core/message.rewind-conversation',
      'core/message.rewind-code', 'core/message.turn-usage'];
    if (!lifted) {
      for (const id of ['core/message.quote', 'core/message.forward', 'core/message.select-text']) {
        if (this.messagePlacements.edited.has(id)) ids.push(id);
      }
    }
    return nativeActionOrder(ids, this.messagePlacements).filter((id: string) => {
      if (id === 'core/message.translate' ? !this.showMenuTranslation(message) : !this.messageMore(id)) return false;
      return this.messageAction(message, id) !== undefined;
    });
  }
  private messageMenuItemID(action: MessageActionChoice): string {
    switch (action.id) {
      case 'core/message.ask-on-side': return 'chat.message.ask_side';
      case 'core/message.send-to-main': return 'chat.message.send_to_main';
      case 'read-aloud': return 'chat.message.read_aloud';
      case 'core/message.rewind-conversation': return action.enabled ? 'chat.message.rewind' : 'chat.message.rewind_disabled';
      case 'core/message.rewind-code': return 'chat.message.rewind_code';
      default: return 'chat.message.' + action.id.slice('core/message.'.length);
    }
  }
  private sendSideReplyToMain(message: ChatMessage): void {
    this.runMessageAction(message, 'core/message.send-to-main');
  }
  private quoteSideReply(message: ChatMessage): void {
    const parent = this.model.sideParentRow();
    if (!parent) return;
    void this.model.quoteSideReplyToParent(parent, this.model.selected, this.copyTextForMessage(message))
      .then((ok: boolean) => {
        if (ok) this.getUIContext().getPromptAction().showToast({ message: tr('side_sent_to_parent') });
        else if (this.model.error) this.getUIContext().getPromptAction().showToast({ message: tr(this.model.error) });
      }).catch(() => {});
  }
  private readMessageAloud(message: ChatMessage): void {
    const id = message.itemId || message.id;
    if (this.readAloud.active && this.readAloud.activeArticleId === id) void this.readAloud.stop();
    else void this.readAloudText(message.text, this.model.selected.title || tr('persona'), id);
  }
  @Builder messageMenuAction(message: ChatMessage, action: MessageActionChoice, entry?: RepeatItem<ConversationLine>) {
    MenuItem({ content: action.label, symbolStartIcon: action.symbol ? new SymbolGlyphModifier(action.symbol) : undefined })
      .enabled(action.enabled).onClick(() => this.runMessageAction(message, action.id, entry)).id(this.messageMenuItemID(action))
  }
  @Builder messageMenu(message: ChatMessage, entry?: RepeatItem<ConversationLine>) {
    Menu() {
      ForEach(this.messageMenuIds(message, entry === undefined), (id: string) => {
        if (this.messageAction(message, id)) {
          this.messageMenuAction(message, this.messageAction(message, id)!, entry)
          if (id === 'core/message.translate' && this.translationEntry(message)?.shown) {
            ReplyTranslationMenuOptions(this.translationEntry(message)!, this.isReadingTranslation(message),
              () => this.readAloudTranslation(message))
          }
        }
      }, (id: string) => id)
    }.onAppear(() => this.captureRevisionMenuLease(message))
  }
  @Monitor('model.sessions') sessionReportChanged(): void {
    if (JSON.stringify(this.currentSessionData?.plan ?? null) !== this.shownPlanReport) this.syncTimeline();
  }
  private insertTimelinePlan(lines: ConversationLine[], plan: ConversationPlan): void {
    const card = new ConversationLine('plan:' + this.model.target());
    card.plan = plan;
    card.planPinned = planPinned(lines, plan, this.model.turnWorking());
    const anchor = this.readingPlan === card.id ? lines.findIndex((line: ConversationLine) => line.id === this.beforePlan) : -1;
    lines.splice(anchor >= 0 ? anchor + 1 : planPosition(lines, plan.sourceId, card.planPinned), 0, card);
  }
  private syncTimeline(): void {
    this.timelinePending = false;
    const rawFeed: JsonObject[] = this.feed.items.map((item: Record<string, Object>) => item as Object as JsonObject);
    const view = this.revisions.branchView(rawFeed);
    const keepBranchWhileLoading = !view.viewing_history && this.revisions.branchLoading && this.lastBranchMessages.length > 0;
    this.viewingHistory = view.viewing_history || keepBranchWhileLoading;
    this.branchBanner = keepBranchWhileLoading ? this.lastBranchBanner : view.banner;
    this.branchPartial = view.partial;
    this.branchSwitchers = keepBranchWhileLoading ? this.lastBranchSwitchers : view.switchers;
    this.tailDisclosure = view.tail_disclosure;

    if (!this.viewingHistory && this.active && this.model.transcriptHistoryReady && this.model.hasMoreMessages) this.model.prefetchOlder();
    let displayMessages: ChatMessage[];
    let displayFeed: Record<string, Object>[];
    if (keepBranchWhileLoading) {
      displayMessages = this.lastBranchMessages;
      displayFeed = this.lastBranchFeed;
    } else if (view.viewing_history) {
      displayMessages = this.model.projectTranscriptItems(view.visible_items, false, true);
      displayFeed = view.visible_feed.map((card: JsonObject) => card as Object as Record<string, Object>);
      this.lastBranchMessages = displayMessages;
      this.lastBranchFeed = displayFeed;
      this.lastBranchBanner = view.banner;
      this.lastBranchSwitchers = view.switchers;
    } else {
      this.lastBranchMessages = []; this.lastBranchFeed = []; this.lastBranchBanner = null; this.lastBranchSwitchers = {};
      displayMessages = this.model.messages;
      displayFeed = this.feed.items;
      if ((this.revisions.editState === 'rewinding' || this.revisions.editState === 'sending' || this.revisions.editState === 'send_failed') &&
        this.revisions.editItemId) {
        const editIdx = displayMessages.findIndex((msg: ChatMessage) => msg.itemId === this.revisions.editItemId);
        const editedText = this.revisions.editOptimisticText || this.revisions.editText;
        if (editIdx >= 0) {
          displayMessages = displayMessages.slice(0, editIdx + 1);
          displayMessages[editIdx] = this.cloneMessageWithText(displayMessages[editIdx], editedText);
        } else {
          // Server already pushed the rewound transcript while phase 2 send is still in flight or failed:
          // keep a synthetic tail bubble so Updating / Retry Send stays visible until completed or cancelled.
          const pending = new ChatMessage('edit-pending:' + this.revisions.editItemId, 'user', editedText);
          pending.itemId = this.revisions.editItemId;
          pending.ownerTarget = this.model.target();
          displayMessages = displayMessages.concat([pending]);
        }
      }
      if (this.model.selected.kind === 'session') {
        const stretchProj = this.engineStretches.project(
          this.model.selected.session || this.model.selected.id,
          this.model.transcriptItems(),
          (items, running, historical) => this.model.projectTranscriptItems(items, running, historical)
        );
        if (stretchProj.messages.length > 0) {
          displayMessages = stretchProj.messages.concat(displayMessages);
        }
      }
    }

    this.imageGallery = conversationImageEntries(displayMessages, this.model.target());
    this.imageIndices.clear();
    this.imageGallery.forEach((entry: MessageImageGalleryEntry, index: number): void => { this.imageIndices.set(entry.key, index); });
    const messages = new Map<string, ChatMessage>(), cards = new Map<string, Record<string, Object>>();
    const inputs: TimelineMessage[] = displayMessages.map((message: ChatMessage): TimelineMessage => {
      messages.set(message.id, message); return { id: message.id, role: message.role, at: message.at };
    });
    const visibleFeed = displayFeed.filter((item: Record<string, Object>): boolean => {
      const kind = Wire.text(item, 'kind');
      return kind !== 'today' &&
        (view.viewing_history || !this.model.feedInBackground(kind, Date.parse(Wire.text(item, 'at'))));
    });
    const planIndex = this.feed.plans as Record<string, Record<string, Object>>;
    const directStartIds = directStartFeedIds(visibleFeed, (item: Record<string, Object>): Record<string, Object> | undefined =>
      resolveFeedPlan(item, planIndex, Wire.text(item, 'conversation', this.feed.conversationId)));
    const activities: TimelineCard[] = visibleFeed.filter((item: Record<string, Object>): boolean =>
      Wire.text(item, 'kind') !== 'task' || isHandoverTaskFeedItem(item) || directStartIds.has(Wire.text(item, 'id')))
      .map((item: Record<string, Object>): TimelineCard => { const id = Wire.text(item, 'id'), stamp = Date.parse(Wire.text(item, 'at')); cards.set(id, item); return { id: id, at: Number.isFinite(stamp) ? stamp : 0 }; });
    const lines = mergeConversationTimeline(inputs, activities).map((entry) => new ConversationLine(entry.id, messages.get(entry.messageId), cards.get(entry.cardId)));
    const report = transcriptRecord(this.currentSessionData?.plan);
    this.shownPlanReport = JSON.stringify(report ?? null);
    const plan = view.viewing_history ? undefined : this.model.executionPlan(report);
    if (plan) this.insertTimelinePlan(lines, plan);
    if (!view.viewing_history) this.model.personaQuestions.forEach((request: Decision) => lines.push(new ConversationLine('persona-question:' + request.id, undefined, undefined, request)));
    if ((!plan || this.readingPlan !== 'plan:' + this.model.target()) && this.readingPlan) this.setPlanReading(this.readingPlan, false);
    const baseVisible = lines.filter((line: ConversationLine) =>
      (line.message?.id !== this.dismissedNextStep || !!line.message?.nextStep?.selected) &&
      !onlyPlanUpdates(line.message?.work));
    const rawUsageItems = view.viewing_history ? view.visible_items : this.model.transcriptItems();
    this.replyUsageLookup = computeMessageExchangeUsages(rawUsageItems);
    const styled = this.insertModelChangeDividers(this.virtualWorkLines(this.processLines(baseVisible, plan)));
    this.cardReplyPlan = placeCardReplies(styled.map((line: ConversationLine): CardReplyTimelineEntry => {
      const m = line.message, user = m?.role === 'user';
      return { lineId: line.id, role: m ? m.role : (line.card ? 'card' : ''), messageId: m?.id,
        cardViewId: line.card ? extractFeedViewId(line.card) : undefined,
        cardItemId: m && m.role === 'assistant' && m.itemId ? m.itemId : undefined,
        cardReply: user && m ? this.model.cardReplyFor(m) : undefined,
        inOutbox: m ? !!(m.held || m.failed || m.localOperation || (m.deliveryState && m.deliveryState !== 'done')) : false,
        editing: m ? (this.revisions.editState === 'editing' && !!m.itemId && m.itemId === this.revisions.editItemId) : false,
        hasForward: m ? this.model.sentForwards(m).length > 0 : false,
        hasOtherSource: m ? !!this.model.sentOtherSourceTitle(m) : false,
        hasMedia: m ? (m.imagePaths.length > 0 || m.imageIds.length > 0 || !!m.imageId || m.filePaths.length > 0) : false,
        hasQuotes: user && m ? this.quoteSplit(m).hasQuotes : false };
    }));
    const display = styled.filter((line: ConversationLine) => !this.cardReplyPlan.hiddenUserIds.has(line.message?.id || ''));
    for (let i = 0; i < display.length; i++) {
      const line = display[i];
      const attached = this.cardReplyPlan.attachedByCardLineId.get(line.id);
      line.cardReplyAttachedKey = attached ? attached.map((item: CardReplyPlacementItem) => item.messageId + ':' + item.viewId).join(',') : '';
      const receipt = line.message ? this.cardReplyPlan.receiptByMessageId.get(line.message.id) : undefined;
      line.cardReplyReceiptKey = receipt ? receipt.viewId + ':' + receipt.targetLineId : '';
      line.summaryViewKey = !view.viewing_history && line.card ? lineSummaryViewKey(line.card, this.feed.views, this.feed.conversationId, this.feed.viewBlocks) : '';
    }
    this.markLatest(display);
    this.prefetchReplyCatalogPrices(displayMessages);
    const place = this.readingPlace(), placed = place ? this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', place.id) : -1;
    if (reconcileTimelineRows(this.lines, display, ConversationLine.same)) this.linesPosVersion++;
    const traceKey = this.model.target();
    if (chatTrace.isEnabled(traceKey)) chatTrace.noteLines(traceKey, display.length, this.model.turnWorking());
    this.restoreRelationAnchor();
    this.keepReadingPlace(place, placed);
    this.pinLatest();
    this.followReading();
  }
  private extractRefusalFallbackMeta(line: ConversationLine): RefusalFallbackMeta | undefined {
    const eventItem = line.message?.event;
    if (!eventItem) return undefined;
    const refusal = transcriptRecord(eventItem.model_refusal);
    if (!refusal) return undefined;
    const textField = (key: string): string => {
      const value = refusal[key];
      return typeof value === 'string' ? value : '';
    };
    return {
      originalModel: textField('original_model'),
      fallbackModel: textField('fallback_model'),
      category: textField('category'),
      subtype: textField('subtype'),
      explanation: textField('explanation'),
      text: textField('text')
    };
  }

  private modelChangeReasonLabel(point: ModelChangePoint): string {
    return refusalDividerReason(
      point.hasRefusal === true,
      point.refusalCategory,
      point.standaloneRefusalOnly === true,
      tr
    );
  }

  private insertModelChangeDividers(lines: ConversationLine[]): ConversationLine[] {
    if (lines.length < 1) return lines;
    const candidates: ModelChangeCandidateLine[] = lines.map((line: ConversationLine): ModelChangeCandidateLine => ({
      id: line.id,
      role: line.message ? line.message.role : (line.card ? 'card' : line.decision ? 'decision' : ''),
      startsExchange: !!line.processReply || line.message?.role === 'work' || !!line.message?.engineSwitch,
      inFoldedRound: false,
      isSupervisionOrRecap: !!line.decision || line.message?.role === 'recap' || !!line.card,
      isUserNoticeOrImages: line.message?.role === 'user' && !line.message.text && (line.message.imagePaths.length > 0 || !!line.message.imageId),
      replyModel: line.message?.role === 'assistant' ? line.message.replyModel : '',
      replySeq: line.message?.role === 'assistant' ? line.message.replySeq : 0,
      refusalFallback: this.model.selected.kind === 'conversation' ? this.extractRefusalFallbackMeta(line) : undefined
    }));
    if (this.model.selected.kind === 'session') {
      for (let i = 0; i < lines.length; i++) {
        const meta = this.extractRefusalFallbackMeta(lines[i]);
        if (meta) candidates[i].refusalFallback = meta;
      }
    }
    // Ordinary switches are attributed to the next reply, never to a separate timeline row.
    const marks = markModelChanges(candidates).filter((point: ModelChangePoint) => point.hasRefusal);
    if (!marks.length) return lines;
    const mergedNoticeIds = new Set<string>();
    for (let m = 0; m < marks.length; m++) {
      if (marks[m].mergedNoticeLineId) mergedNoticeIds.add(marks[m].mergedNoticeLineId!);
    }
    const out: ConversationLine[] = [];
    let markIdx = 0;
    for (let i = 0; i < lines.length; i++) {
      while (markIdx < marks.length && marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
      if (!mergedNoticeIds.has(lines[i].id)) {
        out.push(lines[i]);
      }
      while (markIdx < marks.length && !marks[markIdx].before && marks[markIdx].lineIndex === i) {
        const mc = new ConversationLine(marks[markIdx].id);
        mc.modelChange = marks[markIdx];
        out.push(mc);
        markIdx++;
      }
    }
    return out;
  }
  /** The row the reader is on, unless the view follows the latest. Work disclosure and a linked-chat return keep their own anchors. */
  private readingPlace(): ReadingAnchor | undefined {
    return this.active && !this.atEnd && !this.inspectingWork && !this.relationAnchor ? this.visibleReadingAnchor() : undefined;
  }
  /** Rows added or removed above the reader leave that row where it was, in the same layout pass. */
  private keepReadingPlace(place: ReadingAnchor | undefined, before: number): void {
    if (!place) return;
    const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'reading', place.id);
    if (index < 0 || index === before) return;
    try {
      this.scroller.scrollToIndex(this.readingPrefix() + index, false, ScrollAlign.START, { extraOffset: LengthMetrics.vp(-place.offset) });
    } catch (_) { /* A list that is not laid out yet has no place to keep. */ }
  }
  /** While the view follows the latest, the next layout starts at the end; the frame callback then settles measured rows. */
  private pinLatest(): void {
    if (!this.active || !this.atEnd || this.userScrolling || this.inspectingWork || this.photoOpen || !this.lines.length) return;
    try { this.scroller.scrollEdge(Edge.Bottom); } catch (_) { /* A list that is not laid out yet starts at its end. */ }
  }
  private historyLabel(): string {
    return !this.model.connected ? 'offline' : this.readingLoading ? 'loading' : this.earlierFailed ? 'chat_history_failed' : 'load_more';
  }
  @Monitor('expanded', 'closedSoloGroups') expandedWorkChanged(): void {
    if (this.mounted) this.syncTimeline();
  }
  private virtualWorkLines(lines: ConversationLine[]): ConversationLine[] {
    const result: ConversationLine[] = [];
    for (const header of lines) {
      result.push(header);
      const message = header.message, work = message?.work;
      if (!message || !work || work.inspectionSteps.length <= inlineWorkLimit) continue;
      const open = header.soleProcessGroup ? !this.closedSoloGroups.includes(message.id) : this.expanded.includes(message.id);
      if (!open) continue;
      let batches = this.workBatches.get(work);
      if (!batches) {
        const rows = work.inspectionSteps;
        batches = [];
        for (let i = 0; i < rows.length; i += workBatchSize) batches.push(rows.slice(i, i + workBatchSize));
        this.workBatches.set(work, batches);
      }
      header.workBatch = batches[0]; header.joinsNext = batches.length > 1;
      for (let i = 1; i < batches.length; i++) {
        const batch = batches[i];
        const id = 'work-batch:' + JSON.stringify([header.readingId, batch[0].kind, batch[0].id]);
        const line = new ConversationLine(id, message);
        line.readingId = id; line.workBatch = batch; line.continuation = true; line.joinsNext = i + 1 < batches.length;
        result.push(line);
      }
    }
    return result;
  }
  private processLines(lines: ConversationLine[], plan?: ConversationPlan): ConversationLine[] {
    const owners = new Map<string, ChatMessage>(), leads = new Map<string, ChatMessage>();
    for (const line of lines) {
      const reply = line.message;
      if (reply?.processIds) {
        for (const id of reply.processIds) owners.set(id, reply);
        for (const id of reply.leadIds ?? []) leads.set(id, reply);
      }
    }
    this.hiddenProcessAnchors.clear();
    const counts = new Map<string, number>(), visibleProcess = new Set<string>();
    for (const line of lines) {
      const owner = line.message && owners.get(line.message.id);
      if (!owner) continue;
      visibleProcess.add(owner.itemId);
      if (line.message?.work) counts.set(owner.itemId, (counts.get(owner.itemId) ?? 0) + 1);
    }
    const planOwner = plan?.sourceId ? this.model.messages.find((m: ChatMessage) =>
      m.work?.inspectionSteps.some(step => step.id === plan.sourceId)) : undefined;
    const shown = new Set<string>(), hidden = new Set<string>(), result: ConversationLine[] = [];
    const addHeader = (reply: ChatMessage): void => {
      if (shown.has(reply.itemId)) return;
      const header = new ConversationLine('process:' + reply.itemId);
      header.processReply = reply; result.push(header); shown.add(reply.itemId);
    };
    for (const line of lines) {
      const lead = line.message && leads.get(line.message.id);
      if (lead && visibleProcess.has(lead.itemId)) addHeader(lead);
      // A pinned plan has left its update, so it neither folds nor hides with the process of that turn.
      const owner = owners.get(line.message?.id || (line.plan && !line.planPinned ? planOwner?.id || '' : ''));
      if (owner) {
        const key = owner.itemId;
        if (line.plan && !visibleProcess.has(key) && !(owner.partialProcess && this.model.hasMoreMessages)) continue;
        if (owner.leadIds?.length) addHeader(owner);
        if (!this.openProcesses.includes(key)) {
          hidden.add(key); this.hiddenProcessAnchors.set(line.readingId, 'process:' + key);
          if (line.plan && this.readingPlan === line.id) this.setPlanReading(line.id, false);
          continue;
        }
        addHeader(owner);
        line.soleProcessGroup = !!line.message?.work && counts.get(key) === 1;
      }
      const reply = line.message;
      if (reply && (hidden.has(reply.itemId) || (reply.partialProcess && this.model.hasMoreMessages))) addHeader(reply);
      line.hasProcess = !!reply && shown.has(reply.itemId);
      result.push(line);
    }
    return result;
  }
  private toggleProcess(reply: ChatMessage): void {
    if (!this.active || reply.ownerTarget !== this.model.target()) return;
    const opening = !this.openProcesses.includes(reply.itemId);
    const revision = ++this.processRevision, epoch = this.readingEpoch, motion = this.readingMotion;
    const headerId = 'process:' + reply.itemId;
    const nativeIndex = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId) + this.readingPrefix();
    const offset = this.scroller.getItemRect(nativeIndex).y;
    this.holdWorkReading(() => {
      if (opening) {
        this.atEnd = false;
        this.openProcesses = this.openProcesses.concat([reply.itemId]);
      } else this.openProcesses = this.openProcesses.filter(id => id !== reply.itemId);
      this.syncTimeline();
    });
    if (!opening) return;
    const isOpen = (): boolean => this.mounted && this.active && epoch === this.readingEpoch && this.openProcesses.includes(reply.itemId);
    void this.model.expandTurnProcess(reply, isOpen).then(() => {
      if (!isOpen()) return;
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (!isOpen() || this.processRevision !== revision || this.readingMotion !== motion || !Number.isFinite(offset)) return;
        const index = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', headerId);
        if (index < 0) return;
        const nativeIndex = this.readingPrefix() + index, rect = this.scroller.getItemRect(nativeIndex);
        if (!rect.height || Math.abs(rect.y - offset) > Tokens.hairline) {
          this.scroller.scrollToIndex(nativeIndex, false, ScrollAlign.START, {extraOffset:LengthMetrics.vp(-offset)});
        }
      }));
    });
  }
  private planRunning(plan: ConversationPlan, pinned: boolean = false): boolean {
    if (!this.model.turnWorking()) return false;
    if (!plan.sourceId || pinned) return true;
    const origin = this.model.messages.find(message => message.work?.inspectionSteps.some(step => step.id === plan.sourceId));
    return origin?.work?.latestExchange === true && origin.work.running;
  }
  private processLabel(reply: ChatMessage): string {
    const ms = reply.turnMilliseconds;
    if (ms === undefined || !Number.isFinite(ms) || ms < 0) return tr('turn_process');
    const sec = Math.floor(ms / 1000), min = Math.floor(sec / 60);
    const key = min >= 60 ? 'turn_elapsed_hours' : min ? 'turn_elapsed_minutes' : ms > 0 && ms < 1000 ? 'turn_elapsed_short' : 'turn_elapsed_seconds';
    return tr(key).replace('{h}', String(Math.floor(min / 60))).replace('{m}', String(min % 60)).replace('{s}', String(sec % 60));
  }
  @Builder processHeader(reply: ChatMessage) {
    Button({type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL}) {
      Row({space:5}) {
        DisclosureChevron({ open: this.openProcesses.includes(reply.itemId), tint: Colors.activity, chevronSize: '12vp' })
        Text(this.processLabel(reply)).fontSize(Tokens.progressBody).minFontScale(Tokens.typeMinScaleFor(Tokens.progressBody)).maxFontScale(Tokens.interfaceScaleFor(Tokens.progressBody)).fontColor(Colors.activity).fontWeight(FontWeight.Normal)
      }.constraintSize({minHeight:Tokens.touch}).width('100%').justifyContent(FlexAlign.Start)
    }.width('100%').height('auto').padding(0).backgroundColor(Color.Transparent)
      .responseRegion(ButtonStyles.touchRegion(Tokens.touch))
      .accessibilityText(this.processLabel(reply)).accessibilityStateDescription(tr(this.openProcesses.includes(reply.itemId) ? 'work_expanded' : 'work_collapsed'))
      .onClick(() => this.toggleProcess(reply)).id('chat.turn.process.' + reply.itemId)
  }
  private markLatest(lines: ConversationLine[]): void {
    const m = this.model.messages[this.model.messages.length - 1], last = lines[lines.length - 1];
    const work = m?.work, steps = work?.inspectionSteps;
    const step = steps?.length ? steps[steps.length - 1] : undefined;
    const result = step?.kind === 'tool' ? step.result : undefined;
    const text = m?.text || '';
    const marker = last ? JSON.stringify([last.id, last.plan?.current, last.plan?.done, last.decision?.status, m?.id,
      text.length, text.slice(-128), m?.liveSummary, m?.deliveryState, m?.failed, m?.turnDuration,
      work?.toolCount, work?.unresolvedToolCount, work?.thoughtCount, step?.id, result?.id, result?.text?.length]) : '';
    if (this.tailMarker && marker && marker !== this.tailMarker && (!this.atEnd || this.photoOpen)) this.unseenLatest = true;
    this.tailMarker = marker;
  }
  private setPlanReading(id: string, open: boolean): void {
    if (!open && id !== this.readingPlan) return;
    this.readingPlan = open ? id : '';
    const index = open ? this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', id) : -1;
    this.beforePlan = index > 0 ? this.lines[index - 1].id : '';
  }
  @Monitor('model.memoryTrimGeneration') onMemoryTrim(): void { this.model.trimDocumentCache(this.documents, this.environment.activePaneCount, this.active); }
  aboutToAppear(): void {
    this.onLongDraftHeader(this.floatsDraftHeader);
    this.mounted = true;
    this.questions.sync(this.model, this.active); this.chooser.sync(this.model, this.active);
    this.syncReading(); this.syncFeed(); this.syncAttachments(); this.syncRevision(); this.syncTimeline(); this.primaryStopChanged();
    this.syncHarmonyShare();
    this.syncWork();
    this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, false);
  }
  aboutToDisappear(): void {
    this.highlightsStore.dispose();
    this.relayDelivery.invalidate();
    this.reanswerOpen = false;
    this.setComposerTextInputFocus(false, false);
    this.setComposerTextInputFocus(true, false);
    this.clipboardOffer.setInlineComposerFocus(false);
    this.fieldHoldCtrl.cancel((p: boolean) => { this.fieldPressPressed = p; }, this.voiceHost.fieldHoldCatcher, this.fieldHoldCallbacks(), false);
    this.voiceHost.cancelFieldHold();
    this.releaseInlineLayout();
    this.mounted = false; if (this.resumeHistory) this.releaseHistoryRendering();
    this.inspectionRevision++; this.inspectingWork = false;
    this.workView = undefined; this.workTarget = '';
    this.closeOwnedLift();
    this.clearFocusTimer();
    this.seekingHit = ''; this.clearSearchHighlight();
    this.docScannerSheet = false;
    nativeHarmonyShare.unregister(this.harmonyShareProviderId);
    this.questions.retire(); this.actionIntent = undefined; this.chooser.retire();
    this.onLongDraftHeader(false);
    this.retirePhoto();
    this.retireAnnotation();
    this.onPrimaryStop(false); this.saveReading(); this.readingKey = ''; this.readingEpoch++;
    this.model.pauseTranscriptAutoRetry();
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer); this.feedTimer = -1; this.feed.close(); this.feedKey = '';
    this.attachmentKey = ''; this.attachments.close(); this.invalidateRevisionMenuContext(); this.revisionContextKey = '';
    this.revisions.hide(); this.revisionKey = '';
  }
  @Monitor('model', 'model.selected', 'model.profile', 'model.connected') workContextChanged(): void {
    if (this.mounted) {
      this.syncWork();
    }
  }
  private async syncWork(): Promise<void> {
    const target = this.model.target();
    if (this.workTarget === target && this.workView?.valid()) return;
    const lease = this.model.captureView('work:' + target);
    this.workTarget = target; this.workView = lease; this.workReady = false; this.expanded = [];
    try {
      const value = await lease.read();
      if (value && this.workView === lease && lease.valid()) this.expanded = Wire.strings(Wire.parse(value), 'expanded');
    } catch (_) { /* Unreadable preferences start folded. */ }
    if (this.workView === lease && lease.valid()) this.workReady = true;
  }
  private toggleWork(message: ChatMessage): void {
    const lease = this.workView, id = message.id;
    if (!this.active || !this.workReady || !lease?.valid() || message.ownerTarget !== this.model.target() || this.workTarget !== message.ownerTarget) return;
    this.expanded = this.expanded.includes(id) ? this.expanded.filter((value: string) => value !== id) : this.expanded.concat([id]);
    lease.write(JSON.stringify(Wire.payload(['expanded'], [this.expanded]))).catch(() => {
      if (this.workView === lease && lease.valid()) this.model.error = 'cache_unavailable';
    });
    if (this.expanded.includes(id)) this.model.expandWork(message);
  }
  private confirmChecked(id: string): void {
    this.getUIContext().showAlertDialog({ title: tr('confirm'), message: tr('checked_no_effect'), primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('confirm'), action: () => this.model.acknowledgeWrite(id) } });
  }
  private restoreDraft(message: ChatMessage): void {
    const target = this.model.target(), generation = this.model.connectionGeneration(), scope = this.model.scope();
    if (!this.model.draft && !this.model.sourceContext) { this.model.restoreMessageDraft(message.localOperation); return; }
    this.getUIContext().showAlertDialog({ title: tr('restore_draft'), message: tr('replace_draft'), primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('confirm'), action: () => { if (this.model.owns(generation, scope) && this.model.target() === target) this.model.restoreMessageDraft(message.localOperation); } } });
  }
  private imageKey(message: ChatMessage, kind: string, source: string, index: number = 0): string {
    return conversationImageKey(message.ownerTarget, message.id, kind, source, index);
  }
  private imageIndex(message: ChatMessage, kind: string, source: string, index: number = 0): number {
    return this.imageIndices.get(this.imageKey(message, kind, source, index)) ?? -1;
  }
  private editReceivedImage(image: LoadedMessageImage): void {
    if (!this.active || this.sending || image.target !== this.model.target()) return;
    if (!this.model.demo && this.attachmentKey !== image.target) return;
    const name = image.source.remotePath ? attachmentFileName(image.source.remotePath) : 'image.png';
    this.openAnnotationEditor(image.data, image.mime, name, undefined);
  }
  private syncHarmonyShare(): void {
    runConversationSyncHarmonyShare(
      this.getUIContext(),
      this.harmonyShareProviderId,
      this.mounted,
      this.active,
      this.model.demo,
      () => buildConversationSharePayload(
        this.model.demo,
        this.model.selected.title || tr('persona'),
        this.model.messages
      )
    );
  }
  private quoteSelectionFromMessage(message: ChatMessage, selectedText: string): void {
    const model = this.model, generation = model.connectionGeneration(), scope = model.scope();
    const author = message.role === 'user' ? tr('chat_lift_me') : this.composerAgentName();
    model.quoteMessageContext(message, author, selectedText).then((stored: boolean): void => {
      if (!stored || !this.active || this.model !== model || !model.owns(generation, scope) ||
        model.target() !== message.ownerTarget || !model.sourceContext) return;
      this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
        if (this.active && this.admission() && model.owns(generation, scope) && model.target() === message.ownerTarget &&
          this.shouldAutoRestoreFocus()) {
          this.requestFocusSafely('chat.input');
        }
      }));
    });
  }
  private async createTodoFromSelection(selectedText: string): Promise<void> {
    await runConversationCreateTodoFromSelection(this.model, selectedText);
  }
  private async readAloudText(text: string, title: string, articleId: string, preferredLocale?: string): Promise<void> {
    const ctx = this.getUIContext().getHostContext() as common.Context | undefined;
    await nativeReadAloud.speak(ctx, text, title, articleId, preferredLocale);
  }
  private insertTextIntoDraft(text: string): void {
    const clean = (text || '').trim();
    if (!clean || !this.composerAvailable() || this.sending || this.model.draftLoading) return;
    const prev = this.model.draft.trim();
    const next = prev ? prev + '\n\n' + clean : clean;
    this.model.updateDraft(next.slice(0, Tokens.maxMessage));
    this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
      if (this.active && this.admission() && this.shouldAutoRestoreFocus()) {
        this.requestFocusSafely('chat.input');
      }
    }));
  }
  private quoteTextFromImage(text: string): void {
    const clean = (text || '').trim();
    if (!clean) return;
    const quoted = clean.split(/\r?\n/).map((line: string): string => '> ' + line).join('\n');
    this.insertTextIntoDraft(quoted);
  }
  private async runComposerOcr(): Promise<void> {
    const owner = this.model;
    await runConversationOcr(
      owner,
      (generation: number, scope: string, target: string): boolean => this.mounted && this.active && this.model === owner &&
        owner.owns(generation, scope) && owner.target() === target,
      (text: string): void => this.insertTextIntoDraft(text)
    );
  }
  private openDocScanner(): void {
    if (!NativeVisionTools.isDocScanSupported()) {
      toastCenter.show(tr('vision_unavailable'));
      return;
    }
    this.docScannerOwner = this.model;
    this.docScannerGeneration = this.model.connectionGeneration();
    this.docScannerScope = this.model.scope();
    this.docScannerTarget = this.model.target();
    this.docScannerSheet = true;
  }
  @Builder docScannerContent() {
    ConversationDocScannerSheet({
      onScanResult: (code: number, uris: string[]): void => {
        const owner = this.docScannerOwner;
        const generation = this.docScannerGeneration;
        const scope = this.docScannerScope;
        const target = this.docScannerTarget;
        this.docScannerSheet = false;
        if (!this.mounted || !this.active || !owner || this.model !== owner ||
          !owner.owns(generation, scope) || owner.target() !== target || owner.demo) return;
        if (code === 200 && Array.isArray(uris) && uris.length > 0) {
          this.attachments.addDroppedUris(uris).catch(() => {});
        }
      }
    })
  }
  private messageBottomPad(entry: RepeatItem<ConversationLine>): number {
    const message = entry.item.message!;
    if (message.work) return 1;
    const next = this.lines[entry.index + 1]?.message;
    if (this.model.selected.kind === 'session' && message.role === 'assistant' && message.text &&
      next?.role === 'recap' && next.terminalRecap) return Tokens.gap;
    // The chat's native stack leaves 16pt between consecutive prompt and reply surfaces.
    // The List already contributes its own gap and the next row has a 3vp top inset.
    if (this.model.selected.kind === 'session' && next &&
      ((message.role === 'user' && next.role === 'assistant') || (message.role === 'assistant' && next.role === 'user'))) {
      return Tokens.page - Tokens.gap - 3;
    }
    return Tokens.fine;
  }
  private canLiftMessage(message: ChatMessage): boolean {
    return this.availableWidth > 0 && this.availableWidth < 600 && !this.useNativeHover &&
      this.model.selected.kind === 'session' && this.canSelectMessageText(message);
  }
  private showLift(entry: RepeatItem<ConversationLine>, point?: number, select: boolean = false, touchArea?: Area): void {
    const message=entry.item.message, ui=this.getUIContext();
    if (this.liftOpen || !message || !this.active || !this.admission() ||
      !(select ? this.canSelectMessageText(message) && this.messagePlacements.visibility.get('core/message.select-text') !== 'hidden' :
        this.canLiftMessage(message)) ||
      message.ownerTarget!==this.model.target() || !this.model.isForegroundChat()) return;
    const surface=ui.getFrameNodeById('chat.lift.source.'+entry.item.id);
    const pos=surface?.getPositionToScreenWithTransform(), size=surface?.getMeasuredSize();
    const width=size ? ui.px2vp(size.width) : Number(touchArea?.width)-Tokens.page*2;
    const height=size ? ui.px2vp(size.height) : Number(touchArea?.height)-this.messageBottomPad(entry)-3;
    const x=pos ? pos.x : Number(touchArea?.globalPosition.x)+Tokens.page;
    const y=pos ? pos.y : Number(touchArea?.globalPosition.y)+3;
    if (!(width>0 && height>0 && Number.isFinite(x) && Number.isFinite(y))) return;
    const left=Math.max(4,x-8),top=y-12;
    this.liftFrame={left:left,top:top,width:Math.min(width+16,this.availableWidth-left-4),height:height+24,
      press:Math.max(0,(point ?? y+height/2)-top),fontScale:this.environment.fontScale};
    this.liftMessage=message; this.liftSelectOnOpen=select; this.liftGeneration=this.model.connectionGeneration();
    this.liftScope=this.model.scope();
    // The lifted content keeps its message and frame after dismissal: its bound props are re-read while it
    // animates away, and an undefined message there crashed the app. liftOpen=false already stops every action.
    const presentation: PhoneLiftPresentation={content:():void => this.liftedContent(),didDismiss:():void => {
      this.liftOpen=false; this.ownedLift=undefined;
    }};
    this.liftHost.present(presentation); this.ownedLift=presentation; this.liftOpen=true;
    Haptics.tap();
  }
  private closeOwnedLift(): void {
    if (this.ownedLift && this.liftHost.current===this.ownedLift) this.liftHost.dismiss();
  }
  private currentLift(): ChatMessage | undefined {
    const message=this.liftMessage;
    return this.liftOpen && this.active && this.admission() && message && this.model.owns(this.liftGeneration,this.liftScope) &&
      this.model.target()===message.ownerTarget && (
        this.model.messages.some((row:ChatMessage) => row.id===message.id && row.text===message.text) ||
        this.lines.some((line:ConversationLine) => line.message?.id===message.id && line.message?.text===message.text)
      ) ? message : undefined;
  }
  private quoteLiftedText(text?: string): void {
    const message=this.currentLift(), model=this.model, generation=this.liftGeneration, scope=this.liftScope;
    if (!message || this.messagePlacements.visibility.get('core/message.quote') === 'hidden') return;
    model.quoteMessageContext(message,message.role==='user' ? tr('chat_lift_me') : this.composerAgentName(),text).then((stored:boolean): void => {
      if (!stored || !this.active || this.model!==model || !model.owns(generation,scope) || model.target()!==message.ownerTarget || !model.sourceContext) return;
      this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
        if (this.active && this.admission() && model.owns(generation,scope) && model.target()===message.ownerTarget &&
          this.shouldAutoRestoreFocus())
          this.requestFocusSafely('chat.input');
      }));
    });
  }
  private forwardLiftedMessage(multiple: boolean): void {
    const message=this.currentLift();
    if (!message || this.messagePlacements.visibility.get('core/message.forward') === 'hidden' || !this.forwardState.isEligible(this.model,message)) return;
    this.closeOwnedLift();
    if (multiple) this.forwardState.startPicking(this.model,message);
    else this.forwardState.startForward(this.model,message);
  }
  @Builder liftMore() {
    if (this.liftMessage) this.messageMenu(this.liftMessage!)
  }
  private liftEditLabelKey(message: ChatMessage): string {
    const elig = this.messageEligibility(message);
    if (!elig.showEditAction) return '';
    return elig.actionLabel === 'edit' ? 'edit' : 'edit_as_new';
  }
  private liftEditEnabled(message: ChatMessage): boolean {
    const elig = this.messageEligibility(message);
    return elig.actionLabel === 'edit_as_new' || elig.canEditInPlace;
  }
  private liftActions(message: ChatMessage): string[] {
    return nativeActionOrder(['core/message.copy', 'core/message.select-text', 'core/message.quote',
      'core/message.edit', 'core/message.forward'], this.messagePlacements).filter((id: string) =>
      this.messageMore(id) && this.messageAction(message, id) !== undefined);
  }
  private liftHasMore(message: ChatMessage): boolean {
    return this.messageMenuIds(message, true).some((id: string) => !['core/message.copy', 'core/message.edit'].includes(id));
  }
  @Builder liftedContent() {
    if (this.liftMessage && this.liftFrame) {
      PhoneMessageLift({text:this.copyTextForMessage(this.liftMessage!),own:this.liftMessage!.role==='user',frame:this.liftFrame!,
        barActions:this.liftActions(this.liftMessage!),
        quoteAllowed:this.messagePlacements.visibility.get('core/message.quote') !== 'hidden',
        canForward:this.canForwardMessage(this.liftMessage!) && this.messagePlacements.visibility.get('core/message.forward') !== 'hidden',
        editLabelKey:this.liftEditLabelKey(this.liftMessage!),
        editEnabled:this.liftEditEnabled(this.liftMessage!),
        onEdit:():void => { const message=this.currentLift(); if (message && this.messageMore('core/message.edit')) this.startInPlaceEdit(message); },
        onForward:():void => this.forwardLiftedMessage(false),onSelectMessages:():void => this.forwardLiftedMessage(true),
        selectOnOpen:this.liftSelectOnOpen,hasMore:this.liftHasMore(this.liftMessage!),
        moreMenu:():void => this.liftMore(),onClose:():void => { this.closeOwnedLift(); },
        onCopyText:(text:string):void => { const message=this.currentLift(); if (message) void this.copyMessage(message,text); },
        onQuoteText:(text?:string):void => this.quoteLiftedText(text)})
    }
  }
  @Builder pickMark(picked:boolean,brought:boolean) {
    Stack() {
      Circle().width(22).height(22).fill(picked || brought ? Colors.interfaceAccent : Color.Transparent)
        .stroke(picked || brought ? Colors.interfaceAccent : Colors.secondary).strokeWidth(1)
      if (picked || brought) SymbolGlyph($r('sys.symbol.checkmark')).fontSize(Tokens.cappedFontVp('caption', this.environment.fontScale, this.environment.isCompactSlab)).fontColor([Color.White])
    }.width(24).height(32).margin({left:Tokens.page,top:3}).opacity(brought ? .33 : 1)
  }
  @Computed get bubbleColors(): DeviceLookColorSet {
    const palette = this.look.palette(this.model.style);
    return this.environment.dark ? palette.dark : palette.light;
  }
  @Computed get bubbleMaximum(): number {
    return Math.max(Tokens.touch, Math.min(this.availableWidth, Tokens.readingMax) - Tokens.page * 2 - Tokens.touch);
  }
  private messageMaximum(message: ChatMessage): number {
    const hasAttachments = message.imagePaths.length > 0 || message.imageIds.length > 0 || !!message.imageId || message.filePaths.length > 0;
    return this.bubbleMaximum + (hasAttachments ? Tokens.touch - Tokens.section : 0);
  }
  @Computed get markdownWorkspace(): string {
    const row = this.model.selected;
    return row.machine ? row.path || Wire.text(row.data(), 'cwd') : '';
  }

  @Computed get currentSessionData(): JsonObject | undefined {
    if (this.model.selected.kind !== 'session') return undefined;
    const row = this.model.sessions.find((item: ResourceRow) => item.machine === this.model.selected.machine &&
      (item.session || item.id) === (this.model.selected.session || this.model.selected.id)) || this.model.selected;
    return row.data() as Object as JsonObject;
  }
  @Computed get sessionWorkflows(): WorkflowRun[] {
    return parseSessionWorkflows(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get visibleHeaderWorkflows(): WorkflowRun[] {
    return shownWorkflows(this.sessionWorkflows);
  }
  // The child sessions folded under this one (core/ChildCards.ts): rows read only when the session list changes, placed per exchange.
  @Computed get childCardRows(): ChildCard[] { const s = this.model.selected, sid = s.session || s.id; return s.kind !== 'session' ? [] : childCardsOf(this.model.sessions.filter((r: ResourceRow) => r.raw.includes(sid)).map((r: ResourceRow): ChildRowInput => ({ machine: r.machine, session: r.session || r.id, title: r.title, state: r.state, data: r.data() })), s.machine, sid, new Set<string>(this.sessionSubagents.map((a: SubagentItem) => a.session_id))); }
  @Computed get childCardPlaces(): Map<string, ChildCard[]> { return placeChildCards(this.childCardRows.length ? this.model.messages.map((m: ChatMessage): PlacementMessage => ({ id: m.id, role: m.role, at: m.at })) : [], this.childCardRows, !this.model.hasMoreMessages); }
  @Computed get sessionSubagents(): SubagentItem[] {
    return parseSessionSubagents(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get showsCloseoutCard(): boolean {
    if (this.model.selected.kind !== 'session' || this.model.turnWorking()) return false;
    return !!shownSessionCloseout(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get lastAssistantLineId(): string {
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i]?.message;
      if (!candidate) continue;
      if (candidate.role === 'user' || candidate.event?.supervision_user === true) break;
      if (candidate.role === 'assistant' && !candidate.narration) return candidate.id;
    }
    return '';
  }
  @Computed get isBotmuxSession(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    return isBotmuxSessionData(this.currentSessionData as Object as Record<string, Object> | undefined) ||
      this.model.messages.some((m: ChatMessage) => !!m.botmux);
  }
  @Computed get botmuxExternalTrigger(): BotmuxExternalTrigger | undefined {
    return parseBotmuxExternalTrigger(this.currentSessionData as Object as Record<string, Object> | undefined);
  }
  @Computed get canReviewTurnChanges(): boolean {
    return canReviewTurnChanges(this.model.features, this.markdownWorkspace);
  }
  private workflowsForWork(work: ToolTurnProjection): WorkflowRun[] {
    const toolIds = new Set<string>();
    for (const step of work.inspectionSteps) {
      if (step.kind === 'tool') {
        const tid = step.use.tool_use_id || step.use.toolUseId || step.id;
        if (tid) toolIds.add(tid);
      }
    }
    const matched = this.sessionWorkflows.filter((run: WorkflowRun) => !!run.tool_use_id && toolIds.has(run.tool_use_id));
    if (matched.length > 0) return matched;
    if (work.latestExchange) {
      return this.sessionWorkflows.filter((run: WorkflowRun) => !run.tool_use_id && run.running);
    }
    return [];
  }
  private subagentsForWork(work: ToolTurnProjection): SubagentItem[] {
    const toolIds = new Set<string>();
    for (const step of work.inspectionSteps) {
      if (step.kind === 'tool') {
        const tid = step.use.tool_use_id || step.use.toolUseId || step.id;
        if (tid) toolIds.add(tid);
      }
    }
    return this.sessionSubagents.filter((sub: SubagentItem) => !!sub.tool_use_id && toolIds.has(sub.tool_use_id));
  }
  private openSubagentSession(sessionId: string, machine: string = this.model.selected.machine, fromCollaboration: boolean = false): void {
    if (!sessionId || !this.active || !this.sendCurrent()) return;
    const subject = this.model.selected.group ? this.model.selected : this.model.selected.copy(this.model.profile.id);
    const candidates = fromCollaboration ? this.model.sessions : this.model.sessionFamily(subject).rows;
    const existing = candidates.find((r: ResourceRow) => r.machine === machine && (r.session || r.id) === sessionId);
    if (existing) {
      this.onRelated(existing, this.relatedReadingPosition());
      return;
    }
    const parentData = (this.currentSessionData as Object as Record<string, Object> | undefined) || this.model.selected.data();
    const matchedSub = this.sessionSubagents.find((s: SubagentItem) => s.session_id === sessionId || s.id === sessionId);
    const matchedWf = this.sessionWorkflows.flatMap((w: WorkflowRun) => w.agents)
      .find((a) => a.session_id === sessionId || a.id === sessionId);
    const agentInfo = matchedSub ?? matchedWf;
    if (!agentInfo && !fromCollaboration) return;
    const row = agentInfo ? ResourceRow.from(buildSubagentPayload(parentData, agentInfo), 'session') :
      new ResourceRow(sessionId, tr('collab_transcript_collaborator'), 'session');
    if (!row.session) row.session = sessionId;
    row.group = this.model.profile.id;
    row.machine = machine;
    row.manager = this.model.selected.manager || this.model.profile.manager;
    this.onRelated(row, this.relatedReadingPosition());
  }
  private handleTurnReview(changes: TurnChangeSet): void {
    if (!changes.files.length) return;
    if (!this.canReviewTurnChanges && changes.files.length === 1) {
      this.onOpenFile(changes.files[0].path);
      return;
    }
    this.turnReviewChanges = changes;
    this.turnReviewTargetPath = '';
    this.turnReviewOpen = true;
  }
  private handleTurnReviewFile(file: TurnChangedFile, changes: TurnChangeSet): void {
    const action = routeTurnReview(file.path, this.canReviewTurnChanges, this.markdownWorkspace);
    if (action.kind === 'review') {
      this.turnReviewChanges = changes;
      this.turnReviewTargetPath = file.path;
      this.turnReviewOpen = true;
    } else if (action.kind === 'file') {
      this.onOpenFile(action.path);
    }
  }
  @Builder turnReviewSheetContent() {
    if (this.turnReviewChanges) {
      ConversationTurnReviewHost({
        model: this.model,
        changes: this.turnReviewChanges,
        machineId: this.model.selected.machine,
        cwd: this.markdownWorkspace,
        canReview: this.canReviewTurnChanges,
        initialTargetPath: this.turnReviewTargetPath,
        onOpenFile: (path: string): void => {
          this.turnReviewOpen = false;
          this.onOpenFile(path);
        },
        onClose: (): void => {
          this.turnReviewOpen = false;
          this.turnReviewTargetPath = '';
        }
      })
    }
  }
  @Computed get desktopWait(): boolean {
    if (!this.active || !this.model.connected || this.model.demo || this.model.decision || this.model.personaQuestions.length) return false;
    const row = this.model.selected;
    const live = this.model.sessions.find(item => item.machine === row.machine && (item.session || item.id) === (row.session || row.id));
    return row.kind === 'session' && !!live && waitsOnClaudeDesktop(live.data() as Object as JsonObject);
  }
  @Computed get desktopProposal(): DesktopSessionProposal | undefined {
    if (!this.desktopWait) return undefined;
    const rows = this.model.messages;
    for (let i = rows.length - 1; i >= 0; i--) {
      const row = rows[i];
      if (row.ownerTarget !== this.model.target() || row.held || row.localOperation) continue;
      if (row.work) return pendingDesktopProposal(row.work);
      if (row.role === 'user' || row.role === 'assistant') break;
    }
    return undefined;
  }
  @Computed get desktopQuestionHere(): boolean {
    return this.desktopWait && this.canSendNextStep() && answerableHere(this.model.messages, this.model.target(), (row: ChatMessage) => this.nextStepCurrent(row));
  }
  @Computed get handoffComputer(): ResourceRow | undefined {
    return this.model.selectedScreenMachine();
  }
  @Computed get sessionIssue(): AgentEventDisplay | undefined {
    if (!this.currentSessionData) return undefined;
    return sessionIssueDisplay(this.currentSessionData, tr);
  }
  @Computed get issueEchoId(): string {
    const issue = this.sessionIssue;
    if (!issue) return '';
    const last = this.model.messages.filter(m => m.role === 'assistant' || m.role === 'user' || m.event?.kind === 'provider_error').pop();
    if (!last || last.role === 'user') return '';
    const text = last.event?.kind === 'provider_error' ? last.event.text : last.text;
    if (!text) return '';
    if (text.trim() === issue.body.trim()) return last.id;
    // The Hub prefixes the recorded Codex failure but stores the unprefixed session error.
    return last.event?.kind === 'provider_error' && text.trim().replace(/^API Error:\s*/i, '') === issue.body.trim()
      ? last.id : '';
  }
  private showPhoto(request: ConversationPhotoRequest): void {
    const item = request.gallery.entries[request.gallery.selectedIndex];
    if (this.photoDialog || !this.active || !item || item.target !== this.model.target() || request.scope !== this.model.scope() ||
      request.hub !== (this.model.profile.hubId || this.model.profile.id)) return;
    this.photoOpen = true;
    presentConversationPhotoDialog(
      this.getUIContext(),
      request,
      this.environment.reduceMotion,
      Motion.reveal(this.environment.reduceMotion)?.duration || 180,
      (d: promptAction.DialogController): void => { this.photoDialog = d; },
      (): promptAction.DialogController | undefined => this.photoDialog,
      (d: promptAction.DialogController): void => this.finishPhoto(d),
      (): boolean => this.mounted && this.active,
      (d: promptAction.DialogController): void => { this.photoContent(request, d); }
    );
  }
  private finishPhoto(dialog: promptAction.DialogController): void {
    if (this.photoDialog !== dialog) return;
    this.photoDialog = undefined;
    if (this.unseenLatest) { this.atEnd = false; }
    this.photoOpen = false;
  }
  private retirePhoto(): void {
    const dialog = this.photoDialog;
    if (!dialog) return;
    this.finishPhoto(dialog);
    dialog.close();
  }
  @Builder photoContent(request: ConversationPhotoRequest, dialog: promptAction.DialogController) {
    ConversationPhotoViewer({
      request,
      model: this.model,
      active: this.active,
      canAnnotate: true,
      onClose: () => dialog.close(),
      onAnnotate: (data: ArrayBuffer, mime: string) => {
        const entry = request.gallery.entries[request.gallery.selectedIndex];
        const name = entry?.remotePath ? attachmentFileName(entry.remotePath) : 'annotated.png';
        dialog.close();
        this.openAnnotationEditor(data, mime, name, undefined);
      }
    })
  }
  private openDemoAnnotateEditor(): void {
    if (!this.active || this.sending || !this.model.isChat()) return;
    if (!this.attachmentKey) {
      const host = this.getUIContext().getHostContext();
      if (host && this.model.demo) {
        this.attachmentKey = this.model.target();
        this.attachments.openDemo(this.model, host as common.UIAbilityContext, this.model.selected);
      }
    }
    const sample = buildDemoAnnotationSamplePng();
    const buf = new ArrayBuffer(sample.byteLength);
    new Uint8Array(buf).set(sample);
    this.openAnnotationEditor(buf, 'image/png', 'demo-sample.png', undefined);
  }
  private editAttachmentImage(id: string): void {
    if (!this.active || this.sending || this.attachments.busy) return;
    const item = this.attachments.attachments.find((entry: ChatAttachment) => entry.id === id);
    if (!item || item.kind !== 'image') return;
    const bytes = this.attachments.readAttachmentBytes(id);
    if (!bytes) {
      this.getUIContext().getPromptAction().showToast({ message: tr('preview_unavailable') });
      return;
    }
    this.openAnnotationEditor(bytes, item.mime || 'image/png', item.name || 'image.png', item.id);
  }
  private openAnnotationEditor(bytes: ArrayBuffer, mime: string, name: string, replaceId?: string): void {
    if (this.annotationDialog || !this.active || !this.mounted || !this.model.isChat()) return;
    if (!bytes || !bytes.byteLength) return;
    const target = this.model.target(), scope = this.model.scope(), hub = this.model.profile.hubId || this.model.profile.id;
    const uiContext: UIContext = this.getUIContext();
    this.annotationUiContext = uiContext;
    presentConversationAnnotationDialog({
      uiContext,
      reduceMotion: this.environment.reduceMotion,
      setDialog: (d: promptAction.DialogController): void => { this.annotationDialog = d; },
      getDialog: (): promptAction.DialogController | undefined => this.annotationDialog,
      setDialogId: (id: number): void => { this.annotationDialogId = id; },
      isStillMountedActive: (): boolean => this.mounted && this.active,
      onDidDisappear: (d: promptAction.DialogController): void => this.finishAnnotation(d),
      onContent: (d: promptAction.DialogController, u: UIContext): void => {
        this.annotationContent(bytes, mime, name, replaceId, target, scope, hub, d, u);
      }
    });
  }
  private finishAnnotation(dialog: promptAction.DialogController): void {
    if (this.annotationDialog !== dialog) return;
    this.annotationDialog = undefined;
    this.annotationDialogId = -1;
    this.annotationUiContext = undefined;
  }
  private closeAnnotationDialog(dialog: promptAction.DialogController, uiContext: UIContext): void {
    const activeDialogId = this.annotationDialog === dialog ? this.annotationDialogId : -1;
    if (this.annotationDialog === dialog) {
      this.finishAnnotation(dialog);
    }
    uiContext.runScopedTask(() => {
      if (activeDialogId >= 0) {
        try { uiContext.getPromptAction().closeCustomDialog(activeDialogId); } catch (_) {}
      }
      try { dialog.close(); } catch (_) {}
    });
  }
  private retireAnnotation(): void {
    const dialog = this.annotationDialog;
    if (!dialog) return;
    const uiContext = this.annotationUiContext || this.getUIContext();
    this.closeAnnotationDialog(dialog, uiContext);
  }
  @Builder annotationContent(
    bytes: ArrayBuffer,
    mime: string,
    name: string,
    replaceId: string | undefined,
    expectedTarget: string,
    expectedScope: string,
    expectedHub: string,
    dialog: promptAction.DialogController,
    uiContext: UIContext
  ) {
    ImageAnnotationEditor({
      sourceBytes: bytes,
      sourceMime: mime,
      sourceName: name,
      onCancel: () => this.closeAnnotationDialog(dialog, uiContext),
      onDone: (pngBytes: ArrayBuffer, outMime: string, outName: string) => {
        this.closeAnnotationDialog(dialog, uiContext);
        if (!this.active || !this.mounted || this.model.target() !== expectedTarget ||
          this.model.scope() !== expectedScope || (this.model.profile.hubId || this.model.profile.id) !== expectedHub) {
          return;
        }
        void this.attachments.attachAnnotatedImageBytes(pngBytes, outMime, outName, replaceId);
      }
    })
  }
  @Builder workImages(message: ChatMessage, step: ToolInspectionStep, thumbnail?: TranscriptItem) {
    ForEach(thumbnail ? [thumbnail] : step.images.slice(), (item: TranscriptItem) => {
      TranscriptImage({ model: this.model, itemId: item.id, active: this.active && message.ownerTarget === this.model.target(),
        sourceKey: this.imageKey(message, 'tool', item.id), galleryEntries: this.imageGallery,
        galleryIndex: this.imageIndex(message, 'tool', item.id),
        maximumThumbnailWidth: thumbnail ? Tokens.toolThumbnailWidth : Math.max(1, Math.round(Math.min(Tokens.readingMax, this.bubbleMaximum))),
        maximumThumbnailHeight: thumbnail ? Tokens.toolThumbnailHeight : Math.max(1, Math.round(Math.min(Tokens.readingMax, this.bubbleMaximum))),
        fillTile: !!thumbnail, tileRadius: thumbnail ? Tokens.radiusBadge : -1, hideCornerBadge: !!thumbnail, label: thumbnail ? tr('image') : '',
        sourceMachine: transcriptItemSourceMachine(item), imageVersion: transcriptItemImageVersion(item),
        onPreview:(request: ConversationPhotoRequest) => this.showPhoto(request), onEdit: (image: LoadedMessageImage) => this.editReceivedImage(image),
        onAskPersonaText:(text: string) => this.insertTextIntoDraft(text), onQuoteText:(text: string) => this.quoteTextFromImage(text),
        onCreateTodoText:(text: string): Promise<void> => this.createTodoFromSelection(text) })
    }, (item: TranscriptItem) => this.imageKey(message, 'tool', item.id))
  }
  @Builder userImages(message: ChatMessage, sources: MessageImageGalleryEntry[]) {
    if (sources.length > 0) {
      MessagePictureBlock({
        model: this.model,
        sources: sources,
        active: this.active && message.ownerTarget === this.model.target(),
        alignEnd: true,
        maxWidth: this.bubbleMaximum,
        messageId: message.id,
        galleryEntries: this.imageGallery,
        galleryIndices: this.imageIndices,
        onPreview: (request: ConversationPhotoRequest): void => this.showPhoto(request),
        onEdit: (image: LoadedMessageImage): void => this.editReceivedImage(image),
        onAskPersonaText: (text: string): void => this.insertTextIntoDraft(text),
        onQuoteText: (text: string): void => this.quoteTextFromImage(text),
        onCreateTodoText: (text: string): Promise<void> => this.createTodoFromSelection(text)
      })
    } else if (message.localImageCount > 0) {
      Text(tr('photos') + ' · ' + message.localImageCount).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary)
    }
  }
  private timeHint(message: ChatMessage): string {
    if (message.role !== 'user' || !(message.at > 0)) return '';
    return tr(this.timeMessageId === message.id ? 'chat_hide_sent_time' : 'chat_show_sent_time');
  }
  private displayLanguage(): string | undefined {
    if (this.model.language !== 'default') return this.model.language;
    try { return i18n.getSystemLanguage() || undefined; } catch (_) { return undefined; }
  }
  private toggleMessageTime(message: ChatMessage): void {
    if (!this.active || !this.timeHint(message) || (message.ownerTarget && message.ownerTarget !== this.model.target())) return;
    this.holdWorkReading(() => { this.timeMessageId = this.timeMessageId === message.id ? '' : message.id; });
  }
  @Builder messageTime(message: ChatMessage) {
    if (this.timeMessageId === message.id) {
      Text(messageSentTime(message.at, this.displayLanguage())).fontSize(Tokens.toolMeta).minFontScale(Tokens.typeMinScaleFor(Tokens.toolMeta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolMeta)).fontColor(Colors.secondary)
        .textAlign(TextAlign.End).margin({ right:Tokens.fine }).onClick(() => this.toggleMessageTime(message))
        .accessibilityDescription(this.timeHint(message)).id('chat.sentTime.' + message.id)
    } else if (!message.text) {
      Button({ type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL }) {
        SymbolGlyph($r('sys.symbol.clock')).fontSize(String(Tokens.meta) + 'vp').fontColor([Colors.secondary])
      }.width(Tokens.touch).height(28).padding(0).backgroundColor(Color.Transparent)
        .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
        .accessibilityText(this.timeHint(message)).onClick(() => this.toggleMessageTime(message)).id('chat.attachmentTime.' + message.id)
    }
  }
  @Computed get replySession(): JsonObject | undefined {
    if (this.viewingHistory || !this.model.connected) return undefined;
    return this.model.revisionSessionRow().data() as Object as JsonObject;
  }

  @Builder replyAttribution(entry: RepeatItem<ConversationLine>) {
    // Repeat retains a row while an earlier page or a live update can replace its message.
    if (entry.item.message!.replySource && entry.item.message!.ownerTarget === this.model.target()) {
      ReplyModelLabel({ source: entry.item.message!.replySource!, identity: entry.item.message!.id,
        session: entry.item.message!.historical ? undefined : this.replySession })
    }
  }

  @Builder workBody(entry: RepeatItem<ConversationLine>) {
    ConversationWork({ work: entry.item.message!.work!, ownerTarget: entry.item.message!.ownerTarget,
          awaitingStepIds: entry.item.message!.historical || entry.item.message!.ownerTarget !== this.model.target() ? [] : awaitingApprovalStepIds(this.model.pendingDecisions, entry.item.message!.work!.inspectionSteps, this.model.selected.machine, this.model.selected.session || this.model.selected.id),
          beautifulStyle: this.model.style === 'beautiful',
          batch:entry.item.workBatch, batched:entry.item.message!.work!.inspectionSteps.length > inlineWorkLimit, continuation:entry.item.continuation, joinsNext:entry.item.joinsNext, liveSummary:entry.item.message!.liveSummary, providerRetry:entry.item.message!.providerRetry, expanded: entry.item.continuation || (entry.item.soleProcessGroup ? !this.closedSoloGroups.includes(entry.item.message!.id) : this.expanded.includes(entry.item.message!.id)),
          hold: (change: () => void): void => this.holdWorkReading(change),
          images: (step: ToolInspectionStep, thumbnail?: TranscriptItem): void => this.workImages(entry.item.message!, step, thumbnail),
          ready: this.workReady, active: this.active, onToggle: () => {
            const message = entry.item.message!;
            if (!entry.item.soleProcessGroup) { this.toggleWork(message); return; }
            if (this.closedSoloGroups.includes(message.id)) {
              this.closedSoloGroups = this.closedSoloGroups.filter(id => id !== message.id);
              void this.model.expandWork(message);
            } else this.closedSoloGroups = this.closedSoloGroups.concat([message.id]);
          },
          onLoad: () => { if (this.active) this.model.expandWork(entry.item.message!); } })
    if (!entry.item.joinsNext && entry.item.message!.replySource) this.replyAttribution(entry)
  }
  private canUseCollaboration(message: ChatMessage | undefined): boolean {
    return this.sendCurrent() && message?.ownerTarget === this.model.target() && this.model.chatCollaborationRolesEnabled();
  }
  @Builder message(entry: RepeatItem<ConversationLine>) {
    if (entry.item.message?.engineSwitch &&
      (!entry.item.message.engineSwitch.handoffId || this.model.chatCollaborationRolesEnabled())) {
      EngineSwitchDivider({ engineSwitch: entry.item.message!.engineSwitch!, identity: entry.item.id, model: this.model,
        current: () => this.canUseCollaboration(entry.item.message),
        canAct: !this.viewingHistory && !entry.item.message!.historical,
      })
    }
    if (entry.item.message!.collaboration) {
      if (this.model.chatCollaborationRolesEnabled()) {
        Column() {
          CollaborationRoleRow({ model: this.model, call: entry.item.message!.collaboration!, identity: entry.item.id,
            current: () => this.canUseCollaboration(entry.item.message), canAct: !this.viewingHistory && !entry.item.message!.historical,
            onOpenAgent: (machine: string, session: string) => this.openSubagentSession(session, machine || this.model.selected.machine, true),
          })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page })
      }
    } else if (this.forwardState.isPicking(this.model) && this.forwardState.isEligible(this.model,entry.item.message!)) {
      Row({space:8}) {
        this.pickMark(this.forwardState.isPicked(this.model,entry.item.message!),this.forwardState.isBrought(this.model,entry.item.message!))
        Column() { this.messageBody(entry) }.layoutWeight(1).hitTestBehavior(HitTestMode.None).accessibilityLevel('no-hide-descendants')
      }.width('100%').alignItems(VerticalAlign.Top).accessibilityGroup(true).accessibilityRole(AccessibilityRoleType.BUTTON)
        .accessibilityText(entry.item.message!.text).accessibilitySelected(this.forwardState.isPicked(this.model,entry.item.message!))
        .id('chat.pick.'+(entry.item.message!.itemId || entry.item.message!.id))
        .onClick(() => this.forwardState.toggle(this.model,entry.item.message!))
    } else if (this.forwardState.isPicking(this.model)) {
      Column() { this.messageBody(entry) }.width('100%').hitTestBehavior(HitTestMode.None)
    } else if (this.canLiftMessage(entry.item.message!)) {
      Column() { this.messageBody(entry) }.width('100%')
        .priorityGesture(LongPressGesture({repeat:false}).onActionEnd((event:GestureEvent) => {
          this.showLift(entry,event.fingerList[0]?.globalY,false,event.target.area);
        }))
        .accessibilityCustomActions(this.messageMore('core/message.select-text') ?
          [{name:tr('chat_lift_select'),onAction:():void => this.showLift(entry,undefined,true)}] : [])
    } else {
      Column() { this.messageBody(entry) }.width('100%')
        .bindContextMenu(this.messageMenuBuilder(entry), ResponseType.LongPress, {preview:MenuPreviewMode.IMAGE,
          onAppear:() => { this.readingMenuLine=entry.item.id; },
          onDisappear:() => { if (this.readingMenuLine===entry.item.id) this.readingMenuLine=''; }})
    }
  }
  private isStreamingMessage(message: ChatMessage): boolean {
    if (!this.active || message.role !== 'assistant' || !this.lines.length) return false;
    const working = this.model.assistantReplyWorking() || this.model.canStop();
    if (!working) return false;
    for (let i = this.lines.length - 1; i >= 0; i--) {
      const candidate = this.lines[i].message;
      if (candidate && candidate.role === 'assistant') return candidate.id === message.id;
    }
    return false;
  }
  private userBubbleFold(message: ChatMessage, maxBubbleWidth: number): BubbleFoldDecision {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return { foldable: false, estimatedLines: 1, foldedText: typed };
    return evaluateBubbleFold(typed, maxBubbleWidth, this.environment.fontScale);
  }
  private quoteSplit(message: ChatMessage): SentQuotesSplit {
    if (message.role !== 'user') return { hasQuotes: false, onlyQuotes: false, quotes: [], rest: message.text };
    let cached = this.quoteSplitCache.get(message);
    if (!cached) { cached = splitSentQuotes(message.text); this.quoteSplitCache.set(message, cached); }
    return cached;
  }
  private cardReplyAttached(lineId: string): readonly CardReplyPlacementItem[] { return this.cardReplyPlan.attachedByCardLineId.get(lineId) || []; }
  private cardReplyReceipt(messageId: string): CardReplyPlacementItem | undefined { return this.cardReplyPlan.receiptByMessageId.get(messageId); }
  private jumpToCardLine(lineId: string): void {
    const idx = this.lineIndexCache.get(this.lines, this.linesPosVersion, 'line', lineId);
    if (idx >= 0) { this.atEnd = false; this.scroller.scrollToIndex(this.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.CENTER); }
  }
  private toggleBubbleFold(id: string): void {
    Haptics.tap();
    Motion.run(this.getUIContext(), Motion.layout(this.environment.reduceMotion), () => {
      this.unfoldedBubbles = this.unfoldedBubbles.includes(id)
        ? this.unfoldedBubbles.filter((entry: string) => entry !== id)
        : this.unfoldedBubbles.concat([id]);
    });
  }
  private isUserMessageFoldable(message: ChatMessage): boolean {
    return message.role === 'user' && this.userBubbleFold(message, this.messageMaximum(message)).foldable;
  }
  private renderedUserMessageText(message: ChatMessage): string {
    const typed = this.quoteSplit(message).rest;
    if (message.role !== 'user' || !typed) return typed;
    const fold = this.userBubbleFold(message, this.messageMaximum(message));
    return !fold.foldable || this.unfoldedBubbles.includes(message.id) ? typed : fold.foldedText;
  }

  private effectiveReplyUsage(message: ChatMessage): ReplyTokenUsage | null {
    return resolveEffectiveReplyUsage(message, this.replyUsageLookup);
  }

  private prefetchReplyCatalogPrices(messages: readonly ChatMessage[]): void {
    if (!this.active || !this.model.connected || this.model.demo) return;
    const missing = collectMissingReplyCatalogIds(messages, this.replyCostPrices, this.replyCostFetching, this.replyUsageLookup);
    if (missing.length > 0) void this.fetchCatalogPrices(missing);
  }

  private async fetchCatalogPrices(ids: string[]): Promise<void> {
    const owner = this.model, scope = owner.scope(), generation = owner.connectionGeneration();
    await fetchCatalogPricesForIds(
      owner,
      ids,
      this.replyCostPrices,
      this.replyCostFetching,
      (): boolean => this.mounted && this.model === owner && owner.owns(generation, scope),
      (): void => { this.replyCostPricesRevision++; }
    );
  }

  private replyUsagePillLabel(message: ChatMessage): string {
    const _rev = this.replyCostPricesRevision;
    void _rev;
    const usage = this.effectiveReplyUsage(message);
    if (!usage) return '';
    return replyUsageFooterLabel(usage, this.isAssistantConversationRow(), tr, this.replyCostPrices, message.replyModel);
  }

  private openReplyCost(message: ChatMessage): void {
    const usage = this.effectiveReplyUsage(message);
    if (!usage) return;
    Haptics.tap();
    this.replyCostTarget = message;
    this.replyCostSheetOpen = true;
    const ids = collectReplyModelCatalogIds(usage, message.replyModel);
    if (ids.length > 0 && this.model.connected && !this.model.demo) void this.fetchCatalogPrices(ids);
  }

  private inlinePastePromptOffer(): InlinePasteOffer | null {
    return resolveInlinePasteOffer({
      focused: this.fieldFocused && !this.draftEditorOpen && !this.sending && !this.model.draftLoading,
      draft: this.model.draft,
      changeCount: this.clipboardOffer.inlineChangeCount,
      consumedChangeCount: this.clipboardOffer.inlineConsumedCount,
      detectedKind: this.clipboardOffer.inlineKind,
      supportsImagePaste: !this.model.agentInputNotice() && !this.isCodexWaiting() && this.composerAvailable()
    });
  }

  private async executeInlinePaste(offer: InlinePasteOffer): Promise<void> {
    const owner = this.model, target = owner.target();
    await executeInlinePasteAction(
      owner,
      this.attachments,
      this.clipboardOffer,
      offer,
      (): boolean => this.mounted && this.model === owner && owner.target() === target
    );
  }

  @Builder transcriptList() {
        List({ scroller: this.scroller }) {
          if (this.model.selected.kind === 'session' && this.model.chatHistoryLoading && !this.model.transcriptHistoryReady &&
            !this.lines.length && !this.model.error && !this.model.itemsPageError) ListItem() {
            Text(tr('loading')).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary).padding(Tokens.page).id('chat.history.loading')
          }
          ListItem() {
            if (this.feed.error && this.feed.error !== this.model.error) Row({ space: Tokens.gap }) { Text(tr(this.feed.error)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).layoutWeight(1); Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.feed.refresh()) }.padding(Tokens.inset)
            else if (this.readingFailed) Button({ type: ButtonType.Circle }) {
              SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)])
            }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.retryReading())
          }
          if (this.model.selected.kind === 'conversation' || (this.model.selected.kind === 'session' && !this.lines.length &&
            !this.model.chatHistoryLoading && !this.model.error && !this.model.itemsPageError && !this.readingFailed &&
            this.isCodexWaiting())) ListItem() {
            if (this.model.selected.kind === 'conversation') {
              if (this.showWelcome()) {
                AssistantWelcome({ model: this.model, canAsk: this.welcomeCanAsk(), onPlace: (name: string) => this.onPlace(name),
                  onOpenResource: (row: ResourceRow) => this.onOpenResource(row),
                  onFocusComposer: () => this.requestFocusSafely('chat.input'),
                  onAsk: (prompt: string) => {
                    if (this.sendCurrent() && this.welcomeCanAsk()) { this.model.updateDraft(prompt); this.sendDraft(); }
                  } })
              } else if (!this.viewingHistory) AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow) => this.onOpenResource(row), dockOnly: true, onOpenCard: (itemId: string, kind: string) => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow) => this.onOpenResource(row),
                onOpenTodo: (row: ResourceRow) => this.onOpenResource(row), onOpenInbox: (row: ResourceRow) => this.onOpenResource(row), onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager) })
            } else {
              PersonaEmptyState({
                symbol: $r('sys.symbol.computer'), title: tr('codex_waiting_empty_title').replace('{computer}', () => this.codexWaitingComputer()),
                message: tr('codex_waiting_empty_hint'), compact: true, identity: 'chat.codex_waiting'
              })
            }
          }
          ListItem() {
            if (this.model.hasMoreMessages || this.feed.nextCursor) Row() {
              if (!this.viewingHistory) Button({ type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL }) {
                Row({space:4}) {
                  if (this.readingLoading && this.model.connected) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.activity)
                  else SymbolGlyph(this.earlierFailed ? IconActions.symbol('retry') : Symbols.up).fontSize('12vp').fontColor([Colors.activity])
                  Text(tr(this.historyLabel())).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
                    .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
                }
              }.width('100%').constraintSize({ minHeight: 44 }).padding({left:8,right:8}).backgroundColor(Color.Transparent).enabled(this.model.connected)
                .accessibilityText(tr(this.historyLabel())).onClick(() => this.loadEarlier()).id('chat.history.more')
            }.width('100%').justifyContent(FlexAlign.Center)
            else if (!this.viewingHistory && this.model.selected.kind === 'session' &&
              (this.engineStretches.hasMore || this.engineStretches.loading || !!this.engineStretches.errorAgent)) Row({ space: Tokens.gap }) {
              Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
                Row({ space: Tokens.spaceXs }) {
                  if (this.engineStretches.loading) {
                    LoadingProgress().width(16).height(16).color(Colors.activity)
                    Text(tr('engine_earlier_loading').replace('{engine}', this.engineStretches.nextLegAgentLabel || this.engineStretches.errorAgent || tr('agents')))
                      .fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
                  } else if (this.engineStretches.errorAgent) {
                    SymbolGlyph(IconActions.symbol('retry')).fontSize('13vp').fontColor([Colors.danger])
                    Text(tr('engine_earlier_failed').replace('{engine}', this.engineStretches.errorAgent))
                      .fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.danger)
                  } else {
                    SymbolGlyph(Symbols.up).fontSize('12vp').fontColor([Colors.activity])
                    Text(tr('engine_load_more_earlier').replace('{engine}', this.engineStretches.nextLegAgentLabel || tr('agents')))
                      .fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
                  }
                }
              }
              .constraintSize({ minHeight: Tokens.touch })
              .padding({ left: Tokens.gap, right: Tokens.gap })
              .backgroundColor(Color.Transparent)
              .enabled(!this.engineStretches.loading && this.model.connected)
              .onClick(() => { void this.engineStretches.loadOlder(this.model, this.model.selected); })
              .id('chat.engine.earlier_more')
            }.width('100%').justifyContent(FlexAlign.Center)
          }
          Repeat(this.lines)
            .each((entry: RepeatItem<ConversationLine>) => {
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
                  } else if (entry.item.processReply) this.processHeader(entry.item.processReply!)
                  else if (entry.item.message?.nextStep) {
                    NextStepCard({ proposal: entry.item.message!.nextStep!, selected: this.selectedNextStep(entry.item.message!), choicesEnabled: this.canSendNextStep(),
                      choose: (label: string): void => { void this.useNextStep(entry.item.message!, label); },
                      dismiss: (): void => this.dismissNextStep(entry.item.message!) })
                  } else if (entry.item.plan) {
                    ConversationPlanCard({ plan: entry.item.plan!, scope: entry.item.id, active: this.active, running: this.planRunning(entry.item.plan!, entry.item.planPinned),
                      note: entry.item.planPinned ? tr('plan_before_last_message') : '',
                      onExpansion: (open: boolean): void => this.setPlanReading(entry.item.id, open),
                      hold: (change: () => void): void => this.holdWorkReading(change),
                      read: (plan: ConversationPlan, valid: () => boolean): Promise<ConversationPlan | undefined> => this.model.readPlanDetails(plan, valid) })
                  } else if (entry.item.continuation) {
                    Column() { this.workBody(entry) }.width('100%').padding({left:Tokens.page,right:Tokens.page})
                  } else if (entry.item.message?.role === 'recap') {
                    ConversationRecap({ model:this.model, message:entry.item.message!, active:this.active,
                      onSheetChange:(shown:boolean) => this.readingHeader?.overlay(this.headerOwner,'recap',shown), onLink:(address:string) => this.onLink(address) })
                  } else if (entry.item.message) {
                    this.message(entry)
                  }
                  else if (entry.item.card) {
                    AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow) => this.onOpenResource(row), item: entry.item.card, onOpenCard: (itemId: string, kind: string) => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow) => this.onOpenResource(row),
                      onOpenTodo: (row: ResourceRow) => this.onOpenResource(row), onOpenInbox: (row: ResourceRow) => this.onOpenResource(row), onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager) })
                    if (this.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.cardReplyAttached(entry.item.id), cardId: entry.item.id })
                  }
                  else if (entry.item.decision) this.questionCard(entry)
                }.width('100%')
              }.padding({ left: entry.item.message && !entry.item.message.nextStep ? 0 : Tokens.page, right: entry.item.message && !entry.item.message.nextStep ? 0 : Tokens.page }).margin({bottom:entry.item.processReply || entry.item.joinsNext ? 0 : Tokens.fine}).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            })
            .template('message', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  this.message(entry)
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 8 })
            .template('message_user', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  this.message(entry)
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 6 })
            .template('message_work', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  this.message(entry)
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 6 })
            .template('message_event', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  this.message(entry)
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 3 })
            .template('message_engine_switch', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  this.message(entry)
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .template('continuation', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  Column() { this.workBody(entry) }.width('100%').padding({ left: Tokens.page, right: Tokens.page })
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 4 })
            .template('process_reply', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.processReply) this.processHeader(entry.item.processReply!)
                }.width('100%')
              }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: 0 }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 4 })
            .template('plan', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.plan) {
                    ConversationPlanCard({ plan: entry.item.plan!, scope: entry.item.id, active: this.active, running: this.planRunning(entry.item.plan!, entry.item.planPinned),
                      note: entry.item.planPinned ? tr('plan_before_last_message') : '',
                      onExpansion: (open: boolean): void => this.setPlanReading(entry.item.id, open),
                      hold: (change: () => void): void => this.holdWorkReading(change),
                      read: (plan: ConversationPlan, valid: () => boolean): Promise<ConversationPlan | undefined> => this.model.readPlanDetails(plan, valid) })
                  }
                }.width('100%')
              }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .template('next_step', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.message?.nextStep) {
                    NextStepCard({ proposal: entry.item.message!.nextStep!, selected: this.selectedNextStep(entry.item.message!), choicesEnabled: this.canSendNextStep(),
                      choose: (label: string): void => { void this.useNextStep(entry.item.message!, label); },
                      dismiss: (): void => this.dismissNextStep(entry.item.message!) })
                  }
                }.width('100%')
              }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .template('recap', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.message) {
                    ConversationRecap({ model: this.model, message: entry.item.message!, active: this.active,
                      onSheetChange: (shown: boolean) => this.readingHeader?.overlay(this.headerOwner, 'recap', shown), onLink: (address: string) => this.onLink(address) })
                  }
                }.width('100%')
              }.padding({ left: 0, right: 0 }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .template('card', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.card) AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow) => this.onOpenResource(row), item: entry.item.card, onOpenCard: (itemId: string, kind: string) => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow) => this.onOpenResource(row),
                    onOpenTodo: (row: ResourceRow) => this.onOpenResource(row), onOpenInbox: (row: ResourceRow) => this.onOpenResource(row), onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager) })
                  if (this.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.cardReplyAttached(entry.item.id), cardId: entry.item.id })
                }.width('100%')
              }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 4 })
            .template('decision', (entry: RepeatItem<ConversationLine>) => {
              ListItem() {
                Column() {
                  if (entry.item.decision) this.questionCard(entry)
                }.width('100%')
              }.padding({ left: Tokens.page, right: Tokens.page }).margin({ bottom: entry.item.joinsNext ? 0 : Tokens.fine }).id('chat.line.' + entry.item.id)
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .template('model_change', (entry: RepeatItem<ConversationLine>) => {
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
                .onSizeChange(() => this.followReading())
            }, { cachedCount: 2 })
            .templateId((line: ConversationLine): string => this.lineTemplateId(line))
            .key((line: ConversationLine) => line.id)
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
          onOpen: () => {
            if (this.model.tailBranches.length > 1) {
              this.branchPickerGroup = undefined;
              this.branchPickerOpen = true;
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
            ForEach(this.model.delegatedForSelected(), (answer: DelegatedAnswer) => {
              ListItem() {
                DelegatedCard({
                  answer: answer,
                  reanswered: this.model.reansweredFor(answer.id),
                  onChangeAnswer: () => {
                    this.reanswerTarget = new ReanswerSession(this.model, answer);
                    this.reanswerOpen = true;
                  },
                  onDismiss: () => { this.model.dropDelegated(answer.id); },
                  onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager)
                }).padding({ left: Tokens.page, right: Tokens.page, top: 4, bottom: 4 })
              }.id('chat.delegated.' + answer.interactionId)
            }, (answer: DelegatedAnswer) => answer.id + ':' + String(this.model.delegatedRevision))
          }
          if (!this.viewingHistory && this.sessionIssue && !this.issueEchoId) ListItem() {
            AgentEventLine({ event: this.sessionIssue ?? EMPTY_AGENT_EVENT, identity: this.model.target() + (this.sessionIssue?.label ?? '') })
          }.padding({ left: Tokens.page, right: Tokens.page }).id('chat.turn.issue')
        }.cachedCount(this.model.listCachedCount('transcript', this.environment.activePaneCount)).contentEndOffset(this.transcriptEndInset()).width('100%').height('100%').id('chat.transcript')
          .onAreaChange((_old: Area, area: Area) => this.transcriptViewportChanged(Number(area.height)))
          .bindSheet(this.questions.shown, this.questionContent(), { title: { title: tr('interaction_question_reopen') }, height: SheetSize.LARGE, keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY, showClose: true, onWillAppear: () => this.presentedQuestion = this.questions.beginPresentation(), onAppear: () => { this.questionLayoutReady = true; this.measureQuestion(); }, onWillDismiss: (action: DismissSheetAction) => this.questions.dismiss(this.presentedQuestion, () => action.dismiss()), onDisappear: () => { this.questionLayoutReady = false; this.questions.endPresentation(this.presentedQuestion); this.presentedQuestion = undefined; } })
          .maintainVisibleContentPosition(!this.atEnd || this.photoOpen)
          .onWillScroll((offset: number, _state: ScrollState, source: ScrollSource) => { this.userScroll(offset, source); this.pullHistory(offset); })
          .onReachStart(() => this.reachedEarliest())
          .onScrollIndex((start: number, end: number) => {
            this.trackHistoryRendering(end);
            this.approachHistory(start);
            this.lastVisibleIndex = end;
            this.firstVisibleIndex = start;
            this.markVisibleQuestionsInViewport(start, end);
            if (!this.scrollingByHand) { this.recordReading(start); this.rememberTailPosition(); }
          })
          .onDidScroll(() => this.sampleDragAnchor())
          .onReachEnd(() => this.reachedLatest())
          .onScrollStop(() => this.finishScroll())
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

  @Computed get highlightTurns(): HighlightTurnItem[] { return this.highlightsStore.buildHighlightTurns(this.model, this.starred, this.lines); }
  @Computed get edgeScrubMarks(): EdgeScrubMark[] {
    if (this.model.timelineHighlights === true) return this.highlightsStore.toEdgeScrubMarks(this.highlightTurns);
    const sources: EdgeScrubSourceLine[] = [];
    for (let i = 0; i < this.lines.length; i++) {
      const msg = this.lines[i].message;
      if (msg) sources.push({ id: this.lines[i].id, role: msg.role, text: msg.text, hasImages: msg.imagePaths.length > 0 || !!msg.imageId || msg.localImageCount > 0 });
    }
    return buildEdgeScrubMarks(sources);
  }
  private jumpHost(): HighlightJumpHost {
    return { model: this.model, isActive: () => this.active, isMounted: () => this.mounted, lines: this.lines, syncTimeline: () => this.syncTimeline(),
      scrollToLine: (idx: number, lineId: string) => this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (!this.mounted || !this.active || idx < 0 || idx >= this.lines.length) return;
        try {
          this.atEnd = false;
          this.scroller.scrollToIndex(this.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.START);
          if (this.model.timelineHighlights === true) {
            this.clearSearchHighlight(); this.highlightedLine = lineId;
            this.searchHighlightTimer = setTimeout(() => { this.highlightedLine = ''; this.searchHighlightTimer = -1; }, 2200);
          }
        } catch (_) {}
      })) };
  }
  private jumpToEdgeMark(mark: EdgeScrubMark): void { void this.highlightsStore.jumpToTurn(this.jumpHost(), mark.itemId || mark.id, mark.lineIndex, mark.seq || 0); }
  private jumpToImportantTurn(turn: HighlightTurnItem): void { this.importantTurnsOpen = false; void this.highlightsStore.jumpToTurn(this.jumpHost(), turn.id, turn.lineIndex ?? -1, turn.seq); }
  private markVisibleQuestionsInViewport(start: number, end: number): void {
    if (!this.active || !this.model.isChat()) return;
    const prefix = this.readingPrefix();
    const firstIdx = Math.max(0, start - prefix);
    const lastIdx = Math.min(this.lines.length - 1, end - prefix);
    if (lastIdx < firstIdx || !this.lines.length) return;
    const reads = this.model.questionReadsFor(this.model.selected);
    const toMark: string[] = [];
    for (let i = 0; i <= lastIdx && i < this.lines.length; i++) {
      const msg = this.lines[i]?.message;
      if (!msg || msg.role !== 'user') continue;
      // Scan forward across intermediate process/work/plan lines until the next user turn
      // to find this question's assistant reply line and check whether it entered the viewport.
      let firstReplyIdx = -1;
      let replyMsg: ChatMessage | undefined = undefined;
      for (let j = i + 1; j < this.lines.length; j++) {
        const candidateMsg = this.lines[j]?.message;
        if (candidateMsg?.role === 'user') break;
        if (candidateMsg?.role === 'assistant') {
          if (firstReplyIdx < 0) firstReplyIdx = j;
          if (!candidateMsg.narration) {
            firstReplyIdx = j;
            replyMsg = candidateMsg;
            break;
          }
          if (!replyMsg) replyMsg = candidateMsg;
        }
      }
      if (firstReplyIdx < firstIdx || firstReplyIdx > lastIdx || !replyMsg) continue;
      const key = questionEntryKey(msg.itemId || msg.id);
      if (key && isQuestionAnswerUnread(key, replyMsg.at, reads) && !toMark.includes(key)) {
        toMark.push(key);
      }
    }
    if (toMark.length > 0) {
      void this.model.markQuestionAnswersRead(toMark, this.model.selected);
    }
  }

  @Builder taskInstructions(entry: RepeatItem<ConversationLine>) {
    Column({ space: Tokens.spaceS }) {
      Text(tr('relation_task_instructions')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary).id('chat.task.instructions.'+entry.item.message!.itemId)
      MarkdownText({ documents:this.documents, text:entry.item.message!.text, transcript:true, agentTranscript:true, ownMessage:true,
        ownWidth:Math.max(1,Math.min(Tokens.readingMax,this.availableWidth - 2 * Tokens.page) - 2 * Tokens.inset),
        messageId:entry.item.message!.id, clipped:entry.item.message!.userTextClipped, messageInk:Colors.ink,
        readOriginal:() => this.model.readFullUserText(entry.item.message!), hold:(change: () => void) => this.holdWorkReading(change),
        onBodyTap:() => this.toggleMessageTime(entry.item.message!), workspaceRoot:this.markdownWorkspace,
        onOpenFile:(path: string) => this.onOpenFile(path), onLink:(address: string) => this.onLink(address) })
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).alignItems(HorizontalAlign.Start)
      .padding(Tokens.inset).backgroundColor(this.environment.dark ? Colors.surface : Colors.grouped)
      .borderRadius(Tokens.card).id('chat.lift.source.'+entry.item.id)
  }

  @Builder inlineEditBubble() {
    InPlaceEditBubble({ revisions: this.revisions, noticeText: this.inlineEditNoticeText(),
      maxBubbleWidth: Math.max(Tokens.touch, Math.min(this.availableWidth, Tokens.readingMax) - Tokens.page * 2),
      inputId: 'chat.inline_edit.input', cancelId: 'chat.inline_edit.cancel', sendId: 'chat.inline_edit.send',
      onSubmit: () => { void this.submitInPlaceEdit(); } })
  }
  @Builder branchSwitcherPill(itemId: string, switcher: BranchSwitcherState) {
    BranchSwitcherPill({ itemId, switcher, loading: this.revisions.branchLoading,
      showPicker: (this.revisions.branchGroupFor(itemId)?.versions.length ?? 0) > 1,
      onStep: (groupId: string, delta: -1 | 1) => { void this.revisions.stepBranch(groupId, delta); },
      onOpenPicker: () => { const g = this.revisions.branchGroupFor(itemId); if (g && g.versions.length > 1) { this.branchPickerGroup = g; this.branchPickerOpen = true; } } })
  }
  @Builder branchHistoryBanner() {
    HistoryBranchBanner({ viewingHistory: this.viewingHistory, banner: this.branchBanner, branchLoading: this.revisions.branchLoading,
      branchError: this.revisions.branchError, branchPartial: this.branchPartial, archivedNoticeCurrent: this.revisions.archivedNoticeCurrent,
      archivedNoticeTotal: this.revisions.archivedNoticeTotal, bannerId: 'chat.branch.banner', returnId: 'chat.branch.return',
      onRetry: () => { void this.revisions.retrySelectedBranch(); }, onReturn: () => this.revisions.returnToCurrentBranch() })
  }
  @Builder branchReadOnlyComposer() {
    HistoryReadOnlyComposer({ surfaceFill: this.composerSurface(), rimColor: this.composerRim(), onReturn: () => this.revisions.returnToCurrentBranch() })
  }
  @Builder branchHistorySheetContent() {
    BranchHistorySheet({ revisions: this.revisions, group: this.branchPickerGroup, tailBranches: this.model.tailBranches,
      onClose: () => { this.branchPickerOpen = false; this.branchPickerGroup = undefined; } })
  }

  @Builder messageBody(entry: RepeatItem<ConversationLine>) {
    Column({ space: Tokens.gap }) {
      if (entry.item.message!.role === 'work' && entry.item.message!.running && !entry.item.message!.work) {
        Row({ space: 6 }) {
          if (this.model.style === 'beautiful') {
            PixelLoader({ pattern: 'drive', tint: Colors.ink, active: this.active, identity: 'chat.bui.work.pixel.' + entry.item.message!.id })
            Text(tr('working'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .maxLines(1)
            BeautifulElapsedTimer({ startedAt: entry.item.message!.at, active: this.active, identity: 'chat.bui.work.timer.' + entry.item.message!.id })
          } else {
            WorkingArcSpinner({ diameter: 14, tint: Colors.working, surface: Color.Transparent, showCoreDot: false })
            RunningTurnLabel({ start: entry.item.message!.at, active: this.active })
          }
        }.alignItems(VerticalAlign.Center).id('chat.work.' + entry.item.message!.id)
      } else if (entry.item.message!.work) {
        this.workBody(entry)
        Repeat<WorkflowRun>(this.workflowsForWork(entry.item.message!.work!)).each((wf: RepeatItem<WorkflowRun>) => {
          WorkflowCallCard({ run: wf.item, onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId) }) }).key((run: WorkflowRun) => workflowRunId(run))
        Repeat<SubagentItem>(this.subagentsForWork(entry.item.message!.work!)).each((sub: RepeatItem<SubagentItem>) => {
          SubagentCard({ subagent: sub.item, onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId) }) }).key((subagent: SubagentItem) => subagent.id)
        if (this.model.botmuxDisplayMode === 'decode') {
          ForEach(extractBotmuxRepliesFromWork(entry.item.message!.work!), (reply: BotmuxSyntheticReply) => {
            BotmuxMessagesView({
              itemId: reply.itemId,
              role: 'assistant',
              rawText: reply.botmux.text,
              botmux: reply.botmux,
              at: reply.at || entry.item.message!.at || 0,
              locale: this.displayLanguage() || '',
              workspaceRoot: this.markdownWorkspace,
              onOpenFile: (path: string): void => this.onOpenFile(path),
              onLink: (address: string): void => this.handleChatLink(address)
            })
          }, (reply: BotmuxSyntheticReply) => reply.id)
        }
        if (entry.item.message!.turnChanges && (entry.item.soleProcessGroup ?
          !this.closedSoloGroups.includes(entry.item.message!.id) : this.expanded.includes(entry.item.message!.id))) {
          TurnChangesCard({
            changes: entry.item.message!.turnChanges!,
            onOpenFile: (path: string) => this.onOpenFile(path),
            onReview: (changes: TurnChangeSet) => this.handleTurnReview(changes),
            onReviewFile: (file: TurnChangedFile, changes: TurnChangeSet) => this.handleTurnReviewFile(file, changes)
          })
        }
      }
      if (entry.item.message!.id === this.issueEchoId && this.sessionIssue) {
        AgentEventLine({ event: this.sessionIssue ?? EMPTY_AGENT_EVENT, identity: this.model.target() + ':' + entry.item.message!.id })
      } else if (entry.item.message!.event) {
        if (entry.item.message!.event!.kind === 'model_change') {
          Row({space:8}) {
            Divider().layoutWeight(1).color(Colors.divider)
            Text(tr('chat_model_change').replace('{from}', entry.item.message!.event!.text || '').replace('{to}', String(entry.item.message!.event!.model || '')))
              .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary).constraintSize({maxWidth:'86%'}).textAlign(TextAlign.Center)
            Divider().layoutWeight(1).color(Colors.divider)
          }.width('100%').padding({top:8,bottom:8})
        } else if (entry.item.message!.event!.kind === 'turn_duration') {
          Text(tr('ev_elapsed') + ' · ' + recordedDuration(transcriptRecord(entry.item.message!.event!.turn_duration)?.duration_ms))
            .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
        } else {
          AgentEventLine({ event: agentEventDisplay(entry.item.message!.event!, tr), sourceMessage: entry.item.message!.event!.kind === 'text',
            model: this.model, message: entry.item.message!, active: this.active && this.sendCurrent(),
            onLink: (address: string): void => entry.item.message!.supervisionActivity ? this.handleChatLink(address) : this.onLink(address), hold: (change: () => void): void => this.holdWorkReading(change),
            identity: this.model.target() + entry.item.message!.id,
            clock: eventClock(entry.item.message!.event!.ts), collaborationRolesEnabled: !!entry.item.message!.supervisionActivity })
        }
      }
      if (entry.item.message!.queued) Text(tr('ev_queued')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      if (entry.item.message!.source) {
        if (this.model.sentForwards(entry.item.message!).length) PhoneForwardSentCard({model:this.model,message:entry.item.message!,
          onOpen:(row:ResourceRow,item:string):void => this.onForwardOrigin(row,item)})
        MentionHistorySources({ model: this.model, message: entry.item.message!, active: this.active,
          onOpen: (row: ResourceRow) => this.onOpenResource(row) })
      }
      if (entry.item.message!.taskBrief && entry.item.message!.text) this.taskInstructions(entry)
      if (entry.item.message!.role === 'user') {
        if (entry.item.message!.ownerTarget === this.model.target()) this.userImages(entry.item.message!, messageAttachmentImages(entry.item.message!, this.model.target()))
      } else if (entry.item.message!.ownerTarget === this.model.target() && messageAttachmentImages(entry.item.message!, this.model.target()).length > 0) {
        MessagePictureBlock({
          model: this.model,
          sources: messageAttachmentImages(entry.item.message!, this.model.target()),
          active: this.active,
          alignEnd: false,
          maxWidth: Math.min(Tokens.readingMax, this.availableWidth - 2 * Tokens.page),
          messageId: entry.item.message!.id,
          galleryEntries: this.imageGallery,
          galleryIndices: this.imageIndices,
          onPreview: (request: ConversationPhotoRequest): void => this.showPhoto(request),
          onEdit: (image: LoadedMessageImage): void => this.editReceivedImage(image),
          onAskPersonaText: (text: string): void => this.insertTextIntoDraft(text),
          onQuoteText: (text: string): void => this.quoteTextFromImage(text),
          onCreateTodoText: (text: string): Promise<void> => this.createTodoFromSelection(text)
        })
      }
      if (entry.item.message!.filePaths.length > 0) ReplyFileRows({
        model: this.model, messageId: entry.item.message!.id, filePaths: entry.item.message!.filePaths,
        machineId: this.model.selected.machine || this.model.mainMachineId || '', cwd: this.model.selected.path || '~',
        bubbleMaximum: this.bubbleMaximum, foldLabelTemplate: tr('chat_reply_files_count'), reduceMotion: this.environment.reduceMotion,
        onOpenFile: (path: string): void => this.onOpenFile(path)
      })
      if (entry.item.message!.role === 'user' && this.cardReplyReceipt(entry.item.message!.id)) {
        CardReplyReceiptRow({ item: this.cardReplyReceipt(entry.item.message!.id)!, onJumpToCard: (lineId: string) => this.jumpToCardLine(lineId) })
      } else if (entry.item.message!.role === 'live_activity') {
        Row({ space:6 }) {
          if (entry.item.message!.providerRetry) ToolGlyph({ name:'wifi', ink:Colors.activity }).id('chat.live.provider.retry')
          Text(entry.item.message!.text).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
            .lineHeight(Tokens.typeLineHeightVp('caption', this.environment.fontScale)).wordBreak(WordBreak.BREAK_WORD).layoutWeight(1)
        }.width('100%').alignItems(VerticalAlign.Center).padding({top:4,bottom:4}).id('chat.live.activity')
      } else if (this.revisions.editState === 'editing' && !this.viewingHistory && entry.item.message!.role === 'user' &&
        entry.item.message!.itemId && entry.item.message!.itemId === this.revisions.editItemId) {
        this.inlineEditBubble()
      } else if (hidesBotmuxSentinel(entry.item.message!.text, entry.item.message!.role, this.model.botmuxDisplayMode)) {
        // Hidden in Decoded BotMux mode when assistant returns BOTMUX_NOTHING_TO_SEND.
      } else if (this.model.botmuxDisplayMode === 'decode' && entry.item.message!.botmux) {
        BotmuxMessagesView({
          itemId: entry.item.message!.id,
          role: entry.item.message!.role,
          rawText: entry.item.message!.text,
          botmux: entry.item.message!.botmux!,
          at: entry.item.message!.at || 0,
          locale: this.displayLanguage() || '',
          clipped: entry.item.message!.userTextClipped,
          workspaceRoot: this.markdownWorkspace,
          onReadOriginal: () => this.model.readFullUserText(entry.item.message!),
          onOpenFile: (path: string): void => this.onOpenFile(path),
          onLink: (address: string): void => this.handleChatLink(address)
        })
      } else if (!entry.item.message!.taskBrief && entry.item.message!.id !== this.issueEchoId &&
        (entry.item.message!.role === 'assistant' ? this.renderedMessageText(entry.item.message!).trim().length > 0
          : (entry.item.message!.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(entry.item.message!.id) || this.model.sideRequestFor(entry.item.message!)?.isSideRequest === true))) {
        if (entry.item.message!.role === 'user' && this.model.sideRequestFor(entry.item.message!)?.isSideRequest) {
          SideRequestLabel({ note: this.model.sideRequestFor(entry.item.message!)!.note, messageId: entry.item.message!.id })
        }
        if (entry.item.message!.role === 'user' && this.cardReplyPlan.outboxBadgeMessageIds.has(entry.item.message!.id)) {
          CardReplyOutboxLabel({ messageId: entry.item.message!.id })
        }
        if (entry.item.message!.role === 'user' && this.quoteSplit(entry.item.message!).hasQuotes) {
          QuoteBarView({ quotes: this.quoteSplit(entry.item.message!).quotes, messageId: entry.item.message!.id, maxWidthVp: this.messageMaximum(entry.item.message!), compact: this.environment.isCompactSlab })
        }
        if ((entry.item.message!.role === 'assistant' || entry.item.message!.text.length > 0 || this.cardReplyPlan.outboxBadgeMessageIds.has(entry.item.message!.id)) && !(entry.item.message!.role === 'user' && this.quoteSplit(entry.item.message!).onlyQuotes)) {
        WithTheme({ colorMode: this.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT, theme: nativeMessageTheme(this.look, this.model.style, entry.item.message!.role === 'user', this.environment.dark) }) {
        MessageSurface({ sourceId:'chat.lift.source.'+entry.item.id, agentTranscript:!this.isAssistantConversationRow(), personaReply:entry.item.message!.role === 'assistant' && this.isAssistantConversationRow(), own: entry.item.message!.role === 'user', structured: entry.item.message!.role === 'user' && structuredBubble(this.renderedUserMessageText(entry.item.message!)), text: entry.item.message!.role === 'assistant' ? this.renderedMessageText(entry.item.message!) : this.renderedUserMessageText(entry.item.message!), maximum: entry.item.message!.role === 'user' ? this.messageMaximum(entry.item.message!) : Tokens.readingMax,
          timeHint:this.timeHint(entry.item.message!), onTime:() => this.toggleMessageTime(entry.item.message!) }) {
          if (entry.item.message!.role === 'assistant') AssistantMessage({ streaming:this.isStreamingMessage(entry.item.message!), agentTranscript: !this.isAssistantConversationRow(), model: this.model, documents:this.documents, feed: this.feed, message: entry.item.message!, translation:this.translationEntry(entry.item.message!), translationVersion:this.translationEntry(entry.item.message!)?.version ?? 0, active: this.active, workspaceRoot:this.markdownWorkspace, mediaWidth:Math.min(Tokens.readingMax,this.availableWidth - 2 * Tokens.page), onPreview:(request: ConversationPhotoRequest) => this.showPhoto(request), onEditImage:(image: LoadedMessageImage) => this.editReceivedImage(image), onOpenFile:(path: string) => this.onOpenFile(path), onLink: (address: string) => this.handleChatLink(address), onOpenResource: (row: ResourceRow) => this.onOpenResource(row), onQuoteSelection: (text: string) => this.quoteSelectionFromMessage(entry.item.message!, text), onCreateTodoSelection: (text: string) => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string) => { void this.readAloudText(text, this.model.selected.title || tr('persona'), (entry.item.message!.itemId || entry.item.message!.id) + ':sel'); } })
          else if (entry.item.message!.role === 'user' && this.isUserMessageFoldable(entry.item.message!) && !this.unfoldedBubbles.includes(entry.item.message!.id)) MarkdownText({ streaming:false, transcript: true, agentTranscript:!this.isAssistantConversationRow(), documents:this.documents, text: this.renderedUserMessageText(entry.item.message!), translation:this.translationEntry(entry.item.message!), extractTranslationSlots:false, narration:entry.item.message!.narration, ownMessage: true,
            onBodyTap:entry.item.message!.at > 0 ? () => this.toggleMessageTime(entry.item.message!) : undefined,
            messageId:entry.item.message!.id, clipped:false,
            readOriginal:() => this.model.readFullUserText(entry.item.message!),
            messageInk:this.bubbleColors.userBubbleText,
            messageQuoteInk:deviceLookQuoteInk(this.bubbleColors), ownWidth:Math.max(1,this.messageMaximum(entry.item.message!) - 2 * Tokens.inset),
            hold:(change: () => void) => this.holdWorkReading(change), fitContent: !structuredBubble(this.renderedUserMessageText(entry.item.message!)),
            workspaceRoot:this.markdownWorkspace,
            onOpenFile: (path: string) => this.onOpenFile(path), onLink: (address: string) => this.handleChatLink(address), onQuoteSelection: (text: string) => this.quoteSelectionFromMessage(entry.item.message!, text), onCreateTodoSelection: (text: string) => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string) => { void this.readAloudText(text, this.model.selected.title || tr('persona'), (entry.item.message!.itemId || entry.item.message!.id) + ':sel'); } })
          else if (entry.item.message!.role === 'user' && this.quoteSplit(entry.item.message!).hasQuotes) MarkdownText({ streaming:false, transcript: true, agentTranscript:!this.isAssistantConversationRow(), documents:this.documents, text: this.quoteSplit(entry.item.message!).rest, translation:this.translationEntry(entry.item.message!), extractTranslationSlots:false, narration:entry.item.message!.narration, ownMessage: true,
            onBodyTap:entry.item.message!.at > 0 ? () => this.toggleMessageTime(entry.item.message!) : undefined,
            messageId:entry.item.message!.id, clipped:entry.item.message!.userTextClipped,
            readOriginal:() => this.model.readFullUserText(entry.item.message!),
            messageInk:this.bubbleColors.userBubbleText,
            messageQuoteInk:deviceLookQuoteInk(this.bubbleColors), ownWidth:Math.max(1,this.messageMaximum(entry.item.message!) - 2 * Tokens.inset),
            hold:(change: () => void) => this.holdWorkReading(change), fitContent: !structuredBubble(this.renderedUserMessageText(entry.item.message!)),
            workspaceRoot:this.markdownWorkspace,
            onOpenFile: (path: string) => this.onOpenFile(path), onLink: (address: string) => this.handleChatLink(address), onQuoteSelection: (text: string) => this.quoteSelectionFromMessage(entry.item.message!, text), onCreateTodoSelection: (text: string) => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string) => { void this.readAloudText(text, this.model.selected.title || tr('persona'), (entry.item.message!.itemId || entry.item.message!.id) + ':sel'); } })
          else MarkdownText({ streaming:this.isStreamingMessage(entry.item.message!), transcript: true, agentTranscript:!this.isAssistantConversationRow(), documents:this.documents, text: entry.item.message!.role === 'assistant' ? this.renderedMessageText(entry.item.message!) : entry.item.message!.text, translation:this.translationEntry(entry.item.message!), extractTranslationSlots:this.extractsTranslationSlots(entry.item.message!), narration:entry.item.message!.narration, ownMessage:entry.item.message!.role === 'user',
            onBodyTap:entry.item.message!.role === 'user' && entry.item.message!.at > 0 ? () => this.toggleMessageTime(entry.item.message!) : undefined,
            messageId:entry.item.message!.id, clipped:entry.item.message!.userTextClipped,
            readOriginal:() => this.model.readFullUserText(entry.item.message!),
            messageInk:entry.item.message!.role === 'user' ? this.bubbleColors.userBubbleText : undefined,
            messageQuoteInk:entry.item.message!.role === 'user' ? deviceLookQuoteInk(this.bubbleColors) : undefined, ownWidth:Math.max(1,this.messageMaximum(entry.item.message!) - 2 * Tokens.inset),
            hold:(change: () => void) => this.holdWorkReading(change), fitContent: entry.item.message!.role === 'user' && !structuredBubble(this.renderedUserMessageText(entry.item.message!)),
            workspaceRoot:this.markdownWorkspace, mediaModel:undefined,
            mediaActive:this.active, mediaTarget:entry.item.message!.ownerTarget, mediaWidth:Math.min(Tokens.readingMax,this.availableWidth - 2 * Tokens.page),
            onPreview:(request: ConversationPhotoRequest) => this.showPhoto(request), onEditImage:(image: LoadedMessageImage) => this.editReceivedImage(image),
            onOpenFile: (path: string) => this.onOpenFile(path), onLink: (address: string) => this.handleChatLink(address), onQuoteSelection: (text: string) => this.quoteSelectionFromMessage(entry.item.message!, text), onCreateTodoSelection: (text: string) => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string) => { void this.readAloudText(text, this.model.selected.title || tr('persona'), (entry.item.message!.itemId || entry.item.message!.id) + ':sel'); } })
        }
        }
        if (entry.item.message!.role === 'user' && this.isUserMessageFoldable(entry.item.message!)) {
          Disclosure({
            open: this.unfoldedBubbles.includes(entry.item.message!.id),
            kind: 'full',
            tint: Colors.link,
            compact: true,
            viewId: 'chat.bubble.fold.' + entry.item.message!.id,
            onToggle: (): void => this.toggleBubbleFold(entry.item.message!.id)
          })
        }
        }
      }
      if (!this.viewingHistory && entry.item.message!.role === 'user' && entry.item.message!.itemId &&
        entry.item.message!.itemId === this.revisions.editItemId &&
        (this.revisions.editState === 'rewinding' || this.revisions.editState === 'sending')) {
        Row({ space: Tokens.spaceXs }) {
          LoadingProgress().width(14).height(14).color(Colors.secondary)
          Text(tr('edit_updating'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
        }.alignItems(VerticalAlign.Center).id('chat.inline_edit.updating')
      }
      if (!this.viewingHistory && entry.item.message!.role === 'user' && entry.item.message!.itemId &&
        entry.item.message!.itemId === this.revisions.editItemId && this.revisions.editState === 'send_failed') {
        Column({ space: Tokens.spaceXs }) {
          Text(trError(this.revisions.editError || 'failed'))
            .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .id('chat.inline_edit.send_failed.error')
          Row({ space: Tokens.spaceS }) {
            Button(tr('cancel'), { type: ButtonType.Capsule })
              .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.ink)
              .backgroundColor(Colors.control)
              .constraintSize({ minHeight: Tokens.controlCompact })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .labelStyle({ maxLines: 1, minFontSize: 10, maxFontSize: Tokens.typeSize('label', this.environment.isCompactSlab), overflow: TextOverflow.Ellipsis })
              .onClick(() => { Haptics.tap(); this.revisions.cancelEdit(); })
              .id('chat.inline_edit.send_failed.cancel')
            Button(tr('edit_retry_send'), { type: ButtonType.Capsule })
              .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontColor(Colors.onAction)
              .backgroundColor(Colors.action)
              .constraintSize({ minHeight: Tokens.controlCompact })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .labelStyle({ maxLines: 1, minFontSize: 10, maxFontSize: Tokens.typeSize('label', this.environment.isCompactSlab), overflow: TextOverflow.Ellipsis })
              .onClick(() => { Haptics.tap(); void this.retryInPlaceEditSend(); })
              .id('chat.inline_edit.retry_send')
          }.alignItems(VerticalAlign.Center)
        }.alignItems(HorizontalAlign.End).id('chat.inline_edit.send_failed')
      }
      if (this.revisions.editState === 'idle' && entry.item.message!.role === 'user' &&
        this.switcherForMessage(entry.item.message!) !== undefined) {
        this.branchSwitcherPill(entry.item.message!.itemId || entry.item.message!.id, this.switcherForMessage(entry.item.message!)!)
      }
      if (this.isMessageStarred(entry.item.message!)) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.star_fill')).fontSize('11vp').fontColor([Colors.working])
          Text(tr('starred_badge')).fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.working).maxLines(1)
        }.padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
          .backgroundColor(Colors.workingWash).borderRadius(Tokens.radiusCapsule)
          .accessibilityText(tr('starred_badge')).id('chat.starred.badge.' + (entry.item.message!.itemId || entry.item.message!.id))
      }
      if (entry.item.message!.role === 'user' && entry.item.message!.at > 0) this.messageTime(entry.item.message!)
      if (entry.item.message!.role === 'assistant' && entry.item.message!.replySource &&
        !hidesBotmuxSentinel(entry.item.message!.text, entry.item.message!.role, this.model.botmuxDisplayMode)) {
        this.replyAttribution(entry)
      }
      if (!hidesBotmuxSentinel(entry.item.message!.text, entry.item.message!.role, this.model.botmuxDisplayMode) &&
        (this.messageFooterIDs(entry.item.message!).length > 0 ||
          this.isTranslationCandidate(entry.item.message!) && this.messagePlacements.visibility.get('core/message.translate') !== 'hidden')) {
        this.assistantFooterBar(entry)
      }
      if (entry.item.message!.role === 'assistant' && entry.item.message!.text.trim() && !this.isStreamingMessage(entry.item.message!) && this.model.sideParentRow()) {
        if (this.messageMore('core/message.send-to-main')) Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.arrowshape_turn_up_left')).fontSize('12vp').fontColor([Colors.link]).accessibilityLevel('no')
            this.footerLabel(tr('side_send_to_main'), Colors.link, FontWeight.Medium)
          }.padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            .backgroundColor(Colors.control).borderRadius(Tokens.radiusCapsule)
        }.padding(0).backgroundColor(Color.Transparent).constraintSize({ minHeight: Tokens.touch })
          .accessibilityText(tr('side_send_to_main')).onClick(() => this.sendSideReplyToMain(entry.item.message!))
          .id('chat.aside.send_to_main.' + entry.item.message!.id)
      }
      if (entry.item.message!.held) this.heldStatus(entry.item.message!)
      if (entry.item.message!.turnDuration && !entry.item.hasProcess) Text(tr('ev_elapsed') + ' ' + entry.item.message!.turnDuration)
        .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      if (entry.item.message!.deliveryState && entry.item.message!.deliveryState !== 'done' && !entry.item.message!.failed) Text(tr(entry.item.message!.deliveryState === 'unknown' ? 'result_unknown' : entry.item.message!.deliveryState)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor($r('sys.color.font_secondary'))
      if (entry.item.message!.failed) Text(tr('failed')).fontColor($r('app.color.persona_danger'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
      if (entry.item.message!.localOperation && this.model.canCheckLocalMessage(entry.item.message!.localOperation)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('checked')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('checked', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('checked')).bindTips(tr('checked')).onClick(() => this.confirmChecked(entry.item.message!.localOperation))
      if (entry.item.message!.localOperation && this.model.canRestoreMessage(entry.item.message!.localOperation)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('restore_draft')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('restore_draft', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('restore_draft')).bindTips(tr('restore_draft')).onClick(() => this.restoreDraft(entry.item.message!))
      if (entry.item.message!.role === 'assistant' && this.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.cardReplyAttached(entry.item.id), cardId: entry.item.id })
      if (!entry.item.joinsNext) Repeat<ChildCard>(this.childCardPlaces.get(entry.item.message!.id) ?? []).each((child: RepeatItem<ChildCard>) => {
        ChildSessionCard({ card: child.item, onOpen: (machine: string, session: string): void => this.openSubagentSession(session, machine) }) }).key((card: ChildCard) => card.machine + '/' + card.session + '/' + card.status)
    }.width('100%').alignItems(entry.item.message!.role === 'user' && !entry.item.message!.taskBrief ? HorizontalAlign.End : HorizontalAlign.Start)
      .padding({ left: Tokens.page, right: Tokens.page, top: entry.item.message!.work ? 0 : Tokens.fine, bottom: entry.item.message!.work ? 0 : Tokens.fine })
  }
  @Builder actionsMenu() { SessionActionsMenu({ model: this.model, reviewMenu: this.sessionReviewMenu, actionItems: this.actionItems, actionsRequest: this.actionsRequest }) }
  private confirmHeldDelete(message: ChatMessage): void {
    const model = this.model, generation = model.connectionGeneration(), scope = model.scope(), visibility = this.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && model.owns(generation, scope) && this.revisionVisibilityRevision === visibility;
    if (!current() || !model.canActOnHeld(message, false)) return;
    const photos = message.localImageCount > 0 ? tr('photos') + ' · ' + message.localImageCount : '';
    const body = [message.text, photos].filter((part: string) => !!part).join('\n');
    this.getUIContext().showAlertDialog({ title: tr('agent_delete_held_title'), message: body,
      primaryButton: { value: tr('cancel'), defaultFocus: true, action: () => {} },
      secondaryButton: { value: tr('delete'), action: () => model.actOnHeld(message, false, current) } });
  }
  @Builder footerLabel(label: string, color: ResourceColor, weight: FontWeight = FontWeight.Normal) {
    Text(label).fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
      .fontColor(color).fontWeight(weight).maxLines(1)
  }
  private messageFooterIDs(message: ChatMessage): string[] {
    const translation = this.messagePlacements.visibility.get('core/message.translate') === 'hidden' ? undefined : this.translationEntry(message);
    const ids = ['core/message.translate', 'translation-mode', 'translation-read', 'core/message.turn-usage'];
    for (const id of this.messagePlacements.visibility.keys()) {
      if (!ids.includes(id) && this.messagePinned(id)) ids.push(id);
    }
    return nativeActionOrder(ids, this.messagePlacements).filter((id: string) => {
      if (id === 'core/message.translate') {
        return this.messagePinned(id) && this.offersInlineTranslateButton(message);
      }
      if (id === 'translation-mode') return translation?.shown === true && translation.switchable;
      if (id === 'translation-read') return translation?.shown === true && translation.hasSpeakableText;
      return this.messagePinned(id) && this.messageAction(message, id) !== undefined;
    });
  }
  @Builder assistantFooterBar(entry: RepeatItem<ConversationLine>) {
    ConversationMessageFooter({
      messageID: entry.item.message!.id,
      actions: this.messageFooterIDs(entry.item.message!).map((id: string): MessageActionChoice =>
        this.messageAction(entry.item.message!, id) ?? { id, label: '', enabled: true }),
      translation: this.translationEntry(entry.item.message!),
      readingTranslation: this.isReadingTranslation(entry.item.message!),
      usageLabel: this.replyUsagePillLabel(entry.item.message!),
      onActivate: (id: string): void => this.runMessageAction(entry.item.message!, id, entry, true),
      onReadTranslation: (): void => this.readAloudTranslation(entry.item.message!),
      onRetryTranslation: (): void => this.retryMessageTranslation(entry.item.message!),
    })
  }

  @Builder heldStatus(message: ChatMessage) {
    ConversationHeldStatusRow({
      model: this.model,
      message,
      onRetryHeld: (target: ChatMessage): void => { void this.model.actOnHeld(target, true, () => this.sendCurrent()); },
      onCancelHeld: (target: ChatMessage): void => this.confirmHeldDelete(target)
    })
  }
  private async takeOver(continuation: boolean): Promise<void> {
    const model = this.model, key = this.composerOwnerKey(), visibility = this.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.composerOwnerKey() === key && this.revisionVisibilityRevision === visibility;
    const setBusy = (v: boolean): void => { this.takingOver = v; };
    if (continuation) {
      await runConversationTakeOverContinue(this.getUIContext(), model, () => this.sendCurrent(), this.takingOver, setBusy, current, (r) => this.onOpenResource(r));
    } else {
      await runConversationTakeOver(this.getUIContext(), model, () => this.sendCurrent(), this.takingOver, setBusy, current, (r) => this.onOpenResource(r));
    }
  }
  private offerClaudeForkFallbackDialog(messageKey: string, current: () => boolean): void {
    showConversationClaudeForkFallbackDialog(this.getUIContext(), this.model, messageKey, current, () => { void this.forkClaudeFallback(); });
  }
  private async takeOverClaude(): Promise<void> {
    const model = this.model, key = this.composerOwnerKey(), visibility = this.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.composerOwnerKey() === key && this.revisionVisibilityRevision === visibility;
    await runConversationTakeOverClaude(this.getUIContext(), model, () => this.sendCurrent(), this.takingOver, (v: boolean): void => { this.takingOver = v; }, current, (r) => this.onOpenResource(r), () => { void this.forkClaudeFallback(); });
  }
  private async forkClaudeFallback(): Promise<void> {
    const model = this.model, key = this.composerOwnerKey(), visibility = this.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.composerOwnerKey() === key && this.revisionVisibilityRevision === visibility;
    await runConversationForkClaudeFallback(model, () => this.sendCurrent(), this.takingOver, (v: boolean): void => { this.takingOver = v; }, current, (r) => this.onOpenResource(r));
  }
  private agentNotice(): string {
    return tr(this.model.agentInputNotice()).replace('{computer}', () => this.model.machineName(this.model.selected.machine));
  }
  private actionMenuOptions(request: number): MenuOptions {
    return { onDisappear: () => this.onHideActions(request) };
  }
  private liveSelectedRow(): ResourceRow | undefined {
    const selected = this.model.selected;
    if (!selected || !selected.id) return undefined;
    const targetSession = selected.session || selected.id;
    const pool = selected.kind === 'conversation' ? this.model.conversations : this.model.sessions;
    const matched = pool.find((row: ResourceRow) =>
      (row.session || row.id) === targetSession &&
      (!selected.machine || row.machine === selected.machine) &&
      (!selected.manager || row.manager === selected.manager)
    );
    return matched || selected;
  }

  @Computed get sessionDiagnostics(): SessionContextDiagnostic | null {
    const source = this.liveSelectedRow();
    if (!source || Wire.bool(source.data(), 'usage_unknown')) return null;
    const result = extractSessionContextDiagnostic(source.data());
    // The composer already owns the context meter. Preserve cache diagnostics without repeating its counts.
    if (!result || this.viewingHistory) return result;
    return result.cacheHitPercent !== null || result.cacheExpired ? result : null;
  }

  private sessionDiagnosticText(): string {
    const data = this.sessionDiagnostics;
    if (!data) return '';
    const context = this.viewingHistory ? contextMeter(data.contextTokens, data.contextWindow, tr) : '';
    const cache = data.cacheHitPercent !== null ? tr('context_cache_hit').replace('{rate}', String(data.cacheHitPercent)) :
      (data.cacheExpired ? tr('context_cache_expired') : '');
    return [context, cache].filter((part: string) => !!part).join(' · ');
  }

  private diagnosticLines(): DiagnosticLineLike[] {
    return this.lines.map((line: ConversationLine): DiagnosticLineLike => ({
      id: line.id,
      role: line.message?.role || '',
      at: line.message?.at || 0,
      unread: line.message?.unread === true
    }));
  }
  @Computed get firstUnreadLineId(): string {
    const source = this.liveSelectedRow();
    const seenAtStr = source ? Wire.text(source.data(), 'seen_at') : '';
    const seenAtMs = seenAtStr ? Date.parse(seenAtStr) : 0;
    const idx = findFirstUnreadLineIndex(this.diagnosticLines(), Number.isFinite(seenAtMs) ? seenAtMs : 0);
    return idx >= 0 && idx < this.lines.length ? this.lines[idx].id : '';
  }

  @Computed get userTurnCount(): number {
    let count = 0;
    for (const line of this.lines) {
      if (line.message?.role === 'user') count++;
    }
    return count;
  }

  private jumpToUserTurn(direction: -1 | 1): void {
    const anchor = Math.max(0, this.firstVisibleIndex - this.readingPrefix());
    const idx = findAdjacentUserTurnIndex(this.diagnosticLines(), anchor, direction);
    if (idx < 0) return;
    Haptics.tap();
    try {
      this.atEnd = false;
      this.scroller.scrollToIndex(this.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.START);
    } catch (_) {}
  }
  @Builder unreadSeparatorRow() {
    Row({ space: Tokens.spaceS }) {
      Divider().strokeWidth(Tokens.divider).color(Colors.link).layoutWeight(1)
      Text(tr('chat_unread_separator'))
        .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.link)
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
        .backgroundColor(Colors.selection)
        .borderRadius(Tokens.radiusCapsule)
        .maxLines(1)
      Divider().strokeWidth(Tokens.divider).color(Colors.link).layoutWeight(1)
    }
    .width('100%')
    .alignItems(VerticalAlign.Center)
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
    .id('chat.unread.separator')
  }

  @Builder itemsLoadErrorBanner() { ConversationItemsLoadErrorBanner({ model: this.model }) }

  @Builder readingContent() {
    Column() {
      this.branchHistoryBanner()
      if (this.model.isReadOnlySideSession()) {
        ConversationAsideProvenanceBanner({
          parentRow: this.model.sideParentRow(),
          compactSlab: this.environment.isCompactSlab,
          onOpenParent: (parent: ResourceRow): void => this.onOpenResource(parent)
        })
      }
      ConversationSpaceCategoriesStrip({
        model: this.model,
        active: this.mounted,
        compactSlab: this.environment.isCompactSlab
      })
      ConversationArchivedBanner({
        data: this.model.selected.data(),
        compactSlab: this.environment.isCompactSlab
      })
      if (this.sessionDiagnostics !== null || this.userTurnCount >= 2 || (this.handoffComputer && !this.viewingHistory)) {
        Row({ space: Tokens.spaceS }) {
          if (this.sessionDiagnostics !== null) {
            Text(this.sessionDiagnosticText())
              .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals).fontWeight(FontWeight.Medium)
              .fontColor(this.sessionDiagnostics?.tier === 'danger' ? Colors.danger : this.sessionDiagnostics?.tier === 'warn' ? Colors.working : Colors.secondary)
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .backgroundColor(Colors.control).borderRadius(Tokens.radiusCapsule).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).flexShrink(1)
              .id('chat.diagnostics.context')
          }
          Blank().layoutWeight(1)
          if (this.handoffComputer && !this.viewingHistory) {
            Button({ type: ButtonType.Capsule }) {
              Row({ space: 4 }) {
                SymbolGlyph($r('sys.symbol.display')).fontSize('13vp').fontColor([Colors.link]).accessibilityLevel('no')
                Text(tr('in_chat_screen_open')).fontSize(Tokens.typeSize('label', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
                  .fontWeight(FontWeight.Medium).fontColor(Colors.link).maxLines(1)
              }.padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            }.constraintSize({ minHeight: 30 }).responseRegion(ButtonStyles.barTouchRegion(30)).backgroundColor(Colors.control).accessibilityText(tr('in_chat_screen_open'))
              .onClick(() => { const computer = this.handoffComputer; if (this.admission() && computer) { Haptics.tap(); this.onOpenInChatScreen(computer); } }).id('chat.diagnostics.screen')
          }
          if (this.userTurnCount >= 2) {
            Row({ space: Tokens.spaceXs }) {
              Button({ type: ButtonType.Circle }) {
                SymbolGlyph(Symbols.up).fontSize('13vp').fontColor([Colors.ink])
              }.width(32).height(32).padding(0).responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
                .backgroundColor(Colors.control).accessibilityText(tr('chat_turn_prev')).bindTips(tr('chat_turn_prev'))
                .onClick(() => this.jumpToUserTurn(-1)).id('chat.turn.prev')
              Button({ type: ButtonType.Circle }) {
                SymbolGlyph(Symbols.down).fontSize('13vp').fontColor([Colors.ink])
              }.width(32).height(32).padding(0).responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
                .backgroundColor(Colors.control).accessibilityText(tr('chat_turn_next')).bindTips(tr('chat_turn_next'))
                .onClick(() => this.jumpToUserTurn(1)).id('chat.turn.next')
            }.alignItems(VerticalAlign.Center)
          }
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs }).alignItems(VerticalAlign.Center)
      }
      if (!this.viewingHistory && this.isBotmuxSession && this.botmuxExternalTrigger) {
        Column() {
          BotmuxExternalTriggerBanner({ trigger: this.botmuxExternalTrigger! })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (!this.viewingHistory && this.model.selected.kind === 'session' && this.visibleHeaderWorkflows.length > 0) {
        Column() {
          WorkflowSection({
            runs: this.visibleHeaderWorkflows,
            onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId)
          })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (!this.viewingHistory && this.showsCloseoutCard && this.currentSessionData) {
        Column() {
          CloseoutCard({
            sessionData: this.currentSessionData!,
            startsOpen: this.visibleHeaderWorkflows.length === 0,
            maxHeight: 280,
            onOpenLink: (url: string): void => this.onLink(url),
            onNeedDetail: (): void => { void this.model.refreshSessionDetail(this.model.selected); }
          })
        }.width('100%').padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
      }
      if (this.revisions.forkState === 'branching' || (this.revisions.rewindState === 'rewinding' && this.revisions.editState === 'idle')) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      if (this.revisionResult || this.revisions.forkError || (this.revisions.rewindError && this.revisions.editState === 'idle')) Text(trError(this.revisions.forkError || (this.revisions.editState === 'idle' ? this.revisions.rewindError : '') || this.revisionResult))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .padding(Tokens.inset).width('100%')
      if (this.revisionCacheError) Text(tr(this.revisionCacheError))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor($r('app.color.persona_danger')).padding(Tokens.inset).width('100%')
      if (this.model.itemsPageError) {
        this.itemsLoadErrorBanner()
      }
      if (this.model.error && this.model.error !== this.model.itemsPageError) {
        Row() {
          Text(tr(this.model.error))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .layoutWeight(1)
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.model.refresh())
        }.padding(Tokens.inset)
      }
      if (this.model.unresolvedWrites.length) {
        Row({ space: Tokens.gap }) {
          Text(tr('result_unknown'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .layoutWeight(1)
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('refresh')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('refresh', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('refresh')).bindTips(tr('refresh')).onClick(() => this.model.reconcileWrites())
          if (this.model.unresolvedWrites.some((record) => record.state === 'unknown' && !record.requiresReceipt))
            Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('checked')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('checked', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('checked')).bindTips(tr('checked')).onClick(() => { const record = this.model.unresolvedWrites.find((item) => item.state === 'unknown' && !item.requiresReceipt); if (record) this.confirmChecked(record.id); })
        }.padding(Tokens.inset)
      }
      Stack({ alignContent: this.handPref.effectiveSide === 'left' ? Alignment.BottomStart : Alignment.BottomEnd }) {
        this.transcriptList()
        if (this.active && this.edgeScrubMarks.length >= 2) {
          ChatEdgeScrubOverlay({ marks: this.edgeScrubMarks, viewportHeight: this.transcriptHeight, side: this.handPref.effectiveSide,
            timelineHighlightsEnabled: this.model.timelineHighlights, activeLineIndex: Math.max(-1, this.firstVisibleIndex - this.readingPrefix()),
            onJump: (mark: EdgeScrubMark) => this.jumpToEdgeMark(mark),
            onPreviewMark: (mark: EdgeScrubMark) => { if (this.model.timelineHighlights === true && mark.loadPreview && mark.itemId && mark.seq) this.highlightsStore.requestPreviewFor(this.model, () => this.active, () => this.mounted, mark.itemId, mark.seq); } })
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
        if (this.jumpAvailable || this.unseenLatest || (!this.atEnd && this.lines.length > 0)) {
          Button({ type: ButtonType.Normal }) {
            Stack() {
              SymbolGlyph(IconActions.symbol('latest')).fontSize(String(this.latestArrowSize)+'vp')
                .fontWeight(FontWeight.Medium).fontColor([Colors.link])
                .width(this.latestArrowSize).height(this.latestArrowSize)
            }.width(this.latestDiameter).height(this.latestDiameter).borderRadius(this.latestDiameter/2).clip(true)
              .backgroundColor(Colors.styleID==='glass' ? Colors.elevatedGlass : Colors.surface)
              .backgroundBlurStyle(Colors.styleID==='glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(this.environment.dark), radius: this.latestDiameter / 2 })
              .shadow(PhoneStyle.floatingElevation(this.environment.dark))
          }.width(this.latestDiameter+10).height(this.latestDiameter).padding(0).backgroundColor(Color.Transparent)
            .margin(this.handPref.effectiveSide === 'left' ? { left: Tokens.page, bottom: 14 } : { right: Tokens.page, bottom: 14 })
            .scale({ x: this.latestPressed ? MotionTokens.pressScale : 1, y: this.latestPressed ? MotionTokens.pressScale : 1 })
            .animation(Motion.release(this.environment.reduceMotion))
            .transition(Motion.fadeScale(this.environment.reduceMotion, 0.85))
            .onTouch((event: TouchEvent) => {
              if (event.type === TouchType.Down) this.latestPressed = true;
              else if (event.type === TouchType.Up || event.type === TouchType.Cancel) this.latestPressed = false;
            })
            .accessibilityText(tr('latest')).bindTips(tr('latest')).id('chat.latest')
            .onClick(() => this.smoothJumpToLatest())
        }
      }.layoutWeight(1).width('100%')
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).height('100%')
      .parallelGesture(TapGesture().onAction(() => this.dismissEditor()))
  }

  // The iPhone glass button has a circular face inside a slightly wider native hit area.
  @Computed get latestDiameter(): number { return PhoneStyle.formSize(54, 66.7, this.environment.fontScale); }
  @Computed get latestArrowSize(): number { return PhoneStyle.formSize(18, 24, this.environment.fontScale); }
  private openQuestion(request: Decision): void {
    if (!this.active) return;
    if (this.chooser.session) this.closeChooser(this.chooser.session);
    this.attachmentSheet = false; this.contextKind = '';
    this.questions.open(this.model, this.active, request);
  }
  private measureQuestion(): void { if (this.questionLayoutReady) this.questionInset = nativeSheetInset(this.getUIContext(), this.questionNodeId, this.environment.safeBottomPx); }
  private questionLink(sheet: QuestionSheet): (address: string) => void {
    const valid = this.questions.ticket(sheet); return (address: string): void => { if (valid()) this.onLink(address); };
  }
  @Builder questionCard(entry: RepeatItem<ConversationLine>) {
    if (['open', 'pending', 'unknown'].includes(entry.item.decision!.status)) ConversationQuestionCard({
      request: entry.item.decision!, active: this.active, canApprove: this.model.canApprove(),
      density: this.model.visualAnswersDensity, onOpen: () => this.openQuestion(entry.item.decision!)
    })
    else InteractionDecisionForm({ model: this.model, request: entry.item.decision!, readOnly: true, onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager), onViewTerminal: () => this.onOpenTerminal() })
  }
  @Builder questionContent() {
    Column() {
      if (this.questions.sheet) ForEach([this.questions.sheet], (sheet: QuestionSheet) => {
        InteractionDecisionForm({ model: this.model, request: sheet.request, pinFooter: true, draft: sheet.draft, draftSession: sheet.id, admission: this.questions.ticket(sheet),
          onLater: () => this.questions.close(sheet), onResolved: () => this.questions.close(sheet), onLink: this.questionLink(sheet), onScopedLink: (address: string, manager: string) => { if (this.questions.ticket(sheet)()) this.forwardScopedLink(address, manager); },
          onViewTerminal: () => { this.questions.close(sheet); this.onOpenTerminal(); } })
      }, (sheet: QuestionSheet) => sheet.id)
    }.width('100%').height('100%').padding({ bottom: this.questionInset + Tokens.page }).id(this.questionNodeId)
      .onAreaChange(() => this.measureQuestion())
  }
  private async submitReanswer(session: ReanswerSession, changed: Record<string, string>): Promise<void> {
    const current = (): boolean => this.active && this.reanswerOpen && this.reanswerTarget === session &&
      session.matches(this.model);
    if (!await session.submit(changed, current) || !current()) return;
    this.reanswerOpen = false;
    try {
      this.getUIContext().getPromptAction().showToast({ message: tr('delegate_sent_toast') });
    } catch (_) {}
  }

  @Builder reanswerEditor(session: ReanswerSession) {
    ReanswerSheet({
      answer: session.answer,
      reanswered: this.model.reansweredFor(session.answer.id),
      busy: session.busy,
      errorKey: session.error,
      onSubmit: (changed: Record<string, string>) => { void this.submitReanswer(session, changed); },
      onCancel: () => { if (this.reanswerTarget === session) this.reanswerOpen = false; }
    })
  }

  @Builder reanswerSheetContent() {
    if (this.reanswerTarget) this.reanswerEditor(this.reanswerTarget)
  }

  // Shell ComposerRoundButton uses its own ink/canvas pair in every style.
  @Computed get legacyInterface():boolean { return this.model.style==='brief' || this.model.style==='board'; }
  private roundInk():ResourceColor {
    if(this.model.style==='beautiful') return Colors.beautifulRoundInk;
    return this.legacyInterface ? Colors.ink : Colors.composerRoundInk;
  }
  private roundSymbol():ResourceColor {
    if(this.model.style==='beautiful') return Colors.beautifulRoundSymbol;
    return this.legacyInterface ? Colors.canvas : Colors.composerRoundSymbol;
  }
  private toolInk():ResourceColor {
    if(this.model.style==='beautiful') return Colors.beautifulToolInk;
    return this.legacyInterface ? Colors.secondary : Colors.composerToolInk;
  }
  private composerSurface(): ResourceColor {
    if(this.model.style==='beautiful') return Colors.beautifulSurface;
    if(this.legacyInterface) return Colors.surface;
    if(Colors.styleID==='glass') return Colors.elevatedGlass;
    return Colors.surface;
  }
  private composerRim(): ResourceColor {
    if(this.model.style==='beautiful') return Colors.beautifulComposerRim;
    return this.legacyInterface ? Colors.divider : PhoneStyle.floatingBorder(this.environment.dark);
  }
  @Builder moreDotsGlyph(tint: ResourceColor) {
    Row({ space: 3.5 }) {
      ForEach([0, 1, 2], (_dot: number) => {
        Circle().width(4).height(4).fill(tint)
      }, (dot: number) => String(dot))
    }.accessibilityLevel('no')
  }
  @Builder composerRound(size: number = 44, inline: boolean = false) {
    Stack() {
      Circle().width(inline ? size * 36 / 44 : 40).height(inline ? size * 36 / 44 : 40).fill(this.roundInk())
      if (IconActions.busy(this.primaryActionKey())) LoadingProgress().width(size * 20 / 44).height(size * 20 / 44).color(this.roundSymbol())
      else SymbolGlyph(this.primaryStop() ? Symbols.stop : Symbols.send).fontSize(String(inline ? this.readingSize.shellPoints : 22) + 'vp').fontWeight(FontWeight.Bold).fontColor([this.roundSymbol()])
    }.width(size).height(size)
  }
  private pageToolbarSize(): number {
    return this.compactDraftSpace ? PhoneStyle.formSize(44,57.7,this.environment.fontScale) : 44;
  }
  private pageSendSize(): number {
    if (!this.compactDraftSpace) return 44;
    // Round the shared row and its button together; independent rounding costs a pixel from the editor.
    const ui=this.getUIContext();
    return ui.px2vp(Math.round(ui.vp2px(this.restingSize.target)));
  }
  private pageSymbolSize(): number { return PhoneStyle.formSize(15,21,this.environment.fontScale); }
  private pageSheetHeight(): number | SheetSize {
    if (!this.compactDraftSpace) return SheetSize.LARGE;
    const ui=this.getUIContext(), env=this.environment;
    return ui.px2vp(env.windowHeightPx) - Math.max(Tokens.compactStatusInset,ui.px2vp(env.safeTopPx)+Tokens.gap);
  }
  @Local pageSheetInset: number = 0;
  private pageSheetNodeId: string = 'chat.draft-page.' + util.generateRandomUUID();
  private measurePageSheet(): void {
    if (!this.draftEditorOpen) return;
    const inset=nativeSheetInset(this.getUIContext(),this.pageSheetNodeId,this.environment.safeBottomPx);
    if (Math.abs(inset-this.pageSheetInset)>.1) this.pageSheetInset=inset;
  }
  @Builder hideKeyboard(page: boolean) {
    Button({type:ButtonType.Circle}) {
      Column({space:0}) {
        SymbolGlyph($r('sys.symbol.keyboard')).fontSize(String(page ? this.pageSymbolSize() : this.readingSize.shellPoints) + 'vp').fontColor([this.toolInk()])
        SymbolGlyph(Symbols.down).fontSize(String((page ? this.pageSymbolSize() : this.readingSize.shellPoints) * 7 / 19) + 'vp').fontWeight(FontWeight.Medium).fontColor([this.toolInk()])
      }
    }.width(page ? this.pageToolbarSize() : this.composerActionSize()).height(page ? this.pageToolbarSize() : this.composerActionSize()).padding(0)
      .responseRegion(ButtonStyles.touchRegion(page ? this.pageToolbarSize() : this.composerActionSize())).backgroundColor(Color.Transparent).accessibilityText(tr('phone_chat_hide_keyboard'))
      .bindTips(tr('phone_chat_hide_keyboard')).id(page ? 'chat.editor.keyboard' : 'chat.keyboard')
      .onClick(() => {
        if (page) { this.pageField.stopEditing(); this.draftEditorFocused=false; }
        else this.inlineField.stopEditing();
      })
  }
  private returnActive():boolean {
    return this.look.returnSends && this.fieldFocused && this.sendCurrent() && !this.draftEditorOpen &&
      !this.modeMenuOpen && !this.actionsVisible && !this.chooser.session && !this.attachmentSheet && this.composerAvailable();
  }
  private shortcutSendAllowed(): boolean {
    return (this.fieldFocused || this.draftEditorOpen) && this.sendCurrent() &&
      !this.modeMenuOpen && !this.actionsVisible && !this.chooser.session && !this.attachmentSheet && this.composerAvailable();
  }
  private triggerShortcutSend(): boolean {
    if (!this.shortcutSendAllowed() || this.composingReturn || this.returnDispatching ||
      this.primaryStop() || !this.primaryEnabled()) return false;
    if (this.draftEditorOpen) {
      this.refocusInline = false;
      this.pageField?.stopEditing?.();
      this.draftEditorOpen = false;
    }
    this.returnDispatching = true;
    this.sendDraft().finally(() => { this.returnDispatching = false; });
    return true;
  }
  private allowNextLineBreak():void {
    const revision=++this.inputRevision;
    this.allowLineBreak=true;
    setTimeout(() => { if (this.inputRevision===revision) this.allowLineBreak=false; },0);
  }
  private observeComposition(preview?: PreviewText): void {
    const composing = !!preview?.value;
    if (this.composingReturn && !composing) this.allowNextLineBreak();
    this.composingReturn = composing;
  }
  private inputChanged(value: string, preview?: PreviewText): void {
    this.observeComposition(preview);
    if (!this.draftEditorOpen && value !== this.model.draft) {
      const prev = this.model.draft;
      this.model.updateDraft(value);
      this.syncMentionForDraft?.(prev, value);
    }
  }
  private returnSend():void {
    if (!this.returnActive() || this.allowLineBreak || this.composingReturn || this.returnDispatching ||
      this.primaryStop() || !this.primaryEnabled()) return;
    this.returnDispatching=true;
    this.sendDraft().finally(() => { this.returnDispatching=false; });
  }
  private softwareImeMayOwnReturn(): boolean {
    if (this.environment.keyboardHeightPx <= 0) return false;
    // The built-in English direct-entry subtype commits each letter to the field. The Chinese subtype holds
    // Pinyin privately and still delivers a hardware Return as submit. Unknown subtypes keep the safer IME path.
    try {
      const subtype = inputMethod.getCurrentInputMethodSubtype();
      return !(subtype.id === 'InputEnLowerService' && subtype.language === 'english' && subtype.mode === 'lower');
    } catch (_) { return true; }
  }
  private observeReturnModifiers(event:KeyEvent):boolean {
    // Leave the actual key event to the editor and its IME, except Ctrl/Cmd+Enter which sends unconditionally.
    if (event.type===KeyType.Down) {
      this.modifierRevision++;
      this.returnKeyMode='';
    }
    if (event.keyCode!==KeyCode.KEYCODE_ENTER && event.keyCode!==KeyCode.KEYCODE_NUMPAD_ENTER) return false;
    const modified=(key:string):boolean => event.getModifierKeyState?.([key]) ?? false;
    if (event.type===KeyType.Down && (event.metaKey || modified('Ctrl'))) {
      this.returnKeyMode = 'shortcut';
      return this.triggerShortcutSend();
    }
    if (event.type===KeyType.Down && this.returnActive()) {
      // A visible software keyboard can keep a private candidate strip without publishing marked text.
      // ArkUI still submits an external Return in that state. Keep Return with an IME that may own such a candidate strip.
      if (modified('Shift') || modified('Alt')) {
        this.returnKeyMode = 'line';
        if (this.composingReturn || this.softwareImeMayOwnReturn()) return false;
        this.allowNextLineBreak();
        this.inlineField.addText('\n');
        return true;
      }
      else if (this.softwareImeMayOwnReturn()) this.returnKeyMode = 'ime';
    } else if (event.type===KeyType.Up && this.returnKeyMode) {
      const revision=this.modifierRevision;
      setTimeout(() => { if (revision===this.modifierRevision) this.returnKeyMode=''; },0);
    }
    return false;
  }
  private submittedInline(key:EnterKeyType,event?:SubmitEvent):void {
    if (key!==EnterKeyType.Send || !this.returnActive()) return;
    event?.keepEditableState();
    if (this.composingReturn || this.allowLineBreak || this.returnKeyMode) return;
    this.returnSend();
  }
  @Builder replyGlow() {
    if (this.active && this.look.composerGlow && this.model.assistantReplyWorking() && !this.draftEditorOpen &&
        this.composerFrameWidth > 0 && this.composerFrameHeight > 0) {
      PhoneComposerGlow({barWidth:this.composerFrameWidth,barHeight:this.composerFrameHeight})
    }
  }
  private syncMentionForDraft(prev: string, next: string): void {
    const caret = this.inferCaretAfterEdit(prev, next);
    this.rememberSelection(caret, caret);
    this.mentionMenu.onDraftChange(this.model, next, caret);
  }
  private inferCaretAfterEdit(prev: string, next: string): number {
    if (this.selectionStart >= 0 && this.selectionEnd >= this.selectionStart && this.selectionEnd <= prev.length) {
      const prefix = prev.slice(0, this.selectionStart);
      const suffix = prev.slice(this.selectionEnd);
      if (next.startsWith(prefix) && next.endsWith(suffix)) {
        return Math.max(this.selectionStart, next.length - suffix.length);
      }
    }
    return next.length;
  }
  private triggerMentionInput(groups?: readonly MentionGroupKind[]): void {
    const caret = this.fieldFocused ? this.selectionEnd : this.model.draft.length;
    const triggered = insertMentionTrigger(this.model.draft, caret);
    this.model.updateDraft(triggered.text);
    this.rememberSelection(triggered.caret, triggered.caret);
    this.mentionMenu.onDraftChange(this.model, triggered.text, triggered.caret, groups);
    this.getUIContext().postFrameCallback(new ConversationFrame(() => {
      if (this.active && this.admission()) {
        this.requestFocusSafely('chat.input');
        try { this.inlineField.setTextSelection(triggered.caret, triggered.caret); } catch (_) {}
      }
    }));
  }
  private async pickMentionRow(row: MentionRowItem): Promise<void> {
    const owner = this.model, generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
    const draft = owner.draft;
    const outcome = await this.mentionMenu.pickRow(owner, row, draft);
    if (!this.active || this.model !== owner || !owner.owns(generation, scope) || owner.target() !== target || owner.draft !== draft) return;
    if (outcome.nextDraft !== undefined) {
      owner.updateDraft(outcome.nextDraft);
      const caret = outcome.nextCaret ?? outcome.nextDraft.length;
      this.rememberSelection(caret, caret);
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (this.active && this.model === owner && owner.target() === target && this.shouldAutoRestoreFocus()) {
          this.requestFocusSafely('chat.input');
          try { this.inlineField.setTextSelection(caret, caret); } catch (_) {}
        }
      }));
    }
  }
  private isCodexWaiting(): boolean {
    if (this.model.selected.kind !== 'session') return false;
    const row = this.liveSelectedRow() ?? this.model.selected;
    return isCodexWaitingSession(row.data(), row.state);
  }
  private codexWaitingComputer(): string {
    return codexWaitingComputerName(this.model.machineName(this.model.selected.machine), tr('codex_waiting_computer_fallback'));
  }
  private composerPlaceholder():string {
    if (this.model.agentInputNotice()==='agent_computer_holds') return this.agentNotice();
    if (this.model.selected.kind==='conversation') return tr('chat_ask_persona');
    if (this.model.agentQueuesMessages()) return tr('chat_queued_followup');
    if (this.isCodexWaiting()) {
      return tr('codex_first_message_placeholder').replace('{computer}', () => this.codexWaitingComputer());
    }
    return tr('session_message_to_agent').replace('{agent}',this.composerAgentName());
  }
  private composerAgentName():string {
    const data=this.model.selected.data(), raw=Wire.text(data,'agent_label') || Wire.text(data,'launcher') || Wire.text(data,'agent') || Wire.text(data,'agent_type');
    const agent=raw.toLowerCase();
    const label=agent==='codex' ? 'Codex' : !agent || ['claude','claude-code','claude code'].includes(agent) ? 'Claude' : raw;
    return label;
  }

  @Builder draftPage() {
    Column() {
      Column({space:Tokens.gap}) {
        Row({space:8}) {
          Button({type:ButtonType.Circle}) {
            SymbolGlyph($r('sys.symbol.arrow_down_right_and_arrow_up_left')).fontSize(String(this.pageSymbolSize())+'vp').fontColor([Colors.ink])
          }.width(this.pageToolbarSize()).height(this.pageToolbarSize()).padding(0).backgroundColor(Color.Transparent)
            .responseRegion(ButtonStyles.touchRegion(this.pageToolbarSize())).accessibilityText(tr('phone_chat_close_editor'))
            .onClick(() => { this.finishPageInput(); this.draftEditorOpen=false; }).id('chat.editor.collapse')
          Blank().layoutWeight(1)
          if (this.draftEditorFocused || this.environment.keyboardHeightPx > 0) this.hideKeyboard(true)
        }.width('100%').height(this.pageToolbarSize()).padding({left:Tokens.page,right:Tokens.page})
        Column({space:8}) {
          if (this.model.sourceContext) Text(this.model.contextTitle())
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .maxLines(this.environment.keyboardHeightPx > 0 ? 1 : 2).textOverflow({overflow:TextOverflow.Ellipsis}).width('100%')
          TextArea({text:this.model.draft,placeholder:this.composerPlaceholder(),controller:this.pageField})
            .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
            .maxLength(Tokens.maxMessage).layoutWeight(1).width('100%').fontSize(String(this.readingSize.points)+'vp')
            .placeholderFont({size:String(this.readingSize.shellPoints)+'vp'}).fontColor(Colors.ink)
            .lineHeight(String(this.readingSize.advance)+'vp').letterSpacing(String(this.draftTracking)+'vp').wordBreak(WordBreak.BREAK_WORD).backgroundColor(Color.Transparent).caretColor(Colors.link)
            .padding({left:6,right:6,top:Tokens.gap,bottom:Tokens.gap}).enabled(!this.sending && !this.model.draftLoading)
            .onFocus(() => { this.draftEditorFocused=true; this.setComposerTextInputFocus(true, true); })
            .onBlur(() => { this.draftEditorFocused=false; this.setComposerTextInputFocus(true, false); })
            .onKeyPreIme((event: KeyEvent) => this.observeReturnModifiers(event))
            .onTextSelectionChange((start:number,end:number) => { if (this.draftEditorOpen && this.draftEditorCurrent()) this.rememberSelection(start,end); })
            .onChange((text:string) => { if (this.draftEditorOpen && text !== this.model.draft && this.draftEditorCurrent()) this.model.updateDraft(text); })
            .id('chat.editor.input')
        }.layoutWeight(1).width('100%').padding({left:Tokens.inset,right:Tokens.inset}).clip(true)
        Row() {
          Blank().layoutWeight(1)
          Button({type:ButtonType.Circle}) {
            this.composerRound(this.pageSendSize(),true)
          }.width(this.pageSendSize()).height(this.pageSendSize()).padding(0).backgroundColor(Color.Transparent)
            .responseRegion(ButtonStyles.touchRegion(this.pageSendSize())).accessibilityText(tr(this.primaryActionKey()))
            .enabled(this.draftEditorCurrent() && this.primaryEnabled()).id('chat.editor.send')
            .onClick(() => {
              if (!this.draftEditorCurrent() || !this.primaryEnabled()) return;
              if (this.primaryStop()) { Haptics.warning(); this.model.stop(() => this.draftEditorCurrent()); return; }
              Haptics.impactMedium();
              this.refocusInline=false; this.pageField.stopEditing(); this.draftEditorOpen=false; this.sendDraft();
            })
        }.width('100%').height(this.pageSendSize()+2*Tokens.gap)
          .padding({left:Tokens.page,right:Tokens.page,top:Tokens.gap,bottom:Tokens.gap})
      }.width('100%').height('100%').constraintSize({maxWidth:Tokens.readingMax})
        .padding({top:Tokens.gap,bottom:this.pageSheetInset+(this.compactDraftSpace?.bottomLift ?? 0)})
        .animation(Motion.keyboard(this.environment))
        .id('chat.editor')
    }.width('100%').height('100%').backgroundColor(Colors.surface).id(this.pageSheetNodeId)
      .onAreaChange(() => this.measurePageSheet())
  }
  @Computed get composerQueueState(): ComposerQueueState {
    if (!this.model.selected.id) return extractComposerQueue({});
    return extractComposerQueue(composerQueueRow(this.model).readData(), typeof this.model.pendingQueuedFollowUpCount === 'function' ? this.model.pendingQueuedFollowUpCount() : 0);
  }

  @Computed get relayKey(): string { return this.composerAvailable() ? relayDeliveryKey(this.model) : ''; }
  @Monitor('active', 'model', 'model.connected', 'model.selected', 'model.profile', 'model.viewerRole')
  relayDestinationChanged(): void { this.relayDelivery.rebind(this.model, this.active); }

  @Computed get composerSuggestions(): ComposerSuggestionChip[] {
    if (!this.active || !this.composerAvailable() || this.model.draftLoading || !!this.model.draft.trim() ||
      this.sending || !!this.model.decision || this.model.canStop() || this.model.assistantReplyWorking()) {
      return [];
    }
    if (this.model.demo && this.model.nextSuggestionsValue === false) return [];
    const selected = this.model.selected;
    if (!selected || !selected.id) return [];
    const targetSession = selected.session || selected.id;
    const pool = selected.kind === 'conversation' ? this.model.conversations : this.model.sessions;
    const matched = pool.find((row: ResourceRow) =>
      (row.session || row.id) === targetSession &&
      (!selected.machine || row.machine === selected.machine) &&
      (!selected.manager || row.manager === selected.manager)
    );
    const source = matched || selected;
    return extractSessionSuggestions(source.data());
  }
  private fillSuggestion(chip: ComposerSuggestionChip): void {
    if (!this.sendCurrent() || !this.composerAvailable() || this.sending) return;
    Haptics.tap();
    this.model.updateDraft(chip.text);
    this.requestFocusSafely('chat.input');
  }
  private sendSuggestionNow(chip: ComposerSuggestionChip): void {
    if (!canDirectSendSuggestion(chip) || !this.sendCurrent() || !this.composerAvailable() || this.sending) return;
    Haptics.success();
    this.model.updateDraft(chip.text);
    this.sendDraft().catch(() => undefined);
  }
  @Builder suggestionChipMenu() {
    ConversationSuggestionChipsBar({
      suggestions: this.composerSuggestions,
      availableWidth: this.availableWidth,
      onFill: (chip: ComposerSuggestionChip) => this.fillSuggestion(chip),
      onSendNow: (chip: ComposerSuggestionChip) => this.sendSuggestionNow(chip)
    })
  }
  private queueSendNowKey(owner: ClientModel = this.model, row: ResourceRow = this.model.selected): string {
    if (!row || !row.id) return '';
    return JSON.stringify([owner.scope(), row.machine, row.session || row.id]);
  }
  private async sendQueuedNow(): Promise<void> {
    if (!this.sendCurrent()) return;
    const owner = this.model, row = owner.selected;
    const stillCurrent = (gen: number, scope: string, target: string): boolean =>
      this.active && this.model === owner && owner.owns(gen, scope) && owner.target() === target;
    await runConversationQueueSendNow(owner, row, this.queueSendNowKey(owner, row),
      () => this.queueSendNowTarget, (v: string) => { this.queueSendNowTarget = v; }, stillCurrent);
  }
  private async mutateQueued(index: number, action: 'edit' | 'delete' | 'move', delta: -1 | 1 = -1): Promise<void> {
    if (!this.sendCurrent()) return;
    const owner = this.model, row = owner.selected;
    const stillCurrent = (gen: number, scope: string, target: string): boolean =>
      this.active && this.model === owner && owner.owns(gen, scope) && owner.target() === target;
    await runConversationMutateQueued(owner, row, this.composerQueueState, index, action, delta, this.queueSendNowKey(owner, row),
      () => this.queueSendNowTarget, (v: string) => { this.queueSendNowTarget = v; }, stillCurrent);
  }
  private canAcceptDrop(): boolean {
    return this.composerAvailable() && !this.sending && !this.model.draftLoading;
  }
  private dropChipKey(payload: CrossPaneDropPayload): string { return conversationDropChipKey(payload); }
  private dropChipSymbol(payload: CrossPaneDropPayload): Resource { return conversationDropChipSymbol(payload); }

  private removeDroppedRefChip(target: CrossPaneDropPayload): void {
    const key = this.dropChipKey(target);
    const snippet = this.droppedRefSnippets.get(key) || formatCrossPaneComposerSnippet(target);
    this.droppedRefSnippets.delete(key);
    this.droppedRefChips = this.droppedRefChips.filter((item: CrossPaneDropPayload) => this.dropChipKey(item) !== key);
    const nextDraft = stripConversationDroppedSnippet(this.model.draft, snippet);
    if (nextDraft !== this.model.draft) this.model.updateDraft(nextDraft);
    Haptics.tap();
  }

  @Monitor('model.selected', 'model.draft')
  syncDroppedChipsState(): void {
    const currentKey = this.model.selected?.key() || '';
    if (currentKey !== this.droppedChipsTargetKey) {
      this.droppedChipsTargetKey = currentKey;
      if (this.droppedRefChips.length > 0 || this.droppedRefSnippets.size > 0) {
        this.droppedRefChips = [];
        this.droppedRefSnippets.clear();
      }
      return;
    }
    if (!this.model.draft.trim() && this.droppedRefChips.length > 0) {
      this.droppedRefChips = [];
      this.droppedRefSnippets.clear();
    }
  }

  private handleComposerDrop(event: DragEvent): void {
    this.dropHighlighted = false;
    runConversationComposerDrop({
      model: this.model,
      attachments: this.attachments,
      canAcceptDrop: this.canAcceptDrop(),
      getDroppedChipsTargetKey: () => this.droppedChipsTargetKey,
      setDroppedChipsTargetKey: (v: string) => { this.droppedChipsTargetKey = v; },
      getDroppedRefChips: () => this.droppedRefChips,
      setDroppedRefChips: (chips: CrossPaneDropPayload[]) => { this.droppedRefChips = chips; },
      droppedRefSnippets: this.droppedRefSnippets,
      dropChipKey: (item: CrossPaneDropPayload) => this.dropChipKey(item)
    }, event);
  }
  @Computed get quoteRemoveSize(): number { return Math.min(68,44*this.environment.fontScale); }
  @Computed get sessionIdentity(): ComposerIdentity {
    return sessionComposerIdentity(this.currentSessionData, this.model.optimisticLaunchDisplayModel());
  }
  @Computed get unifiedContextUsage(): UnifiedContextUsage | null {
    const row = this.model.selected;
    if (!this.isAssistantConversationRow()) return row.kind === 'session' ? computeContextUsage(this.currentSessionData) : null;
    const usage = computeContextUsage(row.data() as Object as JsonObject);
    if (usage || !row.session || !row.machine) return usage;
    const session = this.model.sessions.find((item: ResourceRow) => item.machine === row.machine && (item.session || item.id) === row.session);
    return session ? computeContextUsage(session.data() as Object as JsonObject) : null;
  }
  @Computed get contextWithoutWindow(): string {
    if (this.unifiedContextUsage) return '';
    const row = this.model.selected;
    const data = row.data(), session = this.model.revisionSessionRow().data();
    if (Wire.bool(data, 'usage_unknown') || Wire.bool(session, 'usage_unknown')) return '';
    return contextMeter(Wire.number(data, 'context_tokens') || Wire.number(session, 'context_tokens'), 0, tr);
  }
  @Builder identityOptions() {
    Row({space:Tokens.fine}) {
      if (this.sessionIdentity.effort) Text(this.sessionIdentity.effort).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
      if (this.sessionIdentity.speed && this.sessionIdentity.effort) Text('·').fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      if (this.sessionIdentity.speed) Text(this.sessionIdentity.speed).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
    }.constraintSize({ maxWidth:'48%' })
  }
  @Builder composerIdentity() {
    Row({space:Tokens.gap}) {
      if (this.sessionIdentity.agent) {
        if (agentBrand(this.sessionIdentity.brand)) {
          Image(agentBrand(this.sessionIdentity.brand)).width(Tokens.page).height(Tokens.page).objectFit(ImageFit.Contain)
            .fillColor(agentBrandColor(this.sessionIdentity.brand))
            .accessibilityText(this.sessionIdentity.agent)
        } else {
          SymbolGlyph(Symbols.agents).fontSize(String(Tokens.page) + 'vp').fontColor([Colors.teal]).accessibilityText(this.sessionIdentity.agent)
        }
      }
      if (this.sessionIdentity.model) {
        Text(this.sessionIdentity.model).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
      } else { Blank().layoutWeight(1) }
      if (this.sessionIdentity.effort || this.sessionIdentity.speed) this.identityOptions()
      if (this.unifiedContextUsage || this.contextWithoutWindow) {
        ContextUsagePill({
          model: this.model, active: this.active && !this.viewingHistory, usage: this.unifiedContextUsage,
          fallback: this.contextWithoutWindow, language: this.displayLanguage(), reduceMotion: this.environment.reduceMotion,
          onLocations: (): Map<string, string> => contextLocations(this.model, this.lines.map((line: ConversationLine): ContextLine => {
            return { id: line.id, message: line.message, workBatch: line.workBatch };
          }), this.hiddenProcessAnchors),
          onLocate: (id: string): void => this.jumpToCardLine(id)
        })
      }
    }.width('100%').alignItems(VerticalAlign.Center).padding({left:Tokens.gap,right:Tokens.gap})
      .accessibilityGroup(this.unifiedContextUsage === null && !this.contextWithoutWindow).accessibilityText([this.sessionIdentity.agent, this.sessionIdentity.model,
        this.sessionIdentity.effort ? tr('effort') + ' ' + this.sessionIdentity.effort : '',
        this.sessionIdentity.speed ? tr('composer_speed') + ' ' + this.sessionIdentity.speed : '', this.contextWithoutWindow].filter(s => !!s).join(', '))
      .id('chat.composer.identity')
  }

  private collapsedFieldHoldEnabled(): boolean {
    return !this.fieldFocused && !this.voiceHost.talkMode && this.composerAvailable() && !this.sending && !this.model.draftLoading && !this.draftEditorOpen;
  }
  private showsCollapsedHoldHint(): boolean { return this.collapsedFieldHoldEnabled() && !this.model.draft; }
  private handleCollapsedFieldTouch(event: TouchEvent): void {
    this.fieldHoldCtrl.handleTouch(event, (): boolean => this.mounted && this.collapsedFieldHoldEnabled(),
      (pressed: boolean): void => { this.fieldPressPressed = pressed; },
      (): void => { this.clearFocusTimer(); this.inlineField.stopEditing(); },
      (): void => { this.requestFocusSafely('chat.input'); },
      this.voiceHost.fieldHoldCatcher, (): ComposerFieldHoldCallbacks => this.fieldHoldCallbacks());
  }

  private fieldHoldCallbacks(): ComposerFieldHoldCallbacks {
    return this.voiceHost.makeFieldHoldCallbacks(
      this.model,
      (): boolean => this.active && !this.draftEditorOpen && !this.sending && !this.model.draftLoading && this.composerAvailable(),
      (): boolean => this.sendCurrent(),
      (): boolean => this.composerAvailable(),
      (): boolean => this.admission(),
      (): boolean => this.mounted,
      (): Object | undefined => this.getUIContext().getHostContext(),
      (): void => { void this.sendDraft(); },
      (): void => { this.requestFocusSafely('chat.input', 60); }
    );
  }

  @Builder composerDualShadowUnderlay() {
    CraftDualShadowUnderlay({ radius: 25, fillColor: this.dropHighlighted ? Colors.selection : this.composerSurface(), tier: 'floating' })
  }
  @Builder composerSpecularTopRim() { CraftSpecularTopRim({ radius: 25 }) }
  @Builder composer() {
    // The shell measures the decorated editor. Its extra paint area never changes editing layout or hit targets.
    ConversationVoiceHost({
      model: this.model,
      coordinator: this.voiceHost,
      composerBody: () => { this.composerContent(); },
      replyGlowOverlay: () => { this.replyGlow(); },
      onComposerAreaChange: (width: number, height: number): void => {
        this.composerFrameWidth = width;
        this.composerFrameHeight = height;
      },
      onOpenVoiceSettings: (page: string, row: ResourceRow): void => this.onOpenVoiceSettings(page, row)
    })
  }
  @Builder composerAttachmentGlyph() {
    if (this.composerPinned('core/composer.open-attachments')) {
      SymbolGlyph(Symbols.plus).fontSize(String(this.restingSize.plus) + 'vp').fontWeight(FontWeight.Regular).fontColor([this.toolInk()])
    } else {
      this.moreDotsGlyph(this.toolInk())
    }
  }
  @Builder composerAttachmentLauncher() {
    ComposerAttachmentLauncher({
      actionSize: this.composerActionSize(),
      label: tr(this.composerPinned('core/composer.open-attachments') ? 'attach' : 'more'),
      launcherEnabled: !this.sending && !this.attachments.busy && !this.model.draftLoading,
      bindLongPress: this.showContextMenu || !this.model.demo,
      attachmentShown: this.nativeChooser('attachments'), actionsShown: this.nativeChooser('actions'),
      attachmentOptions: this.attachmentMenuOptions(), actionsOptions: this.actionContextMenuOptions(),
      glyph: () => { this.composerAttachmentGlyph(); }, menu: () => { this.attachmentNativeMenu(); },
      onOpen: (event: ClickEvent) => { if (this.model.demo) Haptics.tap(); this.openAttachmentChooser(event); },
      onLongPress: () => { if (this.showContextMenu) this.requestComposerActions(false); }
    })
  }
  @Builder composerModeControl(showButton: boolean) {
    SessionComposerModeChip({ model: this.model, active: this.active && !this.draftEditorOpen,
      showButton, compact: composerModelVariant(this.composerPlacements) === 'compact', openMenuRequest: this.modeMenuRequest,
      onMenu: (open: boolean) => { this.modeMenuOpen = open; }
    }).layoutWeight(1)
  }
  @Builder composerDictationControl(showButton: boolean) {
    ConversationDictationButton({
      model: this.model,
      coordinator: this.voiceHost,
      ink: this.toolInk(),
      actionSize: this.composerActionSize(),
      microphoneSize: this.restingSize.microphone,
      resting: this.composerAvailable(),
      controlsActive: this.active && !this.draftEditorOpen && !this.sending && !this.model.draftLoading,
      sending: this.sending,
      showButton,
      openRequest: this.dictationRequest,
      canSendCurrent: (): boolean => this.sendCurrent(),
      isComposerAvailable: (): boolean => this.composerAvailable(),
      onRequestInputFocus: (): void => this.requestFocusSafely('chat.input')
    })
  }
  @Builder inlineExpandButton() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right')).fontSize('17vp').fontColor([Colors.ink])
    }.width(this.restingSize.target).height(this.restingSize.target).padding(0).backgroundColor(Color.Transparent)
      .responseRegion(ButtonStyles.touchRegion(this.restingSize.target))
      .accessibilityText(tr('phone_chat_expand_editor')).bindTips(tr('phone_chat_expand_editor'))
      .onClick(() => this.expandDraftEditor()).id('chat.expand')
  }
  @Builder orderedComposerToolRow() {
    ComposerPinnedTools({
      ordered: this.orderedComposerTools, actionSize: this.composerActionSize(), ink: this.toolInk(), showExtraTools: !this.model.demo,
      modelAvailable: this.composerModelAvailable(), expandAvailable: this.offersDraftEditor(), dictationAvailable: this.canShowDictation(),
      attachmentsEnabled: this.composerAvailable() && !this.sending && !this.attachments.busy && !this.model.draftLoading,
      referencesEnabled: this.composerAvailable() && this.model.connected && !this.sending && !this.model.draftLoading,
      attachments: () => { this.composerAttachmentLauncher(); }, model: () => { this.composerModeControl(true); },
      dictation: () => { this.composerDictationControl(true); }, expand: () => { this.inlineExpandButton(); },
      onPick: (id: string, event: ClickEvent): void => {
        if (!this.composerAvailable() || !this.composerPinned(id) || this.sending || this.model.draftLoading) return;
        if (id === 'core/composer.attach-local') this.openAttachmentChooser(event, 'local');
        else if (this.model.connected) this.triggerMentionInput(id === 'core/composer.reference-file' ? ['files'] : ['sessions']);
      }
    })
  }

  @Builder composerContent() {
    Column({ space: Tokens.gap }) {
      if (hasVisibleComposerQueue(this.composerQueueState)) {
        ComposerTopStrip({
          queue: this.composerQueueState,
          relayKey: this.relayKey,
          delivering: this.relayDelivery.busy(this.relayKey),
          onDeliverRelays: (key: string) => {
            const owner = this.model;
            void this.relayDelivery.deliver(owner, key,
              (): boolean => owner === this.model && this.sendCurrent() && !this.viewingHistory, showRelayNotice);
          },
          busy: this.queueSendNowTarget !== '' && this.queueSendNowTarget === this.queueSendNowKey(),
          onSendNow: () => { void this.sendQueuedNow(); },
          onEditQueued: (index: number) => { void this.mutateQueued(index, 'edit'); },
          onDeleteQueued: (index: number) => { void this.mutateQueued(index, 'delete'); },
          onMoveQueued: (index: number, delta: -1 | 1) => { void this.mutateQueued(index, 'move', delta); }
        })
      }
      if (this.model.hasForwardContext()) PhoneChatForwardTray({model:this.model})
      if (!this.draftEditorOpen && !this.voiceHost.talkMode) SavedPromptShortcuts({ model: this.model,
        formFactor: this.placementFormFactor, fillEnabled: !this.sending,
        admit: () => this.sendCurrent() && this.composerAvailable() && !this.sending && !this.draftEditorOpen && !this.voiceHost.talkMode })
      AttachmentStrip({ attachments: this.attachments.attachments, errorKey: this.attachments.errorKey, actionsEnabled: !this.sending && !this.attachments.busy,
          onRemove: (id: string) => this.attachments.remove(id), onEdit: (id: string) => this.editAttachmentImage(id), onPreview: (item: ChatAttachment) => this.preview(item) })
      ForEach(this.model.draftMessageQuotes(), (ref: Record<string, Object>) => {
        ComposerQuoteBarRow({
          quoteRef: ref, sending: this.sending, canAskSide: this.model.canAskOnTheSide(this.model.selected),
          beautifulStyle: this.model.style === 'beautiful', quoteRemoveSize: this.quoteRemoveSize,
          compactSlab: this.environment.isCompactSlab,
          onAskSide: () => { this.model.removeMessageQuote(ref); this.openSelectionSideQuestion(Wire.text(ref, 'text'), Wire.text(ref, 'title'), Wire.text(ref, 'msg')); },
          onRemove: () => this.model.removeMessageQuote(ref)
        })
      }, (ref: Record<string, Object>, index: number) => Wire.text(ref, 'msg', Wire.text(ref, 'item_id')) + ':' + String(index))
      MentionDraftChips({ model: this.model, sending: this.sending })
      if (this.model.nonMentionOtherContextTitle()) Row({ space: Tokens.gap }) {
        Text(this.model.nonMentionOtherContextTitle())
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).layoutWeight(1)
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('remove')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('remove', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('remove')).bindTips(tr('remove')).enabled(!this.sending).onClick(() => this.model.removeNonMentionOtherContexts())
      }.width('100%')
      if (this.mentionMenu.open && this.composerAvailable() && !this.draftEditorOpen) {
        MentionMenuOverlay({
          state: this.mentionMenu,
          onPick: (row: MentionRowItem) => { void this.pickMentionRow(row); }
        })
      }
      if (this.matchingSlashCommands().length > 0 && this.composerAvailable() && !this.draftEditorOpen && !this.mentionMenu.open) {
        Column({ space: Tokens.spaceXs }) {
          ForEach(this.matchingSlashCommands(), (cmd: SlashCommandChoice) => {
            Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
              Row({ space: Tokens.gap }) {
                Text(cmd.name)
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Bold)
                  .fontColor(Colors.link)
                Text(tr(cmd.detailKey))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .layoutWeight(1)
              }
              .width('100%')
              .padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
            }
            .padding(0)
            .backgroundColor(Colors.sheetCard)
            .borderRadius(Tokens.radiusControl)
            .constraintSize({ minHeight: Tokens.touch })
            .width('100%')
            .onClick(() => this.executeSlashCommand(cmd))
            .id('chat.slash.' + cmd.name.slice(1))
          }, (cmd: SlashCommandChoice) => cmd.name)
        }
        .width('100%')
        .padding({ left: Tokens.gap, right: Tokens.gap })
        .id('chat.slash.overlay')
      }
      if (this.droppedRefChips.length > 0) {
        Scroll() {
          Row({ space: Tokens.spaceXs }) {
            ForEach(this.droppedRefChips, (chip: CrossPaneDropPayload, index: number) => {
              Row({ space: Tokens.spaceXs }) {
                SymbolGlyph(this.dropChipSymbol(chip))
                  .fontSize('12vp')
                  .fontColor([Colors.link])
                Text(formatCrossPaneDropChipLabel(chip))
                  .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('label'))
                  .maxFontScale(Tokens.typeMaxScale('label'))
                  .fontFamily(chip.kind === 'code_file' ? 'monospace' : 'sans-serif')
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .constraintSize({ maxWidth: 190 })
                Button({ type: ButtonType.Circle }) {
                  SymbolGlyph($r('sys.symbol.xmark')).fontSize('10vp').fontColor([Colors.secondary])
                }
                .width(20)
                .height(20)
                .padding(0)
                .responseRegion(ButtonStyles.touchRegion(20))
                .backgroundColor(Color.Transparent)
                .accessibilityText(tr('dnd_chip_remove'))
                .onClick(() => this.removeDroppedRefChip(chip))
                .id('chat.composer.drop_chip.remove.' + String(index))
              }
              .padding({ left: Tokens.spaceS, right: Tokens.spaceXs, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .backgroundColor(Colors.needsWash)
              .borderRadius(Tokens.radiusCapsule)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: Colors.hairlineGlass,
                radius: Tokens.radiusCapsule
              })
              .alignItems(VerticalAlign.Center)
              .id('chat.composer.drop_chip.' + String(index))
            }, (chip: CrossPaneDropPayload) => this.dropChipKey(chip))
          }
          .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, bottom: Tokens.spaceXs })
        }
        .scrollable(ScrollDirection.Horizontal)
        .scrollBar(BarState.Off)
        .width('100%')
        .id('chat.composer.drop_chips')
      }
      if (this.dropHighlighted) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.plus).fontSize('13vp').fontColor([Colors.link])
          Text(tr('dnd_drop_hint_composer'))
            .fontSize(Tokens.typeSize('label', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('label'))
            .maxFontScale(Tokens.typeMaxScale('label'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .maxLines(1)
        }
        .width('100%')
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS, bottom: Tokens.spaceXs })
        .alignItems(VerticalAlign.Center)
        .id('chat.composer.drop_hint')
      }
      if (this.orderedComposerTools.length > 0) this.orderedComposerToolRow()
      GridRow({ columns: this.composerColumns(), gutter: { x: 0, y: 0 } }) {
        GridCol({ span: this.expandedComposer() ? this.composerColumns() : this.composerColumns() - this.leftColumns() - this.sendColumns(), order: this.expandedComposer() ? 0 : 1 }) {
          Row({ space: Tokens.spaceXs }) {
            if (!this.expandedComposer() && this.composerAvailable()) {
              ConversationTalkModeControl({
                coordinator: this.voiceHost,
                ink: this.toolInk(),
                actionSize: this.composerActionSize(),
                microphoneSize: this.restingSize.microphone,
                controlsActive: this.active && !this.draftEditorOpen && !this.sending && !this.model.draftLoading,
                onStopEditing: () => {
                  this.clearFocusTimer();
                  this.inlineField.stopEditing();
                },
                onRequestInputFocus: () => this.requestFocusSafely('chat.input', 60)
              })
            }
            if (this.voiceHost.talkMode && !this.expandedComposer() && this.composerAvailable()) {
              ConversationTalkCapsuleStrip({
                model: this.model,
                coordinator: this.voiceHost,
                actionSize: this.composerActionSize(),
                controlsActive: this.active && !this.draftEditorOpen && !this.sending && !this.model.draftLoading,
                canSendCurrent: (): boolean => this.sendCurrent(),
                canAdmission: (): boolean => this.admission(),
                isMounted: (): boolean => this.mounted,
                isComposerAvailable: (): boolean => this.composerAvailable(),
                onSendDraft: (): void => { void this.sendDraft(); },
                onRequestInputFocus: (): void => this.requestFocusSafely('chat.input', 60)
              })
                .layoutWeight(1)
            } else {
          Stack({alignContent:Alignment.TopEnd}) {
            Stack({alignContent:Alignment.Start}) {
              TextArea({ text: this.model.draft, controller:this.inlineField, placeholder:this.composerPlaceholder() })
                .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
                .maxLength(Tokens.maxMessage).width('100%')
                .fontSize(this.expandedComposer() ? String(this.readingSize.points) + 'vp' : Tokens.body)
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .placeholderFont({size:String(this.restingSize.promptPoints) + 'vp'})
                .fontColor(Colors.ink).placeholderColor(Color.Transparent).caretColor(Colors.action).backgroundColor(Color.Transparent)
                .lineHeight(this.expandedComposer() ? String(this.readingSize.advance) + 'vp' : String(Tokens.lineHeight) + 'fp')
                .letterSpacing(this.expandedComposer() ? String(this.draftTracking) + 'vp' : 0).wordBreak(WordBreak.BREAK_WORD)
                .padding(this.expandedComposer() ? 0 : { left: Tokens.gap, right: Tokens.gap, top: Tokens.inset, bottom: Tokens.inset })
                .height(this.expandedComposer() ? this.expandedFieldHeight() : this.composerActionSize())
                .enabled(!this.sending && !this.model.draftLoading && !this.voiceHost.fieldHoldActive)
                .hitTestBehavior(this.voiceHost.fieldHoldActive ? HitTestMode.None : HitTestMode.Default)
                .onFocus(() => { this.focusInlineEditor(); this.setComposerTextInputFocus(false, true); this.voiceHost.talkMode = false; })
                .onBlur(() => { this.setComposerTextInputFocus(false, false); this.releaseInlineLayout(); this.fieldFocused=false;this.composingReturn=false;this.returnKeyMode='';this.modifierRevision++;this.allowLineBreak=false;this.inputRevision++; })
                .enterKeyType(this.look.returnSends ? EnterKeyType.Send : EnterKeyType.NEW_LINE).enablePreviewText(true)
                .onKeyPreIme((event:KeyEvent) => this.observeReturnModifiers(event))
                .onWillChange((change:EditableTextChangeValue) => { this.observeComposition(change.previewText); return true; })
                .onPaste(() => this.allowNextLineBreak())
                .onSubmit((key:EnterKeyType,event?:SubmitEvent) => this.submittedInline(key,event))
                .onTextSelectionChange((start:number,end:number) => { if (!this.draftEditorOpen) { this.rememberSelection(start,end); if (this.fieldFocused && start === end) this.mentionMenu.onDraftChange(this.model, this.model.draft, end); } })
                .onChange((value:string,preview?:PreviewText) => this.inputChanged(value,preview)).accessibilityDescription(tr('talk_field_accessibility_hint')).id('chat.input')
              // The native editor keeps its accessible hint and reading size. Its visible prompt uses the shell's single line.
              if (!this.model.draft) {
                if (this.inlinePastePromptOffer() !== null) {
                  ConversationComposerPasteSlot({
                    offer: this.inlinePastePromptOffer()!,
                    placeholder: this.composerPlaceholder(),
                    promptPoints: this.restingSize.promptPoints,
                    minActionHeight: this.composerActionSize(),
                    reduceMotion: this.environment.reduceMotion,
                    onPaste: (offer: InlinePasteOffer): void => { void this.executeInlinePaste(offer); }
                  })
                } else if (this.showsCollapsedHoldHint()) {
                  ComposerHoldHint({ queued: this.model.agentQueuesMessages(), pressed: this.fieldPressPressed, minHeight: this.expandedComposer() ? this.expandedFieldHeight() : Math.max(Tokens.touch, this.composerActionSize()) })
                } else {
                  Text(this.composerPlaceholder()).width('100%').maxLines(1)
                    .minFontSize(String(this.restingSize.promptPoints / 2) + 'vp').maxFontSize(String(this.restingSize.promptPoints) + 'vp')
                    .textOverflow({overflow:TextOverflow.Ellipsis}).fontColor(Colors.tertiary)
                    .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
                }
              }
            }.width('100%').constraintSize({minHeight:this.expandedComposer() ? this.composerActionSize() * (this.hasInlineDraftExpand() ? 48 : 44) / 44 : this.composerActionSize()})
              .padding(this.expandedComposer() ? {left:Tokens.inset, right:Tokens.inset + (this.hasInlineDraftExpand() ? this.restingSize.target : 0), top:Tokens.page} : 0)
            Stack().width('100%').height(this.expandedComposer() ? this.expandedFieldHeight() : Math.max(Tokens.touch, this.composerActionSize()))
              .constraintSize({ minHeight: Math.max(Tokens.touch, this.composerActionSize()) }).backgroundColor(Color.Transparent).zIndex(1)
              .hitTestBehavior(this.collapsedFieldHoldEnabled() || this.voiceHost.fieldHoldActive ? HitTestMode.Block : HitTestMode.None)
              .onTouch((event: TouchEvent) => this.handleCollapsedFieldTouch(event)).accessibilityLevel('no').id('chat.composer.hold_catcher')
            if (this.hasInlineDraftExpand()) {
              Stack() { this.inlineExpandButton() }
                .margin({ right: Tokens.fine, top: Tokens.fine }).zIndex(2)
            }
            if (!this.composerPinned('core/composer.model')) this.composerModeControl(false)
            if (this.composerMore('module/voice/dictation') && this.canShowDictation()) this.composerDictationControl(false)
          }.layoutWeight(1).constraintSize({minHeight:this.expandedComposer() ? this.restingSize.target : this.composerActionSize()}).bindSheet($$this.draftEditorOpen,this.draftPage(),
            {height:this.pageSheetHeight(),showClose:false,dragBar:false,backgroundColor:Colors.surface,keyboardAvoidMode:SheetKeyboardAvoidMode.RESIZE_ONLY,
              onAppear:() => { this.measurePageSheet(); this.focusDraftPage(); },onWillDismiss:(action:DismissSheetAction) => { this.finishPageInput(); action.dismiss(); },
              onDisappear:() => this.draftPageGone()})
            }
            if (!this.expandedComposer() && !this.voiceHost.talkMode && this.composerAvailable() && this.voiceHost.canStartVoiceInChat(this.model)) {
              ConversationVoiceStartButton({
                model: this.model,
                ink: this.toolInk(),
                actionSize: this.composerActionSize(),
                controlsActive: this.active && !this.draftEditorOpen && !this.sending,
                onStopEditing: () => {
                  this.clearFocusTimer();
                  this.inlineField.stopEditing();
                }
              })
            }
          }.width('100%').alignItems(VerticalAlign.Center)
        }.id(this.editorAnchorId)
          .onAreaChange((_old: Area, area: Area) => { this.editorLeft = Number(area.globalPosition.x); this.editorTop = Number(area.globalPosition.y); this.editorWidth = Number(area.width); this.editorHeight = Number(area.height); })
          .bindPopup(this.chooser.shown && this.chooser.session?.preserveInput === true, this.chooserPopupOptions())
        if (this.leftColumns() > 0) GridCol({ span: this.verticalActions() ? this.composerColumns() : this.leftColumns(), order: this.expandedComposer() ? this.verticalActions() ? 2 : 1 : 0 }) {
          Row({ space: this.expandedComposer() ? Tokens.fine : Tokens.gap }) {
            if (!this.orderedComposerTools.length) this.composerAttachmentLauncher()
            if (this.expandedComposer() && this.inlineKeyboardAction()) this.hideKeyboard(false)
          }.width('100%').padding({left:this.expandedComposer() ? Tokens.fine : 0}).constraintSize({ minHeight: this.composerActionSize() }).alignItems(VerticalAlign.Center)
        }
        if (this.expandedComposer() && !this.verticalActions() && !this.orderedComposerTools.length &&
          this.composerPinned('core/composer.model')) GridCol({ span: this.composerColumns() - this.leftColumns() - this.sendColumns(), order: 3 }) {
          Row() {
            this.composerModeControl(true)
          }.width('100%').constraintSize({ minHeight: this.composerActionSize() })
        }
        if (this.sendColumns() > 0 || this.verticalActions()) GridCol({ span: this.verticalActions() ? this.composerColumns() : this.sendColumns(), order: this.expandedComposer() ? this.verticalActions() ? 1 : 4 : 2 }) {
          Row({space:this.expandedComposer() ? Tokens.fine : 0}) {
          if (this.verticalActions() && !this.orderedComposerTools.length && this.composerPinned('core/composer.model')) this.composerModeControl(true)
          if (this.hasInlineDictation() && this.canShowDictation()) {
            this.composerDictationControl(true)
          }
          if (this.hasComposerAction()) Button({ type: ButtonType.Circle }) {
            this.composerRound(this.expandedComposer() ? this.composerActionSize() : 44, this.expandedComposer())
          }.accessibilityText(tr(this.primaryActionKey())).buttonStyle(ButtonStyleMode.TEXTUAL).padding(0)
            .width(this.expandedComposer() ? this.composerActionSize() : 44).height(this.expandedComposer() ? this.composerActionSize() : 44)
            .responseRegion(ButtonStyles.touchRegion(this.expandedComposer() ? this.composerActionSize() : 44))
            .backgroundColor(Color.Transparent)
            .enabled(this.primaryEnabled())
            .scale({ x: this.sendPressed ? 0.90 : 1, y: this.sendPressed ? 0.90 : 1 })
            .animation(Motion.release(this.environment.reduceMotion))
            .transition(Motion.fadeScale(this.environment.reduceMotion, 0.8))
            .onTouch((event: TouchEvent) => {
              if (event.type === TouchType.Down) this.sendPressed = true;
              else if (event.type === TouchType.Up || event.type === TouchType.Cancel) this.sendPressed = false;
            })
            .onClick(() => {
              if (!this.sendCurrent()) return;
              if (this.primaryStop()) { Haptics.warning(); this.model.stop(() => this.sendCurrent()); }
              else { Haptics.impactMedium(); this.sendDraft(); }
            }).id('chat.send')
          }.width('100%').height(this.composerActionSize()).alignItems(VerticalAlign.Center).justifyContent(FlexAlign.End)
            .padding({ right: this.expandedComposer() ? Tokens.fine : 0 })
        }
      }.width('100%').onAreaChange((_old: Area, area: Area) => { const width = Number(area.width); if (Number.isFinite(width) && width > 0) this.composerWidth = width; })
    }.padding(this.composerPadding()).backgroundColor(this.dropHighlighted ? Colors.selection : this.composerSurface())
      .backgroundBlurStyle(PhoneStyle.usesBlurMaterial(this.model.style === 'beautiful' ? 'beautiful' : Colors.styleID) && !this.legacyInterface ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .background(this.composerDualShadowUnderlay)
      .overlay(this.composerSpecularTopRim(), { align: Alignment.Top })
      .border({width:this.dropHighlighted ? 1.5 : this.restingComposer() ? String(this.restingStrokePx()) + 'px' : this.composerStroke,
        color:this.dropHighlighted ? Colors.link : this.composerRim(),radius:25}).borderRadius(25).width('100%').id('chat.composer')
      .allowDrop([
        uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
        uniformTypeDescriptor.UniformDataType.TEXT,
        uniformTypeDescriptor.UniformDataType.IMAGE,
        uniformTypeDescriptor.UniformDataType.FILE_URI
      ])
      .onDragEnter(() => { if (this.canAcceptDrop()) { this.dropHighlighted = true; Haptics.tick(); } })
      .onDragLeave(() => { this.dropHighlighted = false; })
      .onDrop((event: DragEvent) => { this.handleComposerDrop(event); })
      .animation(Motion.layout(this.environment.reduceMotion))
      .shadow(PhoneStyle.floatingElevation(this.environment.dark))
  }

  @Builder taskDock(horizontalInset: number = 0) {
    if (this.isAssistantConversationRow() && this.model.connected) {
          AssistantCards({ model: this.model, feed: this.feed, active: this.active && this.model.connected, onOpenResource: (row: ResourceRow) => this.onOpenResource(row), dockOnly: true, decisionPager:this.decisionPager, dockRoom:this.availableHeight, composerHeight:this.assistantFooterHeight, mainDockSpace:this.mainDockSpace(), onDockVisibility:(shown:boolean):void => { this.assistantDockVisible=shown; }, onOpenCard: (itemId: string, kind: string) => this.onOpenCard(itemId, kind), onOpenSession: (row: ResourceRow) => this.onOpenResource(row),
            onOpenTodo: (row: ResourceRow) => this.onOpenResource(row), onOpenInbox: (row: ResourceRow) => this.onOpenResource(row), onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager) })
            .width('100%').padding({ left: horizontalInset, right: horizontalInset })
    }
  }
  @Computed get pendingHost(): DecisionHost {
    return decisionHost(!!this.model.decision, this.viewingHistory, this.model.selected.kind === 'session');
  }
  @Builder blockingContent() {
    Column({ space: Tokens.gap }) {
      if (this.pendingHost === 'agent') {
        AgentPendingCards({ model: this.model, room: this.agentCardsRoom(), keyboard: this.environment.keyboardHeightPx > 0, shownSide: this.shownSideSession(),
          onCountHeight:(height:number) => { if (Math.abs(height-this.agentCountHeight)>.5) this.agentCountHeight=height; }, admission: () => this.sendCurrent(), onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager), onViewTerminal: () => this.onOpenTerminal() })
          .padding({ left: 12, right: 12 })
        if (this.viewingHistory) Column() { this.branchReadOnlyComposer() }.width('100%').padding(this.controlsPadding()).animation(Motion.keyboard(this.environment))
        else if (this.composerAvailable()) Column() { this.composer() }.width('100%').padding(this.controlsPadding()).animation(Motion.keyboard(this.environment))
          .onAreaChange((_old: Area, area: Area) => {
            const h = Number(area.height);
            if (Number.isFinite(h) && Math.abs(h - this.agentComposerHeight) > 0.5) this.agentComposerHeight = h;
          })
      } else {
        this.taskDock()
      }
      if (this.showContextMenu && !this.composerAvailable()) Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.ink) }
        .attributeModifier(ButtonStyles.quiet).width(Tokens.touch).height(Tokens.touch).padding(0).accessibilityText(tr('more')).onClick(() => { Haptics.tap(); this.openFallbackActions(); })
        .bindMenu(this.actionsVisible, this.actionsMenu, this.actionMenuOptions(this.actionsRequest)).id('chat.more.fallback')
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax, maxHeight: this.maxControlsHeight() })
      .padding(this.model.selected.kind === 'session' ? 0 : { left: Tokens.inset, right: Tokens.inset, bottom: Tokens.footer, top: Tokens.gap })
      .onAreaChange((_before: Area, area: Area) => {
        const height = Number(area.height);
        if (this.model.decision && Number.isFinite(height) && height > 0) {
          this.measuredDecision = this.model.decision.id;
          if (Math.abs(height - this.controlsHeight) > 1) this.controlsHeight = height;
        }
      })
  }
  @Builder interactionContent() {
    if (this.pendingHost !== 'none') this.blockingContent()
    else Scroll(this.controlsScroller) {
      Column({ space: Tokens.gap }) {
      if (this.showContextMenu && (this.model.decision || !this.model.canCompose())) Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.ink) }
        .attributeModifier(ButtonStyles.quiet).width(Tokens.touch).height(Tokens.touch).padding(0).accessibilityText(tr('more')).onClick(() => { Haptics.tap(); this.openFallbackActions(); })
        .bindMenu(this.actionsVisible, this.actionsMenu, this.actionMenuOptions(this.actionsRequest)).id('chat.more.fallback')
      if (!this.viewingHistory) this.taskDock()
      Column({ space: Tokens.gap }) {
        if (!this.viewingHistory && this.desktopWait && !this.desktopQuestionHere) {
          ConversationDesktopWaitCard({
            proposal: this.desktopProposal,
            handoffComputer: this.handoffComputer,
            onOpenComputer: (computer: ResourceRow): void => {
              if (this.admission() && this.desktopWait) this.onOpenComputer(computer);
            }
          })
        }
        if (!this.viewingHistory && (this.unifiedContextUsage !== null || !!this.contextWithoutWindow || (this.model.canCompose() && this.sessionIdentity.agent))) this.composerIdentity()
        if (this.viewingHistory) {
          this.branchReadOnlyComposer()
        } else if (this.model.canCompose() && !this.model.decision) {
          ConversationFallbackSlot({
            model: this.model,
            sessionData: this.currentSessionData as Object as Record<string, Object> | undefined,
            viewingHistory: this.viewingHistory,
            active: this.active && this.mounted
          })
          if (this.attachments.busy && !this.sending && (this.attachments.errorKey === 'chat_attachment_storage_unavailable' || this.model.error === 'cache_unavailable')) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => { this.attachmentKey = ''; this.syncAttachments(); })
          this.suggestionChipMenu()
          ConversationOfflineQueueHost({
            model: this.model,
            sending: this.sending,
            canStageDraft: this.canOfflineStageTextDraft()
          })
          if (!this.model.demo) ConversationCompactionPill({ model: this.model, active: this.active && this.mounted })
          if (!this.model.demo) BackgroundTasksBlockerBanner({ model: this.model, active: this.active && this.mounted })
          if (!this.model.demo) PromptCacheExpiryBanner({ model: this.model, sessionData: this.currentSessionData as Object as Record<string, Object> | undefined, catalogPrices: this.replyCostPrices, pricesRevision: this.replyCostPricesRevision, canCompact: this.sendCurrent() && this.model.canSend(), active: this.active && this.mounted, onCompact: async (): Promise<boolean> => await this.model.send(() => this.sendCurrent(), '/compact') })
          this.composer()
        } else if (!this.model.canSend() && !this.model.decision) {
          if (this.model.takeoverOffered()) Row({space:Tokens.gap}) {
            if (this.model.takeoverCanResume()) Button(tr('agent_resume_session')).attributeModifier(ButtonStyles.secondary).enabled(!this.takingOver)
              .onClick(() => { void this.takeOver(false); }).id('chat.takeover')
            Button(tr('agent_continue_session')).attributeModifier(ButtonStyles.quiet).enabled(!this.takingOver)
              .onClick(() => { void this.takeOver(true); }).id('chat.continue')
          }.width('100%').justifyContent(FlexAlign.Center)
          if (this.model.claudeTakeoverOffered()) {
            ConversationClaudeTakeoverPanel({
              model: this.model,
              takingOver: this.takingOver,
              onTakeOver: (): void => { void this.takeOverClaude(); },
              onForkFallback: (): void => { void this.forkClaudeFallback(); }
            })
          }
          if (this.model.canAttach()) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('attach_live')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('attach_live', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('attach_live')).bindTips(tr('attach_live')).onClick(() => this.model.attach(() => this.sendCurrent()))
          Text(this.model.agentInputNotice() ? this.agentNotice() : tr('read_only'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .padding(Tokens.page)
        }
      }.width('100%').onAreaChange((_before:Area,area:Area):void => {
        if (!this.isAssistantConversationRow()) return;
        const h=Number(area.height);if (h>0 && Math.abs(h-this.assistantFooterHeight)>0.5) this.assistantFooterHeight=h;
      })
      }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).padding(this.controlsPadding())
        .animation(Motion.keyboard(this.environment))
        .onAreaChange((_before: Area, area: Area): void => {
        const height = Number(area.height);
        if (Number.isFinite(height) && height > 0 && Math.abs(height - this.controlsHeight) > 1) {
          this.controlsHeight = height;
          this.revealOverflowingActions();
        }
      })
    }.width('100%').height('100%').enableScrollInteraction(!this.assistantDockVisible || this.controlsHeight>this.maxControlsHeight()+1)
      .onAreaChange(() => this.revealOverflowingActions())
  }

  @Builder askSideSheetBuilder() {
    AskOnSideSheetContent({ model: this.model, targetRow: this.model.selected, onCancel: () => { this.askSideOpen = false; },
      onCreated: (created: ResourceRow) => { this.askSideOpen = false; this.activeSideRow = created; this.activeSideTabId = sideQuestionTabsStore.rememberLiveTab(this.model, this.model.selected, created); this.sideSheetOpen = !this.usesSideSplitPane; } })
  }
  @Builder sideListSheetBuilder() {
    SideSessionsSheet({ sides: this.sideSessionsState, onClose: () => { this.sideListOpen = false; },
      onPick: (entry: SideSessionRow) => { this.pendingSideRow = entry.row; this.sideListOpen = false; } })
  }
  @Builder sideSessionPageBuilder() {
    Column() {
      SideQuestionTabsBar({ parentModel: this.model, parentRow: this.model.selected, sides: this.sideSessionsState, activeSideRow: this.activeSideRow, activeTabId: this.activeSideTabId,
        onSelectSide: (entry: ResourceRow) => { this.activeSideRow = entry; }, onClearSideRow: () => { this.activeSideRow = undefined; },
        onSelectTab: (tabId: string) => { this.activeSideTabId = tabId; if (!tabId || tabId.startsWith('draft:')) this.activeSideRow = undefined; },
        onPromoted: (promoted: ResourceRow) => { this.sideSheetOpen = false; this.activeSideRow = undefined; this.activeSideTabId = ''; this.onOpenResource(promoted); },
        onCloseAll: () => { this.sideSheetOpen = false; this.activeSideRow = undefined; this.activeSideTabId = ''; }, onLink: (address: string) => this.handleChatLink(address) })
      if (this.activeSideRow && !this.activeSideTabId.startsWith('draft:')) {
        SideSessionPage({ parentModel: this.model, parentRow: this.model.selected, sideRow: this.activeSideRow!, sides: this.sideSessionsState,
          splitMode: this.usesSideSplitPane, active: this.active && (this.sideSheetOpen || this.usesSideSplitPane),
          onSelectSide: (entry: ResourceRow) => { this.activeSideRow = entry; this.activeSideTabId = sideQuestionTabsStore.rememberLiveTab(this.model, this.model.selected, entry); },
          onSentToParent: () => { if (!this.usesSideSplitPane && this.environment.isCompactSlab) this.sideSheetOpen = false; },
          onInsertToMain: (text: string) => { if (!this.usesSideSplitPane) this.sideSheetOpen = false; this.insertTextIntoDraft(text); },
          onClose: () => { this.sideSheetOpen = false; this.activeSideRow = undefined; this.activeSideTabId = ''; }, onLink: (address: string) => this.onLink(address), onScopedLink: (address: string, manager: string) => this.forwardScopedLink(address, manager) }).layoutWeight(1)
      }
    }.width('100%').height('100%')
  }
  @Builder assistantModelPickerBuilder() {
    AssistantModelSheet({ model: this.model, conversationRow: this.model.selected, startOnSwitch: this.assistantModelSwitchMode, onClose: () => { this.assistantModelSheetOpen = false; } })
  }

  @Builder importantTurnsSheetContent() { ImportantTurnsSheet({ turns: this.highlightTurns, pending: this.highlightsStore.pending, jumpingTurnId: this.highlightsStore.jumpingTurnId, onSelectTurn: (turn: HighlightTurnItem) => this.jumpToImportantTurn(turn), onRequestPreview: (turn: HighlightTurnItem) => { if (this.model.timelineHighlights === true && turn.loadPreview && turn.seq > 0) this.highlightsStore.requestPreviewFor(this.model, () => this.active, () => this.mounted, turn.id, turn.seq); }, onClose: () => { this.importantTurnsOpen = false; } }) }

  @Builder replyCostSheetBuilder() {
    if (this.replyCostTarget && this.effectiveReplyUsage(this.replyCostTarget!)) {
      ReplyCostSheet({
        usage: this.effectiveReplyUsage(this.replyCostTarget!)!,
        isPersonaReply: this.isAssistantConversationRow(),
        fallbackModel: this.replyCostTarget!.replyModel,
        durationMs: this.replyCostTarget!.turnMilliseconds ?? 0,
        catalogPrices: this.replyCostPrices,
        pricesRevision: this.replyCostPricesRevision,
        onClose: (): void => {
          this.replyCostSheetOpen = false;
          this.replyCostTarget = undefined;
        }
      })
    }
  }

  build() {
    Column() {
      Row() {
        Column() {
          if (this.active && (this.model.selected.kind === 'session' || !this.sideSessionsState.isEmpty)) {
            SessionLinks({
              model: this.model,
              active: this.active,
              sides: this.sideSessionsState,
              onOpenSides: () => { this.sideListOpen = true; },
              navigate: (row: ResourceRow) => { if (this.sendCurrent()) this.onRelated(row, this.relatedReadingPosition()); }
            })
          }
          if (this.useNativeHover) {
            FoldSplitContainer({ primary: (): void => this.readingContent(), secondary: (): void => this.interactionContent(),
              expandedLayoutOptions: { verticalSplitRatio: this.ordinarySplitRatio() },
              foldedLayoutOptions: { verticalSplitRatio: this.ordinarySplitRatio() },
              hoverModeLayoutOptions: { showExtraRegion: false }, animationOptions: null,
              onHoverStatusChange: (status: HoverModeStatus): void => {
                hilog.info(0x0000, 'PersonaLayout', 'fold=%{public}d hover=%{public}s rotation=%{public}d window=%{public}d',
                  status.foldStatus, String(status.isHoverMode), status.appRotation, status.windowStatusType);
              } }).onAreaChange((_old: Area, area: Area): void => { const height = Number(area.height); if (Number.isFinite(height) && height > 0 && Math.abs(height - this.foldContainerHeight) > 0.1) this.foldContainerHeight = height; })
          } else {
            Column() { this.readingContent() }.width('100%').layoutWeight(1).clip(true)
            if (this.forwardState.isPicking(this.model)) PhoneChatPickBar({source:this.model,state:this.forwardState})
            else if (this.pendingHost !== 'none') this.blockingContent()
            else Column() { this.interactionContent() }.width('100%')
              .height(Math.max(1, Math.min(this.controlsHeight, this.maxControlsHeight())))
          }
        }.layoutWeight(1).height('100%')

        if (this.usesSideSplitPane && (this.activeSideRow || this.activeSideTabId)) {
          Column() {
            this.sideSessionPageBuilder()
          }
          .width('44%')
          .constraintSize({ minWidth: 320, maxWidth: 460 })
          .height('100%')
          .border({ width: { left: Tokens.divider }, color: Colors.divider })
          .id('chat.side.split_pane')
        }
      }.width('100%').layoutWeight(1)

      Column().width(0).height(0).bindSheet($$this.askSideOpen, this.askSideSheetBuilder(), {
        height: SheetSize.MEDIUM,
        detents: [SheetSize.MEDIUM, SheetSize.LARGE],
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY,
        onDisappear: () => { this.askSideOpen = false; }
      })
      Column().width(0).height(0).bindSheet($$this.sideListOpen, this.sideListSheetBuilder(), {
        height: SheetSize.MEDIUM,
        detents: [SheetSize.MEDIUM, SheetSize.LARGE],
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.sideListOpen = false;
          if (this.pendingSideRow) {
            const picked = this.pendingSideRow;
            this.pendingSideRow = undefined;
            this.activeSideRow = picked;
            this.activeSideTabId = sideQuestionTabsStore.rememberLiveTab(this.model, this.model.selected, picked);
            this.sideSheetOpen = !this.usesSideSplitPane;
          }
        }
      })
      Column().width(0).height(0).bindSheet($$this.sideSheetOpen, this.sideSessionPageBuilder(), {
        height: SheetSize.LARGE,
        detents: ['60%', SheetSize.LARGE],
        enableOutsideInteractive: true,
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => {
          this.sideSheetOpen = false;
          if (!this.usesSideSplitPane) { this.activeSideRow = undefined; this.activeSideTabId = ''; }
        }
      })
      Column().width(0).height(0).bindSheet($$this.assistantModelSheetOpen, this.assistantModelPickerBuilder(), {
        height: SheetSize.LARGE,
        detents: ['60%', SheetSize.LARGE],
        showClose: false,
        dragBar: true,
        backgroundColor: Colors.sheetBackground,
        onDisappear: () => { this.assistantModelSheetOpen = false; }
      })
      Column().width(0).height(0)
        .bindSheet($$this.attachmentSheet, this.attachmentContent(), { title: { title: tr(this.contextKind === 'knowledge' ? 'knowledge' : this.contextKind === 'todo' ? 'todos' : this.contextKind === 'inbox' ? 'inbox' : 'attach') }, height: SheetSize.LARGE, showClose: true, onAppear: () => { this.attachmentLayoutReady = true; this.measureAttachment(); }, onDisappear: () => this.attachmentLayoutReady = false })
      Column().width(0).height(0)
        .bindSheet($$this.reanswerOpen, this.reanswerSheetContent(), {
          title: { title: tr('delegate_change_answer') },
          height: SheetSize.LARGE,
          showClose: true,
          onDisappear: () => {
            if (!this.reanswerOpen) this.reanswerTarget = undefined;
          }
        })
      Column().width(0).height(0)
        .bindSheet($$this.docScannerSheet, this.docScannerContent(), { title: { title: tr('vision_scan_document') }, height: SheetSize.LARGE, showClose: true, onDisappear: () => { this.docScannerSheet = false; } })
      Column().width(0).height(0)
        .bindSheet($$this.branchPickerOpen, this.branchHistorySheetContent(), { height: SheetSize.MEDIUM, showClose: false, dragBar: true, backgroundColor: Colors.sheetBackground, onDisappear: () => { this.branchPickerOpen = false; this.branchPickerGroup = undefined; } })
      Column().width(0).height(0).bindSheet($$this.importantTurnsOpen, this.importantTurnsSheetContent(), { height: SheetSize.LARGE, detents: [SheetSize.MEDIUM, SheetSize.LARGE], preferType: this.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM, dragBar: true, showClose: false, backgroundColor: Colors.sheetBackground, onDisappear: (): void => { this.importantTurnsOpen = false; } })
      Column().width(0).height(0).bindSheet($$this.replyCostSheetOpen, this.replyCostSheetBuilder(), {
        height: SheetSize.MEDIUM,
        detents: [SheetSize.MEDIUM, SheetSize.LARGE],
        preferType: this.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onDisappear: (): void => {
          this.replyCostSheetOpen = false;
          this.replyCostTarget = undefined;
        }
      })
      Column().width(0).height(0).bindSheet($$this.turnReviewOpen, this.turnReviewSheetContent(), {
        height: SheetSize.LARGE,
        preferType: this.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM,
        dragBar: true,
        showClose: false,
        backgroundColor: Colors.sheetBackground,
        onDisappear: (): void => {
          this.turnReviewOpen = false;
          this.turnReviewTargetPath = '';
        }
      })
    }.width('100%').height('100%')
      .onTouch((event: TouchEvent): void => { this.observePointerSource(event.source, event.sourceTool); })
      .onMouse((event: MouseEvent): void => { if (event.source === SourceType.Mouse) this.observePointerSource(SourceType.Mouse); })
      .backgroundColor(this.legacyInterface || Colors.stylePage ? Colors.canvas : this.environment.dark ? Color.Black : Color.White)
      .expandSafeArea([SafeAreaType.SYSTEM], [SafeAreaEdge.BOTTOM])
      .onAreaChange((_before: Area, area: Area): void => {
      const height = Number(area.height);
      const width = Number(area.width);
      this.contentTop = Number(area.globalPosition.y);
      if (Number.isFinite(width) && width > 0 && Math.abs(width - this.availableWidth) > 1) this.availableWidth = width;
      if (Number.isFinite(height) && height > 0 && Math.abs(height - this.availableHeight) > 1) this.availableHeight = height;
    })
  }
}

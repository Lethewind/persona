import { ConversationDecisionDock, ConversationInteractionDock } from './ConversationDecisionDock';
import { ConversationDecisionDockModel, type DockWindowRect } from '../models/ConversationDecisionDockModel';
import { ConversationMessages } from '../models/ConversationMessages';
import { ConversationMessageRow, ConversationMessageBubble, ConversationReplyAttribution } from './ConversationMessageRow';
import { ConversationStreamOverlay, ConversationLatestOverlay, ConversationStreamActivity } from './ConversationStreamOverlay';
import { ConversationTranscriptList } from './ConversationTranscriptList';
import { ConversationFrame, ConversationLine, ConversationTranscriptReading } from '../models/ConversationTranscriptReading';
import { ComposerAttachmentChoiceList, ComposerAttachmentChoicesMenu, ComposerAttachmentLauncher,
  ComposerChoice, composerAttachmentChoices, ComposerPinnedTools, separateReferenceChoices } from './ConversationComposerTools';
import type { ComposerAttachmentSurface } from './ConversationComposerTools';
import { ConversationMessageFooter, ReplyTranslationMenuOptions, translationActionLabel } from './ConversationMessageFooter';
import type { MessageActionChoice } from './ConversationMessageFooter';
import { uniformTypeDescriptor } from '@kit.ArkData';
import { PhoneComposerGlow } from './PhoneComposerGlow';
import { PhoneChatForward } from '../models/PhoneChatForward';
import { PhoneChatPickBar, PhoneChatForwardTray } from './PhoneChatForward';
import { SessionComposerModeChip } from './SessionComposerModeChip';
import { PhoneMessageLift, PhoneMessageLiftHost, PhoneLiftPresentation } from './PhoneMessageLift';
import { MessageLiftFrame } from '../core/MessageLift';
import { AssistantWelcome } from './AssistantWelcome';
import { agentBrand, agentBrandColor } from '../design/AgentBrand';
import { composerModelVariant } from '../core/ConversationPlacements';
import { decisionHost, ShellPlacements } from '../core/ShellHosts';
import type { DecisionHost } from '../core/ShellHosts';
import { nativeActionOrder } from '../core/UIPlacementProjection';
import type { NativePlacementActions, UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { SavedPromptShortcuts } from './SavedPromptShortcuts';
import { messageSentTime } from '../core/ConversationMetadata';
import { IconActions } from '../design/IconActions';
import { UIContext, UIObserver, SymbolGlyphModifier, FoldSplitContainer, HoverModeStatus, window, promptAction } from '@kit.ArkUI';
import { ComposerOverlayWorkspace, ComposerOverlaySession } from '../models/ComposerOverlayWorkspace';
import type { ComposerPopupLayout } from '../core/ComposerPopupLayout';
import { util } from '@kit.ArkTS';
import type { AgentReadingHeader } from '../models/AgentReadingHeader';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { DeviceLook, deviceLook } from '../models/DeviceLook';
import type { JsonObject, ToolTurnProjection } from '../core/Domain';
import { SessionLinks } from './SessionLinks';
import { pasteboard } from '@kit.BasicServicesKit';
import { SessionRevision, SessionRevisionOutcome } from '../models/SessionRevision';
import type { SessionRevisionRestore } from '../core/SessionRevision';
import { blockReasonToStringKey } from '../core/RewindEdit';
import type { BranchGroupMeta, RewindEligibility } from '../core/RewindEdit';
import { ConversationRevisionLease } from '../core/ConversationRevisionLease';
import type { MentionRowItem } from '../core/MentionMenu';
import { MentionDraftChips } from './MentionReferences';
import { MentionMenuOverlay } from './MentionMenuOverlay';
import { ContextUsagePill, contextLocations } from './ContextUsageGauge';
import type { ContextLine } from './ContextUsageGauge';
import { InPlaceEditBubble } from './InPlaceEditBubble';
import { BranchHistorySheet, BranchSwitcherPill, HistoryBranchBanner, HistoryReadOnlyComposer } from './BranchHistoryViews';
import { ConversationPhotoViewer } from './ConversationPhotoViewer';
import { ImageAnnotationEditor } from './ImageAnnotationEditor';
import { buildDemoAnnotationSamplePng } from '../core/ImageAnnotation';
import { attachmentFileName } from '../core/MessageImageGallery';
import type { LoadedMessageImage, ConversationPhotoRequest } from '../core/MessageImageGallery';
import { ReplyTranslationEntry } from '../models/ReplyTranslationStore';
import { AssistantCards } from './AssistantCards';
import { canDirectSendSuggestion, ComposerSuggestionChip } from '../core/NextSuggestions';
import { DecisionPager } from '../models/DecisionPager';
import { QuestionWorkspace, QuestionSheet } from '../models/QuestionWorkspace';
import { InteractionDecisionForm } from './InteractionDecisionForm';
import { ConversationQuestionCard } from './QuestionContextCard';
import { ReanswerSession } from '../models/InteractionHistory';
import { ReanswerSheet } from './DelegateViews';
import type { DelegatedAnswer } from '../core/DelegateDecisions';
import { AssistantFeedModel } from '../models/AssistantFeed';
import { ChatAttachments, ChatAttachment } from '../models/ChatAttachments';
import { AttachmentStrip } from './AttachmentStrip';
import { TimelinePositionIndex } from '../core/ConversationTimeline';
import { ClientModel } from '../models/ClientModel';
import { ChatMessage, Decision, ResourceRow, Wire } from '../models/Wire';
import { EngineStretchesLoader } from '../models/EngineStretches';
import { SideSessionRow, SideSessionsState, collectSidesForTarget, resolveChatEntityNavigation, sideQuestionTabsStore } from '../models/SideSessions';
import { ComposerQuoteBarRow, SideQuestionTabsBar } from './SideQuestionTabs';
import { pointerAllowsFocusRestore } from '../core/SideChat';
import type { PointerInputSource, SideQuestionQuote } from '../core/SideChat';
import { shouldUseSideSplitPane } from '../core/SideFold';
import { isAssistantConversation, pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { EngineSwitchDivider } from './ModelChangeDivider';
import { AskOnSideSheetContent, SideSessionPage, SideSessionsSheet } from './SideSessionsViews';
import { AssistantModelSheet } from './AssistantModelSheet';
import { Disclosure, DisclosureChevron } from './Disclosure';
import { InlinePasteOffer } from '../core/ComposerPastePrompt';
import { ReplyCostSheet } from './ReplyCostSheet';
import { ConversationComposerPasteSlot } from './ConversationComposerPasteSlot';
import { ConversationSpaceCategoriesStrip } from './ConversationSpaceCategoriesStrip';
import { ConversationDesktopWaitCard } from './ConversationDesktopWaitCard';
import { ConversationDocScannerSheet } from './ConversationDocScannerSheet';
import { ConversationArchivedBanner } from './ConversationArchivedBanner';
import { ConversationAsideProvenanceBanner } from './ConversationAsideProvenanceBanner';
import { BackgroundTasksBlockerBanner, ConversationFallbackSlot, PromptCacheExpiryBanner } from './ConversationFallbackSlot';
import { CardReplyAttachedList } from './CardReplyNote';
import { isHandoverTaskFeedItem } from '../core/PinnedProgressModel';
import type { CardReplyPlacementItem, CardReplyPlacementPlan } from '../core/CardReplyPlace';
import { ConversationCompactionPill } from './ConversationCompactionPill';
import { Tokens } from '../design/Tokens';
import { CraftDualShadowUnderlay, CraftSpecularTopRim, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Colors } from '../design/Colors';
import { SlashCommandChoice, SlashContext } from '../core/SlashCommands';
import { Symbols } from '../design/Symbols';
import { ButtonStyles } from '../design/Controls';
import { nativeSheetInset } from '../platform/NativeInsets';
import { ContextPicker } from './ContextPicker';
import type { RelatedReadingPosition } from '../core/ConversationReading';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { Haptics } from '../platform/Haptics';
import { CollaborationRoleRow, ChildSessionCard } from './WorkflowSubagentCards';
import { ChildCard } from '../core/ChildCards';
import { buildSubagentPayload } from '../core/WorkflowCards';
import type { SubagentItem, WorkflowAgent, WorkflowRun } from '../core/WorkflowCards';
import { hidesBotmuxSentinel } from '../core/BotmuxPresentation';
import { canReviewTurnChanges, routeTurnReview } from '../core/TurnChanges';
import type { TurnChangedFile, TurnChangeSet } from '../core/WorkPresentation';
import { buildEdgeScrubMarks } from '../core/EdgeScrub';
import type { EdgeScrubMark, EdgeScrubSourceLine } from '../core/EdgeScrub';
import { ImportantTurnsSheet } from './ImportantTurnsSheet';
import type { HighlightTurnItem } from '../core/TimelineHighlights';
import { TimelineHighlightsStore, type HighlightJumpHost } from '../models/TimelineHighlightsStore';
import { RelayDelivery, relayDeliveryKey } from '../models/RelayDelivery';
import { hasVisibleComposerQueue } from '../core/ComposerQueue';
import { ComposerTopStrip, showRelayNotice } from './ComposerTopStrip';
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
import { ReplyTokenUsage, collectReplyModelCatalogIds } from '../core/ChatDiagnostics';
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
struct MessageTimeTarget {
  @Param timeHint: string = '';
  @Event onTime: () => void = (): void => {};
  @BuilderParam content: () => void;
  build() {
    if (this.timeHint) {
      Column() { this.content() }.onClick((): void => this.onTime()).accessibilityDescription(this.timeHint)
    } else { this.content() }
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
      const idx = this.messages.lineIndexCache.get(this.lines, this.messages.linesPosVersion, 'message', nav.itemId);
      void this.highlightsStore.jumpToTurn(this.jumpHost(), nav.itemId, idx, idx >= 0 ? (this.lines[idx].message?.at || 0) : 0);
      return;
    }
    if (nav.action === 'open_resource' && nav.row) { this.onOpenResource(nav.row); return; }
    if (this.onScopedLink) this.onScopedLink(address, manager || this.model.selected.manager || this.model.profile.manager); else this.onLink(address);
  }
  @Event onRelated: (row: ResourceRow, anchor?: RelatedReadingPosition) => void = () => {};
  @Event takeReturnAnchor: () => RelatedReadingPosition | undefined = () => undefined;
  @Event onOpenResource: (row: ResourceRow) => void = () => {};
  @Local feed: AssistantFeedModel = new AssistantFeedModel();
  @Local look: DeviceLook = deviceLook;
  @Local attachments: ChatAttachments = new ChatAttachments();
  @Local takingOver: boolean = false;
  @Local private dropHighlighted: boolean = false;
  @Local private droppedRefChips: CrossPaneDropPayload[] = [];
  private droppedRefSnippets: Map<string, string> = new Map();
  private droppedChipsTargetKey: string = '';
  @Local private voiceHost: ConversationVoiceCoordinator = new ConversationVoiceCoordinator();
  @Local private fieldPressPressed: boolean = false;
  private fieldHoldCtrl: CollapsedFieldHoldController = new CollapsedFieldHoldController();
  @Local private handPref: NativeHandPreference = nativeHandPreference;
  @Local private readAloud: NativeReadAloudController = nativeReadAloud;
  @Local private docScannerSheet: boolean = false;
  private docScannerOwner: ClientModel | undefined = undefined;
  private docScannerGeneration: number = 0;
  private docScannerScope: string = '';
  private docScannerTarget: string = '';
  private harmonyShareProviderId: string = 'conversation:' + util.generateRandomUUID();
  @Local revisions: SessionRevision = new SessionRevision();
  @Local private branchPickerOpen: boolean = false;
  @Local private branchPickerGroup: BranchGroupMeta | undefined = undefined;
  private mounted: boolean = false;
  @Local private messages: ConversationMessages = new ConversationMessages({
    model: (): ClientModel => this.model,
    feed: (): AssistantFeedModel => this.feed,
    active: (): boolean => this.active,
    mounted: (): boolean => this.mounted,
    reading: (): ConversationTranscriptReading => this.reading,
    environment: (): NativeEnvironment => this.environment,
    availableWidth: (): number => this.dock.availableWidth,
    revisions: (): SessionRevision => this.revisions,
    engineStretches: (): EngineStretchesLoader => this.engineStretches,
    dismissedNextStep: (): string => this.dock.dismissedNextStep,
    look: (): DeviceLook => this.look,
    starred: (): StarredStore => this.starred,
    readAloud: (): NativeReadAloudController => this.readAloud,
    getUIContext: (): UIContext | undefined => { try { return this.getUIContext(); } catch (_) { return undefined; } },
    isAssistantConversationRow: (): boolean => this.isAssistantConversationRow(),
    workflowsForWork: (work: ToolTurnProjection): WorkflowRun[] => this.workflowsForWork(work),
    subagentsForWork: (work: ToolTurnProjection): SubagentItem[] => this.subagentsForWork(work),
    activityFeed: (visibleFeed: Record<string, Object>[], directStartIds: Set<string>): Record<string, Object>[] =>
      visibleFeed.filter((item: Record<string, Object>): boolean =>
        Wire.text(item, 'kind') !== 'task' || isHandoverTaskFeedItem(item) || directStartIds.has(Wire.text(item, 'id'))),
    displayLines: (styled: ConversationLine[]): ConversationLine[] =>
      styled.filter((line: ConversationLine) => !this.cardReplyPlan.hiddenUserIds.has(line.message?.id || ''))
  });
  @Local private dock: ConversationDecisionDockModel = new ConversationDecisionDockModel({
    messages: (): ConversationMessages => this.messages,
    attachments: (): ChatAttachments => this.attachments,
    chooser: (): ComposerOverlayWorkspace => this.chooser,
    inlineField: (): TextAreaController => this.inlineField,
    pageField: (): TextAreaController => this.pageField,
    actionsVisible: (): boolean => this.actionsVisible,
    showContextMenu: (): boolean => this.showContextMenu,
    attachmentSheet: (): boolean => this.attachmentSheet,
    orderedComposerTools: (): string[] => this.orderedComposerTools,
    getUIContext: (): UIContext | undefined => { try { return this.getUIContext(); } catch (_) { return undefined; } },
    windowRect: (name: string): DockWindowRect | undefined => {
      try {
        const owner = window.findWindow(name), rect = owner.getWindowProperties().windowRect;
        return { width: rect.width, height: rect.height, top: rect.top, fullScreen: owner.getWindowStatus() === window.WindowStatusType.FULL_SCREEN };
      } catch (_) { return undefined; }
    },
    stopEditor: (): void => this.stopField(this.editorController),
    closeAttachmentSheet: (): void => { this.attachmentSheet = false; },
    retireAnnotation: (): void => this.retireAnnotation(),
    editAttachmentImage: (id: string): void => this.editAttachmentImage(id),
    notifyOverflow: (key: string): void => {
      try { this.getUIContext().getPromptAction().showToast({ message: tr(key) }); } catch (_) { /* Detached after send. */ }
    },
    composerPinned: (id: string): boolean => this.composerPinned(id),
    tryHandleSlashSubmit: (draft: string): boolean => this.tryHandleSlashSubmit(draft),
    admission: (): boolean => this.admission(),
    talkMode: (): boolean => this.voiceHost.talkMode,
    shouldAutoRestoreFocus: (): boolean => this.shouldAutoRestoreFocus()
  });
  private get cardReplyPlan(): CardReplyPlacementPlan { return this.messages.cardReplyPlan; }
  private get lines(): ConversationLine[] { return this.messages.lines; }
  private get viewingHistory(): boolean { return this.messages.viewingHistory; }
  private get currentSessionData(): JsonObject | undefined { return this.messages.currentSessionData; }
  private syncTimeline(): void { this.messages.syncTimeline(); }
  private photoDialog: promptAction.DialogController | undefined;
  private annotationDialog: promptAction.DialogController | undefined;
  private annotationDialogId: number = -1;
  private annotationUiContext: UIContext | undefined = undefined;
  @Local photoOpen: boolean = false;
  private feedKey: string = '';
  private feedTimer: number = -1;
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
  @Local private turnReviewOpen: boolean = false;
  @Local private turnReviewChanges: TurnChangeSet | undefined = undefined;
  @Local private turnReviewTargetPath: string = '';
  private ownedLift: PhoneLiftPresentation | undefined;
  @Local liftOpen: boolean = false;
  @Local liftMessage: ChatMessage | undefined;
  @Local liftFrame: MessageLiftFrame | undefined;
  @Local liftSelectOnOpen: boolean = false;
  private liftGeneration: number = -1;
  private liftScope: string = '';
  @Monitor('searchHitId','decisionTool') requestedHitChanged(): void {
    this.reading.searchedHit = ''; this.reading.seekingHit = ''; this.reading.failedHit = '';
    this.reading.clearSearchHighlight(); this.reading.scheduleReading();
  }
  private resetReadingUI(position: RelatedReadingPosition | undefined, epoch: number, key: string): void {
    this.voiceHost?.reset();
    this.messages.documents.clear();
    this.messages.openProcesses = position?.openProcesses || [];
    this.messages.expanded = position?.expandedTools || [];
    this.messages.closedSoloGroups = position?.closedSoloGroups || [];
    this.messages.hiddenProcessAnchors.clear();
    this.retirePhoto();
    this.messages.timeMessageId = '';
    this.branchPickerOpen = false;
    this.branchPickerGroup = undefined;
    this.dock.mentionMenu?.close();
    this.dock.restoreNextStep(epoch, key);
  }
  @Monitor('model.chatHistoryLoading') chatHistoryLoaded(): void {
    if (!this.model.chatHistoryLoading) this.reading.restoreRelationAnchor();
  }
  private relatedReadingPosition(): RelatedReadingPosition | undefined {
    const anchor = this.atEnd ? undefined : this.reading.visibleReadingAnchor();
    if (!anchor) return undefined;
    return {id:anchor.id, offset:anchor.offset, atEnd:anchor.atEnd, openProcesses:this.messages.openProcesses.slice(),
      expandedTools:this.messages.expanded.slice(), closedSoloGroups:this.messages.closedSoloGroups.slice()};
  }
  private retryReading(): void { this.reading.retryReading(); }
  private selectReadingText(line: string, selected: boolean): void {
    if (selected) this.reading.selectedReadingLine = line;
    else if (this.reading.selectedReadingLine === line) this.reading.selectedReadingLine = '';
    if (this.readingHeader && this.headerOwner) this.readingOverlayChanged();
  }
  private canReflowManualHistory(): boolean {
    return this.mounted && this.active && this.admission() && this.model.selected.kind === 'session' && this.model.isForegroundChat() &&
      this.reading.manuallyReading && !!this.reading.lastManualAnchor && this.jumpAvailable && !this.atEnd && !this.reading.scrollingByHand && !this.reading.readingRestoring && !this.readingLoading &&
      !this.searchPresented && !this.searchHitId && !this.reading.seekingHit && !this.reading.highlightedLine && this.decisionTool === undefined &&
      !this.reading.selectedReadingLine && !this.reading.readingMenuLine && !this.dock.fieldFocused && !this.dock.draftEditorOpen &&
      this.dock.selectionStart === this.dock.selectionEnd && !this.environment.keyboardHeightPx && !this.model.draftLoading && !this.model.draft &&
      !this.model.sourceContext && !this.attachments.attachments.length && !this.attachmentSheet && !this.chooser.session && !this.actionsVisible;
  }
  @Monitor('environment.fontScale') readingTextSizeChanged(change: IMonitor): void {
    const size = change.value<number>('environment.fontScale');
    if (size) this.reading.reflowReadingSize(size.before, size.now);
  }
  @Local private reading: ConversationTranscriptReading = new ConversationTranscriptReading({
    model: (): ClientModel => this.model,
    feed: (): AssistantFeedModel => this.feed,
    feedKey: (): string => this.feedKey,
    active: (): boolean => this.active,
    mounted: (): boolean => this.mounted,
    environment: (): NativeEnvironment => this.environment,
    lines: (): ConversationLine[] => this.lines,
    linesPosVersion: (): number => this.messages.linesPosVersion,
    lineIndexCache: (): TimelinePositionIndex => this.messages.lineIndexCache,
    hiddenProcessAnchors: (): Map<string, string> => this.messages.hiddenProcessAnchors,
    readingHeader: (): AgentReadingHeader | undefined => this.readingHeader,
    headerOwner: (): string => this.headerOwner,
    searchHitId: (): string => this.searchHitId,
    decisionTool: (): string | undefined => this.decisionTool,
    fieldFocused: (): boolean => this.dock.fieldFocused,
    draftEditorOpen: (): boolean => this.dock.draftEditorOpen,
    searchPresented: (): boolean => this.searchPresented,
    actionsVisible: (): boolean => this.actionsVisible,
    photoOpen: (): boolean => this.photoOpen,
    availableWidth: (): number => this.dock.availableWidth,
    assistantDockVisible: (): boolean => this.dock.assistantDockVisible,
    latestDiameter: (): number => this.latestDiameter,
    getUIContext: (): UIContext => this.getUIContext(),
    showWelcome: (): boolean => this.messages.showWelcome(),
    admission: (): boolean => this.admission(),
    canReflowManualHistory: (): boolean => this.canReflowManualHistory(),
    syncTimeline: (): void => this.syncTimeline(),
    takeReturnAnchor: (): RelatedReadingPosition | undefined => this.takeReturnAnchor(),
    resetReadingUI: (position: RelatedReadingPosition | undefined, epoch: number, key: string): void => this.resetReadingUI(position, epoch, key),
    stopEditing: (): void => this.stopField(this.inlineField)
  });
  @Computed get atEnd(): boolean { return this.reading.atEnd; }
  @Computed get unseenLatest(): boolean { return this.reading.unseenLatest; }
  @Computed get jumpAvailable(): boolean { return this.reading.jumpAvailable; }
  @Computed get readingFailed(): boolean { return this.reading.readingFailed; }
  @Computed get readingLoading(): boolean { return this.reading.readingLoading; }
  @Computed get earlierFailed(): boolean { return this.reading.earlierFailed; }
  private loadEarlier(): void { void this.reading.loadEarlier(); }
  private historyLabel(): string { return this.reading.historyLabel(); }
  @Local private latestPressed: boolean = false;
  @Local private sendPressed: boolean = false;
  @Monitor('environment.keyboardHeightPx')
  private keyboardHeightChanged(): void { this.reading.keyboardHeightChanged(); }
  private smoothJumpToLatest(): void {
    Haptics.tap();
    this.reading.jumpToLatest();
  }
  @Monitor('questions.shown','attachmentSheet','dock.draftEditorOpen','dock.modeMenuOpen','searchPresented','dock.fieldFocused','headerOwner')
  readingOverlayChanged():void {
    this.readingHeader?.overlay(this.headerOwner,'chat-editor',this.questions.shown || this.attachmentSheet || this.dock.draftEditorOpen ||
      this.dock.modeMenuOpen || this.searchPresented || this.dock.fieldFocused || !!this.reading.selectedReadingLine);
  }
  @Local environment: NativeEnvironment = nativeEnvironment;
  // Keep native input, IME composition and transcript nodes stable for this view.
  // Re-entering the conversation may sample a newly available native capability.
  private useNativeHover: boolean = nativeEnvironment.nativeHoverAvailable;
  private controlsScroller: Scroller = new Scroller();
  private inlineField: TextAreaController = new TextAreaController();
  private stopField(field: TextAreaController): void {
    try { field.stopEditing(); } catch (_) { /* Detached. */ }
  }
  private inlineLayoutObserver?: UIObserver;
  private readonly readInlineLayout = (): void => {
    if (!this.dock.fieldFocused || this.dock.draftEditorOpen || !this.active) return;
    let count: number;
    try { count = this.inlineField.getTextContentLineCount(); } catch (_) { return; }
    if (Number.isFinite(count) && count >= 0) {
      const lines = Math.max(1, Math.min(7, count));
      if (lines !== this.dock.inlineDraftLines) this.dock.inlineDraftLines = lines;
    }
  };
  private focusInlineEditor(): void {
    this.dock.fieldFocused = true;
    if (!this.inlineLayoutObserver) {
      // Nested conversation pages share the accessibility id. Read only this focused
      // controller after the window's layout; never select a text field by that shared id.
      try {
        const observer = this.getUIContext().getUIObserver();
        observer.on('didLayout', this.readInlineLayout);
        this.inlineLayoutObserver = observer;
      } catch (_) { /* Detached before layout. */ }
    }
    this.readInlineLayout();
  }
  private releaseInlineLayout(): void {
    try { this.inlineLayoutObserver?.off('didLayout', this.readInlineLayout); } catch (_) { /* Detached. */ }
    this.inlineLayoutObserver = undefined;
  }
  private pageField: TextAreaController = new TextAreaController();
  private editorController: TextAreaController = new TextAreaController();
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
  private editorAnchorId: string = 'chat.editor.' + util.generateRandomUUID();
  @Local attachmentSheet: boolean = false;
  @Local contextKind: string = '';
  @Local attachmentInset: number = 0;
  private attachmentNodeId: string = 'chat.attachment.' + util.generateRandomUUID();
  private attachmentLayoutReady: boolean = false;
  @Computed get floatsDraftHeader(): boolean { return this.dock.floatsDraftHeader; }
  private announcedFloatingHeader: boolean = false;
  @Monitor('floatsDraftHeader') publishDraftHeader(): void {
    const next = this.floatsDraftHeader;
    if (next !== this.announcedFloatingHeader) { this.announcedFloatingHeader = next; this.onLongDraftHeader(next); }
  }
  @Computed get stopActionVisible(): boolean { return this.active && this.dock.primaryStop(); }
  @Monitor('stopActionVisible')
  primaryStopChanged(): void { this.onPrimaryStop(this.stopActionVisible); }
  private revealOverflowingActions(): void {
    // A long attachment error or a short split window can be taller than even a one-line editor.
    if (this.active && this.dock.fieldFocused && !this.dock.draftEditorOpen && this.environment.keyboardHeightPx > 0 &&
      this.dock.controlsHeight > this.dock.maxControlsHeight() + 1) this.controlsScroller.scrollEdge(Edge.Bottom);
  }
  private measureAttachment(): void {
    if (!this.attachmentLayoutReady) return;
    try {
      const inset = nativeSheetInset(this.getUIContext(), this.attachmentNodeId, this.environment.safeBottomPx);
      if (Math.abs(inset - this.attachmentInset) > 0.1) this.attachmentInset = inset;
    } catch (_) { /* Detached before layout. */ }
  }
  @Monitor('environment.safeBottomPx') safeBottomChanged(): void { this.measureAttachment(); this.measureQuestion(); this.measurePageSheet(); }
  private async selectContext(row: ResourceRow): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (this.dock.sending || !this.attachmentSheet || !this.active) return;
    this.dock.sending = true;
    try {
      if (await this.model.addDraftContext(row, target, generation, scope) && this.active && this.model.owns(generation, scope) && this.model.target() === target) this.attachmentSheet = false;
    } finally { this.dock.sending = false; }
  }
  private chooserLayout(): ComposerPopupLayout {
    const heights = this.chooser.session?.kind === 'actions' ?
      sessionActionsChooserHeights(this.chooserHeights, this.sessionReviewMenu, this.model, this.environment.fontScale) :
      (this.chooserHeights.length ? this.chooserHeights : [Tokens.input]);
    return this.dock.chooserLayout(heights);
  }
  private preserveInput(event: ClickEvent): boolean { return this.dock.fieldFocused && event.source === SourceType.TouchScreen; }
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
    const identity = this.dock.sessionIdentity;
    return this.model.selected.kind === 'session' && !!(identity.model || identity.effort || identity.speed ||
      this.model.features.includes('engine_switch') || this.model.features.includes('launcher_switch'));
  }
  private assignChooser(session: ComposerOverlaySession, surface: ComposerAttachmentSurface = 'tools'): void {
    this.chooserItems = session.kind === 'attachments' ?
      composerAttachmentChoices(session, surface, this.composerPlacements,
        this.composerMore('core/composer.model') && this.composerModelAvailable(),
        this.composerMore('core/composer.expand') && this.dock.offersDraftEditor(), this.canShowDictation()) :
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
    if (!this.composerAvailable() || this.dock.sending || this.attachments.busy || this.model.draftLoading) return;
    this.actionIntent = undefined;
    this.attachmentContinuation = undefined;
    this.contextKind = ''; this.attachmentSheet = false;
    const session = this.chooser.open(this.model, this.active, 'attachments', 0, preserveInput);
    if (session) this.assignChooser(session, surface);
  }
  private requestComposerActions(preserveInput: boolean): void {
    if (!this.composerAvailable() || !this.showContextMenu || this.nativeChooser('actions')) return;
    this.actionIntent = new ComposerActionIntent(this.dock.composerOwnerKey(), preserveInput, this.actionsRequest);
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
      if (intent && intent.owner === this.dock.composerOwnerKey() && this.actionsVisible) this.onHideActions(this.actionsRequest);
      return;
    }
    if (!this.showContextMenu) {
      const previous = this.chooser.session, intent = this.actionIntent; this.actionIntent = undefined;
      if (previous?.kind === 'actions') { this.chooser.retire(); this.onHideActions(previous.request); }
      if (intent && intent.owner === this.dock.composerOwnerKey() && this.actionsVisible) this.onHideActions(this.actionsRequest);
    }
    this.chooser.sync(this.model, true);
    const current = this.chooser.session;
    if (current?.kind === 'actions' && (!this.actionsVisible || current.request !== this.actionsRequest)) this.closeChooser(current);
    const intent = this.actionIntent;
    if (!intent) return;
    if (!this.actionsVisible || intent.owner !== this.dock.composerOwnerKey()) { this.actionIntent = undefined; return; }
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
      if (finished && continuation.owner === this.dock.composerOwnerKey() && this.composerMore('core/composer.open-attachments')) {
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
    if (choice.key === 'open-attachments') this.attachmentContinuation = { session, owner: this.dock.composerOwnerKey() };
    this.closeChooser(session);
    if (choice.key === 'actions') this.requestComposerActions(session.preserveInput);
    else if (choice.key === 'ask_side') { this.askSideOpen = true; }
    else if (choice.key === 'photos') this.attachments.choosePhotos();
    else if (choice.key === 'files') this.attachments.chooseFiles();
    else if (choice.key === 'demo_annotate') { this.openDemoAnnotateEditor(); }
    else if (choice.key === 'mention') { this.dock.triggerMentionInput(separateReferenceChoices(this.composerPlacements) ? ['roles', 'directions', 'workspaces'] : undefined); }
    else if (choice.key === 'core/composer.reference-file') this.dock.triggerMentionInput(['files']);
    else if (choice.key === 'core/composer.reference-session') this.dock.triggerMentionInput(['sessions']);
    else if (choice.key === 'core/composer.model') this.modeMenuRequest++;
    else if (choice.key === 'module/voice/dictation') this.dictationRequest++;
    else if (choice.key === 'core/composer.expand') this.dock.expandDraftEditor();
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

  @Monitor('model.messages', 'model.transcriptHistoryReady', 'model.tailBranches') messagesChanged(): void {
    this.syncRevision(); this.refreshFeed();
    if (this.reading.userScrolling && !this.atEnd && this.active && this.model.selected.kind === 'session' &&
      this.reading.lastVisibleIndex < this.reading.readingPrefix() + this.lines.length - 1) {
      this.reading.timelinePending = true;
      return;
    }
    this.syncTimeline(); this.reading.timelinePositionChanged();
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
    return (!!this.activeSideRow || !!this.activeSideTabId) && shouldUseSideSplitPane(this.environment.foldPosture, this.dock.availableWidth || this.environment.windowWidthVp);
  }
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
    this.dock.requestFocusSafely('chat.composer.mode');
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
      slashContext: (): SlashContext => this.dock.slashContext(),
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
        this.dock.requestFocusSafely('chat.composer.mode');
      }
    }, draftText);
  }
  @Monitor('feed.items', 'feed.plans', 'feed.hasLoaded', 'feed.feedUnavailable', 'feed.views', 'feed.viewBlocks', 'feed.todos') feedChanged(): void { this.syncTimeline(); this.reading.timelinePositionChanged(); }
  @Monitor('active', 'model', 'model.profile', 'model.selected', 'model.connected') feedContextChanged(): void {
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
      this.reading.syncReading();
      if (this.model.selected.kind === 'session') {
        this.engineStretches?.sync(this.model, this.model.selected);
      } else {
        this.engineStretches?.dispose();
      }
      if (typeof this.consumeSideLanding === 'function') this.consumeSideLanding();
    } else {
      this.reading.readingMotion++; this.reading.readingEpoch++; this.reading.readingKey = '';
      this.activeSideRow = undefined;
      this.activeSideTabId = '';
      this.pendingSideRow = undefined;
      this.askSideOpen = false;
      this.sideListOpen = false;
      this.sideSheetOpen = false;
      this.assistantModelSheetOpen = false;
      if (this.reading.resumeHistory) this.reading.releaseHistoryRendering();
    }
    this.syncFeed(); this.dock.syncAttachments(); this.syncRevision();
  }
  @Monitor('active', 'model.selected', 'model.connected') harmonyShareContextChanged(): void {
    this.syncHarmonyShare();
    if (this.docScannerSheet && (!this.active || this.model !== this.docScannerOwner ||
      this.model.connectionGeneration() !== this.docScannerGeneration ||
      this.model.scope() !== this.docScannerScope || this.model.target() !== this.docScannerTarget)) {
      this.docScannerSheet = false;
    }
  }
  @Monitor('model.decision') decisionChanged(): void { this.dock.measuredDecision = ''; this.refreshFeed(); this.reading.scheduleReading(); }
  @Monitor('active', 'model.selected', 'model.profile', 'model.connected', 'model.personaQuestions')
  questionsContextChanged(): void {
    if (this.reanswerOpen && (!this.active || !this.reanswerTarget?.matches(this.model))) this.reanswerOpen = false;
    if (this.liftOpen && !this.currentLift()) this.closeOwnedLift();
    this.questions.sync(this.model, this.active);
  }
  @Monitor('model.personaQuestions') personaQuestionsChanged(): void {
    this.syncTimeline(); this.refreshFeed();
    this.reading.timelinePositionChanged();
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
  @Monitor('active', 'model.selected', 'model.profile', 'model.connected', 'model.decision')
  draftEditorContextChanged(): void { this.dock.draftEditorContextChanged(); }
  private expandedComposer(): boolean { return this.dock.expandedComposer(); }
  private composerAvailable(): boolean { return this.dock.composerAvailable(); }
  private sendCurrent(): boolean { return this.dock.sendCurrent(); }
  private syncRevision(): void {
    this.starred.configure(this.model);
    this.dock.mentionMenu.syncOwner(this.model, this.active && this.composerAvailable() && !this.dock.draftEditorOpen);
    this.messages.syncRevision();
  }
  @Monitor('model.collaborationRolesEnabled', 'model.collaborationRoleCatalog', 'model.collaborationRoleLoading', 'model.viewerRole',
    'model.sidebarConfig', 'model.conversations', 'model.sessions', 'model.directorySessions')
  collaborationMentionsChanged(): void {
    this.dock.mentionMenu.syncRoleCandidates();
  }
  private canStarMessage(message: ChatMessage): boolean { return this.messages.canStarMessage(message); }
  private messageEligibility(message: ChatMessage): RewindEligibility { return this.messages.messageEligibility(message); }
  private translationEntry(message: ChatMessage): ReplyTranslationEntry | undefined { return this.messages.translationEntry(message); }
  private offersInlineTranslateButton(message: ChatMessage): boolean { return this.messages.offersInlineTranslateButton(message); }
  private isTranslationCandidate(message: ChatMessage): boolean { return this.messages.isTranslationCandidate(message); }
  private effectiveReplyUsage(message: ChatMessage): ReplyTokenUsage | null { return this.messages.effectiveReplyUsage(message); }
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
    this.messages.revisionResult = '';
    this.messages.revisionCacheError = '';
    if (this.revisions.beginEdit(message.itemId, message.text)) {
      this.getUIContext().postFrameCallback(new ConversationFrame(() => {
        if (this.active && this.revisions.editState === 'editing') {
          this.dock.requestFocusSafely('chat.inline_edit.input');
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
          if (this.active && this.admission()) this.dock.requestFocusSafely('chat.input');
        }));
      },
      (): void => { this.messages.revisionCacheError = 'cache_unavailable'; }
    );
  }
  private openForkConfirmation(message: ChatMessage): void {
    const lease = this.messages.takeRevisionMenuLease(message);
    if (lease) this.confirmFork(message, lease);
  }
  private openRewindConfirmation(message: ChatMessage, restore: SessionRevisionRestore): void {
    const lease = this.messages.takeRevisionMenuLease(message);
    if (lease) this.confirmRewind(message, restore, lease);
  }
  private confirmFork(message: ChatMessage, lease: ConversationRevisionLease): void {
    const id = lease.itemId, fingerprint = lease.fingerprint;
    if (!this.messages.revisionLeaseCurrent(lease, message) || !this.revisions.canFork(id)) return;
    this.getUIContext().showAlertDialog({ title: tr('branch_chat'), message: this.model.selected.title + '\n' + this.model.machineName(this.model.selected.machine),
      primaryButton: { value: tr('cancel'), action: () => {} }, secondaryButton: { value: tr('branch_chat'), action: () => {
        if (!this.messages.revisionLeaseCurrent(lease, message) || !this.revisions.canFork(id)) return;
        this.revisions.fork(id, fingerprint).then((row: ResourceRow | undefined) => {
          if (row && this.messages.revisionOwnerCurrent(lease, message)) this.onOpenResource(row);
        });
      } } });
  }
  private confirmRewind(message: ChatMessage, restore: SessionRevisionRestore, lease: ConversationRevisionLease): void {
    runConversationConfirmRewind({
      uiContext: this.getUIContext(),
      model: this.model,
      revisions: this.revisions,
      isAssistantConversationRow: (): boolean => this.isAssistantConversationRow(),
      revisionLeaseCurrent: (l: ConversationRevisionLease, m: ChatMessage): boolean => this.messages.revisionLeaseCurrent(l, m),
      clearRevisionNotices: (): void => { this.messages.revisionResult = ''; this.messages.revisionCacheError = ''; },
      onRewindFinished: (outcome: SessionRevisionOutcome, l: ConversationRevisionLease, m: ChatMessage): Promise<void> =>
        this.rewindFinished(outcome, l, m)
    }, message, restore, lease);
  }
  private async rewindFinished(outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage): Promise<void> {
    if (!this.messages.revisionOwnerCurrent(lease, message) || outcome.state !== 'done') return;
    this.messages.revisionResult = outcome.codeRestored ? 'rewind_code_done' : 'rewind_chat_done';
    if (!outcome.inputCleared) this.messages.revisionResult = 'rewind_input_kept';
    else if (outcome.canFillDraft) {
      await this.messages.restoreRevisionDraft(outcome, lease, message);
      if (this.messages.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch((): void => {});
      return;
    }
    else if (outcome.draftUnchanged && outcome.prompt) {
      this.getUIContext().showAlertDialog({ title: tr('restore_draft'), message: tr('replace_draft'), primaryButton: { value: tr('cancel'), action: () => {
        if (this.messages.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch((): void => {});
      } }, secondaryButton: { value: tr('confirm'), action: () => {
        void this.messages.finishRewindDraftConfirmation(outcome, lease, message);
      } } });
      return;
    }
    if (this.messages.revisionOwnerCurrent(lease, message)) this.model.loadChat(this.model.selected).catch((): void => {});
  }
  private async copyMessage(message: ChatMessage, text?: string): Promise<void> {
    if (message.ownerTarget !== this.model.target()) return;
    const payload = text !== undefined ? text : this.messages.copyTextForMessage(message);
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    try { await pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, payload)); }
    catch (_) { if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'failed'; }
  }
  private messageMenuBuilder(entry: RepeatItem<ConversationLine>): CustomBuilder {
    return (): void => { const message = entry.item.message; if (message) this.messageMenu(message, entry); };
  }
  @Monitor('model', 'model.connected', 'model.features', 'model.starredRevision') syncStarredScope(): void {
    this.starred.configure(this.model);
  }
  private async toggleMessageStar(message: ChatMessage): Promise<void> {
    if (!this.canStarMessage(message)) return;
    const source = this.messages.starSourceFor(message);
    if (!source) return;
    await runConversationToggleMessageStar(this.model, this.starred, source, message, this.dock.composerAgentName());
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
          id, label: tr(this.messages.isMessageStarred(message) ? 'unstar_message' : 'star_message'),
          symbol: this.messages.isMessageStarred(message) ? $r('sys.symbol.star_fill') : $r('sys.symbol.star'),
          enabled: !this.messages.isStarPending(message),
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
    if (pinned && (id === 'core/message.fork' || id.startsWith('core/message.rewind-'))) this.messages.captureRevisionMenuLease(message);
    switch (id) {
      case 'core/message.copy': void this.copyMessage(message); break;
      case 'core/message.use-as-context': void this.model.useMessageContext(message); break;
      case 'core/message.ask-on-side':
        this.openSelectionSideQuestion(this.messages.copyTextForMessage(message), message.role === 'user' ? tr('chat_lift_me') :
          (this.model.selected.title || this.dock.composerAgentName()), message.itemId || message.id); break;
      case 'core/message.send-to-main': this.quoteSideReply(message); break;
      case 'read-aloud': this.readMessageAloud(message); break;
      case 'core/message.translate': this.messages.toggleMessageTranslation(message); break;
      case 'core/message.turn-usage': this.openReplyCost(message); break;
      case 'core/message.edit': this.startInPlaceEdit(message); break;
      case 'core/message.star': void this.toggleMessageStar(message); break;
      case 'core/message.fork': this.openForkConfirmation(message); break;
      case 'core/message.rewind-conversation': this.openRewindConfirmation(message, 'conversation'); break;
      case 'core/message.rewind-code': this.openRewindConfirmation(message, 'code_and_conversation'); break;
      case 'core/message.quote': this.dock.quoteSelectionFromMessage(message, this.messages.copyTextForMessage(message)); break;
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
    void this.model.quoteSideReplyToParent(parent, this.model.selected, this.messages.copyTextForMessage(message))
      .then((ok: boolean) => {
        if (ok) this.getUIContext().getPromptAction().showToast({ message: tr('side_sent_to_parent') });
        else if (this.model.error) this.getUIContext().getPromptAction().showToast({ message: tr(this.model.error) });
      }).catch(() => {});
  }
  private readMessageAloud(message: ChatMessage): void {
    const id = message.itemId || message.id;
    if (this.readAloud.active && this.readAloud.activeArticleId === id) void this.readAloud.stop();
    else void this.messages.readAloudText(message.text, this.model.selected.title || tr('persona'), id);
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
            ReplyTranslationMenuOptions(this.translationEntry(message)!, this.messages.isReadingTranslation(message),
              (): void => this.messages.readAloudTranslation(message))
          }
        }
      }, (id: string) => id)
    }.onAppear((): void => this.messages.captureRevisionMenuLease(message))
  }
  @Monitor('model.sessions') sessionReportChanged(): void {
    if (JSON.stringify(this.currentSessionData?.plan ?? null) !== this.messages.shownPlanReport) this.syncTimeline();
  }
  @Monitor('messages.expanded', 'messages.closedSoloGroups') expandedWorkChanged(): void {
    if (this.mounted) this.syncTimeline();
  }
  @LocalBuilder processHeader(entry: RepeatItem<ConversationLine>) {
    Button({type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL}) {
      Row({space:5}) {
        DisclosureChevron({ open: this.messages.openProcesses.includes(entry.item.processReply!.itemId), tint: Colors.activity, chevronSize: '12vp' })
        Text(this.messages.processLabel(entry.item.processReply!)).fontSize(Tokens.progressBody).minFontScale(Tokens.typeMinScaleFor(Tokens.progressBody)).maxFontScale(Tokens.interfaceScaleFor(Tokens.progressBody)).fontColor(Colors.activity).fontWeight(FontWeight.Normal)
      }.constraintSize({minHeight:Tokens.touch}).width('100%').justifyContent(FlexAlign.Start)
    }.width('100%').height('auto').padding(0).backgroundColor(Color.Transparent)
      .responseRegion(ButtonStyles.touchRegion(Tokens.touch))
      .accessibilityText(this.messages.processLabel(entry.item.processReply!)).accessibilityStateDescription(tr(this.messages.openProcesses.includes(entry.item.processReply!.itemId) ? 'work_expanded' : 'work_collapsed'))
      .onClick((): void => this.messages.toggleProcess(entry.item.processReply!)).id('chat.turn.process.' + entry.item.processReply!.itemId)
  }
  @Monitor('model.memoryTrimGeneration') onMemoryTrim(): void { this.model.trimDocumentCache(this.messages.documents, this.environment.activePaneCount, this.active); }
  aboutToAppear(): void {
    this.mounted = true;
    this.dock.attach();
    this.onLongDraftHeader(this.floatsDraftHeader);
    this.questions.sync(this.model, this.active); this.chooser.sync(this.model, this.active);
    this.reading.syncReading(); this.syncFeed(); this.dock.syncAttachments(); this.syncRevision(); this.syncTimeline(); this.primaryStopChanged();
    this.syncHarmonyShare();
    this.messages.syncWork();
    this.highlightsStore.refresh(this.model, () => this.active, () => this.mounted, false);
  }
  aboutToDisappear(): void {
    this.highlightsStore.dispose();
    this.relayDelivery.invalidate();
    this.reanswerOpen = false;
    this.dock.setComposerTextInputFocus(false, false);
    this.dock.setComposerTextInputFocus(true, false);
    this.dock.clipboardOffer.setInlineComposerFocus(false);
    this.fieldHoldCtrl.cancel((p: boolean) => { this.fieldPressPressed = p; }, this.voiceHost.fieldHoldCatcher, this.fieldHoldCallbacks(), false);
    this.voiceHost.cancelFieldHold();
    this.releaseInlineLayout();
    this.mounted = false; if (this.reading.resumeHistory) this.reading.releaseHistoryRendering();
    this.reading.inspectionRevision++; this.reading.inspectingWork = false;
    this.messages.retireWork();
    this.closeOwnedLift();
    this.dock.clearFocusTimer();
    this.reading.seekingHit = ''; this.reading.clearSearchHighlight();
    this.docScannerSheet = false;
    nativeHarmonyShare.unregister(this.harmonyShareProviderId);
    this.questions.retire(); this.actionIntent = undefined; this.chooser.retire();
    this.onLongDraftHeader(false);
    this.retirePhoto();
    this.retireAnnotation();
    this.onPrimaryStop(false); this.reading.saveReading(); this.reading.readingKey = ''; this.reading.readingEpoch++;
    this.model.pauseTranscriptAutoRetry();
    if (this.feedTimer !== -1) clearTimeout(this.feedTimer); this.feedTimer = -1; this.feed.close(); this.feedKey = '';
    this.dock.closeAttachments(); this.messages.retireRevision();
  }
  @Monitor('model', 'model.selected', 'model.profile', 'model.connected') workContextChanged(): void {
    if (this.mounted) {
      this.messages.syncWork();
    }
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
  private editReceivedImage(image: LoadedMessageImage): void {
    if (!this.active || this.dock.sending || image.target !== this.model.target()) return;
    if (!this.model.demo && this.dock.attachmentKey !== image.target) return;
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
  private async createTodoFromSelection(selectedText: string): Promise<void> {
    await runConversationCreateTodoFromSelection(this.model, selectedText);
  }
  private async runComposerOcr(): Promise<void> {
    const owner = this.model;
    await runConversationOcr(
      owner,
      (generation: number, scope: string, target: string): boolean => this.mounted && this.active && this.model === owner &&
        owner.owns(generation, scope) && owner.target() === target,
      (text: string): void => this.dock.insertTextIntoDraft(text)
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
    return this.dock.availableWidth > 0 && this.dock.availableWidth < 600 && !this.useNativeHover &&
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
    this.liftFrame={left:left,top:top,width:Math.min(width+16,this.dock.availableWidth-left-4),height:height+24,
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
    model.quoteMessageContext(message,message.role==='user' ? tr('chat_lift_me') : this.dock.composerAgentName(),text).then((stored:boolean): void => {
      if (!stored || !this.active || this.model!==model || !model.owns(generation,scope) || model.target()!==message.ownerTarget || !model.sourceContext) return;
      this.getUIContext().postFrameCallback(new ConversationFrame((): void => {
        if (this.active && this.admission() && model.owns(generation,scope) && model.target()===message.ownerTarget &&
          this.shouldAutoRestoreFocus())
          this.dock.requestFocusSafely('chat.input');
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
      PhoneMessageLift({text:this.messages.copyTextForMessage(this.liftMessage!),own:this.liftMessage!.role==='user',frame:this.liftFrame!,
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
  @Computed get canReviewTurnChanges(): boolean {
    return canReviewTurnChanges(this.model.features, this.messages.markdownWorkspace);
  }
  private workflowsForWork(work: ToolTurnProjection): WorkflowRun[] {
    const toolIds = new Set<string>();
    for (const step of work.inspectionSteps) {
      if (step.kind === 'tool') {
        const tid = step.use.tool_use_id || step.use.toolUseId || step.id;
        if (tid) toolIds.add(tid);
      }
    }
    const matched = this.messages.sessionWorkflows.filter((run: WorkflowRun): boolean => !!run.tool_use_id && toolIds.has(run.tool_use_id));
    if (matched.length > 0) return matched;
    if (work.latestExchange) {
      return this.messages.sessionWorkflows.filter((run: WorkflowRun): boolean => !run.tool_use_id && run.running);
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
    return this.messages.sessionSubagents.filter((sub: SubagentItem): boolean => !!sub.tool_use_id && toolIds.has(sub.tool_use_id));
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
    const matchedSub = this.messages.sessionSubagents.find((s: SubagentItem): boolean => s.session_id === sessionId || s.id === sessionId);
    const matchedWf = this.messages.sessionWorkflows.flatMap((w: WorkflowRun): readonly WorkflowAgent[] => w.agents)
      .find((a: WorkflowAgent): boolean => a.session_id === sessionId || a.id === sessionId);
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
    const action = routeTurnReview(file.path, this.canReviewTurnChanges, this.messages.markdownWorkspace);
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
        cwd: this.messages.markdownWorkspace,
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
    if (this.unseenLatest) { this.reading.atEnd = false; }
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
    if (!this.active || this.dock.sending || !this.model.isChat()) return;
    this.dock.syncAttachments();
    if (!this.model.demo || !this.dock.attachmentKey) return;
    const sample = buildDemoAnnotationSamplePng();
    const buf = new ArrayBuffer(sample.byteLength);
    new Uint8Array(buf).set(sample);
    this.openAnnotationEditor(buf, 'image/png', 'demo-sample.png', undefined);
  }
  private editAttachmentImage(id: string): void {
    if (!this.active || this.dock.sending || this.attachments.busy) return;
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
  private get timeMessageId(): string { return this.messages.timeMessageId; }
  @Builder messageTime(entry: RepeatItem<ConversationLine>) {
    // Key just the timestamp presentation. Events always resolve the current recycled item.
    ForEach([entry.item.message!], (message: ChatMessage): void => {
      if (this.timeMessageId === message.id) {
        Text(messageSentTime(message.at, this.messages.displayLanguage())).fontSize(Tokens.toolMeta).minFontScale(Tokens.typeMinScaleFor(Tokens.toolMeta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolMeta)).fontColor(Colors.secondary)
          .textAlign(TextAlign.End).margin({ right:Tokens.fine }).onClick((): void => this.messages.toggleMessageTime(entry.item.message!))
          .accessibilityDescription(this.messages.timeHint(entry.item.message!)).id('chat.sentTime.' + message.id)
      } else if (!message.text) {
        Button({ type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL }) {
          SymbolGlyph($r('sys.symbol.clock')).fontSize(String(Tokens.meta) + 'vp').fontColor([Colors.secondary])
        }.width(Tokens.touch).height(28).padding(0).backgroundColor(Color.Transparent)
          .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
          .accessibilityText(this.messages.timeHint(entry.item.message!)).onClick((): void => this.messages.toggleMessageTime(entry.item.message!)).id('chat.attachmentTime.' + message.id)
      }
    }, (message: ChatMessage): string => message.id + ':' + message.at + ':' + (message.text ? '1' : '0'))
  }
  @LocalBuilder messageRow(entry: RepeatItem<ConversationLine>) {
    ConversationMessageRow({
      messages: this.messages, line: entry.item, inlineEdit: this.inlineEditBubble,
      showPhoto: (request: ConversationPhotoRequest): void => this.showPhoto(request),
      editReceivedImage: (image: LoadedMessageImage): void => this.editReceivedImage(image),
      onOpenFile: (path: string): void => this.onOpenFile(path),
      handleChatLink: (address: string): void => this.handleChatLink(address),
      onLink: (address: string): void => this.onLink(address),
      onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
      createTodoFromSelection: (text: string): Promise<void> => this.createTodoFromSelection(text),
      insertTextIntoDraft: (text: string): void => this.dock.insertTextIntoDraft(text),
      quoteTextFromImage: (text: string): void => this.dock.quoteTextFromImage(text),
      onForwardOrigin: (row: ResourceRow, item: string): void => this.onForwardOrigin(row, item),
      openSubagentSession: (session: string): void => this.openSubagentSession(session),
      handleTurnReview: (changes: TurnChangeSet): void => this.handleTurnReview(changes),
      handleTurnReviewFile: (file: TurnChangedFile, changes: TurnChangeSet): void => this.handleTurnReviewFile(file, changes),
      jumpToCardLine: (lineId: string): void => this.jumpToCardLine(lineId),
      sendCurrent: (): boolean => this.sendCurrent()
    })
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
          onAppear: (): void => { this.reading.readingMenuLine=entry.item.id; },
          onDisappear: (): void => { if (this.reading.readingMenuLine===entry.item.id) this.reading.readingMenuLine=''; }})
    }
  }
  private jumpToCardLine(lineId: string): void {
    const idx = this.messages.lineIndexCache.get(this.lines, this.messages.linesPosVersion, 'line', lineId);
    if (idx >= 0) { this.reading.atEnd = false; try { this.reading.scroller.scrollToIndex(this.reading.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.CENTER); } catch (_) {} }
  }
  private openReplyCost(message: ChatMessage): void {
    const usage = this.effectiveReplyUsage(message);
    if (!usage) return;
    Haptics.tap();
    this.replyCostTarget = message;
    this.replyCostSheetOpen = true;
    const ids = collectReplyModelCatalogIds(usage, message.replyModel);
    if (ids.length > 0 && this.model.connected && !this.model.demo) void this.messages.fetchCatalogPrices(ids);
  }

  @LocalBuilder transcriptNoticeSlot() {
    if ((this.feed.error && this.feed.error !== this.model.error) || this.readingFailed) {
      TranscriptNotice({
        error: this.feed.error !== this.model.error ? this.feed.error : '',
        refresh: (): Promise<void> => this.feed.refresh(),
        retryReading: (): void => this.retryReading()
      })
    }
  }
  @LocalBuilder transcriptWelcomeSlot() {
    AssistantWelcome({ model: this.model, canAsk: this.dock.welcomeCanAsk(), onPlace: (name: string): void => this.onPlace(name),
      onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
      onFocusComposer: (): void => this.dock.requestFocusSafely('chat.input'),
      onAsk: (prompt: string): void => {
        if (this.sendCurrent() && this.dock.welcomeCanAsk()) { this.model.updateDraft(prompt); this.dock.sendDraft(); }
      } })
  }
  // The history and header slots retain their registered conversation-tools container names.
  @LocalBuilder transcriptList() {
    if (this.model.hasMoreMessages || this.feed.nextCursor) Row() {
      if (!this.viewingHistory) Button({ type:ButtonType.Normal, buttonStyle:ButtonStyleMode.TEXTUAL }) {
        Row({space:4}) {
          if (this.readingLoading && this.model.connected) LoadingProgress().width(Tokens.symbol).height(Tokens.symbol).color(Colors.activity)
          else SymbolGlyph(this.earlierFailed ? IconActions.symbol('retry') : Symbols.up).fontSize('12vp').fontColor([Colors.activity])
          Text(tr(this.historyLabel())).fontSize(Tokens.toolLabel).minFontScale(Tokens.typeMinScaleFor(Tokens.toolLabel)).maxFontScale(Tokens.interfaceScaleFor(Tokens.toolLabel)).fontColor(Colors.activity)
            .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.width('100%').constraintSize({ minHeight: 44 }).padding({left:8,right:8}).backgroundColor(Color.Transparent).enabled(this.model.connected)
        .accessibilityText(tr(this.historyLabel())).onClick((): void => this.loadEarlier()).id('chat.history.more')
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
      .onClick((): void => { void this.engineStretches.loadOlder(this.model, this.model.selected); })
      .id('chat.engine.earlier_more')
    }.width('100%').justifyContent(FlexAlign.Center)
  }
  @Builder readingPane() {
    ConversationTranscriptList({
      model: this.model, feed: this.feed, reading: this.reading, lines: this.lines,
      environment: this.environment, active: this.active,
      viewingHistory: this.viewingHistory, legacyInterface: this.legacyInterface, photoOpen: this.photoOpen,
      revisions: this.revisions, tailDisclosure: this.messages.tailDisclosure,
      firstUnreadLineId: this.messages.firstUnreadLineId,
      sessionIssue: this.messages.sessionIssue, issueEchoId: this.messages.issueEchoId,
      handPref: this.handPref, edgeScrubMarks: this.edgeScrubMarks,
      readingHeader: this.readingHeader, headerOwner: this.headerOwner,
      onOpenCard: (itemId: string, kind: string): void => this.onOpenCard(itemId, kind),
      onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
      onLink: (address: string): void => this.onLink(address),
      forwardScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager),
      showWelcome: (): boolean => this.messages.showWelcome(),
      isCodexWaiting: (): boolean => this.messages.isCodexWaiting(),
      codexWaitingComputer: (): string => this.messages.codexWaitingComputer(),
      selectedNextStep: (message: ChatMessage): string => this.dock.selectedNextStep(message),
      canSendNextStep: (): boolean => this.dock.canSendNextStep(),
      useNextStep: (message: ChatMessage, label: string): Promise<void> => this.dock.useNextStep(message, label),
      dismissNextStep: (message: ChatMessage): void => this.dock.dismissNextStep(message),
      cardReplyAttached: (lineId: string): readonly CardReplyPlacementItem[] => this.messages.cardReplyAttached(lineId),
      jumpToEdgeMark: (mark: EdgeScrubMark): void => this.jumpToEdgeMark(mark),
      onPreviewMark: (mark: EdgeScrubMark): void => {
        if (this.model.timelineHighlights === true && mark.loadPreview && mark.itemId && mark.seq) {
          this.highlightsStore.requestPreviewFor(this.model, (): boolean => this.active, (): boolean => this.mounted, mark.itemId, mark.seq);
        }
      },
      onPickBranch: (): void => { this.branchPickerGroup = undefined; this.branchPickerOpen = true; },
      onReanswer: (answer: DelegatedAnswer): void => { this.reanswerTarget = new ReanswerSession(this.model, answer); this.reanswerOpen = true; },
      notice: this.transcriptNoticeSlot,
      welcome: this.transcriptWelcomeSlot,
      history: this.transcriptList,
      latest: this.readingLatestSlot,
      unreadSeparatorRow: (): void => this.unreadSeparatorRow(),
      message: (entry: RepeatItem<ConversationLine>): void => this.message(entry),
      questionCard: (entry: RepeatItem<ConversationLine>): void => this.questionCard(entry),
      workBody: this.messageRow,
      processHeader: this.processHeader
    }).layoutWeight(1).width('100%')
      .bindSheet(this.questions.shown, this.questionContent(), {
        title: { title: tr('interaction_question_reopen') }, height: SheetSize.LARGE,
        keyboardAvoidMode: SheetKeyboardAvoidMode.RESIZE_ONLY, showClose: true,
        onWillAppear: (): void => { this.presentedQuestion = this.questions.beginPresentation(); },
        onAppear: (): void => { this.questionLayoutReady = true; this.measureQuestion(); },
        onWillDismiss: (action: DismissSheetAction): void => this.questions.dismiss(this.presentedQuestion, (): void => action.dismiss()),
        onDisappear: (): void => {
          this.questionLayoutReady = false;
          this.questions.endPresentation(this.presentedQuestion);
          this.presentedQuestion = undefined;
        }
      })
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
          this.reading.atEnd = false;
          this.reading.scroller.scrollToIndex(this.reading.readingPrefix() + idx, !this.environment.reduceMotion, ScrollAlign.START);
          if (this.model.timelineHighlights === true) {
            this.reading.clearSearchHighlight(); this.reading.highlightedLine = lineId;
            this.reading.searchHighlightTimer = setTimeout((): void => { this.reading.highlightedLine = ''; this.reading.searchHighlightTimer = -1; }, 2200);
          }
        } catch (_) {}
      })) };
  }
  private jumpToEdgeMark(mark: EdgeScrubMark): void { void this.highlightsStore.jumpToTurn(this.jumpHost(), mark.itemId || mark.id, mark.lineIndex, mark.seq || 0); }
  private jumpToImportantTurn(turn: HighlightTurnItem): void { this.importantTurnsOpen = false; void this.highlightsStore.jumpToTurn(this.jumpHost(), turn.id, turn.lineIndex ?? -1, turn.seq); }

  @LocalBuilder inlineEditBubble() {
    InPlaceEditBubble({ revisions: this.revisions, noticeText: this.messages.inlineEditNoticeText(),
      maxBubbleWidth: Math.max(Tokens.touch, Math.min(this.dock.availableWidth, Tokens.readingMax) - Tokens.page * 2),
      inputId: 'chat.inline_edit.input', cancelId: 'chat.inline_edit.cancel', sendId: 'chat.inline_edit.send',
      onSubmit: (): void => { void this.messages.submitInPlaceEdit(); } })
  }
  @Builder branchSwitcherPill(entry: RepeatItem<ConversationLine>) {
    BranchSwitcherPill({ itemId: entry.item.message!.itemId || entry.item.message!.id, switcher: this.messages.switcherForMessage(entry.item.message!)!, loading: this.revisions.branchLoading,
      showPicker: (this.revisions.branchGroupFor(entry.item.message!.itemId || entry.item.message!.id)?.versions.length ?? 0) > 1,
      onStep: (groupId: string, delta: -1 | 1): void => { void this.revisions.stepBranch(groupId, delta); },
      onOpenPicker: (): void => { const g = this.revisions.branchGroupFor(entry.item.message!.itemId || entry.item.message!.id); if (g && g.versions.length > 1) { this.branchPickerGroup = g; this.branchPickerOpen = true; } } })
  }
  @Builder branchHistoryBanner() {
    HistoryBranchBanner({ viewingHistory: this.viewingHistory, banner: this.messages.branchBanner, branchLoading: this.revisions.branchLoading,
      branchError: this.revisions.branchError, branchPartial: this.messages.branchPartial, archivedNoticeCurrent: this.revisions.archivedNoticeCurrent,
      archivedNoticeTotal: this.revisions.archivedNoticeTotal, bannerId: 'chat.branch.banner', returnId: 'chat.branch.return',
      onRetry: () => { void this.revisions.retrySelectedBranch(); }, onReturn: () => this.revisions.returnToCurrentBranch() })
  }
  @LocalBuilder branchReadOnlyComposer() {
    HistoryReadOnlyComposer({ surfaceFill: this.composerSurface(), rimColor: this.composerRim(), onReturn: () => this.revisions.returnToCurrentBranch() })
  }
  @Builder branchHistorySheetContent() {
    BranchHistorySheet({ revisions: this.revisions, group: this.branchPickerGroup, tailBranches: this.model.tailBranches,
      onClose: () => { this.branchPickerOpen = false; this.branchPickerGroup = undefined; } })
  }

  @Builder messageBody(entry: RepeatItem<ConversationLine>) {
    Column({ space: Tokens.gap }) {
      this.messageRow(entry)
      if (entry.item.message!.role === 'live_activity') {
        ConversationStreamActivity({ line: entry.item, fontScale: this.environment.fontScale })
      } else if (this.messages.showsBubble(entry.item.message!)) {
        MessageTimeTarget({ timeHint: this.messages.timeHint(entry.item.message!), onTime: (): void => this.messages.toggleMessageTime(entry.item.message!) }) {
          ConversationMessageBubble({
            messages: this.messages, line: entry.item,
            showPhoto: (request: ConversationPhotoRequest): void => this.showPhoto(request),
            editReceivedImage: (image: LoadedMessageImage): void => this.editReceivedImage(image),
            onOpenFile: (path: string): void => this.onOpenFile(path),
            handleChatLink: (address: string): void => this.handleChatLink(address),
            onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
            quoteSelectionFromMessage: (message: ChatMessage, text: string): void => this.dock.quoteSelectionFromMessage(message, text),
            createTodoFromSelection: (text: string): Promise<void> => this.createTodoFromSelection(text)
          })
        }
        if (entry.item.message!.role === 'user' && this.messages.isUserMessageFoldable(entry.item.message!)) {
          Disclosure({
            open: this.messages.unfoldedBubbles.includes(entry.item.message!.id),
            kind: 'full',
            tint: Colors.link,
            compact: true,
            viewId: 'chat.bubble.fold.' + entry.item.message!.id,
            onToggle: (): void => this.messages.toggleBubbleFold(entry.item.message!.id)
          })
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
              .onClick((): void => { Haptics.tap(); void this.messages.retryInPlaceEditSend(); })
              .id('chat.inline_edit.retry_send')
          }.alignItems(VerticalAlign.Center)
        }.alignItems(HorizontalAlign.End).id('chat.inline_edit.send_failed')
      }
      if (this.revisions.editState === 'idle' && entry.item.message!.role === 'user' &&
        this.messages.switcherForMessage(entry.item.message!) !== undefined) {
        this.branchSwitcherPill(entry)
      }
      if (this.messages.isMessageStarred(entry.item.message!)) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph($r('sys.symbol.star_fill')).fontSize('11vp').fontColor([Colors.working])
          Text(tr('starred_badge')).fontSize(Tokens.typeSize('badge', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('badge')).maxFontScale(Tokens.typeMaxScale('badge'))
            .fontWeight(FontWeight.Medium).fontColor(Colors.working).maxLines(1)
        }.padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
          .backgroundColor(Colors.workingWash).borderRadius(Tokens.radiusCapsule)
          .accessibilityText(tr('starred_badge')).id('chat.starred.badge.' + (entry.item.message!.itemId || entry.item.message!.id))
      }
      if (entry.item.message!.role === 'user' && entry.item.message!.at > 0) this.messageTime(entry)
      if (entry.item.message!.role === 'assistant' && entry.item.message!.replySource && entry.item.message!.ownerTarget === this.model.target() &&
        !hidesBotmuxSentinel(entry.item.message!.text, entry.item.message!.role, this.model.botmuxDisplayMode)) {
        ConversationReplyAttribution({ messages: this.messages, line: entry.item })
      }
      if (!hidesBotmuxSentinel(entry.item.message!.text, entry.item.message!.role, this.model.botmuxDisplayMode) &&
        (this.messageFooterIDs(entry.item.message!).length > 0 ||
          this.isTranslationCandidate(entry.item.message!) && this.messagePlacements.visibility.get('core/message.translate') !== 'hidden')) {
        this.assistantFooterBar(entry)
      }
      if (entry.item.message!.role === 'assistant' && entry.item.message!.text.trim() && !this.messages.isStreamingMessage(entry.item.message!) && this.model.sideParentRow()) {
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
      if (entry.item.message!.held) this.heldStatus(entry)
      if (entry.item.message!.turnDuration && !entry.item.hasProcess) Text(tr('ev_elapsed') + ' ' + entry.item.message!.turnDuration)
        .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      if (entry.item.message!.deliveryState && entry.item.message!.deliveryState !== 'done' && !entry.item.message!.failed) Text(tr(entry.item.message!.deliveryState === 'unknown' ? 'result_unknown' : entry.item.message!.deliveryState)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor($r('sys.color.font_secondary'))
      if (entry.item.message!.failed) Text(tr('failed')).fontColor($r('app.color.persona_danger'))
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
      if (entry.item.message!.localOperation && this.model.canCheckLocalMessage(entry.item.message!.localOperation)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('checked')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('checked', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('checked')).bindTips(tr('checked')).onClick(() => this.confirmChecked(entry.item.message!.localOperation))
      if (entry.item.message!.localOperation && this.model.canRestoreMessage(entry.item.message!.localOperation)) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('restore_draft')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('restore_draft', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('restore_draft')).bindTips(tr('restore_draft')).onClick(() => this.restoreDraft(entry.item.message!))
      if (entry.item.message!.role === 'assistant' && this.messages.cardReplyAttached(entry.item.id).length > 0) CardReplyAttachedList({ items: this.messages.cardReplyAttached(entry.item.id), cardId: entry.item.id })
      if (!entry.item.joinsNext) Repeat<ChildCard>(this.messages.childCardPlaces.get(entry.item.message!.id) ?? []).each((child: RepeatItem<ChildCard>): void => {
        ChildSessionCard({ card: child.item, onOpen: (machine: string, session: string): void => this.openSubagentSession(session, machine) }) }).key((card: ChildCard): string => card.machine + '/' + card.session + '/' + card.status)
    }.width('100%').alignItems(entry.item.message!.role === 'user' && !entry.item.message!.taskBrief ? HorizontalAlign.End : HorizontalAlign.Start)
      .padding({ left: Tokens.page, right: Tokens.page, top: entry.item.message!.work ? 0 : Tokens.fine, bottom: entry.item.message!.work ? 0 : Tokens.fine })
  }
  @Builder actionsMenu() { SessionActionsMenu({ model: this.model, reviewMenu: this.sessionReviewMenu, actionItems: this.actionItems, actionsRequest: this.actionsRequest }) }
  private confirmHeldDelete(message: ChatMessage): void {
    const model = this.model, generation = model.connectionGeneration(), scope = model.scope(), visibility = this.messages.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && model.owns(generation, scope) && this.messages.revisionVisibilityRevision === visibility;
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
      readingTranslation: this.messages.isReadingTranslation(entry.item.message!),
      usageLabel: this.messages.replyUsagePillLabel(entry.item.message!),
      onActivate: (id: string): void => this.runMessageAction(entry.item.message!, id, entry, true),
      onReadTranslation: (): void => this.messages.readAloudTranslation(entry.item.message!),
      onRetryTranslation: (): void => this.messages.retryMessageTranslation(entry.item.message!),
    })
  }

  @Builder heldStatus(entry: RepeatItem<ConversationLine>) {
    ConversationHeldStatusRow({
      model: this.model,
      message: entry.item.message!,
      onRetryHeld: (target: ChatMessage): void => { void this.model.actOnHeld(target, true, () => this.sendCurrent()); },
      onCancelHeld: (target: ChatMessage): void => this.confirmHeldDelete(target)
    })
  }
  private async takeOver(continuation: boolean): Promise<void> {
    const model = this.model, key = this.dock.composerOwnerKey(), visibility = this.messages.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.dock.composerOwnerKey() === key && this.messages.revisionVisibilityRevision === visibility;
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
    const model = this.model, key = this.dock.composerOwnerKey(), visibility = this.messages.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.dock.composerOwnerKey() === key && this.messages.revisionVisibilityRevision === visibility;
    await runConversationTakeOverClaude(this.getUIContext(), model, () => this.sendCurrent(), this.takingOver, (v: boolean): void => { this.takingOver = v; }, current, (r) => this.onOpenResource(r), () => { void this.forkClaudeFallback(); });
  }
  private async forkClaudeFallback(): Promise<void> {
    const model = this.model, key = this.dock.composerOwnerKey(), visibility = this.messages.revisionVisibilityRevision;
    const current = (): boolean => this.sendCurrent() && this.model === model && this.dock.composerOwnerKey() === key && this.messages.revisionVisibilityRevision === visibility;
    await runConversationForkClaudeFallback(model, () => this.sendCurrent(), this.takingOver, (v: boolean): void => { this.takingOver = v; }, current, (r) => this.onOpenResource(r));
  }
  private actionMenuOptions(request: number): MenuOptions {
    return { onDisappear: () => this.onHideActions(request) };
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

  @LocalBuilder streamNavigation() {
    TranscriptNavigation({ messages: this.messages, handoffComputer: this.dock.handoffComputer,
      admission: (): boolean => this.admission(), onOpenInChatScreen: (row: ResourceRow): void => this.onOpenInChatScreen(row) })
  }
  @LocalBuilder readingContent() {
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
    ConversationStreamOverlay({
      messages: this.messages, revisionResult: this.messages.revisionResult, revisionCacheError: this.messages.revisionCacheError,
      showHandoff: !!this.dock.handoffComputer && !this.viewingHistory, navigation: this.streamNavigation,
      onLink: (address: string): void => this.onLink(address),
      openSubagentSession: (sessionId: string): void => this.openSubagentSession(sessionId)
    })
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
  }
  @LocalBuilder readingLatestSlot() {
    if (this.reading.jumpAvailable || this.reading.unseenLatest || (!this.reading.atEnd && this.lines.length > 0)) {
      ConversationLatestOverlay({ latestControl: this.latestControl })
    }
  }
  @LocalBuilder latestControl() {
    TranscriptLatest({
      latestDiameter: this.latestDiameter, latestArrowSize: this.latestArrowSize, dark: this.environment.dark,
      smoothJumpToLatest: (): void => this.smoothJumpToLatest()
    })
      .margin(this.handPref.effectiveSide === 'left' ? { left: Tokens.page, bottom: this.reading.latestBottom } : { right: Tokens.page, bottom: this.reading.latestBottom })
      .scale({ x: this.latestPressed ? MotionTokens.pressScale : 1, y: this.latestPressed ? MotionTokens.pressScale : 1 })
      .animation(Motion.release(this.environment.reduceMotion))
      .transition(Motion.fadeScale(this.environment.reduceMotion, 0.85))
      .onTouch((event: TouchEvent): void => {
        if (event.type === TouchType.Down) this.latestPressed = true;
        else if (event.type === TouchType.Up || event.type === TouchType.Cancel) this.latestPressed = false;
      })
  }
  @Builder readingSection() {
    Column() {
      this.readingContent()
      this.readingPane()
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).height('100%')
      .parallelGesture(TapGesture().onAction((): void => this.dock.dismissEditor()))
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
  private measureQuestion(): void {
    if (!this.questionLayoutReady) return;
    try { this.questionInset = nativeSheetInset(this.getUIContext(), this.questionNodeId, this.environment.safeBottomPx); }
    catch (_) { /* The sheet detached before layout. */ }
  }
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
      if (IconActions.busy(this.dock.primaryActionKey())) LoadingProgress().width(size * 20 / 44).height(size * 20 / 44).color(this.roundSymbol())
      else SymbolGlyph(this.dock.primaryStop() ? Symbols.stop : Symbols.send).fontSize(String(inline ? this.dock.readingSize.shellPoints : 22) + 'vp').fontWeight(FontWeight.Bold).fontColor([this.roundSymbol()])
    }.width(size).height(size)
  }
  private pageToolbarSize(): number {
    return this.dock.compactDraftSpace ? PhoneStyle.formSize(44,57.7,this.environment.fontScale) : 44;
  }
  private pageSendSize(): number {
    if (!this.dock.compactDraftSpace) return 44;
    // Round the shared row and its button together; independent rounding costs a pixel from the editor.
    try {
      const ui = this.getUIContext();
      return ui.px2vp(Math.round(ui.vp2px(this.dock.restingSize.target)));
    } catch (_) { return this.dock.restingSize.target; }
  }
  private pageSymbolSize(): number { return PhoneStyle.formSize(15,21,this.environment.fontScale); }
  private pageSheetHeight(): number | SheetSize {
    if (!this.dock.compactDraftSpace) return SheetSize.LARGE;
    try {
      const ui = this.getUIContext(), env = this.environment;
      return ui.px2vp(env.windowHeightPx) - Math.max(Tokens.compactStatusInset, ui.px2vp(env.safeTopPx) + Tokens.gap);
    } catch (_) { return SheetSize.LARGE; }
  }
  @Local pageSheetInset: number = 0;
  private pageSheetNodeId: string = 'chat.draft-page.' + util.generateRandomUUID();
  private measurePageSheet(): void {
    if (!this.dock.draftEditorOpen) return;
    try {
      const inset=nativeSheetInset(this.getUIContext(),this.pageSheetNodeId,this.environment.safeBottomPx);
      if (Math.abs(inset-this.pageSheetInset)>.1) this.pageSheetInset=inset;
    } catch (_) { /* Detached before layout. */ }
  }
  @Builder hideKeyboard(page: boolean) {
    Button({type:ButtonType.Circle}) {
      Column({space:0}) {
        SymbolGlyph($r('sys.symbol.keyboard')).fontSize(String(page ? this.pageSymbolSize() : this.dock.readingSize.shellPoints) + 'vp').fontColor([this.toolInk()])
        SymbolGlyph(Symbols.down).fontSize(String((page ? this.pageSymbolSize() : this.dock.readingSize.shellPoints) * 7 / 19) + 'vp').fontWeight(FontWeight.Medium).fontColor([this.toolInk()])
      }
    }.width(page ? this.pageToolbarSize() : this.dock.composerActionSize()).height(page ? this.pageToolbarSize() : this.dock.composerActionSize()).padding(0)
      .responseRegion(ButtonStyles.touchRegion(page ? this.pageToolbarSize() : this.dock.composerActionSize())).backgroundColor(Color.Transparent).accessibilityText(tr('phone_chat_hide_keyboard'))
      .bindTips(tr('phone_chat_hide_keyboard')).id(page ? 'chat.editor.keyboard' : 'chat.keyboard')
      .onClick(() => {
        if (page) { this.stopField(this.pageField); this.dock.draftEditorFocused=false; }
        else this.stopField(this.inlineField);
      })
  }
  @Builder replyGlow() {
    if (this.active && this.look.composerGlow && this.model.assistantReplyWorking() && !this.dock.draftEditorOpen &&
        this.dock.composerFrameWidth > 0 && this.dock.composerFrameHeight > 0) {
      PhoneComposerGlow({barWidth:this.dock.composerFrameWidth,barHeight:this.dock.composerFrameHeight})
    }
  }
  @Builder draftPage() {
    Column() {
      Column({space:Tokens.gap}) {
        Row({space:8}) {
          Button({type:ButtonType.Circle}) {
            SymbolGlyph($r('sys.symbol.arrow_down_right_and_arrow_up_left')).fontSize(String(this.pageSymbolSize())+'vp').fontColor([Colors.ink])
          }.width(this.pageToolbarSize()).height(this.pageToolbarSize()).padding(0).backgroundColor(Color.Transparent)
            .responseRegion(ButtonStyles.touchRegion(this.pageToolbarSize())).accessibilityText(tr('phone_chat_close_editor'))
            .onClick((): void => { this.dock.finishPageInput(); this.dock.draftEditorOpen=false; }).id('chat.editor.collapse')
          Blank().layoutWeight(1)
          if (this.dock.draftEditorFocused || this.environment.keyboardHeightPx > 0) this.hideKeyboard(true)
        }.width('100%').height(this.pageToolbarSize()).padding({left:Tokens.page,right:Tokens.page})
        Column({space:8}) {
          if (this.model.sourceContext) Text(this.model.contextTitle())
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .maxLines(this.environment.keyboardHeightPx > 0 ? 1 : 2).textOverflow({overflow:TextOverflow.Ellipsis}).width('100%')
          TextArea({text:this.model.draft,placeholder:this.dock.composerPlaceholder(),controller:this.pageField})
            .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
            .maxLength(Tokens.maxMessage).layoutWeight(1).width('100%').fontSize(String(this.dock.readingSize.points)+'vp')
            .placeholderFont({size:String(this.dock.readingSize.shellPoints)+'vp'}).fontColor(Colors.ink)
            .lineHeight(String(this.dock.readingSize.advance)+'vp').letterSpacing(String(this.dock.draftTracking)+'vp').wordBreak(WordBreak.BREAK_WORD).backgroundColor(Color.Transparent).caretColor(Colors.link)
            .padding({left:6,right:6,top:Tokens.gap,bottom:Tokens.gap}).enabled(!this.dock.sending && !this.model.draftLoading)
            .onFocus((): void => { this.dock.draftEditorFocused=true; this.dock.setComposerTextInputFocus(true, true); })
            .onBlur((): void => { this.dock.draftEditorFocused=false; this.dock.setComposerTextInputFocus(true, false); })
            .onKeyPreIme((event: KeyEvent): boolean => this.dock.observeReturnModifiers(event))
            .onTextSelectionChange((start:number,end:number): void => { if (this.dock.draftEditorOpen && this.dock.draftEditorCurrent()) this.dock.rememberSelection(start,end); })
            .onChange((text:string): void => { if (this.dock.draftEditorOpen && text !== this.model.draft && this.dock.draftEditorCurrent()) this.model.updateDraft(text); })
            .id('chat.editor.input')
        }.layoutWeight(1).width('100%').padding({left:Tokens.inset,right:Tokens.inset}).clip(true)
        Row() {
          Blank().layoutWeight(1)
          Button({type:ButtonType.Circle}) {
            this.composerRound(this.pageSendSize(),true)
          }.width(this.pageSendSize()).height(this.pageSendSize()).padding(0).backgroundColor(Color.Transparent)
            .responseRegion(ButtonStyles.touchRegion(this.pageSendSize())).accessibilityText(tr(this.dock.primaryActionKey()))
            .enabled(this.dock.draftEditorCurrent() && this.dock.primaryEnabled()).id('chat.editor.send')
            .onClick(() => {
              if (!this.dock.draftEditorCurrent() || !this.dock.primaryEnabled()) return;
              if (this.dock.primaryStop()) { Haptics.warning(); this.model.stop((): boolean => this.dock.draftEditorCurrent()); return; }
              Haptics.impactMedium();
              this.dock.refocusInline=false; this.stopField(this.pageField); this.dock.draftEditorOpen=false; this.dock.sendDraft();
            })
        }.width('100%').height(this.pageSendSize()+2*Tokens.gap)
          .padding({left:Tokens.page,right:Tokens.page,top:Tokens.gap,bottom:Tokens.gap})
      }.width('100%').height('100%').constraintSize({maxWidth:Tokens.readingMax})
        .padding({top:Tokens.gap,bottom:this.pageSheetInset+(this.dock.compactDraftSpace?.bottomLift ?? 0)})
        .animation(Motion.keyboard(this.environment))
        .id('chat.editor')
    }.width('100%').height('100%').backgroundColor(Colors.surface).id(this.pageSheetNodeId)
      .onAreaChange(() => this.measurePageSheet())
  }
  @Computed get relayKey(): string { return this.composerAvailable() ? relayDeliveryKey(this.model) : ''; }
  @Monitor('active', 'model', 'model.connected', 'model.selected', 'model.profile', 'model.viewerRole')
  relayDestinationChanged(): void { this.relayDelivery.rebind(this.model, this.active); }

  private fillSuggestion(chip: ComposerSuggestionChip): void {
    if (!this.sendCurrent() || !this.composerAvailable() || this.dock.sending) return;
    Haptics.tap();
    this.model.updateDraft(chip.text);
    this.dock.requestFocusSafely('chat.input');
  }
  private sendSuggestionNow(chip: ComposerSuggestionChip): void {
    if (!canDirectSendSuggestion(chip) || !this.sendCurrent() || !this.composerAvailable() || this.dock.sending) return;
    Haptics.success();
    this.model.updateDraft(chip.text);
    this.dock.sendDraft().catch((): void => {});
  }
  @Builder suggestionChipMenu() {
    ConversationSuggestionChipsBar({
      suggestions: this.dock.composerSuggestions,
      availableWidth: this.dock.availableWidth,
      onFill: (chip: ComposerSuggestionChip) => this.fillSuggestion(chip),
      onSendNow: (chip: ComposerSuggestionChip) => this.sendSuggestionNow(chip)
    })
  }
  private async sendQueuedNow(): Promise<void> {
    if (!this.sendCurrent()) return;
    const owner = this.model, row = owner.selected;
    const stillCurrent = (gen: number, scope: string, target: string): boolean =>
      this.active && this.model === owner && owner.owns(gen, scope) && owner.target() === target;
    await runConversationQueueSendNow(owner, row, this.dock.queueSendNowKey(owner, row),
      (): string => this.queueSendNowTarget, (v: string): void => {
        this.queueSendNowTarget = v;
        if (v) this.reading.jumpToLatest();
      }, stillCurrent);
  }
  private async mutateQueued(index: number, action: 'edit' | 'delete' | 'move', delta: -1 | 1 = -1): Promise<void> {
    if (!this.sendCurrent()) return;
    const owner = this.model, row = owner.selected;
    const stillCurrent = (gen: number, scope: string, target: string): boolean =>
      this.active && this.model === owner && owner.owns(gen, scope) && owner.target() === target;
    await runConversationMutateQueued(owner, row, this.dock.composerQueueState, index, action, delta, this.dock.queueSendNowKey(owner, row),
      () => this.queueSendNowTarget, (v: string) => { this.queueSendNowTarget = v; }, stillCurrent);
  }
  private canAcceptDrop(): boolean {
    return this.composerAvailable() && !this.dock.sending && !this.model.draftLoading;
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
  @Builder identityOptions() {
    Row({space:Tokens.fine}) {
      if (this.dock.sessionIdentity.effort) Text(this.dock.sessionIdentity.effort).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
      if (this.dock.sessionIdentity.speed && this.dock.sessionIdentity.effort) Text('·').fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      if (this.dock.sessionIdentity.speed) Text(this.dock.sessionIdentity.speed).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
        .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).flexShrink(1)
    }.constraintSize({ maxWidth:'48%' })
  }
  @Builder composerIdentity() {
    Row({space:Tokens.gap}) {
      if (this.dock.sessionIdentity.agent) {
        if (agentBrand(this.dock.sessionIdentity.brand)) {
          Image(agentBrand(this.dock.sessionIdentity.brand)).width(Tokens.page).height(Tokens.page).objectFit(ImageFit.Contain)
            .fillColor(agentBrandColor(this.dock.sessionIdentity.brand))
            .accessibilityText(this.dock.sessionIdentity.agent)
        } else {
          SymbolGlyph(Symbols.agents).fontSize(String(Tokens.page) + 'vp').fontColor([Colors.teal]).accessibilityText(this.dock.sessionIdentity.agent)
        }
      }
      if (this.dock.sessionIdentity.model) {
        Text(this.dock.sessionIdentity.model).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
          .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
      } else { Blank().layoutWeight(1) }
      if (this.dock.sessionIdentity.effort || this.dock.sessionIdentity.speed) this.identityOptions()
      if (this.dock.unifiedContextUsage || this.dock.contextWithoutWindow) {
        ContextUsagePill({
          model: this.model, active: this.active && !this.viewingHistory, usage: this.dock.unifiedContextUsage,
          fallback: this.dock.contextWithoutWindow, language: this.messages.displayLanguage(), reduceMotion: this.environment.reduceMotion,
          onLocations: (): Map<string, string> => contextLocations(this.model, this.lines.map((line: ConversationLine): ContextLine => {
            return { id: line.id, message: line.message, workBatch: line.workBatch };
          }), this.messages.hiddenProcessAnchors),
          onLocate: (id: string): void => this.jumpToCardLine(id)
        })
      }
    }.width('100%').alignItems(VerticalAlign.Center).padding({left:Tokens.gap,right:Tokens.gap})
      .accessibilityGroup(this.dock.unifiedContextUsage === null && !this.dock.contextWithoutWindow).accessibilityText([this.dock.sessionIdentity.agent, this.dock.sessionIdentity.model,
        this.dock.sessionIdentity.effort ? tr('effort') + ' ' + this.dock.sessionIdentity.effort : '',
        this.dock.sessionIdentity.speed ? tr('composer_speed') + ' ' + this.dock.sessionIdentity.speed : '', this.dock.contextWithoutWindow].filter((s: string): boolean => !!s).join(', '))
      .id('chat.composer.identity')
  }

  private collapsedFieldHoldEnabled(): boolean {
    return !this.dock.fieldFocused && !this.voiceHost.talkMode && this.composerAvailable() && !this.dock.sending && !this.model.draftLoading && !this.dock.draftEditorOpen;
  }
  private showsCollapsedHoldHint(): boolean { return this.collapsedFieldHoldEnabled() && !this.model.draft; }
  private handleCollapsedFieldTouch(event: TouchEvent): void {
    this.fieldHoldCtrl.handleTouch(event, (): boolean => this.mounted && this.collapsedFieldHoldEnabled(),
      (pressed: boolean): void => { this.fieldPressPressed = pressed; },
      (): void => { this.dock.clearFocusTimer(); this.stopField(this.inlineField); },
      (): void => { this.dock.requestFocusSafely('chat.input'); },
      this.voiceHost.fieldHoldCatcher, (): ComposerFieldHoldCallbacks => this.fieldHoldCallbacks());
  }

  private fieldHoldCallbacks(): ComposerFieldHoldCallbacks {
    return this.voiceHost.makeFieldHoldCallbacks(
      this.model,
      (): boolean => this.active && !this.dock.draftEditorOpen && !this.dock.sending && !this.model.draftLoading && this.composerAvailable(),
      (): boolean => this.sendCurrent(),
      (): boolean => this.composerAvailable(),
      (): boolean => this.admission(),
      (): boolean => this.mounted,
      (): Object | undefined => this.getUIContext().getHostContext(),
      (): void => { void this.dock.sendDraft(); },
      (): void => { this.dock.requestFocusSafely('chat.input', 60); }
    );
  }

  @Builder composerDualShadowUnderlay() {
    CraftDualShadowUnderlay({ radius: 25, fillColor: this.dropHighlighted ? Colors.selection : this.composerSurface(), tier: 'floating' })
  }
  @Builder composerSpecularTopRim() { CraftSpecularTopRim({ radius: 25 }) }
  @LocalBuilder composer() {
    // The shell measures the decorated editor. Its extra paint area never changes editing layout or hit targets.
    ConversationVoiceHost({
      model: this.model,
      coordinator: this.voiceHost,
      composerBody: () => { this.composerContent(); },
      replyGlowOverlay: () => { this.replyGlow(); },
      onComposerAreaChange: (width: number, height: number): void => {
        this.dock.composerFrameWidth = width;
        this.dock.composerFrameHeight = height;
      },
      onOpenVoiceSettings: (page: string, row: ResourceRow): void => this.onOpenVoiceSettings(page, row)
    })
  }
  @Builder composerAttachmentGlyph() {
    if (this.composerPinned('core/composer.open-attachments')) {
      SymbolGlyph(Symbols.plus).fontSize(String(this.dock.restingSize.plus) + 'vp').fontWeight(FontWeight.Regular).fontColor([this.toolInk()])
    } else {
      this.moreDotsGlyph(this.toolInk())
    }
  }
  @Builder composerAttachmentLauncher() {
    ComposerAttachmentLauncher({
      actionSize: this.dock.composerActionSize(),
      label: tr(this.composerPinned('core/composer.open-attachments') ? 'attach' : 'more'),
      launcherEnabled: !this.dock.sending && !this.attachments.busy && !this.model.draftLoading,
      bindLongPress: this.showContextMenu || !this.model.demo,
      attachmentShown: this.nativeChooser('attachments'), actionsShown: this.nativeChooser('actions'),
      attachmentOptions: this.attachmentMenuOptions(), actionsOptions: this.actionContextMenuOptions(),
      glyph: () => { this.composerAttachmentGlyph(); }, menu: () => { this.attachmentNativeMenu(); },
      onOpen: (event: ClickEvent) => { if (this.model.demo) Haptics.tap(); this.openAttachmentChooser(event); },
      onLongPress: () => { if (this.showContextMenu) this.requestComposerActions(false); }
    })
  }
  @Builder composerModeControl(showButton: boolean) {
    SessionComposerModeChip({ model: this.model, active: this.active && !this.dock.draftEditorOpen,
      showButton, compact: composerModelVariant(this.composerPlacements) === 'compact', openMenuRequest: this.modeMenuRequest,
      onMenu: (open: boolean): void => { this.dock.modeMenuOpen = open; }
    }).layoutWeight(1)
  }
  @Builder composerDictationControl(showButton: boolean) {
    ConversationDictationButton({
      model: this.model,
      coordinator: this.voiceHost,
      ink: this.toolInk(),
      actionSize: this.dock.composerActionSize(),
      microphoneSize: this.dock.restingSize.microphone,
      resting: this.composerAvailable(),
      controlsActive: this.active && !this.dock.draftEditorOpen && !this.dock.sending && !this.model.draftLoading,
      sending: this.dock.sending,
      showButton,
      openRequest: this.dictationRequest,
      canSendCurrent: (): boolean => this.sendCurrent(),
      isComposerAvailable: (): boolean => this.composerAvailable(),
      onRequestInputFocus: (): void => this.dock.requestFocusSafely('chat.input')
    })
  }
  @Builder inlineExpandButton() {
    Button({ type: ButtonType.Circle }) {
      SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right')).fontSize('17vp').fontColor([Colors.ink])
    }.width(this.dock.restingSize.target).height(this.dock.restingSize.target).padding(0).backgroundColor(Color.Transparent)
      .responseRegion(ButtonStyles.touchRegion(this.dock.restingSize.target))
      .accessibilityText(tr('phone_chat_expand_editor')).bindTips(tr('phone_chat_expand_editor'))
      .onClick((): void => this.dock.expandDraftEditor()).id('chat.expand')
  }
  @Builder orderedComposerToolRow() {
    ComposerPinnedTools({
      ordered: this.orderedComposerTools, actionSize: this.dock.composerActionSize(), ink: this.toolInk(), showExtraTools: !this.model.demo,
      modelAvailable: this.composerModelAvailable(), expandAvailable: this.dock.offersDraftEditor(), dictationAvailable: this.canShowDictation(),
      attachmentsEnabled: this.composerAvailable() && !this.dock.sending && !this.attachments.busy && !this.model.draftLoading,
      referencesEnabled: this.composerAvailable() && this.model.connected && !this.dock.sending && !this.model.draftLoading,
      attachments: () => { this.composerAttachmentLauncher(); }, model: () => { this.composerModeControl(true); },
      dictation: () => { this.composerDictationControl(true); }, expand: () => { this.inlineExpandButton(); },
      onPick: (id: string, event: ClickEvent): void => {
        if (!this.composerAvailable() || !this.composerPinned(id) || this.dock.sending || this.model.draftLoading) return;
        if (id === 'core/composer.attach-local') this.openAttachmentChooser(event, 'local');
        else if (this.model.connected) this.dock.triggerMentionInput(id === 'core/composer.reference-file' ? ['files'] : ['sessions']);
      }
    })
  }

  @Builder composerContent() {
    Column({ space: Tokens.gap }) {
      if (hasVisibleComposerQueue(this.dock.composerQueueState)) {
        ComposerTopStrip({
          queue: this.dock.composerQueueState,
          relayKey: this.relayKey,
          delivering: this.relayDelivery.busy(this.relayKey),
          onDeliverRelays: (key: string) => {
            const owner = this.model;
            void this.relayDelivery.deliver(owner, key,
              (): boolean => owner === this.model && this.sendCurrent() && !this.viewingHistory, showRelayNotice);
          },
          busy: this.queueSendNowTarget !== '' && this.queueSendNowTarget === this.dock.queueSendNowKey(),
          onSendNow: () => { void this.sendQueuedNow(); },
          onEditQueued: (index: number) => { void this.mutateQueued(index, 'edit'); },
          onDeleteQueued: (index: number) => { void this.mutateQueued(index, 'delete'); },
          onMoveQueued: (index: number, delta: -1 | 1) => { void this.mutateQueued(index, 'move', delta); }
        })
      }
      if (this.model.hasForwardContext()) PhoneChatForwardTray({model:this.model})
      if (!this.dock.draftEditorOpen && !this.voiceHost.talkMode) SavedPromptShortcuts({ model: this.model,
        formFactor: this.placementFormFactor, fillEnabled: !this.dock.sending,
        admit: (): boolean => this.sendCurrent() && this.composerAvailable() && !this.dock.sending && !this.dock.draftEditorOpen && !this.voiceHost.talkMode })
      AttachmentStrip({ attachments: this.attachments.attachments, errorKey: this.attachments.errorKey, actionsEnabled: !this.dock.sending && !this.attachments.busy,
        onRemove: (id: string): void => { void this.attachments.remove(id); },
        onEdit: (id: string): void => this.editAttachmentImage(id), onPreview: (item: ChatAttachment): void => { void this.dock.preview(item); } })
      ForEach(this.model.draftMessageQuotes(), (ref: Record<string, Object>) => {
        ComposerQuoteBarRow({
          quoteRef: ref, sending: this.dock.sending, canAskSide: this.model.canAskOnTheSide(this.model.selected),
          beautifulStyle: this.model.style === 'beautiful', quoteRemoveSize: this.dock.quoteRemoveSize,
          compactSlab: this.environment.isCompactSlab,
          onAskSide: () => { this.model.removeMessageQuote(ref); this.openSelectionSideQuestion(Wire.text(ref, 'text'), Wire.text(ref, 'title'), Wire.text(ref, 'msg')); },
          onRemove: () => this.model.removeMessageQuote(ref)
        })
      }, (ref: Record<string, Object>, index: number) => Wire.text(ref, 'msg', Wire.text(ref, 'item_id')) + ':' + String(index))
      MentionDraftChips({ model: this.model, sending: this.dock.sending })
      if (this.model.nonMentionOtherContextTitle()) Row({ space: Tokens.gap }) {
        Text(this.model.nonMentionOtherContextTitle())
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink).maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).layoutWeight(1)
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('remove')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('remove', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('remove')).bindTips(tr('remove')).enabled(!this.dock.sending).onClick((): void => this.model.removeNonMentionOtherContexts())
      }.width('100%')
      if (this.dock.mentionMenu.open && this.composerAvailable() && !this.dock.draftEditorOpen) {
        MentionMenuOverlay({
          state: this.dock.mentionMenu,
          onPick: (row: MentionRowItem): void => { void this.dock.pickMentionRow(row); }
        })
      }
      if (this.dock.matchingSlashCommands().length > 0 && this.composerAvailable() && !this.dock.draftEditorOpen && !this.dock.mentionMenu.open) {
        Column({ space: Tokens.spaceXs }) {
          ForEach(this.dock.matchingSlashCommands(), (cmd: SlashCommandChoice): void => {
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
      GridRow({ columns: this.dock.composerColumns(), gutter: { x: 0, y: 0 } }) {
        GridCol({ span: this.expandedComposer() ? this.dock.composerColumns() : this.dock.composerColumns() - this.dock.leftColumns() - this.dock.sendColumns(), order: this.expandedComposer() ? 0 : 1 }) {
          Row({ space: Tokens.spaceXs }) {
            if (!this.expandedComposer() && this.composerAvailable()) {
              ConversationTalkModeControl({
                coordinator: this.voiceHost,
                ink: this.toolInk(),
                actionSize: this.dock.composerActionSize(),
                microphoneSize: this.dock.restingSize.microphone,
                controlsActive: this.active && !this.dock.draftEditorOpen && !this.dock.sending && !this.model.draftLoading,
                onStopEditing: () => {
                  this.dock.clearFocusTimer();
                  this.stopField(this.inlineField);
                },
                onRequestInputFocus: (): void => this.dock.requestFocusSafely('chat.input', 60)
              })
            }
            if (this.voiceHost.talkMode && !this.expandedComposer() && this.composerAvailable()) {
              ConversationTalkCapsuleStrip({
                model: this.model,
                coordinator: this.voiceHost,
                actionSize: this.dock.composerActionSize(),
                controlsActive: this.active && !this.dock.draftEditorOpen && !this.dock.sending && !this.model.draftLoading,
                canSendCurrent: (): boolean => this.sendCurrent(),
                canAdmission: (): boolean => this.admission(),
                isMounted: (): boolean => this.mounted,
                isComposerAvailable: (): boolean => this.composerAvailable(),
                onSendDraft: (): void => { void this.dock.sendDraft(); },
                onRequestInputFocus: (): void => this.dock.requestFocusSafely('chat.input', 60)
              })
                .layoutWeight(1)
            } else {
          Stack({alignContent:Alignment.TopEnd}) {
            Stack({alignContent:Alignment.Start}) {
              TextArea({ text: this.model.draft, controller:this.inlineField, placeholder:this.dock.composerPlaceholder() })
                .keyboardAppearance(this.environment.dark ? KeyboardAppearance.DARK_IMMERSIVE : KeyboardAppearance.LIGHT_IMMERSIVE)
                .maxLength(Tokens.maxMessage).width('100%')
                .fontSize(this.expandedComposer() ? String(this.dock.readingSize.points) + 'vp' : Tokens.body)
                .minFontScale(Tokens.typeMinScale('bodyReading'))
                .maxFontScale(Tokens.typeMaxScale('bodyReading'))
                .placeholderFont({size:String(this.dock.restingSize.promptPoints) + 'vp'})
                .fontColor(Colors.ink).placeholderColor(Color.Transparent).caretColor(Colors.action).backgroundColor(Color.Transparent)
                .lineHeight(this.expandedComposer() ? String(this.dock.readingSize.advance) + 'vp' : String(Tokens.lineHeight) + 'fp')
                .letterSpacing(this.expandedComposer() ? String(this.dock.draftTracking) + 'vp' : 0).wordBreak(WordBreak.BREAK_WORD)
                .padding(this.expandedComposer() ? 0 : { left: Tokens.gap, right: Tokens.gap, top: Tokens.inset, bottom: Tokens.inset })
                .height(this.expandedComposer() ? this.dock.expandedFieldHeight() : this.dock.composerActionSize())
                .enabled(!this.dock.sending && !this.model.draftLoading && !this.voiceHost.fieldHoldActive)
                .hitTestBehavior(this.voiceHost.fieldHoldActive ? HitTestMode.None : HitTestMode.Default)
                .onFocus((): void => { this.focusInlineEditor(); this.dock.setComposerTextInputFocus(false, true); this.voiceHost.talkMode = false; })
                .onBlur((): void => { this.dock.setComposerTextInputFocus(false, false); this.releaseInlineLayout(); this.dock.blurInline(); })
                .enterKeyType(this.look.returnSends ? EnterKeyType.Send : EnterKeyType.NEW_LINE).enablePreviewText(true)
                .onKeyPreIme((event:KeyEvent): boolean => this.dock.observeReturnModifiers(event))
                .onWillChange((change:EditableTextChangeValue): boolean => { this.dock.observeComposition(change.previewText); return true; })
                .onPaste((): void => this.dock.allowNextLineBreak())
                .onSubmit((key:EnterKeyType,event?:SubmitEvent): void => this.dock.submittedInline(key,event))
                .onTextSelectionChange((start:number,end:number): void => { if (!this.dock.draftEditorOpen) { this.dock.rememberSelection(start,end); if (this.dock.fieldFocused && start === end) this.dock.mentionMenu.onDraftChange(this.model, this.model.draft, end); } })
                .onChange((value:string,preview?:PreviewText): void => this.dock.inputChanged(value,preview)).accessibilityDescription(tr('talk_field_accessibility_hint')).id('chat.input')
              // The native editor keeps its accessible hint and reading size. Its visible prompt uses the shell's single line.
              if (!this.model.draft) {
                if (this.dock.inlinePastePromptOffer() !== null) {
                  ConversationComposerPasteSlot({
                    offer: this.dock.inlinePastePromptOffer()!,
                    placeholder: this.dock.composerPlaceholder(),
                    promptPoints: this.dock.restingSize.promptPoints,
                    minActionHeight: this.dock.composerActionSize(),
                    reduceMotion: this.environment.reduceMotion,
                    onPaste: (offer: InlinePasteOffer): void => { void this.dock.executeInlinePaste(offer); }
                  })
                } else if (this.showsCollapsedHoldHint()) {
                  ComposerHoldHint({ queued: this.model.agentQueuesMessages(), pressed: this.fieldPressPressed, minHeight: this.expandedComposer() ? this.dock.expandedFieldHeight() : Math.max(Tokens.touch, this.dock.composerActionSize()) })
                } else {
                  Text(this.dock.composerPlaceholder()).width('100%').maxLines(1)
                    .minFontSize(String(this.dock.restingSize.promptPoints / 2) + 'vp').maxFontSize(String(this.dock.restingSize.promptPoints) + 'vp')
                    .textOverflow({overflow:TextOverflow.Ellipsis}).fontColor(Colors.tertiary)
                    .hitTestBehavior(HitTestMode.None).accessibilityLevel('no')
                }
              }
            }.width('100%').constraintSize({minHeight:this.expandedComposer() ? this.dock.composerActionSize() * (this.dock.hasInlineDraftExpand() ? 48 : 44) / 44 : this.dock.composerActionSize()})
              .padding(this.expandedComposer() ? {left:Tokens.inset, right:Tokens.inset + (this.dock.hasInlineDraftExpand() ? this.dock.restingSize.target : 0), top:Tokens.page} : 0)
            Stack().width('100%').height(this.expandedComposer() ? this.dock.expandedFieldHeight() : Math.max(Tokens.touch, this.dock.composerActionSize()))
              .constraintSize({ minHeight: Math.max(Tokens.touch, this.dock.composerActionSize()) }).backgroundColor(Color.Transparent).zIndex(1)
              .hitTestBehavior(this.collapsedFieldHoldEnabled() || this.voiceHost.fieldHoldActive ? HitTestMode.Block : HitTestMode.None)
              .onTouch((event: TouchEvent) => this.handleCollapsedFieldTouch(event)).accessibilityLevel('no').id('chat.composer.hold_catcher')
            if (this.dock.hasInlineDraftExpand()) {
              Stack() { this.inlineExpandButton() }
                .margin({ right: Tokens.fine, top: Tokens.fine }).zIndex(2)
            }
            if (!this.composerPinned('core/composer.model')) this.composerModeControl(false)
            if (this.composerMore('module/voice/dictation') && this.canShowDictation()) this.composerDictationControl(false)
          }.layoutWeight(1).constraintSize({minHeight:this.expandedComposer() ? this.dock.restingSize.target : this.dock.composerActionSize()}).bindSheet($$this.dock.draftEditorOpen,this.draftPage(),
            {height:this.pageSheetHeight(),showClose:false,dragBar:false,backgroundColor:Colors.surface,keyboardAvoidMode:SheetKeyboardAvoidMode.RESIZE_ONLY,
              onAppear:(): void => { this.measurePageSheet(); this.dock.focusDraftPage(); },onWillDismiss:(action:DismissSheetAction): void => { this.dock.finishPageInput(); action.dismiss(); },
              onDisappear:(): void => this.dock.draftPageGone()})
            }
            if (!this.expandedComposer() && !this.voiceHost.talkMode && this.composerAvailable() && this.voiceHost.canStartVoiceInChat(this.model)) {
              ConversationVoiceStartButton({
                model: this.model,
                ink: this.toolInk(),
                actionSize: this.dock.composerActionSize(),
                controlsActive: this.active && !this.dock.draftEditorOpen && !this.dock.sending,
                onStopEditing: () => {
                  this.dock.clearFocusTimer();
                  this.stopField(this.inlineField);
                }
              })
            }
          }.width('100%').alignItems(VerticalAlign.Center)
        }.id(this.editorAnchorId)
          .onAreaChange((_old: Area, area: Area): void => { this.dock.editorLeft = Number(area.globalPosition.x); this.dock.editorTop = Number(area.globalPosition.y); this.dock.editorWidth = Number(area.width); this.dock.editorHeight = Number(area.height); })
          .bindPopup(this.chooser.shown && this.chooser.session?.preserveInput === true, this.chooserPopupOptions())
        if (this.dock.leftColumns() > 0) GridCol({ span: this.dock.verticalActions() ? this.dock.composerColumns() : this.dock.leftColumns(), order: this.expandedComposer() ? this.dock.verticalActions() ? 2 : 1 : 0 }) {
          Row({ space: this.expandedComposer() ? Tokens.fine : Tokens.gap }) {
            if (!this.orderedComposerTools.length) this.composerAttachmentLauncher()
            if (this.expandedComposer() && this.dock.inlineKeyboardAction()) this.hideKeyboard(false)
          }.width('100%').padding({left:this.expandedComposer() ? Tokens.fine : 0}).constraintSize({ minHeight: this.dock.composerActionSize() }).alignItems(VerticalAlign.Center)
        }
        if (this.expandedComposer() && !this.dock.verticalActions() && !this.orderedComposerTools.length &&
          this.composerPinned('core/composer.model')) GridCol({ span: this.dock.composerColumns() - this.dock.leftColumns() - this.dock.sendColumns(), order: 3 }) {
          Row() {
            this.composerModeControl(true)
          }.width('100%').constraintSize({ minHeight: this.dock.composerActionSize() })
        }
        if (this.dock.sendColumns() > 0 || this.dock.verticalActions()) GridCol({ span: this.dock.verticalActions() ? this.dock.composerColumns() : this.dock.sendColumns(), order: this.expandedComposer() ? this.dock.verticalActions() ? 1 : 4 : 2 }) {
          Row({space:this.expandedComposer() ? Tokens.fine : 0}) {
          if (this.dock.verticalActions() && !this.orderedComposerTools.length && this.composerPinned('core/composer.model')) this.composerModeControl(true)
          if (this.dock.hasInlineDictation() && this.canShowDictation()) {
            this.composerDictationControl(true)
          }
          if (this.dock.hasComposerAction()) Button({ type: ButtonType.Circle }) {
            this.composerRound(this.expandedComposer() ? this.dock.composerActionSize() : 44, this.expandedComposer())
          }.accessibilityText(tr(this.dock.primaryActionKey())).buttonStyle(ButtonStyleMode.TEXTUAL).padding(0)
            .width(this.expandedComposer() ? this.dock.composerActionSize() : 44).height(this.expandedComposer() ? this.dock.composerActionSize() : 44)
            .responseRegion(ButtonStyles.touchRegion(this.expandedComposer() ? this.dock.composerActionSize() : 44))
            .backgroundColor(Color.Transparent)
            .enabled(this.dock.primaryEnabled())
            .scale({ x: this.sendPressed ? 0.90 : 1, y: this.sendPressed ? 0.90 : 1 })
            .animation(Motion.release(this.environment.reduceMotion))
            .transition(Motion.fadeScale(this.environment.reduceMotion, 0.8))
            .onTouch((event: TouchEvent) => {
              if (event.type === TouchType.Down) this.sendPressed = true;
              else if (event.type === TouchType.Up || event.type === TouchType.Cancel) this.sendPressed = false;
            })
            .onClick(() => {
              if (!this.sendCurrent()) return;
              if (this.dock.primaryStop()) { Haptics.warning(); this.model.stop((): boolean => this.sendCurrent()); }
              else { Haptics.impactMedium(); this.dock.sendDraft(); }
            }).id('chat.send')
          }.width('100%').height(this.dock.composerActionSize()).alignItems(VerticalAlign.Center).justifyContent(FlexAlign.End)
            .padding({ right: this.expandedComposer() ? Tokens.fine : 0 })
        }
      }.width('100%').onAreaChange((_old: Area, area: Area): void => { const width = Number(area.width); if (Number.isFinite(width) && width > 0) this.dock.composerWidth = width; })
    }.padding(this.dock.composerPadding()).backgroundColor(this.dropHighlighted ? Colors.selection : this.composerSurface())
      .backgroundBlurStyle(PhoneStyle.usesBlurMaterial(this.model.style === 'beautiful' ? 'beautiful' : Colors.styleID) && !this.legacyInterface ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .background(this.composerDualShadowUnderlay)
      .overlay(this.composerSpecularTopRim(), { align: Alignment.Top })
      .border({width:this.dropHighlighted ? 1.5 : this.dock.restingComposer() ? String(this.dock.restingStrokePx()) + 'px' : this.dock.composerStroke,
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

  @LocalBuilder taskDock() {
    if (this.isAssistantConversationRow() && this.model.connected) {
      AssistantCards({
        model: this.model, feed: this.feed, active: this.active && this.model.connected, dockOnly: true,
        decisionPager: this.decisionPager, dockRoom: this.dock.availableHeight, composerHeight: this.dock.assistantFooterHeight,
        mainDockSpace: this.dock.mainDockSpace(), onDockVisibility: (shown: boolean): void => { this.dock.assistantDockVisible = shown; },
        onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
        onOpenCard: (itemId: string, kind: string): void => this.onOpenCard(itemId, kind),
        onOpenSession: (row: ResourceRow): void => this.onOpenResource(row),
        onOpenTodo: (row: ResourceRow): void => this.onOpenResource(row),
        onOpenInbox: (row: ResourceRow): void => this.onOpenResource(row),
        onLink: (address: string): void => this.onLink(address),
        onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager)
      }).width('100%').padding({ left: 0, right: 0 })
    }
  }
  @Computed get pendingHost(): DecisionHost {
    return decisionHost(!!this.model.decision, this.viewingHistory, this.model.selected.kind === 'session');
  }
  @LocalBuilder blockingContent() {
    if (this.showContextMenu && !this.composerAvailable()) Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.ink) }
      .attributeModifier(ButtonStyles.quiet).width(Tokens.touch).height(Tokens.touch).padding(0).accessibilityText(tr('more')).onClick((): void => { Haptics.tap(); this.openFallbackActions(); })
      .bindMenu(this.actionsVisible, this.actionsMenu, this.actionMenuOptions(this.actionsRequest)).id('chat.more.fallback')
  }
  @Builder decisionDock() {
    ConversationDecisionDock({
      dock: this.dock, pendingHost: this.pendingHost, shownSide: this.shownSideSession(),
      history: this.branchReadOnlyComposer, editor: this.composer, tasks: this.taskDock, fallback: this.blockingContent,
      onLink: (address: string): void => this.onLink(address),
      onScopedLink: (address: string, manager: string): void => this.forwardScopedLink(address, manager),
      onViewTerminal: (): void => this.onOpenTerminal()
    })
  }
  @LocalBuilder interactionContent() {
    if (this.showContextMenu && (this.model.decision || !this.model.canCompose())) Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.ink) }
      .attributeModifier(ButtonStyles.quiet).width(Tokens.touch).height(Tokens.touch).padding(0).accessibilityText(tr('more')).onClick((): void => { Haptics.tap(); this.openFallbackActions(); })
      .bindMenu(this.actionsVisible, this.actionsMenu, this.actionMenuOptions(this.actionsRequest)).id('chat.more.fallback')
    if (!this.viewingHistory) this.taskDock()
    Column({ space: Tokens.gap }) {
      if (!this.viewingHistory && this.dock.desktopWait && !this.dock.desktopQuestionHere) {
        ConversationDesktopWaitCard({
          proposal: this.dock.desktopProposal,
          handoffComputer: this.dock.handoffComputer,
          onOpenComputer: (computer: ResourceRow): void => {
            if (this.admission() && this.dock.desktopWait) this.onOpenComputer(computer);
          }
        })
      }
      if (!this.viewingHistory && (this.dock.unifiedContextUsage !== null || !!this.dock.contextWithoutWindow || (this.model.canCompose() && this.dock.sessionIdentity.agent))) this.composerIdentity()
      if (this.viewingHistory) {
        this.branchReadOnlyComposer()
      } else if (this.model.canCompose() && !this.model.decision) {
        ConversationFallbackSlot({
          model: this.model,
          sessionData: this.currentSessionData as Object as Record<string, Object> | undefined,
          viewingHistory: this.viewingHistory,
          active: this.active && this.mounted
        })
        if (this.attachments.busy && !this.dock.sending && (this.attachments.errorKey === 'chat_attachment_storage_unavailable' || this.model.error === 'cache_unavailable')) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick((): void => this.dock.syncAttachments(true))
        this.suggestionChipMenu()
        ConversationOfflineQueueHost({
          model: this.model,
          sending: this.dock.sending,
          canStageDraft: this.dock.canOfflineStageTextDraft()
        })
        if (!this.model.demo) ConversationCompactionPill({ model: this.model, active: this.active && this.mounted })
        if (!this.model.demo) BackgroundTasksBlockerBanner({ model: this.model, active: this.active && this.mounted })
        if (!this.model.demo) PromptCacheExpiryBanner({ model: this.model, sessionData: this.currentSessionData as Object as Record<string, Object> | undefined, catalogPrices: this.messages.replyCostPrices, pricesRevision: this.messages.replyCostPricesRevision, canCompact: this.sendCurrent() && this.model.canSend(), active: this.active && this.mounted, onCompact: async (): Promise<boolean> => await this.model.send((): boolean => this.sendCurrent(), '/compact') })
        this.composer()
      } else if (!this.model.canSend() && !this.model.decision) {
        if (this.model.takeoverOffered()) Row({space:Tokens.gap}) {
          if (this.model.takeoverCanResume()) Button(tr('agent_resume_session')).attributeModifier(ButtonStyles.secondary).enabled(!this.takingOver)
            .onClick((): void => { void this.takeOver(false); }).id('chat.takeover')
          Button(tr('agent_continue_session')).attributeModifier(ButtonStyles.quiet).enabled(!this.takingOver)
            .onClick((): void => { void this.takeOver(true); }).id('chat.continue')
        }.width('100%').justifyContent(FlexAlign.Center)
        if (this.model.claudeTakeoverOffered()) {
          ConversationClaudeTakeoverPanel({
            model: this.model,
            takingOver: this.takingOver,
            onTakeOver: (): void => { void this.takeOverClaude(); },
            onForkFallback: (): void => { void this.forkClaudeFallback(); }
          })
        }
        if (this.model.canAttach()) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('attach_live')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('attach_live', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('attach_live')).bindTips(tr('attach_live')).onClick((): void => { void this.model.attach((): boolean => this.sendCurrent()); })
        Text(this.model.agentInputNotice() ? this.dock.agentNotice() : tr('read_only'))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .padding(Tokens.page)
      }
    }.width('100%').onAreaChange((_before:Area,area:Area):void => {
      if (!this.isAssistantConversationRow()) return;
      const h=Number(area.height);if (h>0 && Math.abs(h-this.dock.assistantFooterHeight)>0.5) this.dock.assistantFooterHeight=h;
    })
  }
  @Builder interactionPane() {
    if (this.pendingHost !== 'none') this.decisionDock()
    else Scroll(this.controlsScroller) {
      ConversationInteractionDock({ dock: this.dock, controls: this.interactionContent,
        onOverflow: (): void => this.revealOverflowingActions() })
    }.width('100%').height('100%').enableScrollInteraction(!this.dock.assistantDockVisible || this.dock.controlsHeight>this.dock.maxControlsHeight()+1)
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
          onInsertToMain: (text: string): void => { if (!this.usesSideSplitPane) this.sideSheetOpen = false; this.dock.insertTextIntoDraft(text); },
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
        catalogPrices: this.messages.replyCostPrices,
        pricesRevision: this.messages.replyCostPricesRevision,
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
            FoldSplitContainer({ primary: (): void => this.readingSection(), secondary: (): void => this.interactionPane(),
              expandedLayoutOptions: { verticalSplitRatio: this.dock.ordinarySplitRatio() },
              foldedLayoutOptions: { verticalSplitRatio: this.dock.ordinarySplitRatio() },
              hoverModeLayoutOptions: { showExtraRegion: false }, animationOptions: null,
              onHoverStatusChange: (status: HoverModeStatus): void => {
                hilog.info(0x0000, 'PersonaLayout', 'fold=%{public}d hover=%{public}s rotation=%{public}d window=%{public}d',
                  status.foldStatus, String(status.isHoverMode), status.appRotation, status.windowStatusType);
              } }).onAreaChange((_old: Area, area: Area): void => { const height = Number(area.height); if (Number.isFinite(height) && height > 0 && Math.abs(height - this.dock.foldContainerHeight) > 0.1) this.dock.foldContainerHeight = height; })
          } else {
            Column() { this.readingSection() }.width('100%').layoutWeight(1).clip(true)
            if (this.forwardState.isPicking(this.model)) PhoneChatPickBar({source:this.model,state:this.forwardState})
            else if (this.pendingHost !== 'none') this.decisionDock()
            else Column() { this.interactionPane() }.width('100%')
              .height(Math.max(1, Math.min(this.dock.controlsHeight, this.dock.maxControlsHeight())))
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
      Column().width(0).height(0).bindSheet($$this.importantTurnsOpen, this.importantTurnsSheetContent(), { height: SheetSize.LARGE, detents: [SheetSize.MEDIUM, SheetSize.LARGE], preferType: this.dock.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM, dragBar: true, showClose: false, backgroundColor: Colors.sheetBackground, onDisappear: (): void => { this.importantTurnsOpen = false; } })
      Column().width(0).height(0).bindSheet($$this.replyCostSheetOpen, this.replyCostSheetBuilder(), {
        height: SheetSize.MEDIUM,
        detents: [SheetSize.MEDIUM, SheetSize.LARGE],
        preferType: this.dock.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM,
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
        preferType: this.dock.availableWidth >= 600 ? SheetType.CENTER : SheetType.BOTTOM,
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
      this.dock.contentTop = Number(area.globalPosition.y);
      if (Number.isFinite(width) && width > 0 && Math.abs(width - this.dock.availableWidth) > 1) this.dock.availableWidth = width;
      if (Number.isFinite(height) && height > 0 && Math.abs(height - this.dock.availableHeight) > 1) this.dock.availableHeight = height;
    })
  }
}

// Keep the actions in their catalogued containers. The local slots own visibility and pass
// live values to these controls without a reference to the Conversation host.
@ComponentV2
struct TranscriptNotice {
  @Require @Param error: string;
  @Event refresh: () => Promise<void> = (): Promise<void> => Promise.resolve();
  @Event retryReading: () => void = (): void => {};

  @Builder transcriptList() {
    if (this.error) Row({ space: Tokens.gap }) { Text(tr(this.error)).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).layoutWeight(1); Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick((): Promise<void> => this.refresh()) }.padding(Tokens.inset)
    else Button({ type: ButtonType.Circle }) {
      SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)])
    }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick((): void => this.retryReading())
  }
  build() { this.transcriptList() }
}

@ComponentV2
struct TranscriptLatest {
  @Require @Param latestDiameter: number;
  @Require @Param latestArrowSize: number;
  @Require @Param dark: boolean;
  @Event smoothJumpToLatest: () => void = (): void => {};

  @Builder readingContent() {
    Button({ type: ButtonType.Normal }) {
      Stack() {
        SymbolGlyph(IconActions.symbol('latest')).fontSize(String(this.latestArrowSize)+'vp')
          .fontWeight(FontWeight.Medium).fontColor([Colors.link])
          .width(this.latestArrowSize).height(this.latestArrowSize)
      }.width(this.latestDiameter).height(this.latestDiameter).borderRadius(this.latestDiameter/2).clip(true)
        .backgroundColor(Colors.styleID==='glass' ? Colors.elevatedGlass : Colors.surface)
        .backgroundBlurStyle(Colors.styleID==='glass' ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
        .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.floatingBorder(this.dark), radius: this.latestDiameter / 2 })
        .shadow(PhoneStyle.floatingElevation(this.dark))
    }.width(this.latestDiameter+10).height(this.latestDiameter).padding(0).backgroundColor(Color.Transparent)
      .accessibilityText(tr('latest')).bindTips(tr('latest')).id('chat.latest')
      .onClick(() => this.smoothJumpToLatest())
  }
  build() { this.readingContent() }
}

@ComponentV2
struct TranscriptNavigation {
  @Require @Param messages: ConversationMessages;
  @Param handoffComputer: ResourceRow | undefined = undefined;
  @Event admission: () => boolean = (): boolean => false;
  @Event onOpenInChatScreen: (row: ResourceRow) => void = (): void => {};
  @Builder readingContent() {
    Row({ space: Tokens.spaceS }) {
      if (this.handoffComputer && !this.messages.viewingHistory) {
        Button({ type: ButtonType.Capsule }) {
          Row({ space: 4 }) {
            SymbolGlyph($r('sys.symbol.display')).fontSize('13vp').fontColor([Colors.link]).accessibilityLevel('no')
            Text(tr('in_chat_screen_open')).fontSize(Tokens.typeSize('label', this.messages.environment.isCompactSlab)).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .fontWeight(FontWeight.Medium).fontColor(Colors.link).maxLines(1)
          }.padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
        }.constraintSize({ minHeight: 30 }).responseRegion(ButtonStyles.barTouchRegion(30)).backgroundColor(Colors.control).accessibilityText(tr('in_chat_screen_open'))
          .onClick((): void => { const computer = this.handoffComputer; if (this.admission() && computer) { Haptics.tap(); this.onOpenInChatScreen(computer); } }).id('chat.diagnostics.screen')
      }
      if (this.messages.userTurnCount >= 2) {
        Row({ space: Tokens.spaceXs }) {
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.up).fontSize('13vp').fontColor([Colors.ink])
          }.width(32).height(32).padding(0).responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
            .backgroundColor(Colors.control).accessibilityText(tr('chat_turn_prev')).bindTips(tr('chat_turn_prev'))
            .onClick((): void => this.messages.jumpToUserTurn(-1)).id('chat.turn.prev')
          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.down).fontSize('13vp').fontColor([Colors.ink])
          }.width(32).height(32).padding(0).responseRegion(ButtonStyles.touchRegion(Tokens.controlBar))
            .backgroundColor(Colors.control).accessibilityText(tr('chat_turn_next')).bindTips(tr('chat_turn_next'))
            .onClick((): void => this.messages.jumpToUserTurn(1)).id('chat.turn.next')
        }.alignItems(VerticalAlign.Center)
      }
    }.alignItems(VerticalAlign.Center)
  }
  build() { this.readingContent() }
}

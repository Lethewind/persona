import { ConversationMessages } from './ConversationMessages';
import { ConversationFrame, ConversationTranscriptReading } from './ConversationTranscriptReading';
import { inputMethod } from '@kit.IMEKit';
import { KeyCode } from '@kit.InputKit';
import { ComposerSize, restingComposerSize, ComposerReadingSize, composerReadingSize, composerTypeSample, CompactDraftRoom, compactDraftRoom } from '../core/ComposerSize';
import { ComposerIdentity, sessionComposerIdentity } from '../core/ComposerIdentity';
import { answerableHere, pendingDesktopProposal, waitsOnClaudeDesktop } from '../core/ConversationMetadata';
import type { DesktopSessionProposal } from '../core/ConversationMetadata';
import type { UIContext } from '@kit.ArkUI';
import { composerPopupLayout, ComposerPopupLayout } from '../core/ComposerPopupLayout';
import { ComposerOverlayWorkspace } from './ComposerOverlayWorkspace';
import { NativeEnvironment } from '../platform/NativeEnvironment';
import { DeviceLook } from './DeviceLook';
import type { JsonObject } from '../core/Domain';
import { insertMentionTrigger } from '../core/MentionMenu';
import type { MentionGroupKind, MentionRowItem } from '../core/MentionMenu';
import { MentionMenuModel } from './MentionMenuModel';
import { computeContextUsage } from '../core/ContextUsage';
import type { UnifiedContextUsage } from '../core/ContextUsage';
import { ComposerSuggestionChip, extractSessionSuggestions } from '../core/NextSuggestions';
import { ChatAttachments, ChatAttachment } from './ChatAttachments';
import { common } from '@kit.AbilityKit';
import { previewAttachment } from '../platform/NativePreview';
import { ClientModel } from './ClientModel';
import { ChatMessage, ResourceRow, Wire } from './Wire';
import { pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { InlinePasteOffer, resolveInlinePasteOffer } from '../core/ComposerPastePrompt';
import { clipboardOfferWatcher, NativeClipboardOfferWatcher } from '../platform/NativeClipboardOffer';
import { contextMeter } from '../core/ModelDisplay';
import { executeInlinePasteAction } from './ConversationWave38Support';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';
import { matchingSlashCommands as slashMatches, SlashCommandChoice, SlashContext } from '../core/SlashCommands';
import { sessionModeAvailable } from './SessionModes';
import { composerQueueRow } from './RelayDelivery';
import { extractComposerQueue } from '../core/ComposerQueue';
import type { ComposerQueueState } from '../core/ComposerQueue';
import { toastCenter } from './ToastCenter';

export interface DockWindowRect {
  width: number;
  height: number;
  top: number;
  fullScreen: boolean;
}

interface DockOwner {
  owner: ClientModel;
  generation: number;
  scope: string;
  target: string;
}

interface DockHost {
  messages: () => ConversationMessages;
  attachments: () => ChatAttachments;
  chooser: () => ComposerOverlayWorkspace;
  inlineField: () => TextAreaController;
  pageField: () => TextAreaController;
  actionsVisible: () => boolean;
  showContextMenu: () => boolean;
  attachmentSheet: () => boolean;
  orderedComposerTools: () => string[];
  getUIContext: () => UIContext | undefined;
  windowRect: (name: string) => DockWindowRect | undefined;
  stopEditor: () => void;
  closeAttachmentSheet: () => void;
  retireAnnotation: () => void;
  editAttachmentImage: (id: string) => void;
  notifyOverflow: (key: string) => void;
  composerPinned: (id: string) => boolean;
  tryHandleSlashSubmit: (draft: string) => boolean;
  admission: () => boolean;
  talkMode: () => boolean;
  shouldAutoRestoreFocus: () => boolean;
}

// Owned by Conversation, not the conditional decision or scroll surface. Read live
// inputs even in retained editor callbacks and after a send yields to another chat.
@ObservedV2
export class ConversationDecisionDockModel {
  private readonly host: DockHost;
  constructor(host: DockHost) { this.host = host; }

  private get messages(): ConversationMessages { return this.host.messages(); }
  private get attachments(): ChatAttachments { return this.host.attachments(); }
  private get chooser(): ComposerOverlayWorkspace { return this.host.chooser(); }
  private get inlineField(): TextAreaController { return this.host.inlineField(); }
  private get pageField(): TextAreaController { return this.host.pageField(); }
  private get actionsVisible(): boolean { return this.host.actionsVisible(); }
  private get showContextMenu(): boolean { return this.host.showContextMenu(); }
  private get attachmentSheet(): boolean { return this.host.attachmentSheet(); }
  private get orderedComposerTools(): string[] { return this.host.orderedComposerTools(); }
  get model(): ClientModel { return this.messages.model; }
  get environment(): NativeEnvironment { return this.messages.environment; }
  get mounted(): boolean { return this.messages.mounted; }
  get active(): boolean { return this.messages.active; }
  get viewingHistory(): boolean { return this.messages.viewingHistory; }
  get look(): DeviceLook { return this.messages.look; }
  get reading(): ConversationTranscriptReading { return this.messages.reading; }
  private composerPinned(id: string): boolean { return this.host.composerPinned(id); }
  private getUIContext(): UIContext | undefined { return this.host.getUIContext(); }
  private abilityContext(): common.UIAbilityContext | undefined {
    try { return this.getUIContext()?.getHostContext() as common.UIAbilityContext; } catch (_) { return undefined; }
  }
  sendCurrent(): boolean { return this.mounted && this.active && this.host.admission(); }

  private captureOwner(): DockOwner {
    const owner = this.model;
    return { owner: owner, generation: owner.connectionGeneration(), scope: owner.scope(), target: owner.target() };
  }
  private ownerCurrent(snapshot: DockOwner): boolean {
    return this.mounted && this.active && this.model === snapshot.owner && snapshot.owner.owns(snapshot.generation, snapshot.scope) &&
      snapshot.owner.target() === snapshot.target;
  }

  @Trace private uiRevision: number = 0;
  attach(): void { this.uiRevision++; }
  @Trace sending: boolean = false;
  private inlineTextInputActive: boolean = false;
  private pageTextInputActive: boolean = false;
  @Trace mentionMenu: MentionMenuModel = new MentionMenuModel();
  private attachmentOwner?: DockOwner;
  private attachmentRevision: number = 0;
  @Trace private attachmentReady: boolean = false;
  get attachmentKey(): string {
    const binding = this.attachmentOwner;
    return this.attachmentReady && binding && this.ownerCurrent(binding) ? binding.target : '';
  }
  private focusTimer: number = -1;
  @Trace clipboardOffer: NativeClipboardOfferWatcher = clipboardOfferWatcher;
  @Trace availableHeight: number = 800;
  @Trace availableWidth: number = 360;
  @Trace controlsHeight: number = 80;
  @Trace measuredDecision: string = '';
  @Trace fieldFocused: boolean = false;
  @Trace draftEditorOpen: boolean = false;
  @Trace modeMenuOpen:boolean=false;
  @Trace draftEditorFocused: boolean = false;
  @Trace inlineDraftLines: number = 1;
  private composingReturn: boolean = false;
  private allowLineBreak: boolean = false;
  private returnKeyMode: string = '';
  private modifierRevision: number = 0;
  private returnDispatching: boolean = false;
  private inputRevision: number = 0;
  private draftEditorOwner: string = '';
  selectionStart: number = 0;
  selectionEnd: number = 0;
  private parkedStart: number = 0;
  private parkedEnd: number = 0;
  refocusInline: boolean = false;
  @Trace editorDismissed: boolean = false;
  @Trace composerWidth: number = 360;
  @Trace composerFrameWidth: number = 0;
  @Trace composerFrameHeight: number = 0;
  @Trace editorLeft: number = 0;
  @Trace editorTop: number = 0;
  @Trace editorWidth: number = 0;
  @Trace editorHeight: number = 0;
  @Trace contentTop: number = 0;
  @Trace agentComposerHeight: number = 0;
  @Trace assistantFooterHeight: number = 0;
  @Trace assistantDockVisible: boolean = false;
  @Trace agentCountHeight: number = 0;
  @Trace foldContainerHeight: number = 0;
  @Trace dismissedNextStep: string = '';
  @Trace answeredNextStepId: string = '';
  @Trace nextStepAnswer: string = '';
  @Trace nextStepStateReady: boolean = false;

  // The same decision and composer measurements serve ordinary and folded windows.
  @Computed get restingSize(): ComposerSize { return restingComposerSize(this.environment.fontScale, this.environment.isCompactSlab); }
  composerActionSize(): number { return this.composerAvailable() ? this.restingSize.target : Tokens.touch; }
  inlineKeyboardAction(): boolean { return this.fieldFocused || this.environment.keyboardHeightPx > 0; }
  private leftActionWidth(size: number): number { return this.orderedComposerTools.length ? 0 : size; }
  hasInlineDictation(): boolean {
    return !this.orderedComposerTools.length && this.composerPinned('module/voice/dictation');
  }
  hasInlineDraftExpand(): boolean {
    return !this.orderedComposerTools.length && this.composerPinned('core/composer.expand') && this.offersDraftEditor();
  }
  hasComposerAction(): boolean {
    return this.sending || !!this.model.draft.trim() || this.attachments.attachments.length > 0 || !!this.model.sourceContext || this.primaryStop();
  }
  private trailingActionWidth(size: number): number {
    const explicitlyExpanded = this.fieldFocused || this.modeMenuOpen || this.model.draft.length > 0 ||
      this.attachments.attachments.length > 0 || !!this.model.sourceContext;
    const micWidth = !this.hasInlineDictation() ||
      (this.host.talkMode() && !explicitlyExpanded && this.composerAvailable()) ? 0 : size;
    return micWidth + (this.hasComposerAction() ? Tokens.touch : 0);
  }
  expandedComposer(): boolean {
    if (this.fieldFocused || this.modeMenuOpen || (!this.editorDismissed && this.model.draft.length > 0) ||
      this.attachments.attachments.length > 0 || !!this.model.sourceContext) return true;
    const candidate = this.environment.keyboardHeightPx === 0 && this.composerAvailable() ? this.restingSize.target : Tokens.touch;
    const leading = this.leftActionWidth(candidate);
    const available = this.composerWidth - leading - this.trailingActionWidth(candidate) - (leading ? 2 : 1) * Tokens.gap;
    return available < Tokens.minimumInput;
  }
  restingComposer(): boolean {
    return this.environment.keyboardHeightPx === 0 && !this.expandedComposer() && this.composerAvailable();
  }
  readonly composerStroke: number = 0.7;
  restingStrokePx(): number {
    try {
      return Math.max(1, Math.round(this.getUIContext()?.vp2px(this.composerStroke) ?? 1));
    } catch (_) { return 1; }
  }
  composerPadding(): Padding {
    try {
      if (!this.restingComposer() && !this.expandedComposer()) return { left: 5, right: 5, top: 3, bottom: 3 };
      // ArkUI lays out the border and padding separately. Round their combined
      // 4vp / 2vp insets once so the stroke cannot cost either edge a device pixel.
      const ui = this.getUIContext();
      if (!ui) return { left: Tokens.fine, right: Tokens.fine, top: 0, bottom: Tokens.gap };
      const stroke = this.restingStrokePx();
      const side = String(Math.max(0, Math.round(ui.vp2px(Tokens.fine)) - stroke)) + 'px';
      const end = String(Math.max(0, Math.round(ui.vp2px(this.expandedComposer() ? Tokens.gap : 2)) - stroke)) + 'px';
      return { left: side, right: side, top: this.expandedComposer() ? 0 : end, bottom: end };
    } catch (_) { return { left: Tokens.fine, right: Tokens.fine, top: 0, bottom: Tokens.gap }; }
  }
  @Computed get compactDraftSpace(): CompactDraftRoom | undefined {
    if (!this.uiRevision) return undefined;
    try {
      const env = this.environment;
      if (!env.isFullScreen || !env.windowWidthPx || !env.windowHeightPx || !env.safeBottomPx) return undefined;
      const ui = this.getUIContext();
      if (!ui) return undefined;
      const height = ui.px2vp(env.windowHeightPx);
      return compactDraftRoom(ui.px2vp(env.windowWidthPx),height,this.availableWidth,ui.px2vp(env.safeTopPx),
        Math.max(0,height-ui.px2vp(env.safeBottomPx)),ui.px2vp(env.keyboardHeightPx),env.isFullScreen,env.nativeHoverAvailable);
    } catch (_) { return undefined; }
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
  controlsPadding(): Padding {
    try {
      const resting = this.restingComposer(), side = resting || this.expandedComposer() ? Tokens.inset : Tokens.page;
      const space = this.expandedComposer() || this.assistantDockVisible && resting ? this.compactDraftSpace : undefined;
      const stack = space && this.stackedAgentDraft();
      // The native Agent tray has two units of bottom padding when its keyboard is closed.
      const top = stack ? Math.max(0, Tokens.fine - (this.environment.keyboardHeightPx > 0 ? 0 : 2) -
        (this.getUIContext()?.px2vp(this.restingStrokePx()) ?? 0)) : Tokens.gap;
      return { left: side, right: side, top: top, bottom: (resting || this.expandedComposer() ? Tokens.gap : Tokens.footer) + (space?.bottomLift ?? 0) };
    } catch (_) { return { left: Tokens.inset, right: Tokens.inset, top: Tokens.gap, bottom: Tokens.gap }; }
  }
  verticalActions(): boolean {
    // The tools are icon buttons with vp touch targets. Only wrap when their actual slots cannot fit.
    if (this.composerWidth < Tokens.composerNarrowActions) return true;
    const middle = this.composerColumns() - this.leftColumns() - this.sendColumns();
    return this.expandedComposer() && middle * this.composerWidth / this.composerColumns() < Tokens.page;
  }
  // The native grid keeps one editor mounted in both layouts. Pixel columns place each
  // control at its measured target even when it is wider than one twelfth of a phone.
  composerColumns(): number {
    try {
      return Math.max(1, Math.round(this.getUIContext()?.vp2px(this.composerWidth) ?? this.composerWidth));
    } catch (_) { return Math.max(1, Math.round(this.composerWidth)); }
  }
  sendColumns(): number {
    const size = this.composerActionSize();
    const trailing = this.trailingActionWidth(size);
    if (!this.expandedComposer() && trailing <= 0) return 0;
    const width = this.expandedComposer() ? Tokens.fine + (this.hasInlineDictation() ? size : 0) + (this.hasComposerAction() ? Tokens.fine + size : 0) :
      trailing + Tokens.gap;
    return Math.ceil(width * this.composerColumns() / this.composerWidth);
  }
  leftColumns(): number {
    const size = this.composerActionSize(), leading = this.leftActionWidth(size);
    const width = this.expandedComposer() ? Tokens.fine + leading + (this.inlineKeyboardAction() ? size + (leading ? Tokens.fine : 0) : 0) :
      leading + (leading ? Tokens.gap : 0);
    return Math.ceil(width * this.composerColumns() / this.composerWidth);
  }
  primaryStop(): boolean {
    return !this.model.draft.trim() && !this.attachments.attachments.length && this.composerAvailable() &&
      !this.model.hasSendableContext() && this.model.canStop();
  }
  maxControlsHeight(): number {
    // The shell already resizes this view to the top of the IME.
    if (this.environment.keyboardHeightPx > 0) return this.availableHeight;
    if (this.assistantDockVisible && this.model.selected.kind==='conversation') return this.availableHeight;
    if (!this.model.decision) return this.availableHeight*0.8;
    if (this.model.selected.kind === 'session') return this.availableHeight;
    const half = this.availableHeight * Tokens.decisionFraction;
    return this.model.decision.kind === 'question' ? Math.max(half, this.availableHeight - 72) : half;
  }
  mainDockSpace():number {
    try {
      const row=this.model.selected, env=this.environment, ui=this.getUIContext();
      if (!ui || !this.model.mainId || row.kind!=='conversation' || row.id!==this.model.mainId ||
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
    } catch (_) { return -1; }
  }
  agentCardsRoom(): number {
    if (this.floatsDraftHeader && this.compactDraftSpace) return this.preferredCardSpace(this.compactDraftSpace);
    const keyboard = this.environment.keyboardHeightPx > 0;
    let visibleBody=this.availableHeight, page=this.availableHeight;
    try {
      const ui = this.getUIContext(), windowName = ui?.getWindowName();
      const rect = windowName ? this.host.windowRect(windowName) : undefined;
      if (ui && rect) {
        const height=ui.px2vp(rect.height), width=ui.px2vp(rect.width), origin=ui.px2vp(rect.top);
        const topInset=Math.max(0,ui.px2vp(this.environment.safeTopPx));
        const bottomInset=this.environment.safeBottomPx>0 ? Math.max(0,ui.px2vp(rect.top+rect.height-this.environment.safeBottomPx)) : 0;
        const bottom=origin+height-Math.max(bottomInset,ui.px2vp(this.environment.keyboardHeightPx));
        // The Ark navigation header is outside Conversation. Its visible body already starts below that header.
        visibleBody=Math.max(0,Math.min(this.availableHeight,bottom-this.contentTop));
        const compact=rect.fullScreen && !this.environment.nativeHoverAvailable &&
          width<600 && height>width && Math.abs(width-this.availableWidth)<2;
        if (compact) {
          // The compact phone chat's half-page budget includes its header and excludes its safe areas.
          // Larger native cutouts and navigation indicators still take precedence.
          page=height-Math.max(Tokens.compactStatusInset,topInset)-Math.max(34,bottomInset);
        } else page=visibleBody;
      }
    } catch (_) { /* Before the window attaches, use the measured conversation pane. */ }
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
  ordinarySplitRatio(): number {
    const firstMeasure = this.model.decision && this.measuredDecision !== this.model.decision.id;
    const secondary = firstMeasure ? this.maxControlsHeight() : Math.max(1, Math.min(this.controlsHeight, this.maxControlsHeight()));
    return Math.max(1, (this.foldContainerHeight || this.availableHeight) - secondary) / secondary;
  }
  @Computed get readingSize(): ComposerReadingSize { return composerReadingSize(this.environment.fontScale); }
  @Computed get draftTracking(): number {
    if (!this.uiRevision) return 0;
    try {
      const ui = this.getUIContext(), size = this.readingSize;
      if (!ui) return 0;
      const nativeWidth = ui.px2vp(ui.getMeasureUtils().measureText({ textContent: composerTypeSample, fontSize: String(size.points) + 'vp' }));
      return Math.min(0, (size.sampleWidth - nativeWidth) / composerTypeSample.length);
    } catch (_) { return 0; }
  }
  private nativeDraftLines(width: number): number {
    try {
      const ui = this.getUIContext(), text = this.model.draft;
      if (!text) return 1;
      if (!ui) return this.inlineDraftLines;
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
    } catch (_) { return this.inlineDraftLines; }
  }
  @Computed get unreservedDraftLines(): number { return this.fieldFocused || this.draftEditorOpen ? this.inlineDraftLines : this.nativeDraftLines(this.composerWidth - 2 * Tokens.inset); }
  offersDraftEditor(): boolean {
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
  expandedFieldHeight(): number {
    return Math.min(this.inlineEditorMaxHeight(), this.readingSize.height(this.visibleDraftLines));
  }

  // Editor ownership, selection and IME submission survive changes of dock surface.
  setComposerTextInputFocus(page: boolean, focused: boolean): void {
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
  dismissEditor(): void {
    if (!this.fieldFocused) return;
    this.editorDismissed = true;
    this.host.stopEditor();
    try { this.getUIContext()?.getFocusController().clearFocus(); } catch (_) { /* Detached. */ }
    this.fieldFocused = false;
  }
  draftEditorCurrent(): boolean {
    return !!this.draftEditorOwner && this.draftEditorOwner === this.composerOwnerKey() &&
      this.sendCurrent() && this.composerAvailable();
  }
  rememberSelection(start: number, end: number): void {
    if (start >= 0 && end >= start) { this.selectionStart = start; this.selectionEnd = end; }
  }
  private parkSelection(): void { this.parkedStart = this.selectionStart; this.parkedEnd = this.selectionEnd; }
  private restoreSelection(field: TextAreaController): void {
    const length = this.model.draft.length;
    try { field.setTextSelection(Math.min(this.parkedStart, length), Math.min(this.parkedEnd, length)); } catch (_) { /* Detached. */ }
  }
  finishPageInput(): void {
    this.parkSelection();
    try { this.pageField.stopEditing(); } catch (_) { /* Detached. */ }
  }
  expandDraftEditor(): void {
    if (!this.sendCurrent() || !this.composerAvailable() || this.sending || this.model.draftLoading) return;
    this.draftEditorOwner = this.composerOwnerKey();
    this.refocusInline = this.fieldFocused;
    this.parkSelection();
    try { this.inlineField.stopEditing(); } catch (_) { /* Detached. */ }
    this.draftEditorOpen = true;
  }
  clearFocusTimer(): void {
    if (this.focusTimer !== -1) {
      clearTimeout(this.focusTimer);
      this.focusTimer = -1;
    }
  }
  requestFocusSafely(id: string, delayMs: number = 0): void {
    this.clearFocusTimer();
    if (delayMs > 0) {
      this.focusTimer = setTimeout((): void => {
        this.focusTimer = -1;
        if (!this.mounted || !this.active || !this.host.admission()) return;
        try { this.getUIContext()?.getFocusController().requestFocus(id); } catch (_) {}
      }, delayMs);
      return;
    }
    try { this.getUIContext()?.getFocusController().requestFocus(id); } catch (_) {}
  }
  focusDraftPage(): void {
    const owner = this.draftEditorOwner;
    try {
      this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
        if (this.draftEditorOpen && this.draftEditorOwner === owner && this.draftEditorCurrent()) {
          this.requestFocusSafely('chat.editor.input');
          this.restoreSelection(this.pageField);
        }
      }));
    } catch (_) { /* The editor has detached. */ }
  }
  draftPageGone(): void {
    const owner = this.draftEditorOwner;
    const focus = this.refocusInline && this.draftEditorCurrent();
    this.draftEditorFocused = false; this.refocusInline = false; this.draftEditorOwner = '';
    if (!focus) return;
    try {
      this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
        if (!this.draftEditorOpen && this.sendCurrent() && this.composerAvailable() && owner === this.composerOwnerKey()) {
          this.requestFocusSafely('chat.input');
          this.restoreSelection(this.inlineField);
        }
      }));
    } catch (_) { /* The editor has detached. */ }
  }
  draftEditorContextChanged(): void {
    if (this.draftEditorOpen && !this.draftEditorCurrent()) { this.refocusInline = false; this.draftEditorOpen = false; }
  }
  private returnActive():boolean {
    return this.look.returnSends && this.fieldFocused && this.sendCurrent() && !this.draftEditorOpen &&
      !this.modeMenuOpen && !this.actionsVisible && !this.chooser.session && !this.attachmentSheet && this.composerAvailable();
  }
  private shortcutSendAllowed(): boolean {
    return (this.draftEditorOpen ? this.draftEditorCurrent() : this.fieldFocused && this.sendCurrent()) &&
      !this.modeMenuOpen && !this.actionsVisible && !this.chooser.session && !this.attachmentSheet && this.composerAvailable();
  }
  private triggerShortcutSend(): boolean {
    if (!this.shortcutSendAllowed() || this.composingReturn || this.returnDispatching ||
      this.primaryStop() || !this.primaryEnabled()) return false;
    if (this.draftEditorOpen) {
      this.refocusInline = false;
      try { this.pageField.stopEditing(); } catch (_) { /* Detached. */ }
      if (!this.draftEditorCurrent()) return false;
      this.draftEditorOpen = false;
    }
    this.returnDispatching = true;
    this.sendDraft().finally((): void => { this.returnDispatching = false; });
    return true;
  }
  allowNextLineBreak():void {
    const revision=++this.inputRevision;
    this.allowLineBreak=true;
    setTimeout((): void => { if (this.inputRevision===revision) this.allowLineBreak=false; },0);
  }
  observeComposition(preview?: PreviewText): void {
    const composing = !!preview?.value;
    if (this.composingReturn && !composing) this.allowNextLineBreak();
    this.composingReturn = composing;
  }
  inputChanged(value: string, preview?: PreviewText): void {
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
    this.sendDraft().finally((): void => { this.returnDispatching=false; });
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
  observeReturnModifiers(event:KeyEvent):boolean {
    // Leave the actual key event to the editor and its IME, except Ctrl/Cmd+Enter which sends unconditionally.
    if (event.type===KeyType.Down) {
      this.modifierRevision++;
      this.returnKeyMode='';
    }
    if (event.keyCode!==KeyCode.KEYCODE_ENTER && event.keyCode!==KeyCode.KEYCODE_NUMPAD_ENTER) return false;
    const modified = (key: string): boolean => {
      try { return event.getModifierKeyState?.([key]) ?? false; } catch (_) { return false; }
    };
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
        try { this.inlineField.addText('\n'); return true; } catch (_) { return false; }
      }
      else if (this.softwareImeMayOwnReturn()) this.returnKeyMode = 'ime';
    } else if (event.type===KeyType.Up && this.returnKeyMode) {
      const revision=this.modifierRevision;
      setTimeout((): void => { if (revision===this.modifierRevision) this.returnKeyMode=''; },0);
    }
    return false;
  }
  submittedInline(key:EnterKeyType,event?:SubmitEvent):void {
    if (key!==EnterKeyType.Send || !this.returnActive()) return;
    event?.keepEditableState();
    if (this.composingReturn || this.allowLineBreak || this.returnKeyMode) return;
    this.returnSend();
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
  triggerMentionInput(groups?: readonly MentionGroupKind[]): void {
    const snapshot = this.captureOwner(), owner = snapshot.owner;
    if (!this.ownerCurrent(snapshot)) return;
    const caret = this.fieldFocused ? this.selectionEnd : owner.draft.length;
    const triggered = insertMentionTrigger(owner.draft, caret);
    owner.updateDraft(triggered.text);
    this.rememberSelection(triggered.caret, triggered.caret);
    this.mentionMenu.onDraftChange(owner, triggered.text, triggered.caret, groups);
    try {
      this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
        if (this.ownerCurrent(snapshot) && owner.draft === triggered.text && this.host.admission()) {
          this.requestFocusSafely('chat.input');
          try { this.inlineField.setTextSelection(triggered.caret, triggered.caret); } catch (_) {}
        }
      }));
    } catch (_) { /* The editor has detached. */ }
  }
  async pickMentionRow(row: MentionRowItem): Promise<void> {
    const snapshot = this.captureOwner(), owner = snapshot.owner, draft = owner.draft;
    if (!this.ownerCurrent(snapshot)) return;
    const outcome = await this.mentionMenu.pickRow(owner, row, draft);
    if (!this.ownerCurrent(snapshot) || owner.draft !== draft) return;
    if (outcome.nextDraft !== undefined) {
      owner.updateDraft(outcome.nextDraft);
      const caret = outcome.nextCaret ?? outcome.nextDraft.length;
      this.rememberSelection(caret, caret);
      try {
        this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
          if (this.ownerCurrent(snapshot) && owner.draft === outcome.nextDraft && this.host.shouldAutoRestoreFocus()) {
            this.requestFocusSafely('chat.input');
            try { this.inlineField.setTextSelection(caret, caret); } catch (_) {}
          }
        }));
      } catch (_) { /* The editor has detached. */ }
    }
  }
  quoteSelectionFromMessage(message: ChatMessage, selectedText: string): void {
    const model = this.model, generation = model.connectionGeneration(), scope = model.scope();
    const author = message.role === 'user' ? tr('chat_lift_me') : this.composerAgentName();
    model.quoteMessageContext(message, author, selectedText).then((stored: boolean): void => {
      if (!stored || !this.active || this.model !== model || !model.owns(generation, scope) ||
        model.target() !== message.ownerTarget || !model.sourceContext) return;
      try {
        this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
          if (this.active && this.host.admission() && model.owns(generation, scope) && model.target() === message.ownerTarget &&
            this.host.shouldAutoRestoreFocus()) {
            this.requestFocusSafely('chat.input');
          }
        }));
      } catch (_) { /* The editor has detached. */ }
    });
  }
  insertTextIntoDraft(text: string): void {
    const clean = (text || '').trim();
    if (!clean || !this.composerAvailable() || this.sending || this.model.draftLoading) return;
    const prev = this.model.draft.trim();
    const next = prev ? prev + '\n\n' + clean : clean;
    this.model.updateDraft(next.slice(0, Tokens.maxMessage));
    try {
      this.getUIContext()?.postFrameCallback(new ConversationFrame((): void => {
        if (this.active && this.host.admission() && this.host.shouldAutoRestoreFocus()) {
          this.requestFocusSafely('chat.input');
        }
      }));
    } catch (_) { /* The editor has detached. */ }
  }
  quoteTextFromImage(text: string): void {
    const clean = (text || '').trim();
    if (!clean) return;
    const quoted = clean.split(/\r?\n/).map((line: string): string => '> ' + line).join('\n');
    this.insertTextIntoDraft(quoted);
  }
  inlinePastePromptOffer(): InlinePasteOffer | null {
    return resolveInlinePasteOffer({
      focused: this.fieldFocused && !this.draftEditorOpen && !this.sending && !this.model.draftLoading,
      draft: this.model.draft,
      changeCount: this.clipboardOffer.inlineChangeCount,
      consumedChangeCount: this.clipboardOffer.inlineConsumedCount,
      detectedKind: this.clipboardOffer.inlineKind,
      supportsImagePaste: !this.model.agentInputNotice() && !this.messages.isCodexWaiting() && this.composerAvailable()
    });
  }

  async executeInlinePaste(offer: InlinePasteOffer): Promise<void> {
    const snapshot = this.captureOwner(), binding = this.attachmentOwner, revision = this.attachmentRevision;
    // The dock can switch models before the attachment monitor runs. A target alone is not an owner.
    const current = (): boolean => this.ownerCurrent(snapshot) && (offer.kind !== 'image' ||
      (this.attachmentReady && !!binding && this.attachmentOwner === binding && this.attachmentRevision === revision &&
        binding.owner === snapshot.owner && binding.generation === snapshot.generation &&
        binding.scope === snapshot.scope && binding.target === snapshot.target));
    if (!current()) return;
    await executeInlinePasteAction(snapshot.owner, this.attachments, this.clipboardOffer, offer, current);
  }

  // Admission is checked again after asynchronous attachment preparation or staging.
  composerOwnerKey(): string { return JSON.stringify([this.model.scope(), this.model.connectionGeneration(), this.model.target()]); }
  composerAvailable(): boolean {
    return this.active && !this.viewingHistory && (!this.model.decision || this.model.selected.kind === 'session' && !this.model.decisionBlocksMessage()) && this.model.canCompose();
  }
  primaryActionKey(): string {
    if (this.primaryStop()) return 'stop';
    if (this.model.stopPending() || this.sending || this.model.operationState === 'pending') return 'pending';
    return this.model.operationState === 'unknown' ? 'result_unknown' : 'send';
  }
  canOfflineStageTextDraft(): boolean {
    return !this.model.connected && !this.model.demo && this.model.isChat() && this.model.canCompose() &&
      !this.model.decisionBlocksMessage() && !this.attachments.busy && !this.model.draftLoading &&
      !this.attachments.attachments.length && !this.model.sourceContext && this.model.draft.trim().length > 0 &&
      this.model.operationState !== 'pending' && this.model.operationState !== 'unknown';
  }
  primaryEnabled(): boolean {
    const preparing = typeof this.attachments.hasPreparing === 'function' && this.attachments.hasPreparing();
    const onlineReady = this.model.canSend() && !this.model.stopPending() && !this.sending &&
      !this.attachments.busy && !preparing && !this.model.draftLoading &&
      (!this.attachments.attachments.length || !!this.attachmentKey) &&
      (this.model.draft.trim().length > 0 || this.attachments.attachments.length > 0 || this.model.hasSendableContext()) &&
      this.model.operationState !== 'pending' && this.model.operationState !== 'unknown';
    const offlineOptInReady = this.model.offlineQueueOptIn && !this.sending && this.canOfflineStageTextDraft();
    return this.sendCurrent() && (this.primaryStop() || onlineReady || offlineOptInReady);
  }
  private sendAnchor(): () => void {
    // Preparing attachments or staging the outbox can outlive the current viewport.
    const owner = this.model, epoch = this.reading.readingEpoch, motion = this.reading.sendAnchorMotion;
    return (): void => {
      if (this.sendCurrent() && this.model === owner && epoch === this.reading.readingEpoch && motion === this.reading.sendAnchorMotion) {
        this.reading.jumpToLatest();
      }
    };
  }
  async sendDraft(): Promise<void> {
    if (typeof this.attachments.hasPreparing === 'function' && this.attachments.hasPreparing()) {
      toastCenter.info(tr('chat_preparing_images'));
      return;
    }
    if (!this.sendCurrent() || this.sending || this.attachments.busy) return;
    if (!this.model.connected && this.model.offlineQueueOptIn && this.canOfflineStageTextDraft()) {
      const anchor = this.sendAnchor(), target = this.model.target(), scope = this.model.scope();
      if (await this.model.queueOfflineMessage(this.model.draft, false) && this.model.scope() === scope && this.model.target() === target) anchor();
      return;
    }
    if (!this.model.canSend()) return;
    if (!this.attachments.attachments.length && !this.model.sourceContext && this.host.tryHandleSlashSubmit(this.model.draft)) {
      return;
    }
    const anchor = this.sendAnchor();
    const files = this.attachments.attachments.length > 0;
    // A file selection must retain its original owner even before the chat monitor runs.
    const snapshot = files ? this.attachmentOwner : this.captureOwner();
    if (!snapshot) return;
    const current = (): boolean => this.sendCurrent() && this.ownerCurrent(snapshot) &&
      (!files || (this.attachmentReady && this.attachmentOwner === snapshot));
    if (!current()) return;
    const owner = snapshot.owner, draft = owner.draft, context = owner.sourceContext;
    if (!files) {
      const sent = await owner.send(current, undefined, anchor);
      if (sent && owner.demo && current() && typeof owner.refresh === 'function') void owner.refresh();
      return;
    }
    if (owner.demo) {
      const submitted = this.attachments.selectionSnapshot();
      const names = this.attachments.attachments.map((item: ChatAttachment): string => item.name).join(', ');
      const messageText = draft.trim() ? owner.prepareMessageText(draft, 'chat_context_image_note') : '[' + tr('annotate') + ': ' + names + ']';
      const sent = await owner.send(current, messageText, anchor);
      if (sent && current()) {
        this.attachments.clearDemo(submitted);
        if (owner.draft === draft && owner.sourceContext === context) {
          owner.sourceContext = '';
          owner.updateDraft('');
        }
        if (typeof owner.refresh === 'function') void owner.refresh();
      }
      return;
    }
    this.sending = true;
    try {
      const hasImage=this.attachments.attachments.some((item: ChatAttachment): boolean => item.kind==='image');
      const attachmentNote=hasImage ? 'chat_context_image_note' : 'chat_context_files_note';
      const prepared = await this.attachments.prepareSend(owner.prepareMessageText(draft,attachmentNote), current);
      if (!current()) return;
      const sent = await owner.sendPrepared(prepared, draft, context, current, anchor);
      if (sent && current() && prepared.overflowNoticeKey) {
        this.host.notifyOverflow(prepared.overflowNoticeKey);
      }
    } catch (error) { if (current()) this.attachments.errorKey = error instanceof Error && error.message.startsWith('chat_attachment_') ? error.message : 'chat_attachment_send_failed'; }
    finally { this.sending = false; }
  }
  welcomeCanAsk(): boolean {
    return this.composerAvailable() && !this.model.draftLoading && !this.model.draft && !this.model.sourceContext &&
      !this.attachments.busy && !this.attachments.attachments.length && !this.sending;
  }
  selectedNextStep(message: ChatMessage): string {
    return message.nextStep?.selected || (message.id === this.answeredNextStepId ? this.nextStepAnswer : '');
  }
  private nextStepCurrent(message: ChatMessage): boolean {
    return this.sendCurrent() && !this.selectedNextStep(message) && this.dismissedNextStep !== message.id && message.ownerTarget === this.model.target() &&
      this.model.messages.some((row: ChatMessage): boolean => row.id === message.id && !!row.nextStep &&
        JSON.stringify(row.nextStep) === JSON.stringify(message.nextStep));
  }
  dismissNextStep(message: ChatMessage): void {
    if (!this.nextStepCurrent(message)) return;
    this.dismissedNextStep = message.id;
    this.messages.syncTimeline();
    void this.model.captureView('next-step:' + this.model.target()).write(message.id).catch((): void => {});
  }
  canSendNextStep(): boolean {
    return this.nextStepStateReady && !this.sending && !this.model.draftLoading && !this.model.decision && this.model.canSend() &&
      !['pending', 'unknown'].includes(this.model.operationState);
  }
  async useNextStep(message: ChatMessage, label: string): Promise<void> {
    if (!this.canSendNextStep() || !this.nextStepCurrent(message)) return;
    const model = this.model, owner = this.composerOwnerKey(), epoch = this.reading.readingEpoch;
    const current = (): boolean => this.model === model && this.composerOwnerKey() === owner &&
      this.reading.readingEpoch === epoch && this.nextStepCurrent(message);
    this.sending = true;
    try {
      if (await model.send(current, label, this.sendAnchor()) && current()) {
        this.answeredNextStepId = message.id; this.nextStepAnswer = label;
        void model.captureView('next-step:' + model.target()).write(JSON.stringify({id:message.id,answer:label})).catch((): void => {});
      }
    } catch (error) { if (current()) model.reportError(error as Error); }
    finally { this.sending = false; }
  }
  restoreNextStep(epoch: number, key: string): void {
    this.dismissedNextStep = ''; this.answeredNextStepId = ''; this.nextStepAnswer = ''; this.nextStepStateReady = false;
    const saved = this.model.captureView('next-step:' + this.model.target());
    const current = (): boolean => saved.valid() && this.reading.readingEpoch === epoch && this.reading.readingKey === key;
    void saved.read().then((value: string): void => {
      if (!value || !current() || this.dismissedNextStep) return;
      if (value.startsWith('{')) {
        const record = Wire.parse(value);
        this.answeredNextStepId = Wire.text(record,'id'); this.nextStepAnswer = Wire.text(record,'answer');
      } else this.dismissedNextStep = value;
      this.messages.syncTimeline();
    }).catch((): void => {}).finally((): void => { if (current()) this.nextStepStateReady = true; });
  }
  closeAttachments(): void {
    this.attachmentRevision++;
    this.attachmentOwner = undefined;
    this.attachmentReady = false;
    // ChatAttachments detaches and empties the collection before its first await.
    void this.attachments.close();
  }
  syncAttachments(retry: boolean = false): void {
    if (!this.active) this.host.closeAttachmentSheet();
    const snapshot = this.captureOwner(), owner = snapshot.owner, previous = this.attachmentOwner;
    const eligible = this.ownerCurrent(snapshot) && owner.isChat();
    if (!retry && previous && previous.owner === owner && previous.scope === snapshot.scope && previous.target === snapshot.target) {
      if (eligible && previous.generation === snapshot.generation) return;
      // A system picker can pause the ability and reconnect the same local draft.
      if (this.mounted && this.attachmentReady && this.attachments.picking && !owner.demo && owner.isChat()) {
        if (eligible) {
          this.attachmentRevision++;
          this.attachmentOwner = snapshot;
        }
        return;
      }
    }
    this.closeAttachments();
    this.host.retireAnnotation();
    if (!eligible) return;
    const host = this.abilityContext();
    if (!host) return;
    const revision = this.attachmentRevision, row = owner.selected;
    this.attachmentOwner = snapshot;
    const current = (): boolean => this.attachmentRevision === revision && this.attachmentOwner === snapshot && this.ownerCurrent(snapshot);
    if (owner.demo) {
      this.attachments.openDemo(owner, host, row);
      this.attachmentReady = true;
      return;
    }
    this.attachments.busy = true;
    owner.restoreLocalDelivery().then(async (): Promise<void> => {
      if (!current()) return;
      await this.attachments.open(owner, host, row, current);
      if (!current()) return;
      this.attachmentReady = !this.attachments.errorKey;
      if (this.attachments.errorKey === 'chat_attachment_storage_unavailable') this.attachments.busy = true;
    }).catch((): void => {
      if (!current()) return;
      this.attachments.errorKey = 'chat_attachment_storage_unavailable';
      this.attachments.busy = true;
    });
  }
  async preview(item: ChatAttachment): Promise<void> {
    const snapshot = this.attachmentOwner, revision = this.attachmentRevision;
    if (!snapshot || !this.attachmentReady || !this.ownerCurrent(snapshot) || !this.attachments.attachments.includes(item)) return;
    if (snapshot.owner.demo && item.kind === 'image') {
      this.host.editAttachmentImage(item.id);
      return;
    }
    const host = this.abilityContext(); if (!host) return;
    try { await previewAttachment(host, item.localPath, item.name, item.mime); }
    catch (_) {
      if (revision === this.attachmentRevision && this.attachmentOwner === snapshot && this.ownerCurrent(snapshot)) {
        this.attachments.errorKey = 'preview_unavailable';
      }
    }
  }

  // Visible draft context and queued follow-ups always come from the current owner.
  @Computed get desktopWait(): boolean {
    if (!this.active || !this.model.connected || this.model.demo || this.model.decision || this.model.personaQuestions.length) return false;
    const row = this.model.selected;
    const live = this.model.sessions.find((item: ResourceRow): boolean => item.machine === row.machine && (item.session || item.id) === (row.session || row.id));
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
    return this.desktopWait && this.canSendNextStep() && answerableHere(this.model.messages, this.model.target(), (row: ChatMessage): boolean => this.nextStepCurrent(row));
  }
  @Computed get handoffComputer(): ResourceRow | undefined {
    return this.model.selectedScreenMachine();
  }
  agentNotice(): string {
    return tr(this.model.agentInputNotice()).replace('{computer}', (): string => this.model.machineName(this.model.selected.machine));
  }
  composerPlaceholder():string {
    if (this.model.agentInputNotice()==='agent_computer_holds') return this.agentNotice();
    if (this.model.selected.kind==='conversation') return tr('chat_ask_persona');
    if (this.model.agentQueuesMessages()) return tr('chat_queued_followup');
    if (this.messages.isCodexWaiting()) {
      return tr('codex_first_message_placeholder').replace('{computer}', (): string => this.messages.codexWaitingComputer());
    }
    return tr('session_message_to_agent').replace('{agent}',this.composerAgentName());
  }
  composerAgentName():string {
    const data=this.model.selected.data(), raw=Wire.text(data,'agent_label') || Wire.text(data,'launcher') || Wire.text(data,'agent') || Wire.text(data,'agent_type');
    const agent=raw.toLowerCase();
    const label=agent==='codex' ? 'Codex' : !agent || ['claude','claude-code','claude code'].includes(agent) ? 'Claude' : raw;
    return label;
  }

  @Computed get composerQueueState(): ComposerQueueState {
    if (!this.model.selected.id) return extractComposerQueue({});
    return extractComposerQueue(composerQueueRow(this.model).readData(), typeof this.model.pendingQueuedFollowUpCount === 'function' ? this.model.pendingQueuedFollowUpCount() : 0);
  }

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
    const matched = pool.find((row: ResourceRow): boolean =>
      (row.session || row.id) === targetSession &&
      (!selected.machine || row.machine === selected.machine) &&
      (!selected.manager || row.manager === selected.manager)
    );
    const source = matched || selected;
    return extractSessionSuggestions(source.data());
  }
  queueSendNowKey(owner: ClientModel = this.model, row: ResourceRow = this.model.selected): string {
    if (!row || !row.id) return '';
    return JSON.stringify([owner.scope(), row.machine, row.session || row.id]);
  }
  @Computed get quoteRemoveSize(): number { return Math.min(68,44*this.environment.fontScale); }
  @Computed get sessionIdentity(): ComposerIdentity {
    return sessionComposerIdentity(this.messages.currentSessionData, this.model.optimisticLaunchDisplayModel());
  }
  @Computed get unifiedContextUsage(): UnifiedContextUsage | null {
    const row = this.model.selected;
    if (!this.messages.isAssistantConversationRow()) return row.kind === 'session' ? computeContextUsage(this.messages.currentSessionData) : null;
    const usage = computeContextUsage(row.data() as Object as JsonObject);
    if (usage || !row.session || !row.machine) return usage;
    const session = this.model.sessions.find((item: ResourceRow): boolean => item.machine === row.machine && (item.session || item.id) === row.session);
    return session ? computeContextUsage(session.data() as Object as JsonObject) : null;
  }
  @Computed get contextWithoutWindow(): string {
    if (this.unifiedContextUsage) return '';
    const row = this.model.selected;
    const data = row.data(), session = this.model.revisionSessionRow().data();
    if (Wire.bool(data, 'usage_unknown') || Wire.bool(session, 'usage_unknown')) return '';
    return contextMeter(Wire.number(data, 'context_tokens') || Wire.number(session, 'context_tokens'), 0, tr);
  }
  slashContext(): SlashContext {
    const sel = this.model.selected, data: Record<string, Object> = sel.kind === 'session' ? sel.data() : {};
    const machine = this.model.machines.find((m: ResourceRow): boolean => m.id === sel.machine), md: Record<string, Object> = machine ? machine.data() : {};
    return { assistant: this.messages.isAssistantConversationRow(), assistantPicker: pickerAvailable(true, this.model.features),
      session: sel.kind === 'session', features: this.model.features, canAskSide: this.model.canAskOnTheSide(sel),
      permissions: sessionModeAvailable(sel, 'permission_mode'), data, state: sel.state || Wire.text(data, 'status'),
      machineOnline: Wire.bool(md, 'online'), machineClear: Wire.text(md, 'session_clear') };
  }
  matchingSlashCommands(): SlashCommandChoice[] { return slashMatches(this.slashContext(), this.model.draft); }

  chooserLayout(heights: number[]): ComposerPopupLayout {
    let width = this.availableWidth, top = 0, naturalHeight = 0;
    try {
      const context = this.getUIContext();
      if (context) {
        naturalHeight = context.px2vp(heights.reduce((sum: number, value: number): number => sum + Math.round(context.vp2px(value)), 0) +
          Math.max(0, heights.length - 1) * Math.round(context.vp2px(Tokens.divider)));
        width = context.px2vp(this.environment.windowWidthPx) || width;
        top = context.px2vp(this.environment.safeTopPx);
      }
    } catch (_) { /* Use the measured pane when the window detaches. */ }
    if (!naturalHeight) naturalHeight = heights.reduce((sum: number, value: number): number => sum + value, 0);
    return composerPopupLayout({ left: this.editorLeft, top: this.editorTop, width: this.editorWidth, height: this.editorHeight },
      { width: width, top: top, bottom: this.contentTop + this.availableHeight },
      Math.max(...heights), naturalHeight, this.environment.fontScale,
      { ordinaryWidth: Tokens.popupWidth, maximumWidth: Tokens.readingMax, margin: Tokens.page });
  }

  measureDecision(height: number): void {
    if (!this.model.decision || !Number.isFinite(height) || height <= 0) return;
    this.measuredDecision = this.model.decision.id;
    this.measureControls(height);
  }
  measureControls(height: number): boolean {
    if (!Number.isFinite(height) || height <= 0 || Math.abs(height - this.controlsHeight) <= 1) return false;
    this.controlsHeight = height;
    this.reading.dockHeightChanged();
    return true;
  }
  blurInline(): void {
    this.fieldFocused = false;
    this.composingReturn = false;
    this.returnKeyMode = '';
    this.modifierRevision++;
    this.allowLineBreak = false;
    this.inputRevision++;
  }
}

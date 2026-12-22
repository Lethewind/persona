import { ConversationMessages, inlineWorkLimit } from '../models/ConversationMessages';
import { ConversationLine } from '../models/ConversationTranscriptReading';
import { PhoneForwardSentCard } from './PhoneChatForward';
import { awaitingApprovalStepIds } from '../core/ApprovalWait';
import { deviceLookQuoteInk } from '../core/DeviceLook';
import { parseMarkdown, MarkdownInline, markdownInlineText, structuredBubble } from '../core/Markdown';
import { Theme } from '@kit.ArkUI';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { nativeMessageTheme } from '../design/LookTheme';
import { AssistantMessage } from './AssistantMessage';
import { AgentEventLine } from './AgentEventLine';
import { agentEventDisplay, AgentEventDisplay, eventClock, recordedDuration } from '../core/AgentEvents';
import { transcriptRecord } from '../core/Domain';
import type { ToolInspectionStep, TranscriptItem } from '../core/Domain';
import { ConversationWork } from './ConversationWork';
import { MentionHistorySources } from './MentionReferences';
import { TranscriptImage } from './TranscriptImage';
import { BeautifulElapsedTimer, PixelLoader } from './BeautifulUI';
import { messageAttachmentImages, transcriptItemSourceMachine, transcriptItemImageVersion } from '../core/MessageImageGallery';
import type { MessageImageGalleryEntry, LoadedMessageImage, ConversationPhotoRequest } from '../core/MessageImageGallery';
import { MarkdownText } from './MarkdownText';
import { ChatMessage, ResourceRow } from '../models/Wire';
import { MessagePictureBlock } from './MessagePictureBlock';
import { ReplyFileRows } from './ReplyFileRows';
import { ReplyModelLabel } from './ReplyModelLabel';
import { CardReplyOutboxLabel, CardReplyReceiptRow } from './CardReplyNote';
import { QuoteBarView } from './QuoteBarView';
import { SideRequestLabel } from './SideRequestLabel';
import { Tokens } from '../design/Tokens';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Colors } from '../design/Colors';
import { workingTurnLabel } from '../core/PhoneDate';
import { WorkingArcSpinner } from './StatusMotionMarks';
import { TurnChangesCard } from './WorkStepsCard';
import { WorkflowCallCard, SubagentCard } from './WorkflowSubagentCards';
import { workflowRunId } from '../core/WorkflowCards';
import type { SubagentItem, WorkflowRun } from '../core/WorkflowCards';
import { BotmuxMessagesView } from './BotmuxMessagesView';
import { extractBotmuxRepliesFromWork } from '../core/BotmuxPresentation';
import type { BotmuxSyntheticReply } from '../core/BotmuxPresentation';
import type { TurnChangedFile, TurnChangeSet } from '../core/WorkPresentation';

const EMPTY_AGENT_EVENT: AgentEventDisplay = { label: '', title: '', body: '', meta: '', tone: 'normal' };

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
    try {
      const ui = this.getUIContext();
      let width = 0;
      for (const block of blocks) {
        const quoted = block.kind === 'quote';
        const paragraph = quoted && block.children.length === 1 ? block.children[0] : block;
        if (paragraph.kind !== 'paragraph' || paragraph.inlines.some((node: MarkdownInline): boolean => node.kind !== 'text')) return this.maximum;
        const size = Tokens.userBody + 'fp';
        for (const line of markdownInlineText(paragraph.inlines).split('\n')) {
          width = Math.max(width, ui.px2vp(ui.getMeasureUtils().measureText({ textContent: line, fontSize: size })));
        }
      }
      return Math.min(this.maximum, Math.ceil(width) + 2 * Tokens.inset + 2);
    } catch (_) { return this.maximum; }
  }
  build() {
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
    this.timer = setInterval((): void => { this.now = Date.now(); }, 1000);
  }
  aboutToDisappear(): void { this.visible = false; this.syncClock(); }
  build() {
    Text(workingTurnLabel(this.start, this.now, tr))
      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontFeature(Tokens.tabularNumerals)
      .fontColor(Colors.secondary)
      .onVisibleAreaChange([0,1], (shown: boolean, ratio: number): void => {
        const visible = shown && ratio > 0;
        if (this.visible !== visible) { this.visible = visible; this.syncClock(); }
      })
  }
}

@ComponentV2
export struct ConversationMessageRow {
  @Require @Param messages: ConversationMessages;
  @Require @Param line: ConversationLine;
  @Event showPhoto: (request: ConversationPhotoRequest) => void = (): void => {};
  @Event editReceivedImage: (image: LoadedMessageImage) => void = (): void => {};
  @Event onOpenFile: (path: string) => void = (): void => {};
  @Event handleChatLink: (address: string) => void = (): void => {};
  @Event onLink: (address: string) => void = (): void => {};
  @Event onOpenResource: (row: ResourceRow) => void = (): void => {};
  @Event createTodoFromSelection: (text: string) => Promise<void> = (): Promise<void> => Promise.resolve();
  @Event insertTextIntoDraft: (text: string) => void = (): void => {};
  @Event quoteTextFromImage: (text: string) => void = (): void => {};
  @Event onForwardOrigin: (row: ResourceRow, item: string) => void = (): void => {};
  @Event openSubagentSession: (session: string) => void = (): void => {};
  @Event handleTurnReview: (changes: TurnChangeSet) => void = (): void => {};
  @Event handleTurnReviewFile: (file: TurnChangedFile, changes: TurnChangeSet) => void = (): void => {};
  @Event jumpToCardLine: (lineId: string) => void = (): void => {};
  @Event sendCurrent: () => boolean = (): boolean => false;
  @BuilderParam inlineEdit: () => void;

  @LocalBuilder workImages(step: ToolInspectionStep, thumbnail?: TranscriptItem) {
    ForEach(thumbnail ? [thumbnail] : step.images.slice(), (item: TranscriptItem): void => {
      TranscriptImage({ model: this.messages.model, itemId: item.id, active: this.messages.active && this.line.message!.ownerTarget === this.messages.model.target(),
        sourceKey: this.messages.imageKey(this.line.message!, 'tool', item.id), galleryEntries: this.messages.imageGallery,
        galleryIndex: this.messages.imageIndex(this.line.message!, 'tool', item.id),
        maximumThumbnailWidth: thumbnail ? Tokens.toolThumbnailWidth : Math.max(1, Math.round(Math.min(Tokens.readingMax, this.messages.bubbleMaximum))),
        maximumThumbnailHeight: thumbnail ? Tokens.toolThumbnailHeight : Math.max(1, Math.round(Math.min(Tokens.readingMax, this.messages.bubbleMaximum))),
        fillTile: !!thumbnail, tileRadius: thumbnail ? Tokens.radiusBadge : -1, hideCornerBadge: !!thumbnail, label: thumbnail ? tr('image') : '',
        sourceMachine: transcriptItemSourceMachine(item), imageVersion: transcriptItemImageVersion(item),
        onPreview:(request: ConversationPhotoRequest): void => this.showPhoto(request), onEdit: (image: LoadedMessageImage): void => this.editReceivedImage(image),
        onAskPersonaText:(text: string): void => this.insertTextIntoDraft(text), onQuoteText:(text: string): void => this.quoteTextFromImage(text),
        onCreateTodoText:(text: string): Promise<void> => this.createTodoFromSelection(text) })
    }, (item: TranscriptItem): string => this.messages.imageKey(this.line.message!, 'tool', item.id) +
      ':' + transcriptItemSourceMachine(item) + ':' + transcriptItemImageVersion(item))
  }
  @Computed get sources(): MessageImageGalleryEntry[] {
    return messageAttachmentImages(this.line.message!, this.messages.model.target());
  }
  @Builder userImages() {
    if (this.sources.length > 0) {
      MessagePictureBlock({
        model: this.messages.model,
        sources: this.sources,
        active: this.messages.active && this.line.message!.ownerTarget === this.messages.model.target(),
        alignEnd: true,
        maxWidth: this.messages.bubbleMaximum,
        messageId: this.line.message!.id,
        galleryEntries: this.messages.imageGallery,
        galleryIndices: this.messages.imageIndices,
        onPreview: (request: ConversationPhotoRequest): void => this.showPhoto(request),
        onEdit: (image: LoadedMessageImage): void => this.editReceivedImage(image),
        onAskPersonaText: (text: string): void => this.insertTextIntoDraft(text),
        onQuoteText: (text: string): void => this.quoteTextFromImage(text),
        onCreateTodoText: (text: string): Promise<void> => this.createTodoFromSelection(text)
      })
    } else if (this.line.message!.localImageCount > 0) {
      Text(tr('photos') + ' · ' + this.line.message!.localImageCount).fontSize(Tokens.meta).minFontScale(Tokens.typeMinScaleFor(Tokens.meta)).maxFontScale(Tokens.interfaceScaleFor(Tokens.meta)).fontColor(Colors.secondary)
    }
  }
  @Builder workBody() {
    ConversationWork({
      work: this.line.message!.work!, ownerTarget: this.line.message!.ownerTarget,
      awaitingStepIds: this.line.message!.historical || this.line.message!.ownerTarget !== this.messages.model.target() ? [] : awaitingApprovalStepIds(
        this.messages.model.pendingDecisions, this.line.message!.work!.inspectionSteps,
        this.messages.model.selected.machine, this.messages.model.selected.session || this.messages.model.selected.id),
      beautifulStyle: this.messages.model.style === 'beautiful',
      batch: this.line.workBatch, batched: this.line.message!.work!.inspectionSteps.length > inlineWorkLimit,
      continuation: this.line.continuation, joinsNext: this.line.joinsNext,
      liveSummary: this.line.message!.liveSummary, providerRetry: this.line.message!.providerRetry,
      expanded: this.line.continuation || (this.line.soleProcessGroup ?
        !this.messages.closedSoloGroups.includes(this.line.message!.id) : this.messages.expanded.includes(this.line.message!.id)),
      hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
      images: this.workImages, ready: this.messages.workReady, active: this.messages.active,
      onToggle: (): void => this.messages.toggleWorkGroup(this.line),
      onLoad: (): void => { if (this.messages.active) void this.messages.model.expandWork(this.line.message!); }
    })
    if (!this.line.joinsNext && this.line.message!.replySource && this.line.message!.ownerTarget === this.messages.model.target()) {
      ConversationReplyAttribution({ messages: this.messages, line: this.line })
    }
  }
  @Builder taskInstructions() {
    Column({ space: Tokens.spaceS }) {
      Text(tr('relation_task_instructions')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontWeight(FontWeight.Medium)
        .fontColor(Colors.secondary).id('chat.task.instructions.'+this.line.message!.itemId)
      MarkdownText({ documents:this.messages.documents, text:this.line.message!.text, transcript:true, agentTranscript:true, ownMessage:true,
        ownWidth:Math.max(1,Math.min(Tokens.readingMax,this.messages.availableWidth - 2 * Tokens.page) - 2 * Tokens.inset),
        messageId:this.line.message!.id, clipped:this.line.message!.userTextClipped, messageInk:Colors.ink,
        readOriginal: (): Promise<string> => this.messages.model.readFullUserText(this.line.message!), hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
        onBodyTap:(): void => this.messages.toggleMessageTime(this.line.message!), workspaceRoot:this.messages.markdownWorkspace,
        onOpenFile:(path: string): void => this.onOpenFile(path), onLink:(address: string): void => this.onLink(address) })
    }.width('100%').constraintSize({ maxWidth: Tokens.readingMax }).alignItems(HorizontalAlign.Start)
      .padding(Tokens.inset).backgroundColor(this.messages.environment.dark ? Colors.surface : Colors.grouped)
      .borderRadius(Tokens.card).id('chat.lift.source.'+this.line.id)
  }

  @Builder messageBody() {
    if (this.line.message!.role === 'work' && this.line.message!.running && !this.line.message!.work) {
      Row({ space: 6 }) {
        if (this.messages.model.style === 'beautiful') {
          PixelLoader({ pattern: 'drive', tint: Colors.ink, active: this.messages.active, identity: 'chat.bui.work.pixel.' + this.line.message!.id })
          Text(tr('working'))
            .fontSize(Tokens.typeSize('caption', this.messages.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
          BeautifulElapsedTimer({ startedAt: this.line.message!.at, active: this.messages.active, identity: 'chat.bui.work.timer.' + this.line.message!.id })
        } else {
          WorkingArcSpinner({ diameter: 14, tint: Colors.working, surface: Color.Transparent, showCoreDot: false })
          RunningTurnLabel({ start: this.line.message!.at, active: this.messages.active })
        }
      }.alignItems(VerticalAlign.Center).id('chat.work.' + this.line.message!.id)
    } else if (this.line.message!.work) {
      this.workBody()
      Repeat<WorkflowRun>(this.messages.workflowsForWork(this.line.message!.work!)).each((wf: RepeatItem<WorkflowRun>): void => {
        WorkflowCallCard({ run: wf.item, onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId) }) }).key((run: WorkflowRun): string => workflowRunId(run))
      Repeat<SubagentItem>(this.messages.subagentsForWork(this.line.message!.work!)).each((sub: RepeatItem<SubagentItem>): void => {
        SubagentCard({ subagent: sub.item, onOpenAgent: (sessionId: string): void => this.openSubagentSession(sessionId) }) }).key((subagent: SubagentItem): string => subagent.id)
      if (this.messages.model.botmuxDisplayMode === 'decode') {
        Repeat<BotmuxSyntheticReply>(extractBotmuxRepliesFromWork(this.line.message!.work!)).each((reply: RepeatItem<BotmuxSyntheticReply>): void => {
          BotmuxMessagesView({
            itemId: reply.item.itemId,
            role: 'assistant',
            rawText: reply.item.botmux.text,
            botmux: reply.item.botmux,
            at: reply.item.at || this.line.message!.at || 0,
            locale: this.messages.displayLanguage() || '',
            workspaceRoot: this.messages.markdownWorkspace,
            onOpenFile: (path: string): void => this.onOpenFile(path),
            onLink: (address: string): void => this.handleChatLink(address)
          })
        }).key((reply: BotmuxSyntheticReply): string => reply.id)
      }
      if (this.line.message!.turnChanges && (this.line.soleProcessGroup ?
        !this.messages.closedSoloGroups.includes(this.line.message!.id) : this.messages.expanded.includes(this.line.message!.id))) {
        TurnChangesCard({
          changes: this.line.message!.turnChanges!,
          onOpenFile: (path: string): void => this.onOpenFile(path),
          onReview: (changes: TurnChangeSet): void => this.handleTurnReview(changes),
          onReviewFile: (file: TurnChangedFile, changes: TurnChangeSet): void => this.handleTurnReviewFile(file, changes)
        })
      }
    }
    if (this.line.message!.id === this.messages.issueEchoId && this.messages.sessionIssue) {
      AgentEventLine({ event: this.messages.sessionIssue ?? EMPTY_AGENT_EVENT, identity: this.messages.model.target() + ':' + this.line.message!.id })
    } else if (this.line.message!.event) {
      if (this.line.message!.event!.kind === 'model_change') {
        Row({space:8}) {
          Divider().layoutWeight(1).color(Colors.divider)
          Text(tr('chat_model_change').replace('{from}', this.line.message!.event!.text || '').replace('{to}', String(this.line.message!.event!.model || '')))
            .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary).constraintSize({maxWidth:'86%'}).textAlign(TextAlign.Center)
          Divider().layoutWeight(1).color(Colors.divider)
        }.width('100%').padding({top:8,bottom:8})
      } else if (this.line.message!.event!.kind === 'turn_duration') {
        Text(tr('ev_elapsed') + ' · ' + recordedDuration(transcriptRecord(this.line.message!.event!.turn_duration)?.duration_ms))
          .fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
      } else {
        AgentEventLine({ event: agentEventDisplay(this.line.message!.event!, tr), sourceMessage: this.line.message!.event!.kind === 'text',
          model: this.messages.model, message: this.line.message!, active: this.messages.active && this.sendCurrent(),
          onLink: (address: string): void => this.line.message!.supervisionActivity ? this.handleChatLink(address) : this.onLink(address), hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
          identity: this.messages.model.target() + this.line.message!.id,
          clock: eventClock(this.line.message!.event!.ts), collaborationRolesEnabled: !!this.line.message!.supervisionActivity })
      }
    }
    if (this.line.message!.queued) Text(tr('ev_queued')).fontSize(Tokens.caption).minFontScale(Tokens.typeMinScaleFor(Tokens.caption)).maxFontScale(Tokens.interfaceScaleFor(Tokens.caption)).fontColor(Colors.secondary)
    if (this.line.message!.source) {
      if (this.messages.model.sentForwards(this.line.message!).length) PhoneForwardSentCard({model:this.messages.model,message:this.line.message!,
        onOpen:(row:ResourceRow,item:string):void => this.onForwardOrigin(row,item)})
      MentionHistorySources({ model: this.messages.model, message: this.line.message!, active: this.messages.active,
        onOpen: (row: ResourceRow): void => this.onOpenResource(row) })
    }
    if (this.line.message!.taskBrief && this.line.message!.text) this.taskInstructions()
    if (this.line.message!.role === 'user') {
      if (this.line.message!.ownerTarget === this.messages.model.target()) this.userImages()
    } else if (this.line.message!.ownerTarget === this.messages.model.target() && this.sources.length > 0) {
      MessagePictureBlock({
        model: this.messages.model,
        sources: this.sources,
        active: this.messages.active,
        alignEnd: false,
        maxWidth: Math.min(Tokens.readingMax, this.messages.availableWidth - 2 * Tokens.page),
        messageId: this.line.message!.id,
        galleryEntries: this.messages.imageGallery,
        galleryIndices: this.messages.imageIndices,
        onPreview: (request: ConversationPhotoRequest): void => this.showPhoto(request),
        onEdit: (image: LoadedMessageImage): void => this.editReceivedImage(image),
        onAskPersonaText: (text: string): void => this.insertTextIntoDraft(text),
        onQuoteText: (text: string): void => this.quoteTextFromImage(text),
        onCreateTodoText: (text: string): Promise<void> => this.createTodoFromSelection(text)
      })
    }
    if (this.line.message!.filePaths.length > 0) ReplyFileRows({
      model: this.messages.model, messageId: this.line.message!.id, filePaths: this.line.message!.filePaths,
      machineId: this.messages.model.selected.machine || this.messages.model.mainMachineId || '', cwd: this.messages.model.selected.path || '~',
      bubbleMaximum: this.messages.bubbleMaximum, foldLabelTemplate: tr('chat_reply_files_count'), reduceMotion: this.messages.environment.reduceMotion,
      onOpenFile: (path: string): void => this.onOpenFile(path)
    })
    if (this.kind === 'receipt') {
      CardReplyReceiptRow({ item: this.messages.cardReplyReceipt(this.line.message!.id)!, onJumpToCard: (lineId: string): void => this.jumpToCardLine(lineId) })
    } else if (this.kind === 'editing') {
      this.inlineEdit()
    } else if (this.kind === 'decoded') {
      BotmuxMessagesView({
        itemId: this.line.message!.id,
        role: this.line.message!.role,
        rawText: this.line.message!.text,
        botmux: this.line.message!.botmux!,
        at: this.line.message!.at || 0,
        locale: this.messages.displayLanguage() || '',
        clipped: this.line.message!.userTextClipped,
        workspaceRoot: this.messages.markdownWorkspace,
        onReadOriginal: (): Promise<string> => this.messages.model.readFullUserText(this.line.message!),
        onOpenFile: (path: string): void => this.onOpenFile(path),
        onLink: (address: string): void => this.handleChatLink(address)
      })
    } else if (this.kind === 'text') {
      if (this.line.message!.role === 'user' && this.messages.model.sideRequestFor(this.line.message!)?.isSideRequest) {
        SideRequestLabel({ note: this.messages.model.sideRequestFor(this.line.message!)!.note, messageId: this.line.message!.id })
      }
      if (this.line.message!.role === 'user' && this.messages.cardReplyPlan.outboxBadgeMessageIds.has(this.line.message!.id)) {
        CardReplyOutboxLabel({ messageId: this.line.message!.id })
      }
      if (this.line.message!.role === 'user' && this.messages.quoteSplit(this.line.message!).hasQuotes) {
        QuoteBarView({ quotes: this.messages.quoteSplit(this.line.message!).quotes, messageId: this.line.message!.id, maxWidthVp: this.messages.messageMaximum(this.line.message!), compact: this.messages.environment.isCompactSlab })
      }
    }
  }

  @Computed get kind(): string { return this.messages.bodyKind(this.line.message!); }

  // A plain bubble lives in the host. Its empty prefix must not consume a Column gap.
  @Computed get hasContent(): boolean {
    const message = this.line.message!;
    if (this.line.continuation || message.work || (message.role === 'work' && message.running)) return true;
    if (message.event || (message.id === this.messages.issueEchoId && this.messages.sessionIssue)) return true;
    if (message.queued || message.source || (message.taskBrief && message.text) ||
      message.filePaths.length > 0 || this.sources.length > 0) return true;
    if (this.kind === 'receipt' || this.kind === 'editing' || this.kind === 'decoded') return true;
    if (message.role !== 'user') return false;
    if (message.ownerTarget === this.messages.model.target() && message.localImageCount > 0) return true;
    return this.kind === 'text' && (!!this.messages.model.sideRequestFor(message)?.isSideRequest ||
      this.messages.cardReplyPlan.outboxBadgeMessageIds.has(message.id) || this.messages.quoteSplit(message).hasQuotes);
  }

  build() {
    Column({ space: Tokens.gap }) {
      if (this.line.continuation) this.workBody()
      else this.messageBody()
    }.width('100%').alignItems(this.line.message!.role === 'user' && !this.line.message!.taskBrief ? HorizontalAlign.End : HorizontalAlign.Start)
      .visibility(this.hasContent ? Visibility.Visible : Visibility.None)
  }
}

@ComponentV2
export struct ConversationMessageBubble {
  @Require @Param messages: ConversationMessages;
  @Require @Param line: ConversationLine;
  @Event showPhoto: (request: ConversationPhotoRequest) => void = (): void => {};
  @Event editReceivedImage: (image: LoadedMessageImage) => void = (): void => {};
  @Event onOpenFile: (path: string) => void = (): void => {};
  @Event handleChatLink: (address: string) => void = (): void => {};
  @Event onOpenResource: (row: ResourceRow) => void = (): void => {};
  @Event quoteSelectionFromMessage: (message: ChatMessage, text: string) => void = (): void => {};
  @Event createTodoFromSelection: (text: string) => Promise<void> = (): Promise<void> => Promise.resolve();
  private readSelection(text: string): void {
    const message = this.line.message!;
    void this.messages.readAloudText(text, this.messages.model.selected.title || tr('persona'), (message.itemId || message.id) + ':sel');
  }
  @Builder messageBody() {
    WithTheme({ colorMode: this.messages.environment.dark ? ThemeColorMode.DARK : ThemeColorMode.LIGHT,
      theme: nativeMessageTheme(this.messages.look, this.messages.model.style, this.line.message!.role === 'user', this.messages.environment.dark) }) {
      MessageSurface({
        sourceId:'chat.lift.source.'+this.line.id,
        agentTranscript:!this.messages.isAssistantConversationRow(),
        personaReply:this.line.message!.role === 'assistant' && this.messages.isAssistantConversationRow(),
        own: this.line.message!.role === 'user',
        structured: this.line.message!.role === 'user' && structuredBubble(this.messages.renderedUserMessageText(this.line.message!)),
        text: this.line.message!.role === 'assistant' ? this.messages.renderedMessageText(this.line.message!) : this.messages.renderedUserMessageText(this.line.message!),
        maximum: this.line.message!.role === 'user' ? this.messages.messageMaximum(this.line.message!) : Tokens.readingMax
      }) {
        if (this.line.message!.role === 'assistant') AssistantMessage({
            streaming:this.messages.isStreamingMessage(this.line.message!),
            agentTranscript: !this.messages.isAssistantConversationRow(),
            model: this.messages.model,
            documents:this.messages.documents,
            feed: this.messages.feed,
            message: this.line.message!,
            translation:this.messages.translationEntry(this.line.message!),
            translationVersion:this.messages.translationEntry(this.line.message!)?.version ?? 0,
            active: this.messages.active,
            workspaceRoot:this.messages.markdownWorkspace,
            mediaWidth:Math.min(Tokens.readingMax,this.messages.availableWidth - 2 * Tokens.page),
            onPreview:(request: ConversationPhotoRequest): void => this.showPhoto(request),
            onEditImage:(image: LoadedMessageImage): void => this.editReceivedImage(image),
            onOpenFile:(path: string): void => this.onOpenFile(path),
            onLink: (address: string): void => this.handleChatLink(address),
            onOpenResource: (row: ResourceRow): void => this.onOpenResource(row),
            onQuoteSelection: (text: string): void => this.quoteSelectionFromMessage(this.line.message!, text),
            onCreateTodoSelection: (text: string): void => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string): void => this.readSelection(text)
          })
        else if (this.line.message!.role === 'user' && this.messages.isUserMessageFoldable(this.line.message!) && !this.messages.unfoldedBubbles.includes(this.line.message!.id)) MarkdownText({
            streaming:false,
            transcript: true,
            agentTranscript:!this.messages.isAssistantConversationRow(),
            documents:this.messages.documents,
            text: this.messages.renderedUserMessageText(this.line.message!),
            translation:this.messages.translationEntry(this.line.message!),
            extractTranslationSlots:false,
            narration:this.line.message!.narration,
            ownMessage: true,
            onBodyTap:this.line.message!.at > 0 ? (): void => this.messages.toggleMessageTime(this.line.message!) : undefined,
            messageId:this.line.message!.id, clipped:false,
            readOriginal:(): Promise<string> => this.messages.model.readFullUserText(this.line.message!),
            messageInk:this.messages.bubbleColors.userBubbleText,
            messageQuoteInk:deviceLookQuoteInk(this.messages.bubbleColors), ownWidth:Math.max(1,this.messages.messageMaximum(this.line.message!) - 2 * Tokens.inset),
            hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
            fitContent: !structuredBubble(this.messages.renderedUserMessageText(this.line.message!)),
            workspaceRoot:this.messages.markdownWorkspace,
            onOpenFile: (path: string): void => this.onOpenFile(path),
            onLink: (address: string): void => this.handleChatLink(address),
            onQuoteSelection: (text: string): void => this.quoteSelectionFromMessage(this.line.message!, text),
            onCreateTodoSelection: (text: string): void => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string): void => this.readSelection(text)
          })
        else if (this.line.message!.role === 'user' && this.messages.quoteSplit(this.line.message!).hasQuotes) MarkdownText({
            streaming:false,
            transcript: true,
            agentTranscript:!this.messages.isAssistantConversationRow(),
            documents:this.messages.documents,
            text: this.messages.quoteSplit(this.line.message!).rest,
            translation:this.messages.translationEntry(this.line.message!),
            extractTranslationSlots:false,
            narration:this.line.message!.narration,
            ownMessage: true,
            onBodyTap:this.line.message!.at > 0 ? (): void => this.messages.toggleMessageTime(this.line.message!) : undefined,
            messageId:this.line.message!.id, clipped:this.line.message!.userTextClipped,
            readOriginal:(): Promise<string> => this.messages.model.readFullUserText(this.line.message!),
            messageInk:this.messages.bubbleColors.userBubbleText,
            messageQuoteInk:deviceLookQuoteInk(this.messages.bubbleColors), ownWidth:Math.max(1,this.messages.messageMaximum(this.line.message!) - 2 * Tokens.inset),
            hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
            fitContent: !structuredBubble(this.messages.renderedUserMessageText(this.line.message!)),
            workspaceRoot:this.messages.markdownWorkspace,
            onOpenFile: (path: string): void => this.onOpenFile(path),
            onLink: (address: string): void => this.handleChatLink(address),
            onQuoteSelection: (text: string): void => this.quoteSelectionFromMessage(this.line.message!, text),
            onCreateTodoSelection: (text: string): void => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string): void => this.readSelection(text)
          })
        else MarkdownText({
            streaming:this.messages.isStreamingMessage(this.line.message!),
            transcript: true,
            agentTranscript:!this.messages.isAssistantConversationRow(),
            documents:this.messages.documents,
            text: this.line.message!.role === 'assistant' ? this.messages.renderedMessageText(this.line.message!) : this.line.message!.text,
            translation:this.messages.translationEntry(this.line.message!),
            extractTranslationSlots:this.messages.extractsTranslationSlots(this.line.message!),
            narration:this.line.message!.narration,
            ownMessage:this.line.message!.role === 'user',
            onBodyTap:this.line.message!.role === 'user' && this.line.message!.at > 0 ? (): void => this.messages.toggleMessageTime(this.line.message!) : undefined,
            messageId:this.line.message!.id, clipped:this.line.message!.userTextClipped,
            readOriginal:(): Promise<string> => this.messages.model.readFullUserText(this.line.message!),
            messageInk:this.line.message!.role === 'user' ? this.messages.bubbleColors.userBubbleText : undefined,
            messageQuoteInk:this.line.message!.role === 'user' ? deviceLookQuoteInk(this.messages.bubbleColors) : undefined,
            ownWidth:Math.max(1,this.messages.messageMaximum(this.line.message!) - 2 * Tokens.inset),
            hold: (change: () => void): void => this.messages.reading.holdWorkReading(change),
            fitContent: this.line.message!.role === 'user' && !structuredBubble(this.messages.renderedUserMessageText(this.line.message!)),
            workspaceRoot:this.messages.markdownWorkspace, mediaModel:undefined,
            mediaActive:this.messages.active,
            mediaTarget:this.line.message!.ownerTarget,
            mediaWidth:Math.min(Tokens.readingMax,this.messages.availableWidth - 2 * Tokens.page),
            onPreview:(request: ConversationPhotoRequest): void => this.showPhoto(request), onEditImage:(image: LoadedMessageImage): void => this.editReceivedImage(image),
            onOpenFile: (path: string): void => this.onOpenFile(path),
            onLink: (address: string): void => this.handleChatLink(address),
            onQuoteSelection: (text: string): void => this.quoteSelectionFromMessage(this.line.message!, text),
            onCreateTodoSelection: (text: string): void => { void this.createTodoFromSelection(text); },
            onReadAloudSelection: (text: string): void => this.readSelection(text)
          })
      }
    }
  }
  build() { this.messageBody() }
}

@ComponentV2
export struct ConversationReplyAttribution {
  @Require @Param messages: ConversationMessages;
  @Require @Param line: ConversationLine;
  build() {
    ReplyModelLabel({ source: this.line.message!.replySource!, identity: this.line.message!.id,
      session: this.line.message!.historical ? undefined : this.messages.replySession })
  }
}

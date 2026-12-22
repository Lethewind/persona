import { QuestionOptionPreview } from './QuestionOptionPreview';
import { IconActions } from '../design/IconActions';
import { ApprovalQuestion } from './ApprovalQuestion';
import { approvalCanClarify } from '../core/ApprovalQuestion';
import { composerReadingSize } from '../core/ComposerSize';
import { agentReplyBodySize } from '../core/Markdown';
import { CraftDualShadowUnderlay, CraftSpecularTopRim, PhoneStyle } from '../design/PhoneStyle';
import type { ApprovalStepperAnswers, ApprovalStepperChoice, ApprovalStepperQuestion } from '../core/VisualCraft';
import { BeautifulApprovalCard } from './BeautifulUI';
import { Disclosure } from './Disclosure';
import { CardDetailsFormat, CardDetailsSheet } from './CardDetailsSheet';
import { HeldMessageCard } from './HeldMessageCard';
import { ActionBatchApprovalCard } from './ActionBatchApprovalCard';
import { QuestionContextCard } from './QuestionContextCard';
import { LengthMetrics } from '@kit.ArkUI';
import { i18n } from '@kit.LocalizationKit';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PhoneOutlineIcon } from '../design/PhoneOutlineIcon';
import { QuestionDraft } from '../models/QuestionWorkspace';
import { Symbols } from '../design/Symbols';
import { MarkdownText } from './MarkdownText';
import { OutboundSenderPicker } from './OutboundSenderPicker';
import { VoiceLintBanner } from './VoiceLintBanner';
import { RuleSuggestionBar } from './RuleSuggestionBar';
import { PermissionDiffView } from './PermissionDiffView';
import { SecretHandoffForm, SecretRunForm } from './SecretCardsForm';
import { AssistantPickTag, DelegateNotes } from './DelegateViews';
import { ClientModel } from '../models/ClientModel';
import { Decision, DecisionField, ResourceRow, Wire } from '../models/Wire';
import { AgentDecisionQueue, AgentDecisionCard } from '../models/AgentDecisionQueue';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import type { PermissionDiff } from '../core/PermissionDiff';
import { extractPermissionDiff } from '../core/PermissionDiff';
import type { ActionBatchCardView } from '../core/OutboundSenders';
import type { OutboundSenderState } from '../core/OutboundSenders';
import {
  isPermissionEditedTextBlank,
  isPermissionTextEdited,
  outboundSenderErrorKey,
  pickAvailableSenderKey
} from '../core/OutboundSenders';
import { delegateContextDisplay } from '../core/DelegateDecisions';
import {
  ApprovalCommandPreview,
  approvalAction,
  approvalCommandPreview,
  approvalExplanationCreatedAt,
  approvalExplanationHeaders,
  approvalExplanationId,
  approvalExplanationPath,
  approvalExplanationPreview,
  formatApprovalActionSentence,
  parseApprovalExplanationResponse,
  parseApprovalPlainExplainConfig,
  shouldFetchAiApprovalExplanation,
  shouldShowApprovalGatedReferences
} from '../core/ApprovalExplanation';
import { describeAnsweredBy, describeAnsweredVia, extractCardProvenance } from '../core/SupervisionFleet';
import { requestCardFrom } from '../core/RequestSource';
import {
  heldBodyText,
  heldDisplaySender,
  type HeldMessageData,
  heldResolutionOption,
  heldResolutionSummaryKey,
  heldWhy,
  parseHeldMessage
} from '../core/HeldMessage';
import type { SessionReviewCardInput, SessionReviewCardView } from '../core/CrossModelReview';
import { projectSessionReviewCard, splitSessionReviewOptions } from '../core/CrossModelReview';
import type { AgentCardActions } from '../core/CardActions';
import { foldCardText, outwardPlainText, outwardSafeMarkdown, sessionReviewReportDisplayText } from '../core/CardActions';
import { VOICE_LINT_EDIT_REASONS } from '../models/VoiceLintWire';
import type { VoiceLintEditReason } from '../models/VoiceLintWire';
import type { InteractionQuestionPresentation, QuestionBodyDisclosure, QuestionTextFormat } from '../models/InteractionDecision';
import {
  InteractionChoice, InteractionSchemaField, InteractionValidation,
  interactionAgentCardActions, interactionCardAgent, interactionCanHandBack, interactionQuestionHeading,
  interactionQuestionHeader, interactionPermissionTool, interactionPermissionSubject, interactionSessionAllowance, interactionAllowanceScope,
  recordedPlanMode, interactionCanDefer, interactionCanSubmit, interactionOutwardWrite, interactionSupervisorHeld, interactionToolName, interactionToolInput, interactionRawData,
  interactionIsSecretHandoff, interactionIsSecretRun, interactionOwnerApprovalPhrase, interactionRawScreenText, interactionScreenSecret, interactionReason,
  interactionElicitationDefaults, interactionElicitationMessage,
  interactionElicitationMode, interactionElicitationSupported, interactionElicitationUrl, interactionHistoryResolution,
  interactionPermissionFieldPlaceholder, interactionPlanTitle, interactionQuestionOptions, interactionQuestionPresentation,
  interactionSchemaFields, interactionSkipReason, interactionScreenCanCancel, interactionScreenMulti, interactionScreenOptions,
  interactionScreenQuestion, interactionScreenSubmitLabel, validateInteractionElicitation,
  interactionSenderOptions, interactionHasSenderOptions, interactionHasEditableText, interactionEditableText,
  interactionVoiceLintReport, interactionHasVoiceLintHardBlocks,
  interactionOccurrenceKey, interactionSenderState, interactionPermissionOffersAlways,
  interactionCanUseOwnerApprovalPhrase, interactionPermissionAnsweredEcho,
  interactionIsSessionReview, interactionSummary, interactionReviewKind, interactionReviewReport,
  interactionReviewCount, interactionBlockingCount, interactionReviewerLauncher, interactionReviewerModel,
  interactionSessionReviewUid, interactionActionBatchView, interactionIsActionBatchExpired, questionBodyDisclosure
} from '../models/InteractionDecision';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { Motion } from '../design/Motion';
import { MotionTokens } from '../core/MotionTokens';
import { ButtonStyles } from '../design/Controls';
import { tr, trError } from '../design/Strings';
import { Haptics } from '../platform/Haptics';

const QUESTION_BODY_FOLD_LINES: number = 6;

@ComponentV2
struct QuestionBodyPreview {
  @Require @Param body: string;
  @Require @Param format: QuestionTextFormat;
  @Require @Param question: string;
  @Require @Param requestId: string;
  @Param outwardWrite: boolean = false;
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onOpenDetails: (body: string, format: QuestionTextFormat) => void = (_b: string, _f: QuestionTextFormat) => {};
  @Local private environment: NativeEnvironment = nativeEnvironment;

  private displayText(raw: string): string {
    if (!this.outwardWrite) return raw;
    const formatPicture = (host: string): string => tr('card_action_outward_picture').replace('{host}', host);
    return this.format === 'markdown'
      ? outwardSafeMarkdown(raw, formatPicture)
      : outwardPlainText(raw, formatPicture);
  }

  private foldedBody(): string {
    return foldCardText(this.displayText(this.body), { maxLines: QUESTION_BODY_FOLD_LINES, collapseBlankLines: this.format !== 'markdown' }).text;
  }

  private isCut(): boolean {
    const shown = this.displayText(this.body);
    const fold = foldCardText(shown, { maxLines: QUESTION_BODY_FOLD_LINES, collapseBlankLines: this.format !== 'markdown' });
    return fold.truncated || shown.length > 260;
  }

  build() {
    Column({ space: Tokens.spaceXs }) {
      Column() {
        if (this.format === 'markdown') {
          MarkdownText({
            text: this.foldedBody(), chatReply: true, recapReading: true, compact: true, compactHeadings: true,
            nativeTextSelection: false, onLink: (address: string) => this.onLink(address)
          })
        } else {
          Text(this.foldedBody())
            .fontSize(Tokens.typeSize('bodyReading', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .fontWeight(FontWeight.Normal).fontColor(Colors.ink)
            .maxLines(QUESTION_BODY_FOLD_LINES)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .wordBreak(WordBreak.BREAK_WORD).width('100%')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      if (this.isCut()) {
        Disclosure({
          open: false,
          kind: 'details',
          label: tr('disclosure_details'),
          viewId: 'interaction.question.body.toggle.' + this.question,
          onToggle: () => {
            Haptics.selection();
            this.onOpenDetails(this.body, this.format);
          }
        })
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
      .padding(Tokens.spaceS).backgroundColor(Colors.subtle).borderRadius(Tokens.radiusControl)
      .id('interaction.question.body.' + this.question)
  }
}

@ComponentV2
export struct InteractionDecisionForm {
  @Require @Param model: ClientModel;
  @Require @Param request: Decision;
  @Param readOnly: boolean = false;
  @Param docked: boolean = false;
  @Local private headerEnvironment: NativeEnvironment = nativeEnvironment;
  @Param resizeDock: boolean = false;
  @Event onDockResize:(phase:string,delta:number)=>void = (_phase:string,_delta:number)=>{};
  @Local private dockTitleHeight: number = 0;
  @Local private skipReasonOpen: boolean = false;
  @Local private denyExplaining: boolean = false;
  @Monitor('request', 'request.id', 'request.raw') resetSkipReason(): void {
    this.skipReasonOpen = false;
    this.denyExplaining = false;
    this.detailsOpen = false;
    this.detailsSenderText = '';
    this.detailsHideOriginal = false;
    this.detailsReferences = '';
  }

  private cardActions(): AgentCardActions {
    const localOnly = this.readOnly && !this.supervisorHeld;
    return interactionAgentCardActions(this.request, localOnly, this.model.canApprove());
  }

  private isOutwardApproval(): boolean {
    return interactionOutwardWrite(this.request);
  }

  private renderOutwardMarkdown(text: string): string {
    if (!text || !this.isOutwardApproval()) return text;
    return outwardSafeMarkdown(text, (host: string): string =>
      tr('card_action_outward_picture').replace('{host}', host)
    );
  }

  private renderOutwardPlain(text: string): string {
    if (!text || !this.isOutwardApproval()) return text;
    return outwardPlainText(text, (host: string): string =>
      tr('card_action_outward_picture').replace('{host}', host)
    );
  }

  private originalPayloadText(): string {
    const raw = interactionRawData(this.request);
    const input = interactionToolInput(this.request);
    const target = Object.keys(input).length > 0 ? input : raw;
    try {
      return JSON.stringify(target, null, 2);
    } catch (_) {
      return this.request.raw;
    }
  }

  private openCardDetails(
    title: string,
    body: string,
    format: CardDetailsFormat,
    outward: boolean,
    explainLabel: string = '',
    explainText: string = '',
    rawLabel: string = '',
    rawText: string = '',
    referencesText: string = '',
    senderText: string = '',
    hideOriginal: boolean = false
  ): void {
    this.detailsTitle = title || tr('disclosure_details');
    this.detailsSubtitle = this.request.kind === 'permission' ? interactionPermissionTool(this.request) : '';
    this.detailsSenderText = senderText;
    this.detailsBody = body;
    this.detailsFormat = format;
    this.detailsOutward = outward;
    this.detailsExplainLabel = explainLabel;
    this.detailsExplainText = explainText;
    this.detailsReferences = referencesText;
    this.detailsRawLabel = rawLabel;
    this.detailsHideOriginal = hideOriginal;
    this.detailsRawText = hideOriginal ? '' : (rawText || this.originalPayloadText());
    this.detailsOpen = true;
  }

  private heldMessageData(): HeldMessageData | undefined {
    if (this.request.kind !== 'screen') return undefined;
    return parseHeldMessage(this.request.raw, this.request.prompt);
  }

  private openHeldDetails(held: HeldMessageData): void {
    if (!this.admission()) return;
    const title = held.from ? tr('held_title').replace('{from}', held.from) : tr('held_title_unknown');
    const why = heldWhy(held.cause, held.from);
    const whyText = !why.key ? '' : (why.from ? tr(why.key).replace('{from}', why.from) : tr(why.key));
    this.openCardDetails(
      title,
      heldBodyText(held) || tr('held_no_body'),
      'text',
      false,
      whyText ? tr('held_why_label') : '',
      whyText,
      '',
      '',
      '',
      held.from ? heldDisplaySender(held) : '',
      true
    );
  }

  @Builder cardDetailsSheetBuilder() {
    CardDetailsSheet({
      title: this.detailsTitle || tr('disclosure_details'),
      subtitle: this.detailsSubtitle,
      senderText: this.detailsSenderText,
      bodyText: this.detailsBody,
      bodyFormat: this.detailsFormat,
      outwardWrite: this.detailsOutward,
      explanationLabel: this.detailsExplainLabel,
      explanationText: this.detailsExplainText,
      referencesText: this.detailsReferences,
      rawLabel: this.detailsRawLabel,
      rawText: this.detailsRawText,
      hideOriginal: this.detailsHideOriginal,
      requestKey: this.request.id + ':' + this.request.raw,
      onLink: (address: string) => this.openDeliverableLink(address),
      onClose: () => { this.detailsOpen = false; }
    })
  }
  @Local private planNaturalHeight: number = 0;

  private dockPlanLineHeight(lines: number): number {
    // The fold measures an N-line native body Text. Markdown uses its own reading
    // face. Only the N - 1 gaps between its lines have extra leading.
    const scale = nativeEnvironment.fontScale;
    const body = composerReadingSize(scale);
    const markdownPoints = agentReplyBodySize(scale);
    return body.line + markdownPoints * 0.26 * (lines - 1) / lines;
  }

  private dockPlanPreviewLineHeight(lines: number): number {
    const scale = Math.min(1.65, nativeEnvironment.fontScale);
    const body = composerReadingSize(scale);
    const markdownPoints = agentReplyBodySize(scale);
    return body.line + markdownPoints * 0.26 * (lines - 1) / lines;
  }

  private dockPlanShownHeight(): number {
    const full = this.planNaturalHeight;
    if (!full) return 0;
    const maximum = this.model.style === 'beautiful' ? 6 : 8;
    const line = this.dockPlanLineHeight(maximum);
    const cap = this.dockBodyLimit();
    const toggle = this.agentFontSize(13) * 1.2 + 4;
    const lines = Math.max(2, Math.min(maximum, Math.floor((cap - toggle + 0.5) / line)));
    const snapped = lines * line;
    if (this.dockPlanPreview.length === this.taskPlanSource().length && full <= cap && (full <= snapped || full - snapped < 2.5 * line)) {
      return full;
    }
    return Math.min(full, snapped);
  }

  private dockPlanPreviewHeight(): number {
    const full = this.planNaturalHeight;
    if (!full) return 0;
    const maximum = this.model.style === 'beautiful' ? 6 : 8;
    const line = this.dockPlanPreviewLineHeight(maximum);
    const cap = this.dockBodyLimit();
    const lines = Math.max(2, Math.min(maximum, Math.floor((cap + 0.5) / line)));
    const snapped = lines * line;
    if (full <= cap && full <= snapped) return full;
    return Math.min(full, snapped);
  }

  @Computed get dockPlanPreview(): string {
    return foldCardText(this.taskPlanSource(), { maxLines: 6 }).text;
  }
  private isDockPlanClipped():boolean {
    const fold = foldCardText(this.taskPlanSource(), { maxLines: 6 });
    return fold.truncated || this.taskPlanSource().length > 320;
  }
  @Builder dockPlanExpandButton() {
    Flex({
      wrap: FlexWrap.Wrap,
      alignItems: ItemAlign.Center,
      alignContent: FlexAlign.Center,
      space: { main: LengthMetrics.vp(Tokens.spaceM), cross: LengthMetrics.vp(Tokens.spaceXs) }
    }) {
      Disclosure({
        open: false,
        kind: 'details',
        label: tr('disclosure_details'),
        viewId: 'interaction.task.plan.details',
        onToggle: () => {
          if (!this.admission()) return;
          Haptics.selection();
          this.openCardDetails(
            interactionPlanTitle(this.taskPlanSource(), tr('plan')),
            this.taskPlanSource(),
            'markdown',
            false
          );
        }
      })
      Button(tr('phone_plan_fullscreen'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
        .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.link)
        .constraintSize({ minHeight: Tokens.touch })
        .padding({ left: 4, right: 4 })
        .onClick(() => { if (this.admission()) this.fullPlan=true; }).id('interaction.task.plan.expand')
    }.width('100%')
  }
  @Builder dockPlanWords() {
    Column({space:4}) {
      if (this.model.style==='beautiful') {
        Text(tr('style_plan_question')).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(FontWeight.Medium).fontColor(Colors.ink)
          .width('100%').textAlign(TextAlign.Start).margin({bottom:6})
      }
      Stack({alignContent:Alignment.Bottom}) {
        Column() {
          MarkdownText({text:this.dockPlanPreview,chatReply:true,recapReading:true,dockPlan:true,onLink:(address:string)=>this.openDeliverableLink(address)})
        }.width('100%').alignItems(HorizontalAlign.Start)
        if (this.isDockPlanClipped()) {
          Row()
            .width('100%')
            .height(22)
            .linearGradient({
              direction:GradientDirection.Bottom,
              colors:[
                [Colors.surfaceTransparent,0],
                [this.panelSurface(),1]
              ]
            })
            .hitTestBehavior(HitTestMode.None)
            .accessibilityLevel('no')
        }
      }.width('100%')
      if (this.isDockPlanClipped()) {
        this.dockPlanExpandButton()
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  @Param agentCard: boolean = false;
  @Param dockSource: string = '';
  @Event onDockFold: () => void = () => {};
  @Event onViewTask: () => void = () => {};
  @Param taskQueue: AgentDecisionQueue | undefined = undefined;
  @Param taskCard: AgentDecisionCard | undefined = undefined;
  @Param taskAgent: ResourceRow | undefined = undefined;
  @Param pinFooter: boolean = false;
  @Param fillAvailable: boolean = false;
  @Param heightLimit: number = 0;
  @Local inlineBodyHeight: number = 0;
  @Local inlineFooterHeight: number = 44;
  @Local inlineHeaderHeight: number = 28;
  @Local cardFolded: boolean = false;
  // ForEach retains old rows when a refreshed card changes only an option preview.
  @Local private questionVersion: number = 0;
  @Local questionPage: number = 0;
  @Local reviewingQuestions: boolean = false;
  @Local otherQuestion: string = '';
  @Computed get questionPresentation(): InteractionQuestionPresentation {
    return interactionQuestionPresentation(this.request);
  }
  @Local fullPlan: boolean = false;
  @Param draft: QuestionDraft | undefined = undefined;
  @Param draftSession: string = '';
  @Event admission: () => boolean = (): boolean => true;
  @Event onLater: () => void = (): void => {};
  @Event onResolved: () => void = (): void => {};
  @Event onLink: (address: string) => void = (_address: string) => {};
  @Event onScopedLink?: (address: string, manager: string) => void;
  @Event onViewTerminal: () => void = (): void => {};

  private requestManager(): string {
    const parsed = Wire.parse(this.request.raw);
    const inner = Wire.object(parsed, 'interaction');
    return this.taskCard?.manager ||
      this.taskAgent?.manager ||
      Wire.text(inner, 'manager') ||
      Wire.text(parsed, 'manager') ||
      this.model.profile.manager;
  }

  private openDeliverableLink(address: string): void {
    const manager = this.requestManager();
    if (this.onScopedLink) {
      this.onScopedLink(address, manager);
      return;
    }
    this.onLink(address);
  }
  @Local selected: string = '';
  @Local selectedScreen: string = '';
  @Local screenOptions: string[] = [];
  @Local screenText: string = '';
  @Local openedUrl: string = '';
  @Local busy: boolean = false;
  @Local deferred: boolean = false;
  @Local private pressedButton: string = '';
  @Local textValues: Record<string, string> = Wire.payload([], []) as Record<string, string>;
  @Local questionOptions: Record<string, InteractionChoice[]> = {};
  @Local questionPicks: Record<string, string[]> = Wire.payload([], []) as Record<string, string[]>;
  @Local formValues: Record<string, Object> = Wire.payload([], []);
  @Local private senderChoice: string = '';
  @Local private editedTextDraft: string = '';
  @Local private editingOutboundText: boolean = false;
  @Local private ackHardBlocks: boolean = false;
  @Local private editReason: string = '';
  @Local private activeOccurrenceKey: string = '';
  @Local private reviewReportExpanded: boolean = false;
  @Local private reviewReportExpandedUid: string = '';
  @Local private aiExplanation: string = '';
  @Local private aiExplanationKey: string = '';
  @Local private detailsOpen: boolean = false;
  @Local private detailsTitle: string = '';
  @Local private detailsSubtitle: string = '';
  @Local private detailsSenderText: string = '';
  @Local private detailsBody: string = '';
  @Local private detailsFormat: CardDetailsFormat = 'text';
  @Local private detailsOutward: boolean = false;
  @Local private detailsExplainLabel: string = '';
  @Local private detailsExplainText: string = '';
  @Local private detailsRawLabel: string = '';
  @Local private detailsRawText: string = '';
  @Local private detailsHideOriginal: boolean = false;
  @Local private detailsReferences: string = '';
  private explainMounted: boolean = false;
  private aiExplanationSeq: number = 0;
  private cachedDiffKey: string = '';
  private cachedDiffValue: PermissionDiff | undefined = undefined;
  private cachedStepperKey: string = '';
  private cachedStepperQuestions: ApprovalStepperQuestion[] = [];

  aboutToAppear(): void { this.explainMounted = true; this.resetForm(); if (this.draft && this.draft.id === this.request.id && this.draft.raw === this.request.raw && this.draft.owns(this.draftSession)) { const text: Record<string, string> = {}, picks: Record<string, string[]> = {}; Object.keys(this.draft.text).forEach((key: string) => text[key] = this.draft!.text[key]); Object.keys(this.draft.picks).forEach((key: string) => picks[key] = this.draft!.picks[key].slice()); this.textValues = text; this.questionPicks = picks; } }
  @Local private waveTextInputFocused: boolean = false;

  private setWaveTextInputFocus(focused: boolean): void {
    if (focused === this.waveTextInputFocused) return;
    this.waveTextInputFocused = focused;
    if (focused) nativeEnvironment.enterTextInput();
    else nativeEnvironment.leaveTextInput();
  }

  aboutToDisappear(): void { this.fullPlan=false; this.setWaveTextInputFocus(false); this.explainMounted = false; this.aiExplanationSeq++; this.clearSecrets(); if (interactionScreenSecret(this.request)) this.screenText = ''; if (this.draft && this.draft.id === this.request.id && this.draft.raw === this.request.raw) this.draft.save(this.textValues, this.questionPicks, this.draftSession); }
  @Monitor('request', 'request.id', 'request.raw', 'request.machine', 'request.session') requestChanged(): void { this.resetForm(); }
  @Monitor('model', 'model.connected', 'model.language') approvalModelChanged(): void { void this.refreshApprovalExplanation(); }
  @Monitor('request.revision') revisionChanged(): void {
    this.selectedScreen = '';
    this.screenOptions = [];
    this.screenText = '';
    this.deferred = false;
  }

  private resetForm(): void {
    this.cardFolded = false; this.questionPage=0; this.reviewingQuestions=false; this.otherQuestion=''; this.detailsOpen=false; this.detailsSenderText=''; this.detailsHideOriginal=false; this.detailsReferences='';
    this.denyExplaining = false;
    this.fullPlan = false;
    this.selected = '';
    this.selectedScreen = '';
    this.screenOptions = [];
    this.screenText = '';
    this.openedUrl = '';
    this.busy = false;
    this.deferred = false;
    this.senderChoice = '';
    this.editedTextDraft = interactionEditableText(this.request);
    this.editingOutboundText = false;
    this.ackHardBlocks = false;
    this.editReason = '';
    this.activeOccurrenceKey = interactionOccurrenceKey(this.request);
    this.reviewReportExpanded = false;
    this.reviewReportExpandedUid = '';
    this.aiExplanation = '';
    this.aiExplanationKey = '';
    this.aiExplanationSeq++;
    this.textValues = Wire.payload([], []) as Record<string, string>;
    this.questionPicks = Wire.payload([], []) as Record<string, string[]>;
    this.formValues = interactionElicitationDefaults(this.request);
    const choices: Record<string, InteractionChoice[]> = {};
    if (this.request.kind === 'question') {
      this.request.fields.forEach((field: DecisionField) => choices[field.key] = interactionQuestionOptions(this.request, field.key));
    }
    this.questionOptions = choices;
    this.questionVersion++;
    void this.refreshApprovalExplanation();
  }

  private explanationLanguageTag(): string {
    if (this.model.language && this.model.language !== 'default') return this.model.language;
    try {
      return i18n.System.getSystemLanguage() || 'en';
    } catch (_) {
      return 'en';
    }
  }

  private plainApprovalSummaryText(): string {
    if (this.request.kind !== 'permission' || this.isSecretCard()) return '';
    const summary = approvalAction(interactionRawData(this.request));
    return formatApprovalActionSentence(summary, tr, this.explanationLanguageTag());
  }

  private currentAiExplanationText(): string {
    const raw = interactionRawData(this.request);
    const summary = approvalAction(raw);
    if (!shouldFetchAiApprovalExplanation(raw, summary.complex, true)) return '';
    const manager = (Wire.text(raw, 'manager') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    const id = approvalExplanationId(raw, this.request.id);
    const createdAt = approvalExplanationCreatedAt(raw);
    const expectedKey = JSON.stringify([manager, id, createdAt, this.explanationLanguageTag()]);
    return this.aiExplanationKey === expectedKey ? this.aiExplanation : '';
  }

  private async refreshApprovalExplanation(): Promise<void> {
    if (!this.explainMounted || this.request.kind !== 'permission' || this.isSecretCard()) return;
    if (!this.model.connected || this.model.demo) return;
    const raw = interactionRawData(this.request);
    const summary = approvalAction(raw);
    if (!shouldFetchAiApprovalExplanation(raw, summary.complex, true)) return;
    const id = approvalExplanationId(raw, this.request.id);
    const createdAt = approvalExplanationCreatedAt(raw);
    if (!id || !createdAt) return;
    const manager = (Wire.text(raw, 'manager') || this.model.profile.manager || this.model.rosterDefaultId || '').trim();
    const langTag = this.explanationLanguageTag();
    const key = JSON.stringify([manager, id, createdAt, langTag]);
    if (this.aiExplanationKey === key && this.aiExplanation) return;
    const owner = this.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const requestId = this.request.id;
    const requestRaw = this.request.raw;
    const seq = this.aiExplanationSeq;
    const current = (): boolean =>
      this.explainMounted &&
      seq === this.aiExplanationSeq &&
      this.model === owner &&
      owner.owns(generation, scope) &&
      this.request.id === requestId &&
      this.request.raw === requestRaw;

    try {
      const headers = approvalExplanationHeaders(manager, langTag);
      const repo = owner.repo();
      const profileData = await repo.requestDirect('/api/v1/assistant', 'GET', {}, undefined, headers);
      if (!current()) return;
      if (parseApprovalPlainExplainConfig(profileData, manager) !== true) return;
      // Read-only AI explanation lookup must never enter MutationStore (`unresolvedWrites`).
      const result = await repo.requestDirect(approvalExplanationPath(id, createdAt), 'POST', {}, undefined, headers);
      if (!current()) return;
      const explanation = parseApprovalExplanationResponse(result);
      if (explanation) {
        this.aiExplanationKey = key;
        this.aiExplanation = explanation;
      }
    } catch (_) {
      // Missing provider or transient failure silently leaves the original details usable.
    }
  }

  private ensureOccurrenceScoped(): void {
    const currentKey = interactionOccurrenceKey(this.request);
    if (currentKey !== this.activeOccurrenceKey) {
      this.senderChoice = '';
      this.editedTextDraft = interactionEditableText(this.request);
      this.editingOutboundText = false;
      this.ackHardBlocks = false;
      this.editReason = '';
      this.activeOccurrenceKey = currentKey;
    }
  }

  private permissionSenderState(): OutboundSenderState {
    const choice = this.activeOccurrenceKey === interactionOccurrenceKey(this.request) ? this.senderChoice : '';
    return interactionSenderState(this.request, choice);
  }

  private selectPermissionSender(key: string): void {
    if (!this.canRespond()) return;
    this.ensureOccurrenceScoped();
    const picked = pickAvailableSenderKey(interactionSenderOptions(this.request), key);
    if (picked) this.senderChoice = picked;
  }

  private currentEditedTextDraft(): string {
    return this.activeOccurrenceKey === interactionOccurrenceKey(this.request)
      ? this.editedTextDraft
      : interactionEditableText(this.request);
  }

  private isEditingOutboundText(): boolean {
    return this.activeOccurrenceKey === interactionOccurrenceKey(this.request)
      ? this.editingOutboundText
      : false;
  }

  private currentAckHardBlocks(): boolean {
    return this.activeOccurrenceKey === interactionOccurrenceKey(this.request)
      ? this.ackHardBlocks
      : false;
  }

  private supportsVoiceEditReason(): boolean {
    return this.request.kind === 'permission' && !this.readOnly &&
      (interactionHasEditableText(this.request) || interactionVoiceLintReport(this.request) !== undefined);
  }

  private shouldShowEditReasonChips(): boolean {
    if (!this.supportsVoiceEditReason()) return false;
    return this.permissionTextEdited() || this.denyExplaining || this.selected === 'deny' || this.permissionHasDenyReason();
  }

  private currentEditReason(): string {
    if (this.activeOccurrenceKey !== interactionOccurrenceKey(this.request)) return '';
    return this.shouldShowEditReasonChips() ? this.editReason : '';
  }

  private permissionHardBlockSatisfied(): boolean {
    return !interactionHasVoiceLintHardBlocks(this.request) ||
      this.permissionTextEdited() ||
      this.currentAckHardBlocks();
  }

  private editReasonLabelKey(reason: VoiceLintEditReason): string {
    if (reason === 'too_long') return 'edit_reason_too_long';
    if (reason === 'tone') return 'edit_reason_tone';
    if (reason === 'fact_error') return 'edit_reason_fact_error';
    if (reason === 'overstepped') return 'edit_reason_overstepped';
    return 'edit_reason_other';
  }

  private permissionTextEdited(): boolean {
    if (!interactionHasEditableText(this.request)) return false;
    return isPermissionTextEdited(true, interactionEditableText(this.request), this.currentEditedTextDraft());
  }

  private permissionEditedTextBlank(): boolean {
    if (!interactionHasEditableText(this.request)) return false;
    return isPermissionEditedTextBlank(true, interactionEditableText(this.request), this.currentEditedTextDraft());
  }

  private permissionHasDenyReason(): boolean {
    return (this.denyExplaining || this.selected === 'deny') && (this.textValues['feedback'] || '').trim().length > 0;
  }

  private permissionOffersAlways(): boolean {
    const denyReason = this.permissionHasDenyReason() ? (this.textValues['feedback'] || '') : '';
    return interactionPermissionOffersAlways(this.request, this.currentEditedTextDraft(), denyReason);
  }

  private persistQuestionDraft(): void { if (this.request.kind === 'question' && this.draft && this.draft.id===this.request.id && this.draft.raw===this.request.raw && this.draft.owns(this.draftSession) && this.admission()) this.draft.save(this.textValues, this.questionPicks, this.draftSession); }
  private canRespond(): boolean {
    if (!this.admission() || this.busy || !interactionCanSubmit(this.request,this.readOnly)) return false;
    if (this.taskQueue) return !!this.taskCard && this.taskCard.request===this.request && !!this.taskAgent &&
      this.taskQueue.enabled(this.model,this.taskAgent,this.taskCard);
    return this.model.canApprove();
  }

  private canDefer(): boolean {
    return !this.taskQueue && interactionCanDefer(this.request, this.model.selected.kind, this.readOnly, this.busy);
  }

  private headerPrompt(): string {
    if (this.request.kind === 'screen') return interactionScreenQuestion(this.request);
    if (this.request.kind === 'elicitation') return interactionElicitationMessage(this.request);
    // Each question already labels its own body; only a distinct Hub prompt belongs above it.
    return this.request.prompt;
  }

  private submitButtonLabel(): string {
    return this.request.kind === 'screen' && interactionScreenMulti(this.request) ?
      interactionScreenSubmitLabel(this.request) : tr('confirm');
  }

  private submitIconKey(): string {
    if (this.request.kind === 'plan' || this.request.kind === 'permission') {
      if (this.selected === 'deny') return 'deny';
      if (this.selected === 'approve') return 'approve';
    }
    return 'confirm';
  }
  private submitIconLabel(): string {
    if ((this.request.kind === 'plan' || this.request.kind === 'permission') && ['approve', 'deny'].includes(this.selected))
      return tr('confirm') + ' ' + tr(this.selected === 'deny' ? 'deny' : this.request.kind === 'permission' ? 'allow' : 'approve');
    return this.submitButtonLabel();
  }

  private submitButtonOption(): string {
    return this.request.kind === 'screen' && interactionScreenMulti(this.request) ? 'submit' :
      this.request.kind === 'screen' ? this.selectedScreen : this.selected;
  }

  private statusLabel(): string {
    if (this.request.status === 'open') return tr('answer');
    if (this.request.status === 'pending') return tr('pending');
    if (this.request.status === 'resolved') return tr('completed');
    if (this.request.status === 'unknown') return tr('result_unknown');
    if (this.request.status === 'expired' || this.request.status === 'cancelled' || this.request.status === 'dismissed') return tr('canceled');
    return this.request.status;
  }

  private setText(key: string, value: string): void {
    if (!this.admission()) return;
    const next: Record<string, string> = Wire.payload([], []) as Record<string, string>;
    Object.keys(this.textValues).forEach((name: string) => next[name] = this.textValues[name]);
    next[key] = value;
    this.textValues = next;
    this.persistQuestionDraft();
  }

  private setValue(key: string, value: Object | undefined): void {
    const next: Record<string, Object> = Wire.payload([], []);
    Object.keys(this.formValues).filter((name: string) => name !== key).forEach((name: string) => next[name] = this.formValues[name]);
    if (value !== undefined && value !== null) next[key] = value;
    this.formValues = next;
  }

  private setQuestionPicks(key: string, values: string[]): void {
    const next: Record<string, string[]> = Wire.payload([], []) as Record<string, string[]>;
    Object.keys(this.questionPicks).forEach((name: string) => next[name] = this.questionPicks[name]);
    next[key] = values;
    this.questionPicks = next;
  }

  private setScreenOptions(values: string[]): void { this.screenOptions = values; }

  private questionChoices(field: DecisionField): InteractionChoice[] { return this.questionOptions[field.key] || []; }

  private pickedQuestion(field: DecisionField, value: string): boolean {
    return (this.questionPicks[field.key] || []).includes(value);
  }

  private pickQuestion(field: DecisionField, choice: InteractionChoice, checked: boolean | undefined = undefined): void {
    if (field.kind !== 'multi_choice') {
      this.setQuestionPicks(field.key, [choice.label]);
      this.setText(field.key + ':other', '');
      return;
    }
    const next = (this.questionPicks[field.key] || []).filter((item: string) => item !== choice.label);
    const picked = checked === undefined ? !this.pickedQuestion(field, choice.label) : checked;
    if (picked) next.push(choice.label);
    const ordered = this.questionChoices(field).filter((item: InteractionChoice) => next.includes(item.label)).map((item: InteractionChoice) => item.label);
    this.setQuestionPicks(field.key, ordered);
    this.persistQuestionDraft();
  }

  private toggleScreenOption(choice: InteractionChoice, checked: boolean | undefined = undefined): void {
    const next = this.screenOptions.filter((key: string) => key !== choice.key);
    const picked = checked === undefined ? !this.screenOptions.includes(choice.key) : checked;
    if (picked) next.push(choice.key);
    const ordered = interactionScreenOptions(this.request).filter((item: InteractionChoice) => next.includes(item.key)).map((item: InteractionChoice) => item.key);
    this.setScreenOptions(ordered);
  }

  private screenPicked(choice: InteractionChoice): boolean {
    return this.screenOptions.includes(choice.key);
  }

  private screenFreeText(): boolean {
    return interactionScreenOptions(this.request).some((choice: InteractionChoice) => choice.kind === 'type_something');
  }

  private selectedScreenChoice(): InteractionChoice | undefined {
    return interactionScreenOptions(this.request).find((choice: InteractionChoice) => choice.key === this.selectedScreen);
  }

  private schemaFields(): InteractionSchemaField[] { return interactionSchemaFields(this.request); }

  private schemaText(field: InteractionSchemaField): string {
    const value = this.formValues[field.key];
    return value === undefined || value === null ? '' : String(value);
  }

  private schemaPicked(field: InteractionSchemaField, index: number): boolean {
    const value = this.formValues[field.key], choice = field.choices[index];
    if (field.type === 'array') return Array.isArray(value) && (value as Object[]).some((item: Object) => String(item) === String(choice));
    return value !== undefined && String(value) === String(choice);
  }

  private schemaValidation(): InteractionValidation {
    return validateInteractionElicitation(this.request, this.formValues);
  }

  private inputType(field: InteractionSchemaField): InputType {
    if (field.secret) return InputType.Password;
    if (field.type === 'number' || field.type === 'integer') return InputType.Number;
    return InputType.Normal;
  }

  private canSubmit(): boolean {
    if (!this.canRespond()) return false;
    if (this.request.kind === 'plan' || this.request.kind === 'permission') {
      if (!this.selected) return false;
      if (this.selected === 'deny') return true;
      if (this.request.kind === 'permission') return this.permissionAllowed();
      return true;
    }
    if (this.request.kind === 'question') return this.request.fields.length > 0 && this.request.fields.every((field: DecisionField) =>
      !!(this.textValues[field.key + ':other'] || (this.questionPicks[field.key] || []).join(', ')).trim());
    if (this.request.kind === 'screen') {
      if (interactionScreenMulti(this.request)) return this.screenOptions.length > 0 || !!this.screenText.trim();
      const choice = this.selectedScreenChoice();
      return !!choice && choice.kind !== 'unknown' && (choice.kind !== 'type_something' || !!this.screenText.trim());
    }
    if (this.request.kind === 'elicitation') {
      const mode = interactionElicitationMode(this.request);
      if (mode === 'url') return !!interactionElicitationUrl(this.request) && this.openedUrl === interactionElicitationUrl(this.request);
      return interactionElicitationSupported(this.request) && this.schemaValidation().valid;
    }
    return false;
  }

  private answerValues(): Record<string, Object> {
    const values: Record<string, Object> = Wire.payload([], []);
    if (this.request.kind === 'question') {
      this.request.fields.forEach((field: DecisionField) => {
        const other = (this.textValues[field.key + ':other'] || '').trim();
        const options = this.questionChoices(field).filter((choice: InteractionChoice) => (this.questionPicks[field.key] || []).includes(choice.label))
          .map((choice: InteractionChoice) => choice.label);
        const answer = other || options.join(', ');
        if (answer) values[field.key] = answer;
      });
    } else if (this.request.kind === 'plan') {
      values['feedback'] = this.textValues['feedback'] || '';
      if (this.selected==='approve' && this.textValues['mode']) values['mode']=this.textValues['mode'];
    } else if (this.request.kind === 'permission') {
      const reasonCode = this.currentEditReason();
      if (this.selected === 'deny') {
        const explanation = (this.textValues['feedback'] || '').trim();
        if (explanation) values['feedback'] = explanation;
        if (reasonCode) values['edit_reason'] = reasonCode;
      } else {
        this.request.fields.forEach((field: DecisionField) => {
          const value = (this.textValues[field.key] || '').trim();
          if (value) values[field.key] = value;
        });
        const senderState = this.permissionSenderState();
        if (senderState.hasOptions && senderState.effectiveKey) {
          values['selected_sender'] = senderState.effectiveKey;
        }
        const edited = this.permissionTextEdited();
        if (edited) {
          values['edited_text'] = this.currentEditedTextDraft();
          if (reasonCode) values['edit_reason'] = reasonCode;
        }
        if (interactionHasVoiceLintHardBlocks(this.request) && this.currentAckHardBlocks()) {
          values['ack_hard_blocks'] = true;
        }
      }
    } else if (this.request.kind === 'screen') {
      values['options'] = this.screenOptions;
      values['text'] = this.screenText;
    } else if (this.request.kind === 'elicitation') {
      Object.keys(this.formValues).forEach((key: string) => values[key] = this.formValues[key]);
      if (this.openedUrl) values['opened_url'] = this.openedUrl;
    }
    return values;
  }

  private clearSecrets(): void {
    const keys: string[] = this.request.kind === 'permission' ? this.request.fields.filter((field: DecisionField) => field.kind === 'secret').map((field: DecisionField) => field.key) :
      this.request.kind === 'elicitation' ? this.schemaFields().filter((field: InteractionSchemaField) => field.secret).map((field: InteractionSchemaField) => field.key) : [];
    const next: Record<string, string> = Wire.payload([], []) as Record<string, string>;
    Object.keys(this.textValues).filter((key: string) => !keys.includes(key)).forEach((key: string) => next[key] = this.textValues[key]);
    this.textValues = next;
    keys.forEach((key: string) => this.setValue(key, undefined));
  }

  private isSecretHandoff(): boolean {
    return interactionIsSecretHandoff(this.request);
  }

  private isSecretRun(): boolean {
    return interactionIsSecretRun(this.request);
  }

  private isSecretCard(): boolean {
    return this.isSecretHandoff() || this.isSecretRun();
  }

  private isRawScreen(): boolean {
    return this.request.kind === 'screen' && !interactionScreenOptions(this.request).length &&
      (!!interactionRawScreenText(this.request) || interactionScreenSecret(this.request) || !!this.request.prompt);
  }

  private permissionDiff(): PermissionDiff | undefined {
    if (this.request.kind !== 'permission' || this.isSecretCard()) return undefined;
    const key = this.request.kind + '|' + this.request.raw;
    if (this.cachedDiffKey !== key) {
      this.cachedDiffKey = key;
      this.cachedDiffValue = extractPermissionDiff(this.request.kind, interactionToolName(this.request), interactionToolInput(this.request));
    }
    return this.cachedDiffValue;
  }

  private ownerApprovalPhrase(): string {
    return interactionOwnerApprovalPhrase(this.request);
  }

  private ownerApprovalTargetAvailable(): boolean {
    if (this.readOnly || !this.ownerApprovalPhrase()) return false;
    const senderState = this.permissionSenderState();
    const denyReason = this.permissionHasDenyReason() ? (this.textValues['feedback'] || '') : '';
    if (!interactionCanUseOwnerApprovalPhrase(this.request, senderState.selectedKey, this.currentEditedTextDraft(), denyReason, this.currentAckHardBlocks())) {
      return false;
    }
    const raw = interactionRawData(this.request);
    const machine = this.request.machine || Wire.text(raw, 'machine_id') || this.model.selected.machine;
    const session = this.request.session || Wire.text(raw, 'session_id') || this.model.selected.session ||
      (this.model.selected.kind === 'session' ? this.model.selected.id : '');
    return !!machine && !!session;
  }

  private submitOwnerReply(): void {
    if (!this.canRespond() || !this.ownerApprovalTargetAvailable()) return;
    this.busy = true;
    const request = this.request, raw = request.raw, agent = this.taskAgent, card = this.taskCard;
    const ackHardBlocks = this.currentAckHardBlocks();
    const action = this.taskQueue && agent && card
      ? this.taskQueue.answerOwnerReply(this.model, agent, card, this.admission, ackHardBlocks)
      : this.model.sendOwnerApprovalPhrase(request, this.admission, ackHardBlocks);
    action.then((ok: boolean) => {
      if (ok && request === this.request && request.raw === raw) {
        Haptics.success();
        this.onResolved();
      } else if (!ok && request === this.request && request.raw === raw && this.admission()) {
        Haptics.error();
      }
    }).catch(() => {
      if (request === this.request && request.raw === raw && this.admission()) Haptics.error();
    }).finally(() => {
      if (request === this.request && request.raw === raw) this.busy = false;
    });
  }

  private recommendedChoicesFor(fieldKey: string): string[] {
    if (this.request.kind !== 'question') return [];
    const envelope = Wire.parse(this.request.raw);
    const details = Wire.object(envelope, 'interaction');
    const raw = Object.keys(details).length ? details : envelope;
    const idx = this.request.fields.findIndex((f: DecisionField) => f.key === fieldKey);
    if (idx < 0) return [];
    const display = delegateContextDisplay(raw);
    return display.picks[idx] || [];
  }

  private submitFromCard(option: string, customValues?: Record<string, Object>): void {
    if (!this.canRespond()) return;
    const values = customValues ? customValues : Wire.payload([], []);
    this.busy = true;
    this.clearSecrets();
    const request = this.request, raw = request.raw, agent = this.taskAgent, card = this.taskCard;
    const answer = this.taskQueue && agent && card
      ? this.taskQueue.answerForm(this.model, agent, card, option, values, util.generateRandomUUID(), this.admission, true)
      : this.model.answer(option, values, request, this.admission, true);
    answer.then(() => {
      if (request === this.request && request.raw === raw && request.status === 'resolved') {
        Haptics.success();
        this.onResolved();
      }
    }).catch((err: Object) => {
      if (request === this.request && request.raw === raw && this.admission()) {
        Haptics.error();
        if (err instanceof HttpFailure) {
          const senderErr = outboundSenderErrorKey(err.status, err.code, err.rawBody, err.message);
          if (senderErr) {
            this.model.error = senderErr;
          } else if (['secret_handoff_elsewhere', 'secret_run_env_elsewhere', 'outbound_card_only'].includes(err.code)) {
            this.model.error = err.code;
          } else if (!this.model.error) {
            this.model.error = (err.code && tr(err.code) !== err.code) ? err.code : 'failed';
          }
        } else if (!this.model.error) {
          this.model.error = 'failed';
        }
      }
    }).finally(() => {
      if (request === this.request && request.raw === raw) this.busy = false;
    });
  }

  private sendRawScreenKeys(keyCode: string): void {
    if (!this.canRespond()) return;
    const typed = keyCode === 'enter' ? this.screenText : '';
    const values = typed ? Wire.payload(['keys', 'text'], [[keyCode], typed]) : Wire.payload(['keys'], [[keyCode]]);
    this.screenText = '';
    Haptics.tap();
    this.submitFromCard('keys', values);
  }

  private submit(option: string): void {
    if (!this.canRespond()) return;
    if (option === 'dismiss') {
      if ((!this.taskQueue && !this.agentCard && !this.heldMessageData()) || interactionToolName(this.request) === 'ask_user') return;
    } else if (this.request.kind === 'question' && option === 'cancel') {
      if (!interactionScreenCanCancel(this.request)) return;
    } else if (this.request.kind === 'elicitation' && (option === 'decline' || option === 'cancel')) {
      // Decline and cancel remain available when a form is unsupported or incomplete.
    } else if (this.request.kind === 'permission' && option === 'allow_session' && !this.permissionOffersAlways()) {
      return;
    } else if (this.request.kind === 'permission' && option !== 'deny' && !this.permissionAllowed()) {
      return;
    } else if (!this.canSubmit()) return;
    const values = option === 'dismiss' || this.request.kind === 'question' && option === 'cancel' || this.request.kind === 'elicitation' && option !== 'accept' ?
      Wire.payload([], []) : this.answerValues();
    this.busy = true;
    this.clearSecrets();
    const request=this.request, raw=request.raw, agent=this.taskAgent, card=this.taskCard;
    const answer=this.taskQueue && agent && card ? this.taskQueue.answerForm(this.model,agent,card,option,values,util.generateRandomUUID(),this.admission,true) :
      this.model.answer(option,values,request,this.admission,true);
    answer.then(() => {
      if (request===this.request && request.raw===raw && request.status==='resolved') {
        Haptics.success();
        this.onResolved();
      }
    })
      .catch((err: Object) => {
        if (request===this.request && request.raw===raw && this.admission()) {
          Haptics.error();
          if (err instanceof HttpFailure) {
            const senderErr = outboundSenderErrorKey(err.status, err.code, err.rawBody, err.message);
            if (senderErr) this.model.error = senderErr;
            else if (err.code && tr(err.code) !== err.code) this.model.error = err.code;
            else if (!this.model.error) this.model.error = 'failed';
          } else if (!this.model.error) {
            this.model.error = 'failed';
          }
        }
      })
      .finally(() => { if (request===this.request && request.raw===raw) this.busy=false; });
  }

  private historySummary(): string {
    const result = interactionHistoryResolution(this.request), rows: string[] = [];
    if (this.request.kind === 'question') {
      const answeredBy = Wire.text(result, 'answered_by');
      if (answeredBy === 'assistant') rows.push(tr('delegate_answered_title'));
      const answersObj = Wire.object(result, 'answers');
      const source = Object.keys(answersObj).length > 0 ? answersObj : result;
      Object.keys(source).forEach((key: string) => {
        if (['answered_by', 'reason', 'answers'].includes(key)) return;
        const val = Wire.text(source, key);
        if (val) rows.push(key + ': ' + val);
      });
      if (interactionReason(this.request)) rows.push(tr('delegate_why').replace('{reason}', interactionReason(this.request)));
    } else if (this.request.kind === 'plan') {
      if (result['approve'] === true) rows.push(tr('approve'));
      else if (result['approve'] === false) rows.push(tr('deny'));
      if (Wire.text(result, 'feedback')) rows.push(Wire.text(result, 'feedback'));
    } else if (this.request.kind === 'permission') {
      const echo = interactionPermissionAnsweredEcho(this.request);
      if (echo) {
        if (echo.denyReason) {
          rows.push(tr('decision_denied_reason').replace('{reason}', echo.denyReason));
        } else {
          const base = tr(echo.outcomeKey);
          rows.push(echo.senderLabel ? base + ' · ' + echo.senderLabel : base);
        }
      } else {
        if (result['allow'] === true) rows.push(tr('allow'));
        else if (result['allow'] === false) rows.push(tr('deny'));
        const msg = Wire.text(result, 'message') || Wire.text(result, 'feedback');
        if (msg) rows.push(msg);
      }
    } else if (this.request.kind === 'screen') {
      const heldKey = heldResolutionSummaryKey(this.heldMessageData(), Wire.text(result, 'option'));
      const choice = Wire.text(result, 'option_label');
      if (heldKey) rows.push(choice || tr(heldKey));
      else if (choice) rows.push(choice);
      const options = Wire.strings(result, 'options_labels');
      if (options.length) rows.push(options.join(', '));
      const keys = Wire.strings(result, 'keys');
      if (keys.length) rows.push(keys.join(', '));
      if (Wire.text(result, 'text')) rows.push(Wire.text(result, 'text'));
    } else if (this.request.kind === 'elicitation') {
      const action = Wire.text(result, 'action');
      if (action === 'accept') rows.push(tr('approve'));
      else if (action === 'decline') rows.push(tr('deny'));
      else if (action === 'cancel') rows.push(tr('canceled'));
    }
    return rows.join('\n');
  }

  private selectActionChoice(value: string): void {
    this.selected = value;
    if (this.request.kind === 'permission' && value !== 'deny') {
      this.denyExplaining = false;
      if (this.textValues['feedback']) this.setText('feedback', '');
      if (!this.shouldShowEditReasonChips()) this.editReason = '';
    }
  }

  @Builder actionChoice(label: string, value: string) {
    Row({ space: Tokens.inset }) {
      Text(label)
        .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1)
      Radio({ value: value, group: 'persona-interaction-action-' + this.request.id })
        .checked(this.selected === value)
        .radioStyle({ checkedBackgroundColor: Colors.action, uncheckedBorderColor: Colors.secondary, indicatorColor: Colors.onAction })
        .accessibilityText(label).enabled(this.canRespond())
        .onChange((checked: boolean) => { if (checked) this.selectActionChoice(value); })
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
      .enabled(this.canRespond()).onClick(() => { if (this.canRespond()) this.selectActionChoice(value); })
      .id('interaction.action.' + value)
  }

  @Builder questionChoice(field: DecisionField, choice: InteractionChoice) {
    Row({ space: Tokens.inset }) {
      Column({ space: Tokens.fine }) {
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Start, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          Text(choice.label)
            .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .margin({ right: 6 })
          if (this.recommendedChoicesFor(field.key).includes(choice.label)) {
            AssistantPickTag()
          }
        }.width('100%')
        if (choice.detail) Text(choice.detail)
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
      }.layoutWeight(1).alignItems(HorizontalAlign.Start).onClick(() => {
        if (this.canRespond()) this.pickQuestion(field, choice);
      })
      if (field.kind === 'multi_choice') Checkbox({ name: choice.label })
        .select(this.pickedQuestion(field, choice.label)).selectedColor(Colors.action).unselectedColor(Colors.secondary)
        .accessibilityText(choice.label).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => this.pickQuestion(field, choice, checked))
      else Radio({ value: choice.label, group: 'persona-interaction-question-' + this.request.id + '-' + field.key })
        .checked(this.pickedQuestion(field, choice.label))
        .radioStyle({ checkedBackgroundColor: Colors.action, uncheckedBorderColor: Colors.secondary, indicatorColor: Colors.onAction })
        .accessibilityText(choice.label).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => { if (checked) this.pickQuestion(field, choice); })
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
      .enabled(this.canRespond()).onClick(() => { if (this.canRespond() && field.kind !== 'multi_choice') this.pickQuestion(field, choice); })
      .id('interaction.question.' + field.key + '.' + choice.label)
  }

  @Builder screenChoice(choice: InteractionChoice) {
    Row({ space: Tokens.inset }) {
      Column({ space: Tokens.fine }) {
        Text(choice.label)
          .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).width('100%')
        if (choice.detail) Text(choice.detail)
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).width('100%')
      }.layoutWeight(1).alignItems(HorizontalAlign.Start).onClick(() => {
        if (!this.canRespond()) return;
        if (interactionScreenMulti(this.request) && choice.kind === 'plain') this.toggleScreenOption(choice);
        else if (!interactionScreenMulti(this.request)) this.selectedScreen = choice.key;
      })
      if (interactionScreenMulti(this.request) && choice.kind === 'plain') Checkbox({ name: choice.label })
        .select(this.screenPicked(choice)).selectedColor(Colors.action).unselectedColor(Colors.secondary)
        .accessibilityText(choice.label).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => this.toggleScreenOption(choice, checked))
      else if (!interactionScreenMulti(this.request)) Radio({ value: choice.key, group: 'persona-interaction-screen-' + this.request.id })
        .checked(this.selectedScreen === choice.key)
        .radioStyle({ checkedBackgroundColor: Colors.action, uncheckedBorderColor: Colors.secondary, indicatorColor: Colors.onAction })
        .accessibilityText(choice.label).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => { if (checked) this.selectedScreen = choice.key; })
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
      .enabled(this.canRespond()).onClick(() => {
        if (!this.canRespond()) return;
        if (!interactionScreenMulti(this.request)) this.selectedScreen = choice.key;
      }).id('interaction.screen.' + choice.key)
  }

  @Builder schemaChoice(field: InteractionSchemaField, index: number) {
    Row({ space: Tokens.inset }) {
      Text(field.choiceLabels[index])
        .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1).onClick(() => {
        if (!this.canRespond()) return;
        if (field.type === 'array') this.toggleSchemaChoice(field, index, !this.schemaPicked(field, index));
        else this.setValue(field.key, field.choices[index]);
      })
      if (field.type === 'array') Checkbox({ name: field.choiceLabels[index] })
        .select(this.schemaPicked(field, index)).selectedColor(Colors.action).unselectedColor(Colors.secondary)
        .accessibilityText(field.choiceLabels[index]).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => this.toggleSchemaChoice(field, index, checked))
      else Radio({ value: String(field.choices[index]), group: 'persona-interaction-field-' + this.request.id + '-' + field.key })
        .checked(this.schemaPicked(field, index))
        .radioStyle({ checkedBackgroundColor: Colors.action, uncheckedBorderColor: Colors.secondary, indicatorColor: Colors.onAction })
        .accessibilityText(field.choiceLabels[index]).responseRegion({ x: -Tokens.fine, y: -Tokens.fine, width: Tokens.touch, height: Tokens.touch }).enabled(this.canRespond())
        .onChange((checked: boolean) => { if (checked) this.setValue(field.key, field.choices[index]); })
    }.width('100%').constraintSize({ minHeight: Tokens.touch }).padding({ left: Tokens.inset, right: Tokens.inset, top: Tokens.fine, bottom: Tokens.fine })
      .enabled(this.canRespond()).onClick(() => {
        if (!this.canRespond()) return;
        if (field.type !== 'array') this.setValue(field.key, field.choices[index]);
      }).id('interaction.field.choice.' + field.key + '.' + String(index))
  }

  private toggleSchemaChoice(field: InteractionSchemaField, index: number, checked: boolean): void {
    const selected: Object[] = Array.isArray(this.formValues[field.key]) ? this.formValues[field.key] as Object[] : [];
    const choice = field.choices[index], next = selected.filter((item: Object) => String(item) !== String(choice));
    if (checked) next.push(choice);
    const ordered = field.choices.filter((item: Object) => next.some((value: Object) => String(value) === String(item)));
    this.setValue(field.key, ordered.length ? ordered : undefined);
  }

  private openQuestionLink(address: string): void {
    if (this.admission() && /^https?:\/\/[^/?#\s@\\]+(?:[/?#]|$)/i.test(address)) {
      this.openDeliverableLink(address);
    }
  }

  @Builder questionMarkdownTitle(field: DecisionField) {
    MarkdownText({
      text: field.title, chatReply: true, recapReading: true, compact: true, compactHeadings: true,
      nativeTextSelection: false, onLink: (address: string) => this.openQuestionLink(address)
    })
  }

  @Builder questionBodyPreview(field: DecisionField) {
    if (this.questionPresentation.bodies.has(field.key)) {
      QuestionBodyPreview({
        body: this.questionPresentation.bodies.get(field.key)!.body,
        format: this.questionPresentation.bodies.get(field.key)!.bodyFormat,
        question: field.key, requestId: this.request.id,
        outwardWrite: this.isOutwardApproval(),
        onLink: (address: string) => this.openQuestionLink(address),
        onOpenDetails: (bodyText: string, format: QuestionTextFormat) => {
          if (!this.admission()) return;
          this.openCardDetails(
            interactionQuestionHeader(this.request, field.key) || field.title || this.cardHeading(),
            bodyText,
            format === 'markdown' ? 'markdown' : 'text',
            this.isOutwardApproval()
          );
        }
      })
    }
  }

  @Builder optionPreview(questionIndex: number, choice: InteractionChoice, index: number) {
    if (choice.preview) {
      QuestionOptionPreview({
        preview: choice.preview, label: choice.label,
        identity: 'interaction.question.preview.' + String(questionIndex) + '.' + String(index)
      })
    }
  }

  @Builder questionField(field: DecisionField, questionIndex: number) {
    Column({ space: Tokens.gap }) {
      if (this.questionPresentation.format === 'markdown') {
        this.questionMarkdownTitle(field)
      } else {
        Text(field.title).fontSize(Tokens.body).minFontScale(Tokens.typeMinScale('bodyReading')).fontWeight(FontWeight.Medium).width('100%')
      }
      this.questionBodyPreview(field)
      ForEach(this.questionChoices(field), (choice: InteractionChoice, index: number) => {
        this.questionChoice(field, choice)
        this.optionPreview(questionIndex, choice, index)
      }, (_choice: InteractionChoice, index: number) => String(index))
      if (this.cardActions().writeOther) {
        TextInput({ text: this.textValues[field.key + ':other'] || '', placeholder: tr('other') })
          .width('100%').constraintSize({ minHeight: Tokens.touch }).fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .enabled(this.canRespond()).onChange((value: string) => this.setText(field.key + ':other', value)).id('interaction.question.' + field.key + '.other')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder permissionField(field: DecisionField) {
    Column({ space: Tokens.gap }) {
      Row({ space: Tokens.gap }) {
        Text(field.title).fontSize(Tokens.body).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading')).fontWeight(FontWeight.Medium).layoutWeight(1)
        if (field.required) Text(tr('required'))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
      }.width('100%')
      TextInput({ text: this.textValues[field.key] || '', placeholder: interactionPermissionFieldPlaceholder(this.request, field.key) })
        .type(field.kind === 'secret' ? InputType.Password : InputType.Normal).showPasswordIcon(false)
        .enterKeyType(EnterKeyType.Done)
        .width('100%').constraintSize({ minHeight: Tokens.touch }).fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
        .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
        .enabled(this.canRespond()).onSubmit(() => {
          try { this.getUIContext().getFocusController().clearFocus(); } catch (_) {}
        }).onChange((value: string) => this.setText(field.key, value)).id('interaction.field.' + field.key)
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder elicitationField(field: InteractionSchemaField) {
    Column({ space: Tokens.gap }) {
      Row({ space: Tokens.gap }) {
        Text(field.title).fontSize(Tokens.body).minFontScale(Tokens.typeMinScale('bodyReading')).fontWeight(FontWeight.Medium).layoutWeight(1)
        if (field.required) Text(tr('required'))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
      }.width('100%')
      if (field.description) Text(field.description)
        .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
      if (field.type === 'boolean') {
        Toggle({ type: ToggleType.Switch, isOn: this.formValues[field.key] === true })
          .selectedColor(Colors.action).enabled(this.canRespond()).onChange((checked: boolean) => this.setValue(field.key, checked)).id('interaction.field.' + field.key)
      } else if (field.choices.length > 0) {
        ForEach(field.choices, (_choice: Object, index: number) => this.schemaChoice(field, index), (choice: Object, index: number) => field.key + ':' + String(index) + ':' + String(choice))
      } else {
        TextInput({ text: this.schemaText(field), placeholder: field.title }).type(this.inputType(field)).showPasswordIcon(false)
          .width('100%').constraintSize({ minHeight: Tokens.touch }).fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .enabled(this.canRespond()).onChange((value: string) => this.setValue(field.key, value || undefined)).id('interaction.field.' + field.key)
      }
      if (this.schemaValidation().errors[field.key]) Text(tr(this.schemaValidation().errors[field.key] === 'required' ? 'required' : 'failed'))
        .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.needs).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder elicitationForm() {
    if (interactionElicitationSupported(this.request)) {
      ForEach(this.schemaFields(), (field: InteractionSchemaField) => this.elicitationField(field), (field: InteractionSchemaField) => field.key)
    } else {
      Text(tr('unknown_field'))
        .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontColor(Colors.secondary).width('100%')
    }
  }

  @Builder terminalKeyButton(labelKey: string, keyCode: string) {
    Button(tr(labelKey), { type: ButtonType.Normal })
      .constraintSize({ minHeight: Tokens.touch })
      .padding({ left: 10, right: 10, top: 6, bottom: 6 })
      .margin({ right: 6, bottom: 6 })
      .fontFamily('monospace')
      .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontColor(Colors.ink)
      .backgroundColor(Colors.control)
      .borderRadius(8)
      .enabled(this.canRespond())
      .onClick(() => this.sendRawScreenKeys(keyCode))
      .id('interaction.screen.key.' + keyCode)
  }

  @Builder rawScreenContent() {
    Column({ space: 10 }) {
      if (interactionRawScreenText(this.request)) {
        Column({ space: Tokens.spaceXs }) {
          Text(foldCardText(interactionRawScreenText(this.request), { maxLines: 4, fromTail: true }).text)
            .fontFamily('monospace')
            .fontSize(Tokens.typeSize('codeBlock', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('codeBlock'))
            .maxFontScale(Tokens.typeMaxScale('codeBlock'))
            .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink)
            .maxLines(4)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .padding(10)
            .backgroundColor(Colors.codeCanvas)
            .borderRadius(10)
            .id('interaction.screen.raw')
          if (foldCardText(interactionRawScreenText(this.request), { maxLines: 4, fromTail: true }).truncated ||
            interactionRawScreenText(this.request).length > 220) {
            Disclosure({
              open: false,
              kind: 'details',
              label: tr('disclosure_details'),
              viewId: 'interaction.screen.details',
              onToggle: () => {
                if (!this.admission()) return;
                Haptics.selection();
                const full = interactionRawScreenText(this.request);
                this.openCardDetails(
                  this.cardHeading(),
                  full,
                  'terminal',
                  false,
                  '',
                  '',
                  tr('disclosure_original'),
                  full
                );
              }
            })
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }
      if (!this.readOnly) {
        TextInput({
          text: this.screenText,
          placeholder: tr(interactionScreenSecret(this.request) ? 'screen_raw_secret_placeholder' : 'screen_raw_placeholder')
        })
          .type(interactionScreenSecret(this.request) ? InputType.Password : InputType.Normal)
          .showPasswordIcon(false)
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .caretColor(Colors.action)
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .enabled(this.canRespond())
          .onFocus(() => this.setWaveTextInputFocus(true))
          .onBlur(() => this.setWaveTextInputFocus(false))
          .onChange((value: string) => { this.screenText = value; })
          .id('interaction.screen.raw_input')

        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Start, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          this.terminalKeyButton('screen_key_ctrl_c', 'ctrl+c')
          this.terminalKeyButton('screen_key_esc', 'esc')
          this.terminalKeyButton('screen_key_up', 'up')
          this.terminalKeyButton('screen_key_down', 'down')
          this.terminalKeyButton('screen_key_left', 'left')
          this.terminalKeyButton('screen_key_right', 'right')
          this.terminalKeyButton('screen_key_tab', 'tab')
          this.terminalKeyButton('screen_key_enter', 'enter')
        }.width('100%').id('interaction.screen.keybar')

        Button(tr('screen_view_terminal'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.link)
          .backgroundColor(Color.Transparent)
          .onClick(() => { Haptics.tap(); this.onViewTerminal(); })
          .id('interaction.screen.view_terminal')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  private isSessionReviewCard(): boolean {
    return interactionIsSessionReview(this.request);
  }

  private isReviewReportExpanded(): boolean {
    return this.reviewReportExpanded && this.reviewReportExpandedUid === interactionSessionReviewUid(this.request);
  }

  private toggleReviewReport(): void {
    Haptics.tap();
    const uid = interactionSessionReviewUid(this.request);
    const next = !this.isReviewReportExpanded();
    Motion.run(this.getUIContext(), Motion.state(this.headerEnvironment.reduceMotion), () => {
      this.reviewReportExpandedUid = uid;
      this.reviewReportExpanded = next;
    });
  }

  private sessionReviewKindLabel(kind: string): string {
    if (kind === 'plan') return tr('second_opinion_kind_plan');
    if (kind === 'decision') return tr('second_opinion_kind_decision');
    return '';
  }

  private sessionReviewCardView(): SessionReviewCardView {
    const kind = interactionReviewKind(this.request);
    const count = interactionReviewCount(this.request);
    const blocking = interactionBlockingCount(this.request);
    const firstField = this.request.fields.length > 0 ? this.request.fields[0] : undefined;
    const header = firstField ? interactionQuestionHeader(this.request, firstField.key) : '';
    const question = firstField ? firstField.title : this.request.prompt;
    const cardInput: SessionReviewCardInput = {
      summary: interactionSummary(this.request),
      reviewKind: kind,
      reviewCount: count,
      blockingCount: blocking,
      reviewerLauncher: interactionReviewerLauncher(this.request),
      reviewerModel: interactionReviewerModel(this.request),
      kindLabel: this.sessionReviewKindLabel(kind),
      findingsText: count !== undefined ? tr('session_review_findings').replace('{count}', String(count)) : '',
      blockingText: blocking !== undefined && blocking > 0 ? tr('session_review_blocking').replace('{count}', String(blocking)) : '',
      question,
      header,
      fallbackTitle: tr('session_review_title'),
      fallbackKicker: tr('session_review_title')
    };
    return projectSessionReviewCard(cardInput);
  }

  private sessionReviewChoices(): InteractionChoice[] {
    if (this.request.fields.length === 0) return [];
    return this.questionChoices(this.request.fields[0]);
  }

  private hasTwoOptionSessionReview(): boolean {
    if (!this.isSessionReviewCard() || this.request.fields.length !== 1) return false;
    const choices = this.sessionReviewChoices();
    return splitSessionReviewOptions(choices.map((choice: InteractionChoice) => choice.kind)) !== undefined;
  }

  private sessionReviewOptionChoice(role: 'send' | 'dismiss'): InteractionChoice | undefined {
    const choices = this.sessionReviewChoices();
    const split = splitSessionReviewOptions(choices.map((choice: InteractionChoice) => choice.kind));
    if (!split) return undefined;
    return role === 'send' ? choices[split.sendIndex] : choices[split.dismissIndex];
  }

  private submitSessionReviewOption(label: string): void {
    if (!this.canRespond() || this.request.fields.length === 0) return;
    const field = this.request.fields[0];
    Haptics.tap();
    this.setQuestionPicks(field.key, [label]);
    this.setText(field.key + ':other', '');
    this.submit('answer');
  }

  @Builder sessionReviewBody() {
    Column({ space: Tokens.spaceS }) {
      Flex({
        wrap: FlexWrap.Wrap,
        alignItems: ItemAlign.Center,
        alignContent: FlexAlign.Center,
        space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXxs) }
      }) {
        Text(this.sessionReviewCardView().kicker)
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(this.sessionReviewCardView().hasBlocking ? Colors.danger : Colors.secondary)
          .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
          .backgroundColor(this.sessionReviewCardView().hasBlocking ? Colors.dangerWash : Colors.control)
          .borderRadius(Tokens.radiusCapsule)
          .id('interaction.session_review.kicker')
        if (this.sessionReviewCardView().reviewerLabel &&
          !this.sessionReviewCardView().kicker.includes(this.sessionReviewCardView().reviewerLabel)) {
          Text(this.sessionReviewCardView().reviewerLabel)
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusCapsule)
            .id('interaction.session_review.reviewer')
        }
      }.width('100%')

      Text(this.sessionReviewCardView().title)
        .fontSize(Tokens.typeSize('cardTitle', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
        .width('100%')
        .id('interaction.session_review.title')

      if (interactionReviewReport(this.request)) {
        Column({ space: Tokens.spaceXs }) {
          Column() {
            MarkdownText({
              text: this.renderOutwardMarkdown(
                sessionReviewReportDisplayText(interactionReviewReport(this.request), this.isReviewReportExpanded(), 6)
              ),
              chatReply: true,
              onLink: (address: string) => this.openDeliverableLink(address)
            })
          }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('interaction.session_review.report')
          if (foldCardText(interactionReviewReport(this.request), { maxLines: 6 }).truncated ||
            interactionReviewReport(this.request).length > 320) {
            Flex({
              wrap: FlexWrap.Wrap,
              alignItems: ItemAlign.Center,
              alignContent: FlexAlign.Center,
              space: { main: LengthMetrics.vp(Tokens.spaceM), cross: LengthMetrics.vp(Tokens.spaceXs) }
            }) {
              Disclosure({
                open: this.isReviewReportExpanded(),
                kind: 'full',
                viewId: 'interaction.session_review.toggle_report',
                onToggle: () => this.toggleReviewReport()
              })
              Disclosure({
                open: false,
                kind: 'details',
                label: tr('disclosure_details'),
                viewId: 'interaction.session_review.details',
                onToggle: () => {
                  if (!this.admission()) return;
                  Haptics.selection();
                  const fullReport = interactionReviewReport(this.request);
                  this.openCardDetails(
                    this.sessionReviewCardView().title || tr('session_review_title'),
                    fullReport,
                    'markdown',
                    this.isOutwardApproval()
                  );
                }
              })
            }.width('100%')
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.sessionReviewCardView().advisoryOnly) {
        Text(tr('second_opinion_advisory_only'))
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('interaction.session_review.advisory')
      }

      if (!this.hasTwoOptionSessionReview() && this.request.fields.length > 0) {
        ForEach(this.request.fields, (field: DecisionField, index: number) => {
          this.questionField(field, index)
        }, (field: DecisionField) => String(this.questionVersion) + ':' + field.key)
      }
    }.width('100%').alignItems(HorizontalAlign.Start).id('interaction.session_review.card')
  }

  @Builder sessionReviewActions() {
    if (this.hasTwoOptionSessionReview()) {
      Row({ space: Tokens.spaceS }) {
        if (this.sessionReviewOptionChoice('dismiss')) {
          Button(this.sessionReviewOptionChoice('dismiss')!.label, { type: ButtonType.Capsule })
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .fontWeight(FontWeight.Medium)
            .backgroundColor(this.secondaryButtonFill())
            .fontColor(this.secondaryButtonInk())
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: this.secondaryButtonBorder(), radius: Tokens.radiusCapsule })
            .enabled(this.canRespond())
            .onClick(() => {
              const choice = this.sessionReviewOptionChoice('dismiss');
              if (choice) this.submitSessionReviewOption(choice.label);
            })
            .id('interaction.session_review.dismiss')
        }
        if (this.sessionReviewOptionChoice('send')) {
          Button(this.sessionReviewOptionChoice('send')!.label, { type: ButtonType.Capsule })
            .layoutWeight(1)
            .constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .fontWeight(FontWeight.Medium)
            .backgroundColor(Colors.action)
            .fontColor(Colors.onAction)
            .enabled(this.canRespond())
            .onClick(() => {
              const choice = this.sessionReviewOptionChoice('send');
              if (choice) this.submitSessionReviewOption(choice.label);
            })
            .id('interaction.session_review.send')
        }
      }.width('100%')
    } else {
      this.agentQuestionActions()
    }
  }

  private usesBeautifulQuestionStepper(): boolean {
    return this.model.style === 'beautiful' && !this.readOnly && !this.deferred &&
      this.request.kind === 'question' && this.request.fields.length > 0 && !this.isSecretCard() && !this.isSessionReviewCard() &&
      this.questionPresentation.format === 'plain' && this.questionPresentation.bodies.size === 0;
  }

  private beautifulStepperQuestions(): ApprovalStepperQuestion[] {
    const canWriteOther = !!this.cardActions().writeOther;
    const cacheKey = this.request.id + '|' + this.request.raw + '|' + String(canWriteOther) + '|' + String(this.questionVersion);
    if (this.cachedStepperKey === cacheKey && this.cachedStepperQuestions.length > 0) {
      return this.cachedStepperQuestions;
    }
    const built = this.request.fields.map((field: DecisionField): ApprovalStepperQuestion => {
      const recommended = this.recommendedChoicesFor(field.key);
      const choices: ApprovalStepperChoice[] = this.questionChoices(field).map((choice: InteractionChoice, idx: number): ApprovalStepperChoice => ({
        key: choice.key || String(idx),
        label: choice.label,
        detail: choice.detail || undefined,
        preview: choice.preview || undefined,
        tag: recommended.includes(choice.label) ? tr('delegate_assistant_pick') : undefined,
        enabled: true
      }));
      return {
        key: field.key,
        prompt: field.title,
        eyebrow: interactionQuestionHeader(this.request, field.key) || undefined,
        multiSelect: field.kind === 'multi_choice',
        choices,
        allowsCustom: canWriteOther
      };
    });
    this.cachedStepperKey = cacheKey;
    this.cachedStepperQuestions = built;
    return built;
  }

  private beautifulStepperAnswers(): ApprovalStepperAnswers {
    const picks: Record<string, readonly string[]> = {};
    const custom: Record<string, string> = {};
    for (const field of this.request.fields) {
      picks[field.key] = (this.questionPicks[field.key] || []).slice();
      custom[field.key] = this.textValues[field.key + ':other'] || '';
    }
    return { picks, custom };
  }

  private applyBeautifulStepperAnswers(next: ApprovalStepperAnswers): void {
    if (!this.admission()) return;
    const nextPicks: Record<string, string[]> = Wire.payload([], []) as Record<string, string[]>;
    const nextText: Record<string, string> = Wire.payload([], []) as Record<string, string>;
    Object.keys(this.textValues).forEach((k: string) => nextText[k] = this.textValues[k]);
    for (const field of this.request.fields) {
      nextPicks[field.key] = (next.picks[field.key] || []).slice();
      nextText[field.key + ':other'] = next.custom[field.key] || '';
    }
    this.questionPicks = nextPicks;
    this.textValues = nextText;
    this.persistQuestionDraft();
  }

  @Builder beautifulQuestionStepper(drawsSurface: boolean) {
    Column({ space: Tokens.spaceS }) {
      DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
      BeautifulApprovalCard({
        questions: this.beautifulStepperQuestions(),
        answers: this.beautifulStepperAnswers(),
        canRespond: this.canRespond(),
        busy: this.busy,
        autoAdvance: true,
        canSkip: this.canDefer() || !!this.cardActions().skip,
        skipLabel: this.canDefer() ? tr('interaction_question_later') : tr('craft_bui_approval_skip'),
        sendLabel: tr('answer'),
        drawsSurface: drawsSurface,
        identity: 'interaction.bui.approval.' + this.request.id + '.' + String(this.request.revision) + '.' + String(this.questionVersion),
        onAnswersChange: (next: ApprovalStepperAnswers) => this.applyBeautifulStepperAnswers(next),
        onSubmit: (finalAnswers: ApprovalStepperAnswers) => {
          this.applyBeautifulStepperAnswers(finalAnswers);
          this.submit('answer');
        },
        onSkip: () => {
          if (this.canDefer()) {
            this.deferred = true;
            this.onLater();
          } else if (this.cardActions().skip && !this.cardActions().skip!.disabled) {
            this.submit('cancel');
          }
        }
      })
      if (this.taskQueue ? this.taskQueue.error : this.model.error) {
        Text(trError(this.taskQueue ? this.taskQueue.error : this.model.error))
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.danger)
          .width('100%')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder permissionPlainExplanationSection() {
    if (this.plainApprovalSummaryText() || this.currentAiExplanationText()) {
      Column({ space: Tokens.spaceXs }) {
        if (this.plainApprovalSummaryText()) {
          Text(foldCardText(this.plainApprovalSummaryText(), { maxLines: 4 }).text)
            .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .lineHeight(Tokens.typeLineHeightVp('secondary', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink)
            .maxLines(4)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .id('interaction.permission.plain_summary')
        }
        if (this.currentAiExplanationText()) {
          Column({ space: 2 }) {
            Text(tr('approval_explain_ai_label'))
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
            Text(approvalExplanationPreview(this.currentAiExplanationText(), 2).text)
              .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
              .fontColor(Colors.ink)
              .maxLines(2)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
            if (approvalExplanationPreview(this.currentAiExplanationText(), 2).truncated) {
              Disclosure({
                open: false,
                kind: 'details',
                label: tr('disclosure_details'),
                viewId: 'interaction.permission.ai_details',
                onToggle: () => { this.openPermissionDetails(); }
              })
            }
          }
          .width('100%')
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.subtle)
          .borderRadius(Tokens.radiusControl)
          .alignItems(HorizontalAlign.Start)
          .id('interaction.permission.ai_explanation')
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
  }

  @Builder bodyContent() {
    if (this.isSessionReviewCard()) {
      this.sessionReviewBody()
    } else if (this.request.kind === 'question') {
      if (this.usesBeautifulQuestionStepper()) {
        this.beautifulQuestionStepper(!this.agentCard && !this.docked && this.heightLimit === 0)
      } else {
        DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
        ForEach(this.request.fields, (field: DecisionField, index: number) => {
          this.questionField(field, index)
        }, (field: DecisionField) => String(this.questionVersion) + ':' + field.key)
      }
    } else if (this.request.kind === 'plan') {
      DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
      this.actionChoice(tr('approve'), 'approve')
      this.actionChoice(tr('deny'), 'deny')
      if (this.selected === 'deny') TextArea({ text: this.textValues['feedback'] || '', placeholder: tr('feedback') })
        .width('100%').constraintSize({ minHeight: Tokens.touch })
        .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
        .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
        .enabled(this.canRespond()).onChange((value: string) => this.setText('feedback', value))
    } else if (this.request.kind === 'permission') {
      if (this.isSecretHandoff()) {
        SecretHandoffForm({
          request: this.request,
          readOnly: this.readOnly,
          interactive: this.canRespond(),
          maxBodyHeight: this.docked && this.heightLimit > 0 ? Math.max(96, Math.min(180, this.dockBodyLimit() - 180)) : 0,
          errorText: this.taskQueue ? this.taskQueue.error : this.model.error,
          onApprove: () => this.submitFromCard('allow'),
          onApproveAlways: () => this.submitFromCard('allow_always'),
          onDeny: () => this.submitFromCard('deny')
        })
      } else if (this.isSecretRun()) {
        SecretRunForm({
          request: this.request,
          requestKey: this.request.id + ':' + this.request.raw,
          readOnly: this.readOnly,
          interactive: this.canRespond(),
          errorText: this.taskQueue ? this.taskQueue.error : this.model.error,
          onSubmitRun: (pw: string) => this.submitFromCard('allow', Wire.payload(['password'], [pw])),
          onDecline: () => this.submitFromCard('deny')
        })
      } else {
        this.permissionVoiceLintSection()
        this.permissionPlainExplanationSection()
        if (this.permissionDiff()) {
          PermissionDiffView({ diff: this.permissionDiff()!, requestKey: this.request.id + ':' + this.request.raw })
        } else if (this.permissionSubject) {
          if (this.isOutwardApproval() && Wire.text(interactionRawData(this.request), 'format') === 'markdown') {
            Column() {
              MarkdownText({
                text: foldCardText(this.renderOutwardMarkdown(this.permissionSubject), { maxLines: 5 }).text,
                chatReply: true,
                onLink: (address: string) => this.openDeliverableLink(address)
              })
            }
              .width('100%').padding(Tokens.spaceM).backgroundColor(Colors.subtle).borderRadius(Tokens.radiusControl)
              .alignItems(HorizontalAlign.Start).id('interaction.permission.command')
          } else {
            Text(foldCardText(this.isOutwardApproval() ? this.renderOutwardPlain(this.permissionSubject) : this.permissionSubject, { maxLines: 4 }).text)
              .fontFamily('monospace')
              .fontSize(Tokens.typeSize('codeBlock', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .fontColor(Colors.ink)
              .maxLines(4).textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%').padding(Tokens.spaceM).backgroundColor(Colors.subtle).borderRadius(Tokens.radiusControl)
              .id('interaction.permission.command.plain')
          }
        }
        if (this.permissionDetailNeeded(this.permissionSubject)) {
          Disclosure({
            open: false,
            kind: 'details',
            label: tr('disclosure_details'),
            viewId: 'interaction.permission.details',
            onToggle: () => { this.openPermissionDetails(); }
          })
        }
        this.permissionOutboundSection()
        DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
        ForEach(this.request.fields, (field: DecisionField) => this.permissionField(field), (field: DecisionField) => field.key)
        this.actionChoice(tr('allow'), 'approve')
        this.actionChoice(tr('deny'), 'deny')
        if (this.selected === 'deny' && !this.readOnly) {
          TextArea({
            text: this.textValues['feedback'] || '',
            placeholder: tr('deny_explain_placeholder_generic')
          })
            .width('100%').constraintSize({ minHeight: Tokens.touch })
            .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
            .enabled(this.canRespond()).onChange((value: string) => this.setText('feedback', value))
            .id('interaction.permission.deny_reason')
        }
        if (this.ownerApprovalTargetAvailable()) {
          Button(tr('owner_reply_once').replace('{phrase}', this.ownerApprovalPhrase()), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.touch })
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
            .backgroundColor(Color.Transparent)
            .enabled(this.canRespond())
            .onClick(() => { Haptics.impactMedium(); this.submitOwnerReply(); })
            .id('interaction.permission.owner_reply')
        }
      }
    } else if (this.request.kind === 'screen') {
      if (this.heldMessageData()) {
        HeldMessageCard({
          held: this.heldMessageData()!,
          canRespond: this.canRespond(),
          busy: this.busy,
          readOnly: this.readOnly,
          resolved: this.request.status === 'resolved',
          canHandBack: !this.supervisorHeld && interactionCanHandBack(this.request),
          errorText: this.taskQueue ? this.taskQueue.error : this.model.error,
          onDeliver: () => {
            const option = heldResolutionOption(this.heldMessageData(), 'deliver');
            if (option) {
              this.submitFromCard(option);
            }
          },
          onDeny: () => {
            const option = heldResolutionOption(this.heldMessageData(), 'deny');
            if (option) {
              this.submitFromCard(option);
            }
          },
          onHandBack: () => {
            this.submit('dismiss');
          },
          onOpenDetails: () => {
            const held = this.heldMessageData();
            if (held) {
              this.openHeldDetails(held);
            }
          }
        })
      } else if (this.isRawScreen()) {
        this.rawScreenContent()
      } else {
        ForEach(interactionScreenOptions(this.request), (choice: InteractionChoice) => this.screenChoice(choice), (choice: InteractionChoice) => choice.key)
        if (interactionScreenMulti(this.request) && this.screenFreeText()) TextInput({ text: this.screenText, placeholder: tr('other') })
          .width('100%').constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
          .enabled(this.canRespond()).onChange((value: string) => this.screenText = value).id('interaction.screen.other')
        else if (!interactionScreenMulti(this.request) && this.selectedScreenChoice()?.kind === 'type_something') TextInput({ text: this.screenText, placeholder: tr('other') })
          .width('100%').constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
          .enabled(this.canRespond()).onChange((value: string) => this.screenText = value).id('interaction.screen.other.single')
      }
    } else if (this.request.kind === 'elicitation') {
      if (interactionElicitationMode(this.request) === 'url' && interactionElicitationUrl(this.request)) {
        Text(interactionElicitationUrl(this.request))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .width('100%')
      } else if (interactionElicitationMode(this.request) === 'url') {
        Text(tr('unsafe_endpoint'))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).width('100%')
      } else {
        this.elicitationForm()
      }
    }
  }

  private openUrl(): void {
    const address = interactionElicitationUrl(this.request);
    if (!address || !this.canRespond()) return;
    this.openDeliverableLink(address);
    this.openedUrl = address;
  }

  @Builder headerContent() {
    Column({ space: Tokens.gap }) {
      if (this.request.status !== 'open' || this.readOnly || this.deferred) Row({ space: Tokens.gap }) {
        Text(this.deferred ? tr('interaction_question_later') : this.statusLabel())
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium).layoutWeight(1)
        if (this.readOnly) Text(tr('read_only'))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
      }.width('100%')
      if (this.request.kind === 'plan' && this.taskPlanSource()) {
        Column({ space: Tokens.spaceXs }) {
          MarkdownText({ text: this.dockPlanPreview, chatReply: true, onLink: (address: string) => this.openDeliverableLink(address) })
          if (this.isDockPlanClipped()) {
            this.dockPlanExpandButton()
          }
        }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(12)
          .backgroundColor(this.headerEnvironment.dark ? Colors.hairlineGlass : Colors.subtle)
          .borderRadius(Tokens.radiusCard - 2)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.headerEnvironment.dark), radius: Tokens.radiusCard - 2 })
      } else if (this.headerPrompt() &&
        !(this.isSessionReviewCard() && !this.readOnly && this.request.status !== 'resolved') &&
        !(this.heldMessageData() && !this.readOnly && this.request.status !== 'resolved') &&
        !(this.isSecretCard() && !this.readOnly && this.request.status !== 'resolved')) {
        Text(this.isOutwardApproval() ? this.renderOutwardPlain(this.headerPrompt()) : this.headerPrompt())
          .fontSize(Tokens.typeSize('cardTitle', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).width('100%')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)

  }

  private taskPlanSource():string {
    const envelope=Wire.parse(this.request.raw), details=Wire.object(envelope,'interaction');
    return Wire.text(Object.keys(details).length ? details : envelope,'plan') || this.request.prompt;
  }

  private cardHeading():string {
    if (this.isSessionReviewCard()) return tr('session_review_title');
    if (this.heldMessageData()) return tr('held_kicker');
    if (this.request.kind==='plan') return tr('phone_agent_plan_approval');
    if (this.request.kind==='permission') return tr('phone_agent_needs_approval');
    if (this.request.kind==='question') {
      const heading = interactionQuestionHeading(this.request, this.model.selected.data(), this.taskAgent?.data());
      if (heading.isClaude) return tr('card_action_claude_question');
      return tr('phone_agent_asks').replace('{agent}', heading.agentDisplay || tr('agent'));
    }
    return tr('needs_you');
  }

  private foldPreview():string {
    if (this.taskCard) return this.taskCard.preview;
    if (!this.agentCard) return '';
    if (this.heldMessageData()) {
      const held = this.heldMessageData()!;
      return held.from ? tr('held_title').replace('{from}', held.from) : tr('held_title_unknown');
    }
    if (this.request.kind==='question') return this.request.fields[0]?.title || this.request.prompt;
    if (this.request.kind==='plan') return interactionPlanTitle(this.taskPlanSource(),tr('plan'));
    if (this.request.kind==='permission') return interactionPermissionSubject(this.request) || interactionPermissionTool(this.request);
    return this.headerPrompt();
  }

  private toggleCard():void {
    if (!this.admission()) return;
    Haptics.tap();
    if (this.docked) this.onDockFold();
    else Motion.run(this.getUIContext(), Motion.state(this.headerEnvironment.reduceMotion), () => { this.cardFolded=!this.cardFolded; });
  }

  @Builder planReader() {
    Column() {
      Row() {
        Button({type:ButtonType.Circle}) { SymbolGlyph(IconActions.symbol('close')).fontSize('19vp').fontColor([Colors.ink]) }
          .attributeModifier(ButtonStyles.chrome).accessibilityText(tr('close')).onClick(() => this.fullPlan=false).id('interaction.task.reader.close')
        Text(interactionPlanTitle(this.taskPlanSource(),tr('plan'))).layoutWeight(1).fontSize(Tokens.typeHeading).minFontScale(Tokens.typeMinScale('navTitle')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeHeading))
          .fontWeight(FontWeight.Medium).fontColor(Colors.ink).textAlign(TextAlign.Center).maxLines(1)
          .textOverflow({overflow:TextOverflow.Ellipsis}).id('interaction.task.reader.title')
        Blank().width(Tokens.touch).accessibilityLevel('no')
      }.width('100%').padding({left:12,right:12,top:6,bottom:6})
      Scroll() {
        Column() { MarkdownText({ text: this.taskPlanSource(), chatReply: true, onLink: (address: string) => this.openDeliverableLink(address) }) }
          .width('100%').alignItems(HorizontalAlign.Start).padding(16)
      }.width('100%').layoutWeight(1).align(Alignment.TopStart).id('interaction.task.reader')
    }.width('100%').height('100%').backgroundColor(Colors.surface)
  }

  @Builder dockMenu() {
    Menu() {
      if (this.request.kind === 'question' && this.cardActions().skip) MenuItem({ content: tr('card_action_skip') })
        .enabled(this.canRespond() && !this.cardActions().skip!.disabled)
        .onClick(() => this.submit('cancel'))
      if ((this.taskQueue || this.agentCard) && interactionCanHandBack(this.request)) MenuItem({content:tr('phone_interaction_terminal')})
        .enabled(this.canRespond()).onClick(() => this.submit('dismiss'))
    }
  }
  private agentFontSize(points:number):number {
    return points*Math.min(nativeEnvironment.fontScale,Tokens.interfaceScaleFor(points));
  }
  private headerControlSide():number {
    return this.agentCard || this.docked ? 28*Math.max(1,Math.min(nativeEnvironment.fontScale,67/51)) : 28;
  }
  private dockSkipTarget():number {
    // The 44-point target grows with the interface, with a fixed eight-point
    // overlap at each edge of the header, like the two pager arrows.
    return 44 * this.headerControlSide() / 28;
  }
  private dockGlyphScale(points:number):number {
    return Math.min(this.headerEnvironment.fontScale,Tokens.interfaceScaleFor(points));
  }
  @Computed get systemDockHeader():boolean {
    return this.docked && Colors.systemControls && Colors.styleID==='glass';
  }
  private dockPlanCaptionLine():string | undefined {
    return this.taskQueue && this.request.kind==='plan' ? String(this.agentFontSize(13)*1.23)+'vp' : undefined;
  }
  private agentActionHeight():number {
    return 30 + this.agentFontSize(17)*1.2;
  }
  @Computed get supervisorHeld():boolean {
    return !this.readOnly && interactionSupervisorHeld(this.request);
  }
  @Builder supervisorNote() {
    Row({space:8}) {
      SymbolGlyph($r('sys.symbol.eye')).fontSize(Tokens.cappedFontVp('caption', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontColor([Colors.secondary]).accessibilityLevel('no')
      Column({space:3}) {
        Text(tr('interaction_supervisor_handling'))
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(600).fontColor(Colors.ink)
        Text(tr('interaction_supervisor_escalation'))
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
      }.layoutWeight(1).alignItems(HorizontalAlign.Start)
    }.width('100%').padding(12).alignItems(VerticalAlign.Top).backgroundColor(Colors.control).borderRadius(12)
      .accessibilityGroup(true).id('interaction.supervisor-held')
  }
  private headerSemanticColor(): ResourceColor {
    if (this.isSessionReviewCard()) {
      const blocking = interactionBlockingCount(this.request);
      return blocking !== undefined && blocking > 0 ? Colors.danger : Colors.secondary;
    }
    if (this.request.kind === 'plan') return Colors.needsMark;
    if (this.request.kind === 'permission') return Colors.workingMark;
    if (this.request.kind === 'question') return Colors.link;
    return Colors.needsMark;
  }
  private headerTitleColor(): ResourceColor {
    if (this.systemDockHeader) return $r('app.color.decision_header_title');
    if (this.request.kind === 'permission') return Colors.working;
    if (this.request.kind === 'plan' || this.request.kind === 'question') return $r('app.color.decision_header_title');
    return Colors.needs;
  }
  private panelSurface(): ResourceColor {
    return Colors.styleCard || (Colors.styleID === 'glass' ? Colors.glassSurface : Colors.surface);
  }
  private secondaryButtonFill(): ResourceColor {
    return Colors.styleID === 'glass' ? Colors.pressOverlay : Colors.control;
  }
  private secondaryButtonBorder(): ResourceColor {
    return PhoneStyle.floatingBorder(this.headerEnvironment.dark);
  }
  private secondaryButtonInk(): ResourceColor {
    return Colors.ink;
  }
  @Builder moreDotsGlyph(tint: ResourceColor) {
    Row({ space: 3.5 }) {
      ForEach([0, 1, 2], (_dot: number) => {
        Circle().width(4).height(4).fill(tint)
      }, (dot: number) => String(dot))
    }.accessibilityLevel('no')
  }
  /** Who asks, when it is not the open chat itself: a subagent, a worker or a side session (core/RequestSource.ts). */
  private fromLabel(): string {
    const open = this.model.selected;
    return requestCardFrom(Wire.parse(this.request.raw), this.model.features.includes('sessions_side_fold'),
      { machine: open.machine, session: open.session || open.id }, tr);
  }
  @Builder fromLine() {
    if (this.fromLabel()) {
      Text(this.fromLabel())
        .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
        .fontColor(this.systemDockHeader ? $r('app.color.decision_header_secondary') : Colors.secondary)
        .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis }).width('100%').id('interaction.from')
    }
  }
  @Builder taskHeader() {
    Column({space:4}) {
      Row({space:this.docked ? 6 : 5}) {
        Button({type:ButtonType.Normal}) {
          Row({space:this.docked ? 6 : 5}) {
            if (this.docked && this.request.kind==='plan') {
              Stack() {
                PhoneOutlineIcon({name:'decisionClipboard',color:this.systemDockHeader ? Colors.needsMark : this.headerSemanticColor()})
                  .scale({x:this.dockGlyphScale(12),y:this.dockGlyphScale(12)})
              }.width(13*this.dockGlyphScale(12)).height(this.headerControlSide()-4).accessibilityLevel('no')
            } else {
              SymbolGlyph(this.request.kind==='plan' ? Symbols.document : this.request.kind==='question' ? $r('sys.symbol.ellipsis_bubble') : $r('sys.symbol.hand_raised_fingers_spread'))
                .fontSize(this.agentCard || this.docked ? Tokens.interfaceFontVp(13,this.headerEnvironment.fontScale) : '13vp').fontColor([this.headerSemanticColor()])
            }
            Text(this.cardHeading()).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontWeight(600)
              .fontColor(this.headerTitleColor()).maxLines(1)
              .layoutWeight(this.docked && !this.cardFolded ? 1 : 0).textOverflow({overflow:TextOverflow.Ellipsis})
            if (this.cardFolded && this.foldPreview()) Text(this.foldPreview()).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
              .fontColor(Colors.ink).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis}).layoutWeight(1)
          }.align(Alignment.Start).width('100%').padding({right:this.docked ? 4 : 0}).clip(this.docked)
        }.layoutWeight(1).constraintSize({minHeight:this.headerControlSide()}).backgroundColor(Color.Transparent).padding(0)
          .onClick(() => this.toggleCard()).accessibilityText(this.cardHeading()).accessibilityDescription(tr(this.cardFolded ? 'control_collapsed' : 'control_expanded'))
        if (!this.docked && !this.supervisorHeld && this.agentCard && !!this.cardActions().skip) Button(tr('card_action_skip'),{type:ButtonType.Normal})
          .constraintSize({minHeight:this.headerControlSide()}).padding({left:3,right:3}).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.link)
          .backgroundColor(Color.Transparent).responseRegion(ButtonStyles.barTouchRegion(this.headerControlSide())).accessibilityText(tr('card_action_skip')).enabled(this.canRespond() && !this.cardActions().skip!.disabled).onClick(() => this.submit('cancel')).id('interaction.task.skip')
        if (!this.cardFolded && this.request.kind==='plan') Button({type:ButtonType.Circle}) {
          if (this.docked) {
            PhoneOutlineIcon({name:'decisionEnlarge',color:this.systemDockHeader ? $r('app.color.decision_header_secondary') : Colors.secondary})
              .scale({x:this.dockGlyphScale(13),y:this.dockGlyphScale(13)})
          } else {
            SymbolGlyph($r('sys.symbol.arrow_up_left_and_arrow_down_right')).fontSize('13vp').fontColor([Colors.secondary])
          }
        }.width(this.headerControlSide()).height(this.headerControlSide()).padding(0).backgroundColor(Color.Transparent).accessibilityText(tr('phone_plan_fullscreen'))
          .onClick(() => { if (this.admission()) this.fullPlan=true; }).id('interaction.task.expand_plan')
        if (!this.supervisorHeld && (this.taskQueue || this.agentCard) &&
          (interactionCanHandBack(this.request) || (this.request.kind === 'question' && !!this.cardActions().skip))) Button({type:ButtonType.Circle}) {
          Row({space:this.docked ? 2.17 : 2}) {
            ForEach([0,1,2],(_dot:number) => {
              Circle().width(this.docked ? 2.67 : 2.5).height(this.docked ? 2.67 : 2.5)
                .fill(this.systemDockHeader ? $r('app.color.decision_header_secondary') : Colors.secondary)
            },(dot:number) => String(dot))
          }.scale({x:this.docked ? this.dockGlyphScale(13) : 1,y:this.docked ? this.dockGlyphScale(13) : 1})
        }.width(this.headerControlSide()).height(this.headerControlSide()).padding(0).backgroundColor(Color.Transparent)
          .responseRegion(ButtonStyles.touchRegion(this.headerControlSide())).enabled(this.canRespond()).accessibilityText(tr('more'))
          .bindMenu(this.dockMenu).id('interaction.task.menu')
        Button({type:ButtonType.Circle}) {
          if (this.docked) {
            PhoneOutlineIcon({name:'decisionChevron',color:this.systemDockHeader ? $r('app.color.decision_header_secondary') : Colors.secondary})
              .rotate({angle:this.cardFolded ? 180 : 0}).animation(Motion.state(this.headerEnvironment.reduceMotion))
              .scale({x:this.dockGlyphScale(13),y:this.dockGlyphScale(13)})
          } else {
            SymbolGlyph(Symbols.down).fontSize('13vp').fontColor([Colors.secondary])
              .rotate({angle:this.cardFolded ? 180 : 0}).animation(Motion.state(this.headerEnvironment.reduceMotion))
          }
        }.width(this.agentCard || this.docked ? this.headerControlSide() : 27).height(this.agentCard || this.docked ? this.headerControlSide() : 27).padding(0)
          .backgroundColor(this.systemDockHeader ? $r('app.color.decision_header_chip') : Colors.control)
          .accessibilityText(tr(this.cardFolded ? 'agent_expand' : 'agent_collapse'))
          .accessibilityDescription(tr(this.cardFolded ? 'control_collapsed' : 'control_expanded')).onClick(() => this.toggleCard()).id('interaction.task.fold')
      }.width('100%')
      if (!this.cardFolded) this.fromLine()
      if (this.docked && !this.cardFolded && (this.taskAgent || (!this.supervisorHeld && (!!this.cardActions().skip || !!interactionSkipReason(this.request))))) {
        Row({space:Tokens.spaceM}) {
          if (this.taskAgent) Button(tr('decision_view_in_chat'),{type:ButtonType.Normal})
            .constraintSize({minHeight:this.headerControlSide()}).padding({left:0,right:6}).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
            .fontColor(this.systemDockHeader ? Colors.needsMark : Colors.link)
            .responseRegion({x:-6,y:-5,width:'100%',height:Math.max(44,this.headerControlSide())}).backgroundColor(Color.Transparent)
            .onClick(() => { if (this.admission()) this.onViewTask(); }).id('interaction.task.source')
          if (!this.supervisorHeld && !!this.cardActions().skip) Button(tr('card_action_skip'),{type:ButtonType.Normal})
            .constraintSize({minHeight:this.headerControlSide()}).padding({left:3,right:3}).fontSize(Tokens.typeLabel).minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeLabel)).fontColor(Colors.link)
            .responseRegion({x:0,y:-5,width:'100%',height:Math.max(44,this.headerControlSide())})
            .backgroundColor(Color.Transparent).enabled(this.canRespond() && !this.cardActions().skip!.disabled).onClick(() => this.submit('cancel')).id('interaction.task.skip.compact')
          else if (!this.supervisorHeld && interactionSkipReason(this.request)) Button({type:ButtonType.Circle}) {
            SymbolGlyph($r('sys.symbol.info_circle'))
              .fontSize(Tokens.interfaceFontVp(13,this.headerEnvironment.fontScale))
              .fontColor([$r('app.color.persona_dock_warning')])
          }
            .width(this.headerControlSide()).height(this.headerControlSide()).padding(0)
            .responseRegion({x:-6,y:-6,width:44,height:44})
            .backgroundColor(Color.Transparent)
            .accessibilityText(tr(interactionSkipReason(this.request)))
            .bindTips(tr(interactionSkipReason(this.request)))
            .onClick(() => { Haptics.tap(); this.skipReasonOpen = !this.skipReasonOpen; })
            .id('interaction.task.skip_hint')
        }.width('100%').alignItems(VerticalAlign.Center)
      }
    }.width('100%').onAreaChange((_before:Area,area:Area) => {
      const height=Number(area.height);
      if (height>0 && Math.abs(this.inlineHeaderHeight-height)>0.5) this.inlineHeaderHeight=height;
    })
  }

  private approveTaskPlan(mode:string):void {
    if (!this.canRespond()) return;
    Haptics.impactMedium();
    this.selected='approve'; this.setText('mode',mode); this.submit('approve');
  }

  // System control sizes track the control font independently of the uncapped plan body.
  private dockActionSize(primary:boolean):number {
    const growth=(Math.max(17,this.agentFontSize(17))-17)/6;
    return 17*1.2+(primary ? 30+growth*4 : 14+growth*2);
  }
  private dockActionInk(): ResourceColor {
    return Colors.onAction;
  }
  @Builder dockSecondary(label:string,id:string,edits:boolean,stacked:boolean=false) {
    Button(tr(label),{type:ButtonType.Capsule}).layoutWeight(stacked ? 0 : 1).width(stacked ? '100%' : undefined)
      .constraintSize({minHeight:Math.max(Tokens.controlBar,this.dockActionSize(false))})
      .padding({left:Tokens.spaceS,right:Tokens.spaceS,top:8,bottom:8})
      .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab)).minFontScale(Tokens.typeMinScale('buttonSecondary')).maxFontScale(Tokens.typeMaxScale('buttonSecondary')).fontWeight(FontWeight.Medium)
      .labelStyle({maxLines:1,minFontSize:11.5,maxFontSize:Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab),overflow:TextOverflow.Ellipsis,textAlign:TextAlign.Center})
      .fontColor(this.secondaryButtonInk())
      .backgroundColor(this.secondaryButtonFill())
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:this.secondaryButtonBorder(),radius:Tokens.radiusCapsule})
      .shadow(PhoneStyle.cardElevation(this.headerEnvironment.dark))
      .scale({x:this.pressedButton===id ? MotionTokens.pressScale : 1,y:this.pressedButton===id ? MotionTokens.pressScale : 1})
      .animation(Motion.release(this.headerEnvironment.reduceMotion))
      .onTouch((event:TouchEvent) => {
        if (event.type===TouchType.Down) this.pressedButton=id;
        else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton===id) this.pressedButton=''; }
      })
      .enabled(this.canRespond()).onClick(() => {
        Haptics.tap();
        if (edits) this.approveTaskPlan('acceptEdits'); else this.selected='deny';
      }).id(id)
  }

  @Builder beautifulPlanChoice(label:string,detail:string,mode:string,id:string) {
    Button({type:ButtonType.Normal}) {
      Row({space:10}) {
        Circle().width(16).height(16).fill(Color.Transparent).stroke(Colors.secondary).strokeWidth(1)
        Column({space:2}) {
          Text(label)
            .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
          Text(detail)
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
        }.layoutWeight(1).alignItems(HorizontalAlign.Start)
      }.width('100%').constraintSize({minHeight:49}).padding({top:4,bottom:4})
    }.width('100%').padding(0).borderRadius(0).backgroundColor(Color.Transparent)
      .accessibilityText(label+'，'+detail).enabled(this.canRespond()).onClick(()=>this.approveTaskPlan(mode)).id(id)
  }
  @Builder beautifulPlanChoices() {
    Column({space:4}) {
      if (recordedPlanMode(this.request)) {
        this.beautifulPlanChoice(tr('approve'),this.terminalPlanLabel(recordedPlanMode(this.request)),recordedPlanMode(this.request),'interaction.task.approve')
      } else {
        this.beautifulPlanChoice(tr('session_task_approve_run'),tr('style_plan_run_detail'),'bypassPermissions','interaction.task.approve')
        this.beautifulPlanChoice(tr('style_plan_edits'),tr('style_plan_edits_detail'),'acceptEdits','interaction.task.edits')
      }
      TextInput({text:this.textValues['feedback'] || '',placeholder:tr('style_plan_return_hint')})
        .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .constraintSize({minHeight:32}).padding({left:10,right:8,top:4,bottom:4})
        .backgroundColor(Color.Transparent).enabled(this.canRespond()).enterKeyType(EnterKeyType.Send)
        .onSubmit(()=>{if((this.textValues['feedback'] || '').trim()) this.submit('deny');})
        .onChange((value:string)=>{this.selected=value.trim() ? 'deny' : '';this.setText('feedback',value);}).id('interaction.task.feedback')
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  @Builder beautifulPlanSubmit() {
    Row() {
      Blank().layoutWeight(1)
      Button(tr('send'),{type:ButtonType.Capsule}).constraintSize({minWidth:56,minHeight:28}).padding({left:12,right:12,top:4,bottom:4})
        .responseRegion({ x: 0, y: -8, width: '100%', height: Tokens.controlBar })
        .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .fontColor(Color.White).backgroundColor(Colors.action)
        .enabled(this.canRespond() && !!(this.textValues['feedback'] || '').trim())
        .onClick(()=>this.submit('deny')).id('interaction.task.return')
    }.width('100%').padding({top:6,bottom:6})
  }
  private terminalPlanLabel(mode:string):string {
    if(mode==='acceptEdits') return tr('style_plan_mode_edits');
    if(mode==='bypassPermissions') return tr('style_plan_mode_all');
    return mode==='auto' ? tr('style_plan_mode_auto') : tr('style_plan_mode_default');
  }
  private readonly approveActionId: string = 'interaction.task.approve';

  @Builder taskPlanActions() {
    Column({space:this.docked ? 12 : 5}) {
      if (this.model.style==='beautiful') {
        this.beautifulPlanChoices()
        this.beautifulPlanSubmit()
      } else if (this.selected==='deny') {
        TextArea({text:this.textValues['feedback'] || '',placeholder:tr('feedback')})
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .constraintSize({minHeight:48})
          .onChange((value:string) => this.setText('feedback',value)).id('interaction.task.feedback.standard')
        Row({space:6}) {
          Button(tr('cancel')).layoutWeight(1).constraintSize({minHeight:Tokens.controlBar})
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
            .onClick(() => this.selected='')
          Button(tr('session_task_return')).layoutWeight(1).constraintSize({minHeight:Tokens.controlBar})
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
            .enabled(this.canRespond()).onClick(() => this.submit('deny'))
        }.width('100%')
      } else if (this.docked) {
        Button({type:ButtonType.Capsule}) {
          Row({space:6}) {
            if (!recordedPlanMode(this.request)) SymbolGlyph($r('sys.symbol.play_fill')).fontSize(Tokens.cappedFontVp('buttonPrimary', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontColor([this.dockActionInk()])
            Text(tr(recordedPlanMode(this.request) ? 'approve' : 'session_task_approve_run'))
              .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .fontColor(this.dockActionInk()).fontWeight(FontWeight.Medium).maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
          }
        }.width('100%').constraintSize({minHeight:Math.max(Tokens.controlBar,this.dockActionSize(true))}).padding({left:8,right:8}).backgroundColor(Colors.action)
          .scale({x:this.pressedButton==='plan_approve' ? MotionTokens.pressScale : 1,y:this.pressedButton==='plan_approve' ? MotionTokens.pressScale : 1})
          .animation(Motion.release(this.headerEnvironment.reduceMotion))
          .onTouch((event:TouchEvent) => {
            if (event.type===TouchType.Down) this.pressedButton='plan_approve';
            else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='plan_approve') this.pressedButton=''; }
          })
          .accessibilityText(tr(recordedPlanMode(this.request) ? 'approve' : 'session_task_approve_run')).enabled(this.canRespond())
          .onClick(() => this.approveTaskPlan(recordedPlanMode(this.request) || 'bypassPermissions')).id(this.approveActionId)
        if (this.headerEnvironment.fontScale >= 1.35) {
          Column({space:8}) {
            if (!recordedPlanMode(this.request)) this.dockSecondary('session_task_auto_edits','interaction.task.edits',true,true)
            this.dockSecondary('session_task_return','interaction.task.return',false,true)
          }.width('100%')
        } else {
          Row({space:8}) {
            if (!recordedPlanMode(this.request)) this.dockSecondary('session_task_auto_edits','interaction.task.edits',true)
            this.dockSecondary('session_task_return','interaction.task.return',false)
          }.width('100%')
        }
      } else {
        Button({type:ButtonType.Capsule}) {
          Row({space:6}) {
            SymbolGlyph($r('sys.symbol.play_fill')).fontSize(Tokens.cappedFontVp('buttonPrimary', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontColor([Colors.onAction])
            Text(tr(recordedPlanMode(this.request) ? 'approve' : 'session_task_approve_run'))
              .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonPrimary'))
              .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
              .maxLines(1).textOverflow({overflow:TextOverflow.Ellipsis})
              .fontWeight(FontWeight.Medium).fontColor(Colors.onAction)
          }
        }.width('100%').constraintSize({minHeight:Tokens.controlBar}).accessibilityText(tr(recordedPlanMode(this.request) ? 'approve' : 'session_task_approve_run'))
          .backgroundColor(Colors.action).enabled(this.canRespond())
          .scale({x:this.pressedButton==='plan_approve' ? MotionTokens.pressScale : 1,y:this.pressedButton==='plan_approve' ? MotionTokens.pressScale : 1})
          .animation(Motion.release(this.headerEnvironment.reduceMotion))
          .onTouch((event:TouchEvent) => {
            if (event.type===TouchType.Down) this.pressedButton='plan_approve';
            else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='plan_approve') this.pressedButton=''; }
          })
          .onClick(() => this.approveTaskPlan(recordedPlanMode(this.request) || 'bypassPermissions')).id(this.approveActionId)
        Row({space:Tokens.spaceS}) {
          if (!recordedPlanMode(this.request)) Button(tr('session_task_auto_edits'),{type:ButtonType.Capsule}).layoutWeight(1)
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium).constraintSize({minHeight:Tokens.controlBar})
            .padding({left:Tokens.spaceM,right:Tokens.spaceM,top:Tokens.spaceXs,bottom:Tokens.spaceXs})
            .labelStyle({maxLines:this.headerEnvironment.fontScale<=1.05?1:2,minFontSize:12,maxFontSize:Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab),overflow:TextOverflow.Ellipsis,textAlign:TextAlign.Center})
            .backgroundColor(this.secondaryButtonFill()).fontColor(this.secondaryButtonInk())
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:this.secondaryButtonBorder(),radius:Tokens.radiusCapsule})
            .scale({x:this.pressedButton==='plan_edits' ? MotionTokens.pressScale : 1,y:this.pressedButton==='plan_edits' ? MotionTokens.pressScale : 1})
            .animation(Motion.release(this.headerEnvironment.reduceMotion))
            .onTouch((event:TouchEvent) => {
              if (event.type===TouchType.Down) this.pressedButton='plan_edits';
              else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='plan_edits') this.pressedButton=''; }
            })
            .enabled(this.canRespond())
            .onClick(() => this.approveTaskPlan('acceptEdits')).id('interaction.task.edits')
          Button(tr('session_task_return'),{type:ButtonType.Capsule}).layoutWeight(1)
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium).constraintSize({minHeight:Tokens.controlBar})
            .padding({left:Tokens.spaceM,right:Tokens.spaceM,top:Tokens.spaceXs,bottom:Tokens.spaceXs})
            .labelStyle({maxLines:this.headerEnvironment.fontScale<=1.05?1:2,minFontSize:12,maxFontSize:Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab),overflow:TextOverflow.Ellipsis,textAlign:TextAlign.Center})
            .backgroundColor(this.secondaryButtonFill()).fontColor(this.secondaryButtonInk())
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:this.secondaryButtonBorder(),radius:Tokens.radiusCapsule})
            .scale({x:this.pressedButton==='plan_return' ? MotionTokens.pressScale : 1,y:this.pressedButton==='plan_return' ? MotionTokens.pressScale : 1})
            .animation(Motion.release(this.headerEnvironment.reduceMotion))
            .onTouch((event:TouchEvent) => {
              if (event.type===TouchType.Down) this.pressedButton='plan_return';
              else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='plan_return') this.pressedButton=''; }
            })
            .enabled(this.canRespond()).onClick(() => { Haptics.tap(); this.selected='deny'; }).id('interaction.task.return.standard')
        }.width('100%')
      }
      if (this.taskQueue?.error) Text(tr(this.taskQueue.error))
        .fontSize(Tokens.typeSize('label', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('label'))
        .maxFontScale(Tokens.typeMaxScale('label'))
        .fontColor(Colors.danger)
    }.width('100%')
  }

  private sendPermission(action:string):void {
    if (!this.canRespond()) return;
    if (action==='allow_session' && !interactionSessionAllowance(this.request)) return;
    if (action==='deny' && !this.denyExplaining && this.textValues && this.textValues['feedback']) this.setText('feedback', '');
    this.selected=action==='deny' ? 'deny' : 'approve';
    if (action !== 'deny' && !this.shouldShowEditReasonChips()) this.editReason = '';
    this.submit(action);
  }
  private actionBatchView(): ActionBatchCardView | undefined {
    return interactionActionBatchView(this.request);
  }
  private permissionAllowed():boolean {
    return this.canRespond() &&
      !interactionIsActionBatchExpired(this.request) &&
      this.permissionHardBlockSatisfied() &&
      this.permissionSenderState().canSend &&
      !this.permissionEditedTextBlank() &&
      !this.permissionHasDenyReason() &&
      !this.request.fields.some((field:DecisionField) => field.required && !(this.textValues[field.key] || '').trim());
  }
  @Builder permissionVoiceLintSection() {
    if (interactionVoiceLintReport(this.request) !== undefined) {
      VoiceLintBanner({
        report: interactionVoiceLintReport(this.request),
        acked: this.currentAckHardBlocks(),
        edited: this.permissionTextEdited(),
        disabled: !this.canRespond(),
        occurrenceKey: interactionOccurrenceKey(this.request),
        identityPrefix: 'interaction.permission.voice_lint',
        onAckChange: (next: boolean) => {
          if (!this.canRespond()) return;
          this.ensureOccurrenceScoped();
          this.ackHardBlocks = next;
        }
      })
    }
  }
  @Builder permissionEditReasonChips() {
    if (this.shouldShowEditReasonChips()) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('edit_reason_label'))
          .fontSize(Tokens.typeSize('label', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontColor(Colors.secondary)
          .width('100%')
        Flex({
          wrap: FlexWrap.Wrap,
          justifyContent: FlexAlign.Start,
          alignItems: ItemAlign.Center,
          alignContent: FlexAlign.Center,
          space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) }
        }) {
          ForEach(
            VOICE_LINT_EDIT_REASONS.slice(),
            (reason: VoiceLintEditReason) => {
              Button(tr(this.editReasonLabelKey(reason)), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlCompact })
                .responseRegion({ x: 0, y: -4, width: '100%', height: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
                .fontSize(Tokens.typeSize('label', this.headerEnvironment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('label'))
                .maxFontScale(Tokens.typeMaxScale('label'))
                .fontWeight(this.currentEditReason() === reason ? FontWeight.Medium : FontWeight.Normal)
                .fontColor(this.currentEditReason() === reason ? Colors.onAction : Colors.ink)
                .backgroundColor(this.currentEditReason() === reason ? Colors.action : Colors.subtle)
                .border({
                  width: PhoneStyle.surfaceEdgeWidth(0.5),
                  color: this.currentEditReason() === reason ? Colors.action : PhoneStyle.cardBorder(this.headerEnvironment.dark),
                  radius: Tokens.radiusCapsule
                })
                .enabled(this.canRespond())
                .accessibilitySelected(this.currentEditReason() === reason)
                .onClick(() => {
                  if (!this.canRespond()) return;
                  Haptics.selection();
                  this.ensureOccurrenceScoped();
                  this.editReason = this.editReason === reason ? '' : reason;
                })
                .id('interaction.permission.edit_reason.' + reason)
            },
            (reason: VoiceLintEditReason) => reason + ':' + (this.currentEditReason() === reason ? '1' : '0')
          )
        }.width('100%')
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .id('interaction.permission.edit_reason_group')
    }
  }
  @Builder permissionOutboundSection() {
    if (interactionHasSenderOptions(this.request)) {
      OutboundSenderPicker({
        state: this.permissionSenderState(),
        forApproval: true,
        disabled: !this.canRespond(),
        identityPrefix: 'interaction.permission.sender',
        onSelect: (key: string) => this.selectPermissionSender(key)
      })
    }
    if (interactionHasEditableText(this.request)) {
      Column({ space: Tokens.spaceXs }) {
        Row({ space: Tokens.spaceS }) {
          Text(tr('permission_message_label'))
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .layoutWeight(1)
          if (this.permissionTextEdited() && !this.readOnly) {
            Button(tr('permission_reset_text'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.touch })
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .backgroundColor(Color.Transparent)
              .enabled(this.canRespond())
              .onClick(() => {
                Haptics.tap();
                this.ensureOccurrenceScoped();
                this.editedTextDraft = interactionEditableText(this.request);
                this.ackHardBlocks = false;
                if (!this.shouldShowEditReasonChips()) {
                  this.editReason = '';
                }
              })
              .id('interaction.permission.reset_text')
          }
          if (!this.readOnly) {
            Button(tr(this.isEditingOutboundText() ? 'permission_done_editing' : 'permission_edit_text'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.touch })
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.link)
              .backgroundColor(Color.Transparent)
              .enabled(this.canRespond())
              .onClick(() => {
                Haptics.tap();
                const wasEditing = this.isEditingOutboundText();
                this.ensureOccurrenceScoped();
                this.editingOutboundText = !wasEditing;
              })
              .id('interaction.permission.toggle_edit')
          }
        }.width('100%').alignItems(VerticalAlign.Center)

        if (this.isEditingOutboundText() && !this.readOnly) {
          TextArea({ text: this.currentEditedTextDraft(), placeholder: tr('permission_edit_placeholder') })
            .width('100%')
            .constraintSize({ minHeight: 88 })
            .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink)
            .placeholderColor(Colors.secondary)
            .caretColor(Colors.action)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .padding(Tokens.spaceS)
            .enabled(this.canRespond())
            .onFocus(() => this.setWaveTextInputFocus(true))
            .onBlur(() => this.setWaveTextInputFocus(false))
            .onChange((value: string) => {
              if (this.activeOccurrenceKey !== interactionOccurrenceKey(this.request)) {
                this.ensureOccurrenceScoped();
                return;
              }
              if (value !== this.editedTextDraft) {
                this.ackHardBlocks = false;
              }
              this.editedTextDraft = value;
              if (!this.shouldShowEditReasonChips()) {
                this.editReason = '';
              }
            })
            .id('interaction.permission.editable_text')
        } else if (this.isOutwardApproval() && Wire.text(interactionRawData(this.request), 'format') === 'markdown') {
          Column() {
            MarkdownText({
              text: foldCardText(this.renderOutwardMarkdown(this.currentEditedTextDraft()), { maxLines: 4 }).text,
              chatReply: true,
              onLink: (address: string) => this.openDeliverableLink(address)
            })
          }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .alignItems(HorizontalAlign.Start)
            .id('interaction.permission.editable_preview')
        } else if (!this.isOutwardApproval() && !foldCardText(this.currentEditedTextDraft(), { maxLines: 4 }).truncated) {
          Text(this.currentEditedTextDraft())
            .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink)
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('interaction.permission.editable_preview.plain')
        } else {
          Text(foldCardText(this.isOutwardApproval() ? this.renderOutwardPlain(this.currentEditedTextDraft()) : this.currentEditedTextDraft(), { maxLines: 4 }).text)
            .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyReading'))
            .maxFontScale(Tokens.typeMaxScale('bodyReading'))
            .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
            .fontColor(Colors.ink)
            .maxLines(4)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.subtle)
            .borderRadius(Tokens.radiusControl)
            .id('interaction.permission.editable_preview.folded')
        }

        if (this.permissionEditedTextBlank()) {
          Text(tr('permission_edited_text_empty'))
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.danger)
            .width('100%')
            .id('interaction.permission.editable_error')
        }
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
    this.permissionEditReasonChips()
  }
  private permissionScope():string {
    const scope=interactionAllowanceScope(this.request);
    return scope.startsWith('decision_scope_') ? tr(scope) : scope;
  }
  private pickedAnswer(field:DecisionField):string {
    return (this.textValues[field.key+':other'] || (this.questionPicks[field.key] || []).join(', ')).trim();
  }
  private chooseAgentAnswer(field:DecisionField,choice:InteractionChoice):void {
    if (!this.canRespond()) return;
    this.otherQuestion='';this.pickQuestion(field,choice);
    if (field.kind==='multi_choice') return;
    if (this.request.fields.length===1) {
      if (this.questionPresentation.bodies.size === 0) this.submit('answer');
    }
    else if (this.questionPage+1<this.request.fields.length) this.questionPage++;
    else this.reviewingQuestions=true;
  }
  @Computed get permissionSubject():string { return interactionPermissionSubject(this.request); }
  private permissionCommandPreview(): ApprovalCommandPreview | undefined {
    if (this.request.kind !== 'permission' || this.isSecretCard()) return undefined;
    const raw = interactionRawData(this.request);
    return approvalCommandPreview(raw, 4, this.permissionSubject);
  }
  private permissionDetailNeeded(subject: string): boolean {
    const fold = foldCardText(subject, { maxLines: 4 });
    const aiFold = approvalExplanationPreview(this.currentAiExplanationText(), 2);
    const plainFold = foldCardText(this.plainApprovalSummaryText(), { maxLines: 4 });
    const preview = this.permissionCommandPreview();
    return fold.truncated || subject.length > 240 ||
      aiFold.truncated || this.currentAiExplanationText().length > 240 ||
      plainFold.truncated || this.plainApprovalSummaryText().length > 240 ||
      Boolean(preview && (preview.truncated || preview.distinctFromSubject || preview.showGatedReferences)) ||
      Object.keys(interactionToolInput(this.request)).length > 0;
  }

  private openPermissionDetails(): void {
    if (!this.admission()) return;
    Haptics.selection();
    const raw = interactionRawData(this.request);
    const fmt: CardDetailsFormat = Wire.text(raw, 'format') === 'markdown' ? 'markdown' : 'code';
    const preview = this.permissionCommandPreview();
    const body = (preview && preview.commandText) ? preview.commandText : (this.permissionSubject || this.plainApprovalSummaryText());
    const refs = shouldShowApprovalGatedReferences(raw) ? (preview?.gatedReferences.join(' · ') || '') : '';
    this.openCardDetails(
      interactionPermissionTool(this.request) || this.cardHeading(),
      body,
      fmt,
      this.isOutwardApproval(),
      this.currentAiExplanationText() ? tr('approval_explain_ai_label') : '',
      this.currentAiExplanationText(),
      tr('disclosure_original'),
      this.originalPayloadText(),
      refs
    );
  }

  @Builder agentPermissionBody() {
    Column({space:12}) {
      Row({space:8}) {
        if (interactionToolName(this.request)==='Bash') Text('>_').fontFamily('monospace')
          .fontSize(Tokens.cappedFontVp('label', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontWeight(600)
          .fontColor(Colors.link).padding({left:2,right:2}).border({width:1,color:Colors.link,radius:3}).accessibilityLevel('no')
        else SymbolGlyph(Symbols.document).fontSize('17vp').fontColor([Colors.link])
        Text(interactionPermissionTool(this.request) || tr('tool'))
          .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(600).fontColor(Colors.ink).id('interaction.permission.tool')
      }.width('100%')
      this.permissionVoiceLintSection()
      if (!this.actionBatchView()) {
        this.permissionPlainExplanationSection()
      }
      if (this.actionBatchView()) {
        ActionBatchApprovalCard({
          view: this.actionBatchView()!,
          compact: this.headerEnvironment.isCompactSlab
        })
      } else if (this.permissionDiff()) {
        PermissionDiffView({ diff: this.permissionDiff()!, requestKey: this.request.id + ':' + this.request.raw })
      } else {
        if (this.permissionSubject) {
          if (this.isOutwardApproval() && Wire.text(interactionRawData(this.request), 'format') === 'markdown') {
            Column() {
              MarkdownText({
                text: foldCardText(this.renderOutwardMarkdown(this.permissionSubject), { maxLines: 5 }).text,
                chatReply: true,
                onLink: (address: string) => this.openDeliverableLink(address)
              })
            }
            .width('100%').padding(12).backgroundColor(Colors.subtle).borderRadius(10)
            .alignItems(HorizontalAlign.Start).id('interaction.agent.permission.command.markdown')
          } else {
            Text(foldCardText(this.isOutwardApproval() ? this.renderOutwardPlain(this.permissionSubject) : this.permissionSubject, { maxLines: 4 }).text)
              .fontFamily('monospace')
              .fontSize(Tokens.typeSize('codeBlock', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .fontColor(Colors.ink)
              .letterSpacing(String(this.agentFontSize(13)/80)+'vp')
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
              .maxLines(4).textOverflow({overflow:TextOverflow.Ellipsis})
              .width('100%').padding(12).backgroundColor(Colors.subtle).borderRadius(10).id('interaction.agent.permission.command.plain')
          }
        }
        if (this.permissionCommandPreview() && this.permissionCommandPreview()!.distinctFromSubject && this.permissionCommandPreview()!.previewText) {
          Column({ space: Tokens.spaceXs }) {
            Text(tr('w42b2_approval_command_preview'))
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.secondary)
              .width('100%')
            Text(this.permissionCommandPreview()!.previewText)
              .fontFamily('monospace')
              .fontSize(Tokens.typeSize('codeBlock', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('codeBlock'))
              .maxFontScale(Tokens.typeMaxScale('codeBlock'))
              .lineHeight(Tokens.typeLineHeightVp('codeBlock', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab))
              .fontColor(Colors.ink)
              .maxLines(4)
              .textOverflow({ overflow: TextOverflow.Ellipsis })
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.subtle)
              .borderRadius(Tokens.radiusControl)
              .id('interaction.permission.command_preview')
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }
        if (shouldShowApprovalGatedReferences(interactionRawData(this.request)) &&
          this.permissionCommandPreview()?.gatedReferences.length) {
          Text(this.permissionCommandPreview()!.gatedReferences.join(' · '))
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .wordBreak(WordBreak.BREAK_WORD)
            .width('100%')
            .id('interaction.permission.command_refs')
        }
      }
      if (this.permissionDetailNeeded(this.permissionSubject)) {
        Disclosure({
          open: false,
          kind: 'details',
          label: tr('disclosure_details'),
          viewId: 'interaction.permission.details',
          onToggle: () => { this.openPermissionDetails(); }
        })
      }
      this.permissionOutboundSection()
      DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
      ForEach(this.request.fields,(field:DecisionField) => this.permissionField(field),(field:DecisionField) => field.key)
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  @Builder agentPermissionActions() {
    Column({space:12}) {
      if (this.denyExplaining) {
        TextInput({
          text: this.textValues['feedback'] || '',
          placeholder: tr('deny_explain_placeholder').replace('{agent}', interactionCardAgent(this.request, this.model.selected.data()))
        })
          .width('100%')
          .constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyReading'))
          .maxFontScale(Tokens.typeMaxScale('bodyReading'))
          .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab) })
          .fontColor(Colors.ink)
          .placeholderColor(Colors.secondary)
          .enabled(this.canRespond())
          .onFocus(() => this.setWaveTextInputFocus(true))
          .onBlur(() => this.setWaveTextInputFocus(false))
          .onChange((v: string) => this.setText('feedback', v))
          .id('interaction.agent.permission.deny_reason')
        Row({ space: 8 }) {
          Button(tr('cancel'), { type: ButtonType.Capsule }).layoutWeight(1).constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .backgroundColor(this.secondaryButtonFill()).fontColor(this.secondaryButtonInk())
            .onClick(() => { this.denyExplaining = false; this.selected = ''; this.setText('feedback', ''); if (!this.shouldShowEditReasonChips()) this.editReason = ''; })
          Button(tr('deny_explain_send'), { type: ButtonType.Capsule }).layoutWeight(1).constraintSize({ minHeight: Tokens.controlBar })
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .backgroundColor(Colors.action).fontColor(Colors.onAction)
            .enabled(this.canRespond() && (!!(this.textValues['feedback'] || '').trim() || !!this.currentEditReason()))
            .onClick(() => {
              const reason = (this.textValues['feedback'] || '').trim();
              const editReason = this.currentEditReason();
              this.selected = 'deny';
              this.setText('feedback', '');
              Haptics.tap();
              const payload = reason ? Wire.payload(['message'], [reason]) : Wire.payload([], []);
              if (editReason) payload['edit_reason'] = editReason;
              this.submitFromCard('deny', payload);
            })
            .id('interaction.permission.deny_send')
        }.width('100%')
      } else {
        Row({space:8}) {
          Button(tr('deny'),{type:ButtonType.Capsule}).layoutWeight(1).height(this.agentActionHeight()).constraintSize({minHeight:Math.max(Tokens.controlBar,this.agentActionHeight())})
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
            .fontWeight(FontWeight.Medium)
            .backgroundColor(this.secondaryButtonFill()).fontColor(this.secondaryButtonInk())
            .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:this.secondaryButtonBorder(),radius:this.agentActionHeight()/2})
            .enabled(this.canRespond())
            .scale({x:this.pressedButton==='deny'?MotionTokens.pressScale:1,y:this.pressedButton==='deny'?MotionTokens.pressScale:1})
            .animation(Motion.release(this.headerEnvironment.reduceMotion))
            .onTouch((event:TouchEvent) => {
              if (event.type===TouchType.Down) this.pressedButton='deny';
              else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='deny') this.pressedButton=''; }
            })
            .onClick(() => { Haptics.tap(); this.sendPermission('deny'); }).id('interaction.permission.deny')
          Button(tr('allow'),{type:ButtonType.Capsule}).layoutWeight(1).height(this.agentActionHeight()).constraintSize({minHeight:Math.max(Tokens.controlBar,this.agentActionHeight())})
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
            .backgroundColor(Colors.action).fontColor(Colors.onAction).enabled(this.permissionAllowed())
            .scale({x:this.pressedButton==='allow'?MotionTokens.pressScale:1,y:this.pressedButton==='allow'?MotionTokens.pressScale:1})
            .animation(Motion.release(this.headerEnvironment.reduceMotion))
            .onTouch((event:TouchEvent) => {
              if (event.type===TouchType.Down) this.pressedButton='allow';
              else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='allow') this.pressedButton=''; }
            })
            .onClick(() => { Haptics.impactMedium(); this.sendPermission('allow'); }).id('interaction.permission.allow')
        }.width('100%')
        Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Center, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          if (this.ownerApprovalTargetAvailable()) {
            Button(tr('owner_reply_once').replace('{phrase}', this.ownerApprovalPhrase()), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.touch })
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.link)
              .backgroundColor(Color.Transparent)
              .enabled(this.canRespond())
              .onClick(() => { Haptics.impactMedium(); this.submitOwnerReply(); })
              .id('interaction.agent.permission.owner_reply')
          }
          Button(tr('deny_explain_btn'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
            .constraintSize({ minHeight: Tokens.touch })
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .backgroundColor(Color.Transparent)
            .enabled(this.canRespond())
            .onClick(() => { Haptics.tap(); this.denyExplaining = true; this.selected = 'deny'; })
            .id('interaction.permission.deny_explain')
        }.width('100%')
        if (this.permissionOffersAlways()) {
          Row() {
            Text(tr('decision_allow_session'))
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontColor(Colors.ink)
              .accessibilityRole(AccessibilityRoleType.BUTTON).enabled(this.permissionAllowed())
              .responseRegion({x:0,y:-6,width:'100%',height:'160%'})
              .onClick(() => { Haptics.impactMedium(); this.sendPermission('allow_session'); }).id('interaction.permission.allow_session')
          }.width('100%').justifyContent(FlexAlign.Center)
          if (this.permissionScope()) Text(this.permissionScope())
            .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)).fontColor(Colors.secondary)
            .width('100%').id('interaction.permission.scope')
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder agentQuestion(field:DecisionField) {
    Column({space:12}) {
      if (interactionQuestionHeader(this.request,field.key) || this.request.fields.length>1)
        Text([interactionQuestionHeader(this.request,field.key),this.request.fields.length>1 ? String(this.questionPage+1)+'/'+String(this.request.fields.length) : '']
          .filter((item:string) => !!item).join(' · '))
          .fontSize(Tokens.typeSize('label', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('label'))
          .maxFontScale(Tokens.typeMaxScale('label'))
          .fontFeature(Tokens.tabularNumerals)
          .fontWeight(600).fontColor(Colors.secondary).width('100%')
      if (this.questionPresentation.format === 'markdown') {
        Column() { this.questionMarkdownTitle(field) }.width('100%').id('interaction.question.title')
      } else {
        Text(field.title)
          .fontSize(Tokens.typeSize('cardTitle', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(600).fontColor(Colors.ink)
          .width('100%').id('interaction.question.title.plain')
      }
      this.questionBodyPreview(field)
      Column() {
        ForEach(this.questionChoices(field),(choice:InteractionChoice,i:number) => {
          Row({space:12}) {
            Text(String(i+1)).width(28)
              .fontSize(Tokens.typeSize('label', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('label'))
              .maxFontScale(Tokens.typeMaxScale('label'))
              .fontFeature(Tokens.tabularNumerals)
              .textAlign(TextAlign.Center).fontColor(Colors.secondary)
            Column({space:4}) {
              Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.Start, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                Text(choice.label)
                  .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontWeight(500).fontColor(Colors.ink)
                  .margin({ right: 6 })
                if (this.recommendedChoicesFor(field.key).includes(choice.label)) {
                  AssistantPickTag()
                }
              }.width('100%')
              if (choice.detail) Text(choice.detail)
                .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            if (this.pickedQuestion(field,choice.label)) SymbolGlyph(Symbols.check).fontSize('16vp').fontColor([Colors.link])
          }.width('100%').padding(12).constraintSize({minHeight:choice.detail ? 64 : 48}).enabled(this.canRespond())
            .accessibilityGroup(true).accessibilitySelected(this.pickedQuestion(field,choice.label)).accessibilityText(choice.label)
            .onClick(() => {
              Haptics.selection();
              Motion.run(this.getUIContext(), Motion.state(this.headerEnvironment.reduceMotion), () => {
                this.chooseAgentAnswer(field,choice);
              });
            }).id('interaction.question.'+field.key+'.'+choice.label)
          this.optionPreview(this.questionPage, choice, i)
          Divider().color(Colors.divider).strokeWidth(0.5).margin({left:52})
        }, (_choice: InteractionChoice, i: number) => String(i))
        if (this.cardActions().writeOther) {
          if (!this.questionChoices(field).length || this.otherQuestion===field.key || this.textValues[field.key+':other']) {
            TextInput({text:this.textValues[field.key+':other'] || '',placeholder:tr('decision_other_choice')})
              .width('100%').constraintSize({minHeight:48})
              .fontSize(Tokens.typeSize('bodyReading', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyReading'))
              .maxFontScale(Tokens.typeMaxScale('bodyReading'))
              .placeholderFont({size:Tokens.cappedFontVp('bodyUi', this.headerEnvironment.fontScale, this.headerEnvironment.isCompactSlab)})
              .enabled(this.canRespond())
              .onFocus(() => this.setWaveTextInputFocus(true))
              .onBlur(() => this.setWaveTextInputFocus(false))
              .onChange((v:string) => this.setText(field.key+':other',v)).id('interaction.question.'+field.key+'.other')
          } else Button({type:ButtonType.Normal}) {
            Row({space:12}) {
              SymbolGlyph(Symbols.edit).width(28).fontSize('14vp').fontColor([Colors.secondary])
              Text(tr('decision_other_choice'))
                .fontSize(Tokens.typeSize('bodyUi', this.headerEnvironment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.secondary)
            }.width('100%').padding(12)
          }.width('100%').constraintSize({minHeight:48}).backgroundColor(Color.Transparent).padding(0).enabled(this.canRespond())
            .onClick(() => this.otherQuestion=field.key).id('interaction.question.other')
        }
      }.width('100%').backgroundColor(Colors.subtle).borderRadius(12).clip(true)
    }.width('100%').alignItems(HorizontalAlign.Start)
  }
  @Builder agentQuestionActions() {
    Row({space:8}) {
      if (this.questionPage>0 || this.reviewingQuestions) Button(tr('decision_previous'),{type:ButtonType.Capsule}).layoutWeight(1)
        .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
        .fontWeight(FontWeight.Medium).constraintSize({minHeight:Tokens.controlBar})
        .backgroundColor(this.secondaryButtonFill()).fontColor(this.secondaryButtonInk())
        .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:this.secondaryButtonBorder(),radius:Tokens.radiusCapsule})
        .scale({x:this.pressedButton==='q_prev'?MotionTokens.pressScale:1,y:this.pressedButton==='q_prev'?MotionTokens.pressScale:1})
        .animation(Motion.release(this.headerEnvironment.reduceMotion))
        .onTouch((event:TouchEvent) => {
          if (event.type===TouchType.Down) this.pressedButton='q_prev';
          else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='q_prev') this.pressedButton=''; }
        })
        .enabled(this.canRespond()).onClick(() => {
          Haptics.tap();
          if (this.reviewingQuestions) this.reviewingQuestions=false;
          else this.questionPage--;
        }).id('interaction.question.previous')
      if (this.reviewingQuestions || this.request.fields.length===1)
        Button(tr('answer'),{type:ButtonType.Capsule}).layoutWeight(1)
          .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonPrimary'))
          .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
          .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
          .fontWeight(FontWeight.Medium).constraintSize({minHeight:Tokens.controlBar})
          .backgroundColor(Colors.action).fontColor(Colors.onAction)
          .scale({x:this.pressedButton==='q_submit'?MotionTokens.pressScale:1,y:this.pressedButton==='q_submit'?MotionTokens.pressScale:1})
          .animation(Motion.release(this.headerEnvironment.reduceMotion))
          .onTouch((event:TouchEvent) => {
            if (event.type===TouchType.Down) this.pressedButton='q_submit';
            else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='q_submit') this.pressedButton=''; }
          })
          .enabled(this.canSubmit()).onClick(() => { Haptics.tap(); this.submit('answer'); }).id('interaction.submit')
      else if (this.request.fields.length>0) Button(tr(this.questionPage+1<this.request.fields.length ? 'decision_next' : 'review'),{type:ButtonType.Capsule})
        .layoutWeight(1)
        .fontSize(Tokens.typeSize('buttonSecondary', this.headerEnvironment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .labelStyle({maxLines:1,overflow:TextOverflow.Ellipsis})
        .fontWeight(FontWeight.Medium).constraintSize({minHeight:Tokens.controlBar})
        .backgroundColor(Colors.action).fontColor(Colors.onAction)
        .scale({x:this.pressedButton==='q_next'?MotionTokens.pressScale:1,y:this.pressedButton==='q_next'?MotionTokens.pressScale:1})
        .animation(Motion.release(this.headerEnvironment.reduceMotion))
        .onTouch((event:TouchEvent) => {
          if (event.type===TouchType.Down) this.pressedButton='q_next';
          else if (event.type===TouchType.Up || event.type===TouchType.Cancel) { if (this.pressedButton==='q_next') this.pressedButton=''; }
        })
        .enabled(this.canRespond() && !!this.pickedAnswer(this.request.fields[this.questionPage]))
        .onClick(() => { Haptics.tap(); if (this.questionPage+1<this.request.fields.length) this.questionPage++;else this.reviewingQuestions=true; })
        .id('interaction.question.next')
    }.width('100%')
  }
  @Builder agentBody() {
    if (this.readOnly || this.request.status === 'resolved') this.formBody()
    else if (this.isSecretHandoff()) {
      SecretHandoffForm({
        request: this.request,
        readOnly: this.readOnly,
        interactive: this.canRespond(),
        errorText: this.taskQueue ? this.taskQueue.error : this.model.error,
        onApprove: () => this.submitFromCard('allow'),
        onApproveAlways: () => this.submitFromCard('allow_always'),
        onDeny: () => this.submitFromCard('deny')
      })
    } else if (this.isSecretRun()) {
      SecretRunForm({
        request: this.request,
        requestKey: this.request.id + ':' + this.request.raw,
        readOnly: this.readOnly,
        interactive: this.canRespond(),
        errorText: this.taskQueue ? this.taskQueue.error : this.model.error,
        onSubmitRun: (pw: string) => this.submitFromCard('allow', Wire.payload(['password'], [pw])),
        onDecline: () => this.submitFromCard('deny')
      })
    } else if (this.isSessionReviewCard()) {
      this.sessionReviewBody()
    } else if (this.request.kind==='permission') {
      this.agentPermissionBody()
    } else if (this.request.kind==='plan') {
      Column({ space: 10 }) {
        DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
        MarkdownText({text:this.dockPlanPreview,chatReply:true,onLink:(address:string) => this.openDeliverableLink(address)})
        if (this.isDockPlanClipped()) {
          this.dockPlanExpandButton()
        }
      }.width('100%').alignItems(HorizontalAlign.Start)
    }
    else if (this.request.kind==='question' && this.request.fields.length) {
      this.questionContext()
      if (this.usesBeautifulQuestionStepper()) {
        this.beautifulQuestionStepper(false)
      } else {
        Column({ space: 10 }) {
          DelegateNotes({ request: this.request, onLink: (address: string) => this.openDeliverableLink(address) })
          if (this.reviewingQuestions) Column({space:8}) {
            ForEach(this.request.fields,(field:DecisionField) => {
              if (this.questionPresentation.format === 'markdown') {
                this.questionMarkdownTitle(field)
              } else {
                Text(field.title)
                  .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontWeight(600).fontColor(Colors.ink).width('100%')
              }
              Text(this.pickedAnswer(field))
                .fontSize(Tokens.typeSize('secondary', this.headerEnvironment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary).width('100%')
            },(field:DecisionField) => field.key)
          }.width('100%').alignItems(HorizontalAlign.Start)
          else ForEach(this.request.fields.slice(this.questionPage, this.questionPage + 1), (field: DecisionField) => {
            this.agentQuestion(field)
          }, (_field: DecisionField) => String(this.questionVersion) + '.' + String(this.questionPage))
        }.width('100%').alignItems(HorizontalAlign.Start)
      }
    } else this.formBody()
  }
  private agentHasFooter():boolean {
    if (this.readOnly || this.request.status === 'resolved' || this.isSecretCard() || this.usesBeautifulQuestionStepper() || !!this.heldMessageData()) return false;
    if (this.isSessionReviewCard()) return true;
    if (this.isRawScreen()) return !!(this.taskQueue ? this.taskQueue.error : this.model.error);
    if (this.request.kind!=='question' || this.request.fields.length!==1) return true;
    const field=this.request.fields[0];
    return this.questionPresentation.bodies.size > 0 || field.kind==='multi_choice' || !this.questionChoices(field).length ||
      this.otherQuestion===field.key || !!this.textValues[field.key+':other'];
  }
  /** "Have a question" on an assistant-owned approval (`can_clarify`): asks without answering. */
  private canClarify(): boolean {
    return !this.readOnly && this.request.kind === 'permission' && this.request.status !== 'resolved' &&
      !this.denyExplaining && approvalCanClarify(interactionRawData(this.request));
  }
  @Builder approvalQuestion() {
    if (this.canClarify()) ApprovalQuestion({ model: this.model, request: this.request, busy: !this.canRespond() })
  }
  @Builder agentFooter() {
    if (this.isSessionReviewCard()) this.sessionReviewActions()
    else if (this.request.kind==='permission') { this.agentPermissionActions(); this.approvalQuestion() }
    else if (this.request.kind==='plan') this.taskPlanActions()
    else if (this.request.kind==='question') this.agentQuestionActions()
    else this.responseFooter()
    if (this.model.error && ['permission','plan','question'].includes(this.request.kind)) Text(trError(this.model.error))
      .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('caption'))
      .maxFontScale(Tokens.typeMaxScale('caption'))
      .fontColor(Colors.danger)
  }
  @Builder agentDecisionCard() {
    Column({space:12}) {
      this.taskHeader()
      if (!this.cardFolded) {
        Column() { this.agentBody() }.width('100%').alignItems(HorizontalAlign.Start)
          .onAreaChange((_before:Area,after:Area) => {
            const h=Number(after.height); if (h>0 && Math.abs(this.inlineBodyHeight-h)>0.5) this.inlineBodyHeight=h;
          }).id('interaction.body.agent')
        if (this.agentHasFooter()) Column() { this.agentFooter() }.width('100%')
          .onAreaChange((_before:Area,after:Area) => {
            const h=Number(after.height); if (h>0 && Math.abs(this.inlineFooterHeight-h)>0.5) this.inlineFooterHeight=h;
          })
        if (Object.keys(this.ruleSuggestionObject()).length > 0) {
          RuleSuggestionBar({
            model: this.model,
            rawSuggestion: this.ruleSuggestionObject(),
            cardKey: 'card|' + this.request.id,
            manager: this.ruleSuggestionManager(),
            onSettled: () => { this.model.refresh().catch(() => undefined); }
          })
        }
      }
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:16,right:16,top:12,bottom:16})
      .backgroundColor(this.panelSurface())
      .backgroundBlurStyle(PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .background(this.dockBacklight)
      .overlay(this.cardSpecularRim(), { align: Alignment.Top })
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.headerEnvironment.dark),radius:22}).borderRadius(22)
      .shadow(PhoneStyle.floatingElevation(this.headerEnvironment.dark))
      .id('interaction.card.agent')
      .bindSheet($$this.fullPlan,this.planReader(),{height:SheetSize.LARGE,showClose:false,dragBar:false,preferType:SheetType.BOTTOM})
  }

  @Builder responseFooter() {
    Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.End, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.gap), cross: LengthMetrics.vp(Tokens.gap) } }) {
      if (this.deferred && !this.readOnly) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('interaction_question_reopen')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('interaction_question_reopen', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('interaction_question_reopen')).bindTips(tr('interaction_question_reopen'))
        .onClick(() => this.deferred = false).id('interaction.reopen')
      else if (!this.readOnly && this.request.status !== 'resolved' && this.request.kind === 'question') {
        if (this.isSessionReviewCard()) {
          this.sessionReviewActions()
        } else if (this.pinFooter || this.fillAvailable) Flex({ wrap: FlexWrap.Wrap, justifyContent: FlexAlign.End, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(0), cross: LengthMetrics.vp(Tokens.gap) } }) {
          if (this.pinFooter || this.canDefer()) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('interaction_question_later')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('interaction_question_later', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('interaction_question_later')).bindTips(tr('interaction_question_later')).flexShrink(0).margin({ end: LengthMetrics.vp(Tokens.gap) }).enabled(this.canDefer())
            .onClick(() => { this.deferred = true; this.onLater(); }).id('interaction.later')
          if (!!this.cardActions().skip && !this.pinFooter && !this.docked) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('card_action_skip')).bindTips(tr('card_action_skip')).flexShrink(0).margin({ end: LengthMetrics.vp(Tokens.gap) })
            .enabled(this.canRespond() && !this.cardActions().skip!.disabled).onClick(() => this.submit('cancel')).id('interaction.cancel')
          if (!!this.cardActions().skip && this.pinFooter) Button({ type: ButtonType.Circle }) { this.moreDotsGlyph(Colors.ink) }
            .attributeModifier(ButtonStyles.chrome).enabled(this.canRespond() && !this.cardActions().skip!.disabled).accessibilityText(tr('more'))
            .margin({ end: LengthMetrics.vp(Tokens.gap) }).bindMenu([{ value: tr('card_action_skip'), action: () => this.submit('cancel') }]).flexShrink(0).id('interaction.more')
          Button(tr('answer'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .fontWeight(FontWeight.Medium)
            .constraintSize({ minHeight: Tokens.controlBar }).padding({ left: 16, right: 16 }).backgroundColor(Colors.action).fontColor(Colors.onAction)
            .accessibilityText(tr('answer')).enabled(this.canSubmit())
            .onClick(() => this.submit('answer')).id('interaction.question.submit.pinned')
        }.width('100%')
        else {
          if (this.canDefer()) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('interaction_question_later')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('interaction_question_later', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('interaction_question_later')).bindTips(tr('interaction_question_later'))
            .onClick(() => { this.deferred = true; this.onLater(); }).id('interaction.question.later')
          if (!!this.cardActions().skip) Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('card_action_skip')).bindTips(tr('card_action_skip'))
            .enabled(this.canRespond() && !this.cardActions().skip!.disabled).onClick(() => this.submit('cancel')).id('interaction.question.cancel')
          Button(tr('answer'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonPrimary', this.headerEnvironment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .labelStyle({ maxLines: 1, overflow: TextOverflow.Ellipsis })
            .fontWeight(FontWeight.Medium)
            .constraintSize({ minHeight: Tokens.controlBar }).padding({ left: 16, right: 16 }).backgroundColor(Colors.action).fontColor(Colors.onAction)
            .accessibilityText(tr('answer')).enabled(this.canSubmit())
            .onClick(() => this.submit('answer')).id('interaction.question.submit')
        }
      } else if (!this.readOnly && this.request.status !== 'resolved' && this.request.kind === 'elicitation') {
        if (interactionElicitationMode(this.request) === 'url' && interactionElicitationUrl(this.request)) {
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('open')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('open', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('open')).bindTips(tr('open')).enabled(this.canRespond())
            .onClick(() => this.openUrl()).id('interaction.open')
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('continue')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('continue', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('continue')).bindTips(tr('continue')).enabled(this.canSubmit())
            .onClick(() => this.submit('accept')).id('interaction.continue')
        } else if (interactionElicitationMode(this.request) !== 'url' && interactionElicitationSupported(this.request)) {
          Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('confirm')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('confirm', true)]) }.attributeModifier(ButtonStyles.iconPrimary).accessibilityText(tr('confirm')).bindTips(tr('confirm')).enabled(this.canSubmit())
            .onClick(() => this.submit('accept')).id('interaction.accept')
        }
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('deny')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('deny', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('deny')).bindTips(tr('deny')).enabled(this.canRespond())
          .onClick(() => this.submit('decline')).id('interaction.decline')
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('cancel')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('cancel', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('cancel')).bindTips(tr('cancel')).enabled(this.canRespond())
          .onClick(() => this.submit('cancel')).id('interaction.elicitation.cancel')
      } else if (!this.readOnly && this.request.status !== 'resolved' && !this.isSecretCard() && !this.isRawScreen() && !this.heldMessageData()) {
        Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol(this.submitIconKey())).fontSize(Tokens.symbolFont).fontColor([IconActions.color(this.submitIconKey(), this.submitIconKey() !== 'deny')]) }.attributeModifier(this.submitIconKey() === 'deny' ? ButtonStyles.icon : ButtonStyles.iconPrimary).accessibilityText(this.submitIconLabel()).bindTips(this.submitIconLabel()).enabled(this.canSubmit())
          .onClick(() => this.submit(this.submitButtonOption())).id('interaction.decision.submit')
      }
      if (!this.isSecretCard() && !this.heldMessageData() && (this.taskQueue ? this.taskQueue.error : this.model.error))
        Text(trError(this.taskQueue ? this.taskQueue.error : this.model.error))
          .fontSize(Tokens.meta).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).width('100%')
      this.approvalQuestion()
    }.width('100%').padding({ top: Tokens.gap })

  }

  private resolvedProvenance(): string {
    const provenance = extractCardProvenance(Wire.parse(this.request.raw), this.request.resolution);
    const parts: string[] = [];
    const bySpec = describeAnsweredBy(provenance.answeredBy);
    if (bySpec) {
      const label = tr(bySpec.key);
      parts.push(bySpec.param ? label.replace('{who}', bySpec.param) : label);
    }
    const viaSpec = describeAnsweredVia(provenance.answeredVia);
    if (viaSpec) {
      const base = tr(viaSpec.key);
      if (viaSpec.channelKey) parts.push(base.replace('{channel}', tr(viaSpec.channelKey)));
      else if (viaSpec.param !== undefined) parts.push(base.replace('{device}', viaSpec.param).replace('{extension}', viaSpec.param).replace('{channel}', viaSpec.param));
      else parts.push(base);
    }
    return parts.join(' · ');
  }

  @Builder formBody() {
    this.headerContent()
    this.questionContext()
    if (this.readOnly || this.request.status === 'resolved') {
      if (this.resolvedProvenance()) {
        Text(this.resolvedProvenance())
          .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
          .id('interaction.answered.provenance')
      }
      if (this.historySummary()) Text(this.historySummary())
        .fontSize(Tokens.body).minFontScale(Tokens.typeMinScale('bodyReading')).maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .fontColor(Colors.ink).width('100%').id('interaction.answered.echo')
    } else if (!this.deferred) this.bodyContent()
  }

  @Builder private questionContext() {
    if (this.request.kind === 'question' && this.request.contextView) {
      QuestionContextCard({
        evidence: this.request.contextView,
        identity: this.request.id,
        density: this.model.visualAnswersDensity
      })
    }
  }

  // The grip moves with the card: a local y coordinate would reset part of each
  // drag as layout follows the finger. Read the stable window coordinates instead.
  @Local private gripWidth:number = 0;
  private gripWindowY:number = 0;
  private gripWindowX:number = 0;
  private gripDistance:number = 0;
  private gripDown:boolean = false;
  private gripMoved:boolean = false;
  private gripEnded:number = 0;
  private trackGrip(event:TouchEvent):void {
    const touch=event.changedTouches[0] || event.touches[0];
    if (event.type===TouchType.Down && touch) {
      this.gripDown=true;this.gripMoved=false;this.gripDistance=0;this.gripWindowY=touch.windowY;this.gripWindowX=touch.windowX;
      event.stopPropagation();return;
    }
    if (!this.gripDown) return;
    if (event.type===TouchType.Move && touch) {
      const dy=touch.windowY-this.gripWindowY;
      if (!this.gripMoved && Math.abs(dy)>=4 && Math.abs(dy)>Math.abs(touch.windowX-this.gripWindowX)) {
        this.gripMoved=true;Haptics.selection();this.onDockResize('begin',0);
      }
      if (this.gripMoved) { this.gripDistance=dy;this.onDockResize('move',dy); }
    } else if (event.type===TouchType.Up || event.type===TouchType.Cancel) {
      this.gripDown=false;this.gripEnded=Date.now();
      if (this.gripMoved) { Haptics.tap(); this.onDockResize(event.type===TouchType.Up ? 'end' : 'cancel',this.gripDistance); }
      else if (event.type===TouchType.Up) { Haptics.tap(); this.onDockResize('toggle',0); }
    }
    event.stopPropagation();
  }
  @Builder dockGrip() {
    Button({type:ButtonType.Normal}) {
      Row() {
        Blank().width(38*this.headerControlSide()/28).height(5*this.headerControlSide()/28)
          .backgroundColor(Colors.tertiary).borderRadius(4)
      }.width('100%').height(16).justifyContent(FlexAlign.Center).alignItems(VerticalAlign.Center)
    }.width('100%').height(16).padding(0).backgroundColor(Color.Transparent)
       .onAreaChange((_before:Area,area:Area):void => {
        const w=Number(area.width);if (w>0 && Math.abs(w-this.gripWidth)>0.5) this.gripWidth=w;
      }).responseRegion({x:-8,y:-8,width:this.gripWidth>0 ? this.gripWidth+16 : '100%',height:32}).accessibilityText(tr('phone_decision_height'))
      .accessibilityDescription(tr('phone_decision_height_hint')).accessibilityCustomActions([
        {name:tr('phone_decision_taller'),onAction:() => this.onDockResize('up',0)},
        {name:tr('phone_decision_shorter'),onAction:() => this.onDockResize('down',0)}])
      .onTouch((event:TouchEvent):void => this.trackGrip(event))
      .onClick(() => { if (Date.now()-this.gripEnded>400) this.onDockResize('toggle',0); }).id('interaction.grabber')
  }
  private dockHeadingAway():boolean {
    // On a short keyboard viewport keep the answer interface ahead of the optional title row.
    return !this.resizeDock && nativeEnvironment.keyboardHeightPx>0 && !this.cardFolded &&
      this.dockTitleHeight>0 && this.heightLimit-16-this.dockTitleHeight-12-12-16<120;
  }
  private dockBodyLimit():number {
    const header=this.dockHeadingAway() ? 0 : this.dockTitleHeight || this.headerControlSide();
    const headerGap=header>0 ? 12 : 0;
    const minBody=Math.max(76,Math.ceil(composerReadingSize(nativeEnvironment.fontScale).line * 2.2)+headerGap);
    return Math.max(minBody,this.heightLimit-header-this.inlineFooterHeight-(this.resizeDock ? 16 : 12)-16-headerGap-12);
  }
  @Builder dockBacklight() {
    CraftDualShadowUnderlay({
      radius: 22,
      fillColor: this.panelSurface(),
      tier: 'floating'
    })
  }
  @Builder cardSpecularRim() {
    CraftSpecularTopRim({ radius: 22 })
  }
  private ruleSuggestionObject(): Record<string, Object> {
    const envelope = Wire.parse(this.request.raw);
    const top = Wire.object(envelope, 'suggestion');
    if (Object.keys(top).length > 0) return top;
    return Wire.object(Wire.object(envelope, 'interaction'), 'suggestion');
  }

  private ruleSuggestionManager(): string {
    const envelope = Wire.parse(this.request.raw);
    return Wire.text(envelope, 'manager') || this.model.profile.manager;
  }

  @Builder dockPanel() {
    Column() {
      if (this.resizeDock && !this.cardFolded) this.dockGrip()
      if (!this.dockHeadingAway()) Column({space:2}) {
        this.taskHeader()
        if (!this.cardFolded && this.dockSource) Text(this.dockSource).fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption))
          .lineHeight(this.dockPlanCaptionLine()).fontColor(Colors.secondary).maxLines(2).width('100%').id('interaction.task.origin')
        if (!this.cardFolded && this.skipReasonOpen && interactionSkipReason(this.request)) Text(tr(interactionSkipReason(this.request)))
          .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).lineHeight(this.dockPlanCaptionLine())
          .fontColor($r('app.color.persona_dock_warning')).width('100%').id('interaction.task.skip_reason')
      }.width('100%').alignItems(HorizontalAlign.Start).onAreaChange((_before:Area,area:Area):void => {
        const h=Number(area.height);if (h>0 && Math.abs(h-this.dockTitleHeight)>0.5) this.dockTitleHeight=h;
      })
      if (!this.cardFolded) Column({space:12}) {
        Column({space:8}) {
          if (this.taskQueue && this.request.kind==='plan') {
            this.dockPlanWords()
            if (this.model.style==='beautiful') this.beautifulPlanChoices()
          }
          else this.formBody()
          if (Object.keys(this.ruleSuggestionObject()).length > 0) {
            RuleSuggestionBar({
              model: this.model,
              rawSuggestion: this.ruleSuggestionObject(),
              cardKey: 'card|' + this.request.id,
              manager: this.ruleSuggestionManager(),
              onSettled: () => { this.model.refresh().catch(() => undefined); }
            })
          }
        }.width('100%').alignItems(HorizontalAlign.Start).onAreaChange((_before:Area,area:Area):void => {
          const h=Number(area.height);if (h>0 && Math.abs(h-this.inlineBodyHeight)>0.5) this.inlineBodyHeight=h;
        }).id('interaction.body')
        Column({space:8}) {
          if (this.taskQueue && this.request.kind==='plan' && this.model.style==='beautiful') this.beautifulPlanSubmit()
          else if (this.taskQueue && this.request.kind==='plan') this.taskPlanActions()
          else if (!this.usesBeautifulQuestionStepper()) this.responseFooter()
          if (!this.supervisorHeld && !this.heldMessageData() && this.request.kind !== 'question' && (this.taskQueue || this.agentCard) &&
            interactionCanHandBack(this.request)) {
            Button(tr('phone_interaction_terminal'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.touch })
              .fontSize(Tokens.typeSize('caption', this.headerEnvironment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.link)
              .backgroundColor(Color.Transparent)
              .enabled(this.canRespond())
              .onClick(() => this.submit('dismiss'))
              .id('interaction.hand_back')
          }
        }.width('100%').alignItems(HorizontalAlign.Start).onAreaChange((_before:Area,area:Area):void => {
          const h=Number(area.height);if (h>=0 && Math.abs(h-this.inlineFooterHeight)>0.5) this.inlineFooterHeight=h;
        })
      }.width('100%').padding({top:this.dockHeadingAway() ? 0 : 12})
    }.width('100%').padding({left:16,right:16,top:this.resizeDock && !this.cardFolded ? 0 : 12,bottom:16})
      .alignItems(HorizontalAlign.Start).backgroundColor(this.panelSurface())
      .backgroundBlurStyle(PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
      .borderRadius(22)
      .background(this.dockBacklight)
      .overlay(this.cardSpecularRim(), { align: Alignment.Top })
      .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.headerEnvironment.dark),radius:22})
      .shadow(PhoneStyle.floatingElevation(this.headerEnvironment.dark)).id('interaction.card')
      .bindSheet($$this.fullPlan,this.planReader(),{height:SheetSize.LARGE,showClose:false,dragBar:false,preferType:SheetType.BOTTOM})
  }
  private inlineSpace(): number {
    if (this.agentCard) return Math.max(1,this.heightLimit-this.inlineHeaderHeight-40-(this.agentHasFooter() ? this.inlineFooterHeight+12 : 0));
    return Math.max(1, this.heightLimit - this.inlineFooterHeight - (this.docked || this.taskQueue ? this.inlineHeaderHeight + 28 : 22));
  }
  build() {
    Column({ space: 0 }) {
      if (this.supervisorHeld) Column({space:12}) {
        this.taskHeader()
        if (!this.cardFolded) this.supervisorNote()
      }.width('100%').padding({left:16,right:16,top:12,bottom:16}).alignItems(HorizontalAlign.Start)
        .backgroundColor(this.panelSurface())
        .backgroundBlurStyle(PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
        .background(this.dockBacklight)
        .overlay(this.cardSpecularRim(), { align: Alignment.Top })
        .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.headerEnvironment.dark),radius:22}).borderRadius(22)
        .shadow(PhoneStyle.floatingElevation(this.headerEnvironment.dark)).id('interaction.card.supervisor')
        .bindSheet($$this.fullPlan,this.planReader(),{height:SheetSize.LARGE,showClose:false,dragBar:false,preferType:SheetType.BOTTOM})
      else if (this.agentCard) this.agentDecisionCard()
      else if (this.docked) this.dockPanel()
      else if (this.heightLimit > 0) Column({space: 6}) {
        if (this.docked || this.taskQueue) this.taskHeader()
        if (!this.cardFolded) Column({space: Tokens.gap}) {
          if (!this.docked && !this.taskQueue) Row({space: 6}) {
            Circle().width(7).height(7).fill(this.headerSemanticColor())
            Text(this.cardHeading())
              .fontSize(Tokens.typeCaption).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.interfaceScaleFor(Tokens.typeCaption)).fontWeight(600).fontColor(this.headerTitleColor())
          }
          if (!this.docked && !this.taskQueue) this.fromLine()
          if (this.taskQueue && this.request.kind==='plan') this.dockPlanWords()
          else this.formBody()
        }.width('100%').alignItems(HorizontalAlign.Start).onAreaChange((_before: Area, area: Area) => {
          const h = Number(area.height);
          if (Number.isFinite(h) && h > 0 && Math.abs(this.inlineBodyHeight - h) > 0.5) this.inlineBodyHeight = h;
        }).id('interaction.body.limited')
        if (!this.cardFolded) Column() {
          if (this.taskQueue && this.request.kind==='plan') this.taskPlanActions()
          else if (!this.usesBeautifulQuestionStepper()) this.responseFooter()
          if (Object.keys(this.ruleSuggestionObject()).length > 0) {
            RuleSuggestionBar({
              model: this.model,
              rawSuggestion: this.ruleSuggestionObject(),
              cardKey: 'card|' + this.request.id,
              manager: this.ruleSuggestionManager(),
              onSettled: () => { this.model.refresh().catch(() => undefined); }
            })
          }
        }.width('100%').onAreaChange((_before: Area, area: Area) => {
          const h = Number(area.height);
          if (Number.isFinite(h) && h > 0 && Math.abs(this.inlineFooterHeight - h) > 0.5) this.inlineFooterHeight = h;
        })
      }.width('100%').padding({left:this.docked ? 16 : 14,right:this.docked ? 16 : 14,top:10,bottom:12}).alignItems(HorizontalAlign.Start)
        .backgroundColor(this.panelSurface())
        .backgroundBlurStyle(PhoneStyle.usesBlurMaterial() ? BlurStyle.COMPONENT_THICK : BlurStyle.NONE)
        .background(this.dockBacklight)
        .overlay(this.cardSpecularRim(), { align: Alignment.Top })
        .border({width:PhoneStyle.surfaceEdgeWidth(0.5),color:PhoneStyle.floatingBorder(this.headerEnvironment.dark),radius:22}).borderRadius(22)
        .shadow(PhoneStyle.floatingElevation(this.headerEnvironment.dark)).id('interaction.card.limited')
        .bindSheet($$this.fullPlan,this.planReader(),{height:SheetSize.LARGE,showClose:false,dragBar:false,preferType:SheetType.BOTTOM})
      else Column({ space: Tokens.gap }) {
        this.fromLine()
        Column({ space: Tokens.gap }) { this.formBody() }
          .width('100%').alignItems(HorizontalAlign.Start).id('interaction.body.full')
        if (!this.usesBeautifulQuestionStepper()) this.responseFooter()
      }.width('100%').height(this.pinFooter || this.fillAvailable ? '100%' : undefined)
        .padding({ left: this.fillAvailable ? 0 : Tokens.page, right: this.fillAvailable ? 0 : Tokens.page, top: Tokens.page, bottom: this.pinFooter || this.fillAvailable ? 0 : Tokens.page }).alignItems(HorizontalAlign.Start)

      Column()
        .width(0)
        .height(0)
        .bindSheet($$this.detailsOpen, this.cardDetailsSheetBuilder(), {
          height: SheetSize.LARGE,
          showClose: false,
          dragBar: true,
          backgroundColor: Colors.sheetBackground,
          onDisappear: () => { this.detailsOpen = false; }
        })
    }.width('100%')
  }
}

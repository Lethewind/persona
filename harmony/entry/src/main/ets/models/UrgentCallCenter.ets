import { common } from '@kit.AbilityKit';
import { i18n } from '@kit.LocalizationKit';
import {
  buildUrgentCallFeedbackBody,
  buildUrgentCallStateBody,
  DEFAULT_REALTIME_FALLBACK_MS,
  isReviewUrgentCall,
  launchOutboundCall,
  parseLiveCallsList,
  parseLiveCallsWsEvent,
  parseUrgentCallFeedbackResponse,
  parseUrgentCallInfo,
  parseUrgentCallWsEvent,
  shouldEndLocalVoiceCall,
  URGENT_CALL_RING_TIMEOUT_MS,
  urgentCallFeedbackPath,
  UrgentCallStateMachine
} from '../core/UrgentCallSession';
import type {
  CallFeedbackVerdict,
  LiveCallRecord,
  OutboundCallMode,
  OutboundVoiceStartRequest,
  UrgentCallCardInput,
  UrgentCallFeedbackResponse,
  UrgentCallInfo,
  UrgentCallPendingDecision,
  UrgentCallPhase,
  UrgentCallReportState,
  UrgentCallTranscriptLine,
  UrgentCallTurnOutcome
} from '../core/UrgentCallSession';
import { buildUndoTightenBody, parseUrgentCallSettingsAnswer, URGENT_CALL_UNDO_TIGHTEN_PATH } from '../core/UrgentCallSettings';
import type { UrgentCallSettingsAnswer } from '../core/UrgentCallSettings';
import { tr } from '../design/Strings';
import { HttpFailure } from '../platform/HubTransport';
import { NativeDictation } from '../platform/NativeDictation';
import type { DictationListener } from '../platform/NativeDictation';
import { nativeReadAloud } from '../platform/NativeReadAloud';
import { nativeVoipCall } from '../platform/NativeVoipCall';
import { ClientModel } from './ClientModel';
import { Decision, Wire } from './Wire';

function extractCardInput(decision: Decision | undefined): UrgentCallCardInput | undefined {
  if (!decision) return undefined;
  let data: Record<string, Object> = {};
  try { data = Wire.parse(decision.raw || '{}'); } catch (_) { data = {}; }
  const held = Wire.bool(data, 'supervisor_held');
  if (held) return undefined;
  const kind = decision.kind || Wire.text(data, 'kind');
  let question = '';
  const options: string[] = [];
  const rawQuestions = data['questions'];
  if (Array.isArray(rawQuestions) && (rawQuestions as Object[]).length > 0) {
    const first = (rawQuestions as Object[])[0];
    if (first && typeof first === 'object' && !Array.isArray(first)) {
      const qRec = first as Record<string, Object>;
      question = Wire.text(qRec, 'question');
      const rawOpts = qRec['options'];
      if (Array.isArray(rawOpts)) {
        for (const item of rawOpts as Object[]) {
          if (typeof item === 'string' && (item as string).trim()) {
            options.push((item as string).trim());
          } else if (item && typeof item === 'object' && !Array.isArray(item)) {
            const label = Wire.text(item as Record<string, Object>, 'label').trim();
            if (label) options.push(label);
          }
        }
      }
    }
  }
  if (options.length === 0 && decision.options.length > 0) {
    for (const opt of decision.options) {
      if (opt.trim()) options.push(opt.trim());
    }
  }
  const summary = decision.prompt || Wire.text(data, 'summary') || Wire.text(data, 'tool_name');
  return {
    id: decision.id,
    kind: kind,
    answerableHere: !held,
    question: question || decision.prompt,
    options: options,
    summary: summary
  };
}

@ObservedV2
export class UrgentCallCenter {
  static onUrgentCallLifecycle: ((active: boolean, title?: string) => void) | undefined = undefined;
  @Trace activeCall: UrgentCallInfo | undefined = undefined;
  @Trace phase: UrgentCallPhase = 'idle';
  @Trace overlayVisible: boolean = false;
  @Trace minimized: boolean = false;
  @Trace lines: UrgentCallTranscriptLine[] = [];
  @Trace pendingDecision: UrgentCallPendingDecision | undefined = undefined;
  @Trace activeCard: UrgentCallCardInput | undefined = undefined;
  @Trace muted: boolean = false;
  @Trace held: boolean = false;
  @Trace speakerOn: boolean = true;
  @Trace tapOnly: boolean = false;
  @Trace listeningSpeech: boolean = false;
  @Trace speechPreview: string = '';
  @Trace elapsedSeconds: number = 0;
  @Trace systemCallUiActive: boolean = false;
  @Trace error: string = '';
  @Trace liveCalls: LiveCallRecord[] = [];
  @Trace activeReviewId: string = '';
  @Trace activeReviewCallId: string = '';
  @Trace callMode: OutboundCallMode = 'walkie_talkie';
  @Trace feedbackSubmitted: string = '';
  @Trace feedbackAutoTightened: boolean = false;

  private readonly machine: UrgentCallStateMachine = new UrgentCallStateMachine();
  private ownerModel: ClientModel | undefined = undefined;
  private abilityContext: common.UIAbilityContext | undefined = undefined;
  private ringTimer: number = -1;
  private elapsedTimer: number = -1;
  private maxDurationTimer: number = -1;
  private dictation: NativeDictation | undefined = undefined;
  private lastReportHttpStatus: number = 0;
  private speechSequence: number = 0;
  private callEpoch: number = 0;
  private ringRequestSeq: number = 0;
  private pendingRingCallId: string = '';
  private answeringEpoch: number = -1;
  private endingEpoch: number = -1;
  private liveCallsSeq: number = 0;
  private onOpenReviewCall: ((reviewId: string, callId: string) => void) | undefined = undefined;
  private onRemoteEndVoiceCall: ((callIds: string[]) => void) | undefined = undefined;
  private onStartOutboundRealtime: ((mid: string, sid: string, outbound: OutboundVoiceStartRequest, onEnded: (sec: number, transcript: string) => void) => void) | undefined = undefined;

  constructor() {
    nativeVoipCall.setCallbacks({
      onAnswer: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase === 'ringing') {
          void this.answerCall();
        }
      },
      onReject: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase === 'ringing') {
          void this.declineCall();
        }
      },
      onHangUp: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase !== 'idle' && this.phase !== 'ended') {
          void this.hangUp();
        }
      },
      onMuteChanged: (callId: string, muted: boolean): void => {
        if (this.activeCall && this.activeCall.id === callId) {
          this.setMuted(muted);
        }
      },
      onSpeakerChanged: (callId: string, speakerOn: boolean): void => {
        if (this.activeCall && this.activeCall.id === callId) {
          this.setSpeaker(speakerOn);
        }
      }
    });
  }

  bind(
    model: ClientModel,
    context: common.UIAbilityContext | undefined,
    onOpenReviewCall?: (reviewId: string, callId: string) => void,
    onRemoteEndVoiceCall?: (callIds: string[]) => void,
    onStartOutboundRealtime?: (mid: string, sid: string, outbound: OutboundVoiceStartRequest, onEnded: (sec: number, transcript: string) => void) => void
  ): void {
    this.ownerModel = model;
    if (context) this.abilityContext = context;
    if (onOpenReviewCall) this.onOpenReviewCall = onOpenReviewCall;
    if (onRemoteEndVoiceCall) this.onRemoteEndVoiceCall = onRemoteEndVoiceCall;
    if (onStartOutboundRealtime) this.onStartOutboundRealtime = onStartOutboundRealtime;
  }

  hasActiveCall(): boolean {
    return !!this.activeCall && this.phase !== 'idle' && this.phase !== 'ended';
  }

  hasMinimizedCall(): boolean {
    return this.hasActiveCall() && this.minimized;
  }

  remoteLiveCalls(): LiveCallRecord[] {
    return this.liveCalls.filter((c: LiveCallRecord) => !c.here && !c.ending);
  }

  minimize(): void {
    if (!this.hasActiveCall()) return;
    this.minimized = true;
    this.overlayVisible = false;
  }

  restore(): void {
    if (!this.hasActiveCall()) return;
    this.minimized = false;
    this.overlayVisible = true;
  }

  private syncFromMachine(): void {
    this.phase = this.machine.phase;
    this.lines = this.machine.lines.slice();
    this.pendingDecision = this.machine.pending;
    this.activeCard = this.machine.card;
    this.muted = this.machine.muted;
    this.held = this.machine.held;
  }

  private clearTimers(): void {
    if (this.ringTimer !== -1) { clearTimeout(this.ringTimer); this.ringTimer = -1; }
    if (this.elapsedTimer !== -1) { clearInterval(this.elapsedTimer); this.elapsedTimer = -1; }
    if (this.maxDurationTimer !== -1) { clearTimeout(this.maxDurationTimer); this.maxDurationTimer = -1; }
  }

  private stopDictation(): void {
    const run = this.dictation;
    this.dictation = undefined;
    this.listeningSpeech = false;
    this.speechPreview = '';
    run?.cancel();
  }

  async receiveUrgentCallEvent(model: ClientModel, data: Record<string, Object>): Promise<void> {
    const ev = parseUrgentCallWsEvent(data);
    if (!ev) return;
    this.ownerModel = model;
    if (ev.state === 'ringing') {
      if ((this.activeCall && this.activeCall.id === ev.id && this.phase !== 'idle' && this.phase !== 'ended') ||
        this.pendingRingCallId === ev.id) {
        return;
      }
      await this.ringIncoming(model, ev.id);
      return;
    }
    if (this.pendingRingCallId === ev.id) {
      this.ringRequestSeq++;
      this.pendingRingCallId = '';
    }
    if (this.activeCall && this.activeCall.id === ev.id && this.phase === 'ringing') {
      const epoch = this.callEpoch;
      this.clearTimers();
      await nativeVoipCall.reportCallStateChange(ev.id, 'disconnected');
      if (epoch === this.callEpoch) {
        this.resetCallState();
      }
    }
  }

  async receiveLiveCallsEvent(model: ClientModel, data: Record<string, Object>): Promise<void> {
    const ev = parseLiveCallsWsEvent(data);
    if (!ev) return;
    this.ownerModel = model;
    if (ev.end.length > 0) {
      if (this.activeCall && ev.end.includes(this.activeCall.id) && this.hasActiveCall()) {
        await this.hangUp();
      }
      if (shouldEndLocalVoiceCall(ev.end, this.liveCalls)) {
        this.onRemoteEndVoiceCall?.(ev.end);
      }
    }
    await this.refreshLiveCalls(model);
  }

  async refreshLiveCalls(model?: ClientModel): Promise<void> {
    const owner = model || this.ownerModel;
    if (!owner || (!owner.connected && !owner.demo)) return;
    const seq = ++this.liveCallsSeq;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    try {
      const raw = await owner.repo().call('/api/v1/assistant/live-calls', 'GET');
      if (seq !== this.liveCallsSeq || (this.ownerModel && owner !== this.ownerModel) || !owner.owns(generation, scope)) return;
      this.liveCalls = parseLiveCallsList(raw);
    } catch (_) {}
  }

  async endLiveCall(model: ClientModel, callId: string): Promise<boolean> {
    const cleanId = (callId || '').trim();
    if (!cleanId) return false;
    try {
      await model.repo().call('/api/v1/assistant/live-calls/' + encodeURIComponent(cleanId) + '/end', 'POST', {});
      await this.refreshLiveCalls(model);
      return true;
    } catch (_) {
      return false;
    }
  }

  async fetchUrgentCall(model: ClientModel, callId: string): Promise<UrgentCallInfo | undefined> {
    const raw = await model.repo().call('/api/v1/assistant/calls/' + encodeURIComponent(callId), 'GET');
    return parseUrgentCallInfo(raw);
  }

  async reportCallState(
    model: ClientModel,
    callId: string,
    state: UrgentCallReportState,
    seconds?: number,
    outcome?: string,
    transcript?: string
  ): Promise<UrgentCallInfo | undefined> {
    const body = buildUrgentCallStateBody(state, seconds, outcome, transcript);
    const path = '/api/v1/assistant/calls/' + encodeURIComponent(callId) + '/state';
    this.lastReportHttpStatus = 0;
    let lastErr: Error | undefined = undefined;
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        const raw = await model.repo().call(path, 'POST', body);
        return parseUrgentCallInfo(raw);
      } catch (err) {
        lastErr = err as Error;
        if (err instanceof HttpFailure && err.status >= 400 && err.status < 500) {
          this.lastReportHttpStatus = err.status;
          break;
        }
      }
    }
    if (lastErr) this.error = lastErr.message || 'failed';
    return undefined;
  }

  async markSeen(model: ClientModel, callId: string): Promise<void> {
    if (!callId) return;
    await this.reportCallState(model, callId, 'seen');
  }

  async ringIncoming(model: ClientModel, callId: string, prefetched?: UrgentCallInfo): Promise<boolean> {
    this.ownerModel = model;
    this.error = '';
    const ringSeq = ++this.ringRequestSeq;
    this.pendingRingCallId = callId;
    let info = prefetched;
    if (!info) {
      try {
        info = await this.fetchUrgentCall(model, callId);
      } catch (_) {
        if (this.pendingRingCallId === callId && ringSeq === this.ringRequestSeq) {
          this.pendingRingCallId = '';
        }
        return false;
      }
    }
    if (ringSeq !== this.ringRequestSeq) return false;
    this.pendingRingCallId = '';
    if (!info) return false;

    const epoch = ++this.callEpoch;
    this.answeringEpoch = -1;
    this.endingEpoch = -1;
    this.clearTimers();
    this.stopDictation();
    this.activeCall = info;
    this.callMode = 'walkie_talkie';
    this.elapsedSeconds = 0;
    this.minimized = false;
    this.activeReviewId = isReviewUrgentCall(info) ? info.review : '';
    this.activeReviewCallId = isReviewUrgentCall(info) ? info.id : '';

    this.machine.startRinging(info);
    this.attachMatchingDecision(model, info.interaction_id);
    this.syncFromMachine();

    const callerTitle = isReviewUrgentCall(info)
      ? (info.title || tr('weekly_review_call_title'))
      : (info.title ? tr('urgent_call_ring_prefix').replace('{title}', info.title) : tr('urgent_call_default_caller'));
    const nativeResult = await nativeVoipCall.reportIncomingCall(this.abilityContext, info.id, callerTitle);
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || this.phase !== 'ringing') {
      return false;
    }
    this.systemCallUiActive = nativeResult.systemCallUiShown;
    try { UrgentCallCenter.onUrgentCallLifecycle?.(true, callerTitle); } catch (_) {}
    // Always show the in-app overlay so emulator / non-CallUI devices and active app sessions can answer immediately.
    this.overlayVisible = true;

    const ringingId = info.id;
    this.ringTimer = setTimeout(() => {
      if (epoch === this.callEpoch && this.activeCall && this.activeCall.id === ringingId && this.phase === 'ringing') {
        void this.handleMissedTimeout(ringingId, epoch);
      }
    }, URGENT_CALL_RING_TIMEOUT_MS);
    return true;
  }

  private attachMatchingDecision(model: ClientModel, interactionId: string): void {
    if (!interactionId) {
      this.machine.attachCard(undefined);
      return;
    }
    let found: Decision | undefined = model.pendingDecisions.find((d: Decision) => d.id === interactionId);
    if (!found && model.decision && model.decision.id === interactionId) {
      found = model.decision;
    }
    this.machine.attachCard(extractCardInput(found));
  }

  private async handleMissedTimeout(callId: string, expectedEpoch: number): Promise<void> {
    if (expectedEpoch !== this.callEpoch || this.endingEpoch === expectedEpoch) return;
    this.endingEpoch = expectedEpoch;
    const model = this.ownerModel;
    this.clearTimers();
    await nativeVoipCall.reportCallStateChange(callId, 'disconnected');
    if (model) {
      await this.reportCallState(model, callId, 'missed');
    }
    if (expectedEpoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  async answerCall(): Promise<void> {
    const info = this.activeCall;
    const model = this.ownerModel;
    const epoch = this.callEpoch;
    if (!info || !model || this.phase === 'ended' || this.answeringEpoch === epoch || this.endingEpoch === epoch) return;
    this.answeringEpoch = epoch;
    if (this.ringTimer !== -1) { clearTimeout(this.ringTimer); this.ringTimer = -1; }

    this.machine.answer(Date.now());
    this.syncFromMachine();
    this.overlayVisible = true;
    this.minimized = false;

    await nativeVoipCall.reportCallStateChange(info.id, 'active');
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || !this.hasActiveCall()) {
      return;
    }
    const reported = await this.reportCallState(model, info.id, 'answered');
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || !this.hasActiveCall()) {
      return;
    }
    if (!reported && this.lastReportHttpStatus === 409) {
      await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');
      if (epoch === this.callEpoch) {
        this.resetCallState();
      }
      return;
    }

    this.elapsedSeconds = 0;
    this.elapsedTimer = setInterval(() => {
      if (epoch === this.callEpoch && this.machine.answeredAtMs > 0 && this.phase !== 'ended') {
        this.elapsedSeconds = Math.max(0, Math.floor((Date.now() - this.machine.answeredAtMs) / 1000));
      }
    }, 1000);

    if (info.max_seconds > 0) {
      this.maxDurationTimer = setTimeout(() => {
        if (epoch === this.callEpoch && this.activeCall && this.activeCall.id === info.id && this.hasActiveCall()) {
          this.speakPersonaLine(tr('urgent_call_time_up'));
          void this.hangUp();
        }
      }, info.max_seconds * 1000);
    }

    if (isReviewUrgentCall(info) && info.review) {
      this.activeReviewId = info.review;
      this.activeReviewCallId = info.id;
      this.overlayVisible = false;
      this.minimized = true;
      this.onOpenReviewCall?.(info.review, info.id);
      return;
    }

    const startRealtime = this.onStartOutboundRealtime;
    if (info.machine_id && info.conversation_id && startRealtime) {
      this.machine.setThreeTierPolicy(!!info.context_packet);
      const callId = info.id;
      const mode = await launchOutboundCall({
        callId: callId,
        machineId: info.machine_id,
        conversationId: info.conversation_id,
        contextPacket: info.context_packet,
        timeoutMs: info.context_packet?.fallback_after_ms ?? DEFAULT_REALTIME_FALLBACK_MS,
        requestRealtime: (mid: string, sid: string, outbound: OutboundVoiceStartRequest): void => {
          startRealtime(mid, sid, outbound, (seconds: number, transcript: string): void => {
            if (epoch === this.callEpoch && this.activeCall && this.activeCall.id === callId) {
              this.reportCallState(model, callId, 'ended', seconds, '', transcript).catch(() => {});
              this.resetCallState();
            }
          });
        }
      });
      if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== callId || !this.hasActiveCall()) {
        return;
      }
      this.callMode = mode;
      if (mode === 'realtime') {
        this.overlayVisible = false;
        this.minimized = true;
        return;
      }
    }

    const intro = info.context_packet?.opening_line || this.buildIntroduction(info, this.machine.card);
    this.speakPersonaLine(intro);
  }

  async declineCall(): Promise<void> {
    const info = this.activeCall;
    const model = this.ownerModel;
    const epoch = this.callEpoch;
    if (!info || this.endingEpoch === epoch) return;
    this.endingEpoch = epoch;
    this.clearTimers();
    this.stopDictation();
    await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');
    if (model) {
      await this.reportCallState(model, info.id, 'declined');
    }
    if (epoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  setMuted(muted: boolean): void {
    this.machine.setMuted(muted);
    if (muted) this.stopDictation();
    this.syncFromMachine();
    if (this.activeCall) {
      nativeVoipCall.reportAudioEvent(this.activeCall.id, muted, this.speakerOn).catch(() => {});
    }
  }

  setHeld(held: boolean): void {
    this.machine.setHeld(held);
    if (held) {
      this.stopDictation();
      nativeReadAloud.stop().catch(() => {});
    }
    this.syncFromMachine();
    if (this.activeCall) {
      nativeVoipCall.reportCallStateChange(this.activeCall.id, held ? 'holding' : 'active').catch(() => {});
    }
  }

  setSpeaker(speakerOn: boolean): void {
    this.speakerOn = speakerOn;
    if (this.activeCall) {
      nativeVoipCall.reportAudioEvent(this.activeCall.id, this.muted, speakerOn).catch(() => {});
    }
  }

  chooseOption(label: string): void {
    const outcome = this.machine.offerDecision({ kind: 'option', value: label }, true);
    this.syncFromMachine();
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
    }
  }

  decideApproval(allow: boolean): void {
    const outcome = this.machine.offerDecision({ kind: allow ? 'allow' : 'deny', value: '' }, true);
    this.syncFromMachine();
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
    }
  }

  async confirmPending(): Promise<void> {
    const outcome = this.machine.handleReadBack('', true);
    this.syncFromMachine();
    await this.applyTurnOutcome(outcome);
  }

  cancelPending(): void {
    const outcome = this.machine.handleReadBack('', false);
    this.syncFromMachine();
    if (outcome.kind === 'cancelled') {
      this.speakPersonaLine(tr('urgent_call_cancelled_prompt'));
    }
  }

  async submitSpokenOrTyped(text: string): Promise<void> {
    const clean = (text || '').trim();
    if (!clean || !this.hasActiveCall()) return;
    const outcome = this.machine.handleOwnerTurn(clean);
    this.syncFromMachine();
    await this.applyTurnOutcome(outcome);
  }

  private async applyTurnOutcome(outcome: UrgentCallTurnOutcome): Promise<void> {
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
      return;
    }
    if (outcome.kind === 'cancelled') {
      this.speakPersonaLine(tr('urgent_call_cancelled_prompt'));
      return;
    }
    if (outcome.kind === 'resolved' && outcome.resolvedCardId && outcome.resolution) {
      await this.resolveCardOnHub(outcome.resolvedCardId, outcome.resolution);
      this.speakPersonaLine(tr('urgent_call_done_prompt'));
      return;
    }
    if (outcome.kind === 'forward_text' && outcome.forwardedText) {
      await this.forwardWordsToConversation(outcome.forwardedText);
      this.speakPersonaLine(tr('urgent_call_forwarded_prompt'));
      return;
    }
    if (outcome.kind === 'screen_only') {
      this.speakPersonaLine(tr('urgent_call_screen_only_approval'));
      return;
    }
    if (outcome.kind === 'hang_up') {
      this.speakPersonaLine(tr('urgent_call_goodbye_prompt'));
      await this.hangUp();
    }
  }

  async submitCallFeedback(
    model: ClientModel,
    callId: string,
    verdict: CallFeedbackVerdict
  ): Promise<UrgentCallFeedbackResponse | undefined> {
    const cleanId = (callId || '').trim();
    if (!cleanId) return undefined;
    try {
      const raw = await model.repo().call(
        urgentCallFeedbackPath(cleanId),
        'POST',
        buildUrgentCallFeedbackBody(verdict)
      );
      const parsed = parseUrgentCallFeedbackResponse(raw);
      if (parsed) {
        this.feedbackSubmitted = parsed.feedback;
        this.feedbackAutoTightened = !!parsed.auto_tightened;
      }
      return parsed;
    } catch (_) {
      return undefined;
    }
  }

  async undoAutoTighten(
    model: ClientModel,
    entryId: string = '',
    ruleId: string = ''
  ): Promise<UrgentCallSettingsAnswer | undefined> {
    try {
      const raw = await model.repo().call(
        URGENT_CALL_UNDO_TIGHTEN_PATH,
        'POST',
        buildUndoTightenBody(entryId, ruleId)
      );
      return parseUrgentCallSettingsAnswer(raw);
    } catch (_) {
      return undefined;
    }
  }

  private async resolveCardOnHub(cardId: string, resolution: Record<string, Object>): Promise<void> {
    const model = this.ownerModel;
    if (!model) return;
    try {
      await model.repo().call('/api/v1/interactions/' + encodeURIComponent(cardId) + '/resolve', 'POST', resolution);
      model.refreshDecisions().catch(() => {});
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 410) {
        model.refreshDecisions().catch(() => {});
      }
    }
  }

  private async forwardWordsToConversation(text: string): Promise<void> {
    const model = this.ownerModel;
    const info = this.activeCall;
    if (!model || !info || !info.machine_id || !info.conversation_id) return;
    try {
      const path = '/api/v1/sessions/' + encodeURIComponent(info.machine_id) + '/' + encodeURIComponent(info.conversation_id) + '/messages';
      await model.repo().call(path, 'POST', Wire.payload(['text'], [text]));
    } catch (_) {}
  }

  startListeningTurn(): void {
    if (!this.hasActiveCall() || this.muted || this.held || this.listeningSpeech) return;
    const context = this.abilityContext;
    if (!context) {
      this.tapOnly = true;
      return;
    }
    this.stopDictation();
    const callId = this.activeCall?.id || 'urgent';
    const locale = this.ownerModel?.language === 'default' || !this.ownerModel?.language
      ? i18n.getSystemLanguage()
      : this.ownerModel.language;
    const listener: DictationListener = {
      listening: (): void => {
        this.listeningSpeech = true;
        this.tapOnly = false;
      },
      preview: (text: string): void => {
        this.speechPreview = text;
      },
      completed: (text: string): void => {
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
        void this.submitSpokenOrTyped(text);
      },
      failed: (_key: string): void => {
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
        this.tapOnly = true;
      },
      cancelled: (): void => {
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
      }
    };
    const run = new NativeDictation(listener, 'urgent:' + callId);
    this.dictation = run;
    this.listeningSpeech = true;
    run.start(context, locale).catch(() => {
      this.listeningSpeech = false;
      this.tapOnly = true;
    });
  }

  stopListeningTurn(): void {
    if (!this.dictation) {
      this.listeningSpeech = false;
      return;
    }
    this.dictation.finish();
  }

  private speakPersonaLine(text: string): void {
    const clean = (text || '').trim();
    if (!clean) return;
    const seq = ++this.speechSequence;
    const callId = this.activeCall?.id || '';
    this.machine.beginSpeaking(clean);
    this.syncFromMachine();
    const finish = (): void => {
      if (seq === this.speechSequence && this.activeCall && this.activeCall.id === callId && this.phase !== 'ended') {
        this.machine.finishSpeaking();
        this.syncFromMachine();
      }
    };
    if (this.held) {
      finish();
      return;
    }
    const context = this.abilityContext;
    const locale = this.ownerModel?.language === 'default' ? undefined : this.ownerModel?.language;
    nativeReadAloud.speak(context, clean, tr('urgent_call_badge'), 'urgent-call-' + String(this.lines.length), locale)
      .then(() => { finish(); })
      .catch(() => { finish(); });
  }

  private buildIntroduction(info: UrgentCallInfo, card: UrgentCallCardInput | undefined): string {
    const parts: string[] = [];
    parts.push(tr('urgent_call_intro_title').replace('{title}', info.title || tr('urgent_call_default_caller')));
    const detail = info.happening || info.body;
    if (detail) parts.push(detail);
    if (card) {
      if (card.kind === 'question' && card.question) {
        parts.push(card.question);
      } else if (card.kind === 'permission' || card.kind === 'plan') {
        if (card.summary) parts.push(card.summary);
        parts.push(tr('urgent_call_intro_approve_hint'));
      }
    } else {
      parts.push(tr('urgent_call_intro_open_prompt'));
    }
    return parts.join(' ');
  }

  async hangUp(): Promise<void> {
    const info = this.activeCall;
    const model = this.ownerModel;
    const epoch = this.callEpoch;
    if (!info) {
      this.resetCallState();
      return;
    }
    if (this.endingEpoch === epoch) return;
    this.endingEpoch = epoch;
    const wasRinging = this.phase === 'ringing';
    this.clearTimers();
    this.stopDictation();
    nativeReadAloud.stop().catch(() => {});
    await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');

    if (model) {
      if (wasRinging) {
        await this.reportCallState(model, info.id, 'declined');
      } else {
        const reportBody = this.machine.end(Date.now(), tr('voice_you'));
        const seconds = typeof reportBody['seconds'] === 'number' ? (reportBody['seconds'] as number) : 0;
        const outcome = typeof reportBody['outcome'] === 'string' ? (reportBody['outcome'] as string) : '';
        const transcript = typeof reportBody['transcript'] === 'string' ? (reportBody['transcript'] as string) : '';
        await this.reportCallState(model, info.id, 'ended', seconds, outcome, transcript);
      }
    }
    if (epoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  private resetCallState(): void {
    const wasActive = !!this.activeCall;
    this.callEpoch++;
    this.answeringEpoch = -1;
    this.endingEpoch = -1;
    this.clearTimers();
    this.stopDictation();
    this.activeCall = undefined;
    this.phase = 'idle';
    this.callMode = 'walkie_talkie';
    this.overlayVisible = false;
    this.minimized = false;
    this.lines = [];
    this.pendingDecision = undefined;
    this.activeCard = undefined;
    this.muted = false;
    this.held = false;
    this.elapsedSeconds = 0;
    this.systemCallUiActive = false;
    this.activeReviewId = '';
    this.activeReviewCallId = '';
    if (wasActive) {
      try { UrgentCallCenter.onUrgentCallLifecycle?.(false); } catch (_) {}
    }
  }
}

export const urgentCallCenter: UrgentCallCenter = new UrgentCallCenter();

import { requestHome } from '../core/RequestSource';
import type { DemoRepository } from './DemoRepository';
import { DELEGATED_KEPT_MAX, buildOwnerApprovalReplyBody, decodeInteractionDecision, extractOwnerApprovalPhrase, firstBlockingDecision, interactionCanSubmit, interactionCanUseOwnerApprovalPhrase, interactionRawData, interactionResolution, isPersonaAskUserQuestion, parseDelegatedQuestions, parseResolutionInfo, reanswerErrorKey } from './InteractionDecision';
import type { DelegatedAnswer, DelegatedQuestion } from '../core/DelegateDecisions';
import { answeredViaToWire, parseAnsweredVia } from '../core/SupervisionFleet';
import { type AgentAttentionCard, agentAttentionCards } from './AgentAttention';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import { type HubRepository, segment } from './HubRepository';
import { Wire, ResourceRow, Decision } from './Wire';
import { tr } from '../design/Strings';
import type { TranscriptModel } from './TranscriptModel';
import type { EffectiveSessionCapabilities } from '../core/Domain';
import type { QuestionReadsSnapshot } from '../core/QuestionReads';
import type { ClientModel } from './ClientModel';

export interface ClientInteractionHost {
  cachedSessionByMachineSession: (machine: string, sid: string) => ResourceRow | undefined;
  conversationBySession: (sid: string, machine: string) => ResourceRow | undefined;
  capabilities: (row?: ResourceRow) => EffectiveSessionCapabilities;
  repository: () => HubRepository | undefined;
  attentionReadRevision: () => number;
  setAttentionReadRevision: (value: number) => void;
  setAttentionCards: (value: AgentAttentionCard[]) => void;
  setAttentionOwner: (value: string) => void;
  setRawPendingInteractions: (value: Record<string, Object>[]) => void;
  setRawPendingInteractionsLoaded: (value: boolean) => void;
  refreshMainBackgroundProjection: () => void;
  notifyStatusHooks: () => void;
  decisionRefreshSequence: () => number;
  setDecisionRefreshSequence: (value: number) => void;
  pendingDecisionTarget: () => string;
  setPendingDecisionTarget: (value: string) => void;
  setDecisionReadyTarget: (value: string) => void;
  transcript: () => TranscriptModel | undefined;
  publishMessages: () => void;
  failure: (error: Error) => void;
  queueRefresh: (background?: boolean) => void;
  demoRepository: () => DemoRepository | undefined;
  refreshDemo: () => void;
}

export class ClientInteractionController {
  private readonly model: ClientModel;
  private readonly host: ClientInteractionHost;
  private delegatedScope: string = '';
  private delegatedAnswersList: DelegatedAnswer[] = [];
  private reansweredAnswers: Map<string, Record<string, string>> = new Map();

  constructor(model: ClientModel, host: ClientInteractionHost) {
    this.model = model;
    this.host = host;
  }

  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get attentionReadRevision(): number { return this.host.attentionReadRevision(); }
  private set attentionReadRevision(value: number) { this.host.setAttentionReadRevision(value); }
  private set attentionCards(value: AgentAttentionCard[]) { this.host.setAttentionCards(value); }
  private set attentionOwner(value: string) { this.host.setAttentionOwner(value); }
  private set rawPendingInteractions(value: Record<string, Object>[]) { this.host.setRawPendingInteractions(value); }
  private set rawPendingInteractionsLoaded(value: boolean) { this.host.setRawPendingInteractionsLoaded(value); }
  private get decisionRefreshSequence(): number { return this.host.decisionRefreshSequence(); }
  private set decisionRefreshSequence(value: number) { this.host.setDecisionRefreshSequence(value); }
  private get pendingDecisionTarget(): string { return this.host.pendingDecisionTarget(); }
  private set pendingDecisionTarget(value: string) { this.host.setPendingDecisionTarget(value); }
  private set decisionReadyTarget(value: string) { this.host.setDecisionReadyTarget(value); }
  private get transcript(): TranscriptModel | undefined { return this.host.transcript(); }
  private get demoRepository(): DemoRepository | undefined { return this.host.demoRepository(); }

  private ownsAnswer(answer: DelegatedAnswer): boolean {
    return (!answer.group || answer.group === this.model.profile.id) &&
      (!answer.manager || answer.manager === (this.model.profile.manager || this.model.rosterDefaultId));
  }

  delegatedForSelected(): DelegatedAnswer[] {
    if (!this.model.isChat() || this.delegatedScope !== this.model.scope()) return [];
    const machine = this.model.selected.machine;
    const session = this.model.selected.session || this.model.selected.id;
    const _rev = this.model.delegatedRevision;
    void _rev;
    return this.delegatedAnswersList.filter((item: DelegatedAnswer): boolean =>
      item.machineId === machine && item.sessionId === session && this.ownsAnswer(item)
    );
  }

  reansweredFor(uid: string): Record<string, string> | undefined {
    const _rev = this.model.delegatedRevision;
    void _rev;
    return this.delegatedScope === this.model.scope() ? this.reansweredAnswers.get(uid) : undefined;
  }

  dropDelegated(uid: string): void {
    if (this.delegatedScope !== this.model.scope()) return;
    const next = this.delegatedAnswersList.filter((item: DelegatedAnswer): boolean => item.id !== uid);
    if (next.length !== this.delegatedAnswersList.length) {
      this.delegatedAnswersList = next;
      this.model.delegatedRevision++;
    }
  }

  clearDelegatedState(): void {
    this.delegatedScope = this.model.scope();
    this.delegatedAnswersList = [];
    this.reansweredAnswers.clear();
    this.model.delegatedRevision++;
  }

  keepDelegatedAnswer(decision: Decision, answeredBy: string, reason: string, answers: Record<string, string>): void {
    if (decision.kind !== 'question' || answeredBy !== 'assistant') return;
    const raw = interactionRawData(decision);
    const activeManager = this.model.profile.manager || this.model.rosterDefaultId;
    const manager = Wire.text(raw, 'manager') || activeManager;
    if (manager !== activeManager) return;
    if (this.delegatedScope !== this.model.scope()) this.clearDelegatedState();
    const group = this.model.profile.id;
    const uid = group ? group + '|' + decision.id : decision.id;
    if (this.delegatedAnswersList.some((item: DelegatedAnswer): boolean => item.id === uid)) return;
    const questions: DelegatedQuestion[] = parseDelegatedQuestions(raw);
    const entry: DelegatedAnswer = {
      id: uid,
      interactionId: decision.id,
      group,
      machineId: decision.machine,
      sessionId: decision.session,
      manager,
      questions,
      answers,
      reason,
      at: Date.now(),
      reanswerable: questions.length > 0,
      rawInteraction: raw
    };
    const next = this.delegatedAnswersList.concat([entry]);
    if (next.length > DELEGATED_KEPT_MAX) {
      next.splice(0, next.length - DELEGATED_KEPT_MAX);
    }
    this.delegatedAnswersList = next;
    this.model.delegatedRevision++;
  }

  noteReanswered(uidOrId: string, answers: Record<string, string>): void {
    const keys = Object.keys(answers);
    if (!uidOrId || keys.length === 0) return;
    if (this.delegatedScope !== this.model.scope()) this.clearDelegatedState();
    const candidates: string[] = [uidOrId];
    if (this.model.profile.id && !uidOrId.includes('|')) {
      candidates.push(this.model.profile.id + '|' + uidOrId);
    }
    for (const targetUid of candidates) {
      const existing = this.reansweredAnswers.get(targetUid) || {};
      const merged: Record<string, string> = {};
      for (const k of Object.keys(existing)) merged[k] = existing[k];
      for (const k of keys) merged[k] = answers[k];
      this.reansweredAnswers.set(targetUid, merged);
    }
    this.model.delegatedRevision++;
  }

  canChangeDelegatedAnswer(answer: DelegatedAnswer): boolean {
    if (!this.ownsAnswer(answer)) return false;
    if (!this.model.connected && !this.model.demo) return false;
    const machine = answer.machineId;
    const sid = answer.sessionId;
    const row = this.host.cachedSessionByMachineSession(machine, sid) ||
      this.host.conversationBySession(sid, machine);
    if (!row) {
      return this.model.isChat() && this.model.selected.machine === machine && (this.model.selected.session || this.model.selected.id) === sid && this.model.canCompose();
    }
    return this.host.capabilities(row).canSend;
  }

  async reanswerDelegated(answer: DelegatedAnswer, changedAnswers: Record<string, string>): Promise<string> {
    if (Object.keys(changedAnswers).length === 0) return tr('delegate_error_no_answer');
    if (!this.ownsAnswer(answer)) return tr('delegate_error_offline');
    if ((!this.model.connected && !this.model.demo) || !this.repository) return tr('delegate_error_offline');
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.repository;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    try {
      await repo.reanswer(answer.interactionId, changedAnswers, answer.manager, current);
      if (!current()) return tr('delegate_error_offline');
      this.model.noteReanswered(answer.id, changedAnswers);
      return '';
    } catch (error) {
      if (!current()) return tr('delegate_error_offline');
      if (error instanceof HttpFailure) {
        const key = reanswerErrorKey(error.status, error.code, error.userMessage);
        const translated = tr(key);
        return translated !== key ? translated : (error.userMessage || tr('delegate_error_failed'));
      }
      return tr('delegate_error_failed');
    }
  }
  async readInteractionSnapshot(): Promise<Record<string, Object>[]> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), revision = ++this.attentionReadRevision;
    const owner = this.repository;
    try {
      const values = await this.model.repo().decisions();
      if (revision === this.attentionReadRevision && owner === this.repository && this.model.owns(generation, scope)) {
        this.attentionCards = agentAttentionCards(values, this.model.profile.manager);
        this.attentionOwner = JSON.stringify([generation, scope]);
        this.rawPendingInteractions = values.slice();
        this.rawPendingInteractionsLoaded = true;
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
        this.host.notifyStatusHooks();
        return values;
      }
      return [];
    } catch (error) {
      if (revision === this.attentionReadRevision && owner === this.repository && this.model.owns(generation, scope)) {
        this.rawPendingInteractionsLoaded = false;
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
      }
      throw error as Error;
    }
  }
  // A folded request is displayed under the parent but must be sent to the child.
  private requestAtHome(row: ResourceRow, machine: string, session: string, data: Record<string, Object>): boolean {
    const selected = row.session || row.id;
    if (machine === row.machine && session === selected) return true;
    const home = requestHome(data, this.model.features.includes('sessions_side_fold'));
    return home.machine === row.machine && home.session === selected;
  }

  replacePendingDecisions(interactions: Record<string, Object>[], row: ResourceRow, target: string,
    generation: number, scope: string, sequence: number): void {
    if (!this.model.owns(generation, scope) || this.model.target() !== target || sequence !== this.decisionRefreshSequence) return;
    const next: Decision[] = [], seen = new Set<string>(), previous = this.model.pendingDecisions;
    for (const data of interactions) {
      const nested = Wire.object(data, 'interaction');
      const machine = Wire.text(data, 'machine_id', Wire.text(nested, 'machine_id'));
      const sessionId = Wire.text(data, 'session_id', Wire.text(nested, 'session_id'));
      const manager = Wire.text(data, 'manager') || Wire.text(data, 'manager_id') || Wire.text(nested, 'manager') || Wire.text(nested, 'manager_id');
      if (!this.requestAtHome(row, machine, sessionId, data) || manager && manager !== (this.model.profile.manager || this.model.rosterDefaultId)) continue;
      let request = this.decodeDecision(data);
      request.machine = machine; request.session = sessionId;
      if (!request.id || seen.has(request.id)) continue;
      seen.add(request.id);
      const old = previous.find((item: Decision): boolean => item.id === request.id);
      if (old && old.revision === request.revision && old.raw === request.raw) {
        if (old.status === 'resolved' && request.status === 'open' || old.status === 'pending' && request.status === 'open') {
          request = old;
        } else {
          old.status = request.status;
          request = old;
        }
      }
      next.push(request);
    }
    this.pendingDecisionTarget = target;
    this.model.pendingDecisions = next;
    this.model.personaQuestions = next.filter((request: Decision): boolean => isPersonaAskUserQuestion(request, this.model.selected.kind));
    this.model.decision = firstBlockingDecision(next, this.model.selected.kind);
    this.decisionReadyTarget = target;
    this.model.pendingSignalsRev++;
    this.host.refreshMainBackgroundProjection();
    if (this.transcript?.liveActive || this.transcript?.liveThinking) this.host.publishMessages();
  }
  async refreshDecisions(): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target(), row = this.model.selected;
    const sequence = ++this.decisionRefreshSequence, owner = this.repository;
    const pending = this.readInteractionSnapshot();
    const revision = this.attentionReadRevision;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === owner &&
      this.model.target() === target && sequence === this.decisionRefreshSequence && revision === this.attentionReadRevision;
    try {
      const interactions = await pending;
      if (current()) this.replacePendingDecisions(interactions, row, target, generation, scope, sequence);
    } catch (error) {
      if (!current()) return;
      this.host.failure(error as Error);
      throw error as Error;
    }
  }

  questionReadsFor(row: ResourceRow = this.model.selected): QuestionReadsSnapshot {
    const _rev = this.model.questionReadsRevision;
    void _rev;
    const mid = row.machine;
    const sid = row.session || row.id;
    return this.model.questionReadsBook.snapshot(mid, sid);
  }

  private async questionRead(repo: HubRepository, generation: number, scope: string, path: string, method: string,
    body?: Record<string, Object>): Promise<Record<string, Object>> {
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    if (!current()) throw new Error('request_updated');
    try {
      const reply = await repo.call(path, method, body || {}, '', current);
      if (current()) return reply;
    } catch (error) {
      if (current()) throw error as Error;
    }
    // Do not let an old 404 put the new owner's read book into local-only mode.
    throw new Error('request_updated');
  }

  async loadQuestionReads(row: ResourceRow = this.model.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !this.model.connected || !this.repository) return;
    const repo = this.repository, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const transport = (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
      this.questionRead(repo, generation, scope, path, method, body);
    await this.model.questionReadsBook.load(mid, sid, transport, Date.now());
    if (this.model.owns(generation, scope) && this.repository === repo) {
      this.model.questionReadsRevision++;
    }
  }

  async markQuestionAnswersRead(keys: readonly string[], row: ResourceRow = this.model.selected): Promise<void> {
    const mid = row.machine;
    const sid = row.session || row.id;
    if (!mid || !sid || !keys.length) return;
    const repo = this.repository, generation = this.model.connectionGeneration(), scope = this.model.scope();
    const transport = repo && this.model.connected
      ? (path: string, method: string, body?: Record<string, Object>): Promise<Record<string, Object>> =>
          this.questionRead(repo, generation, scope, path, method, body)
      : undefined;
    const changed = await this.model.questionReadsBook.markRead(mid, sid, keys, transport, Date.now());
    if (changed && this.repository === repo && this.model.owns(generation, scope)) {
      this.model.questionReadsRevision++;
    }
  }
  private decodeDecision(data: Record<string, Object>): Decision {
    const decision = decodeInteractionDecision(data);
    const nested = Wire.object(data, 'interaction');
    if (!decision.revision) decision.revision = Wire.text(data, 'revision', Wire.text(nested, 'revision'));
    decision.machine = Wire.text(data, 'machine_id', decision.machine);
    decision.session = Wire.text(data, 'session_id', decision.session);
    if (this.model.operationBlocked('/api/v1/interactions/' + segment(decision.id) + '/resolve')) decision.status = 'unknown';
    return decision;
  }
  async sendOwnerApprovalPhrase(decision: Decision, admit?: () => boolean, ackHardBlocks: boolean = false): Promise<boolean> {
    if (admit && !admit()) return false;
    if (!this.model.connected || !interactionCanSubmit(decision)) return false;
    const rawData = interactionRawData(decision);
    const phrase = extractOwnerApprovalPhrase(rawData);
    if (!interactionCanUseOwnerApprovalPhrase(decision, '', undefined, '', ackHardBlocks)) {
      this.model.error = 'request_updated';
      return false;
    }
    const machine = decision.machine || Wire.text(rawData, 'machine_id') || this.model.selected.machine;
    const session = decision.session || Wire.text(rawData, 'session_id') ||
      (this.model.selected.kind === 'session' ? (this.model.selected.session || this.model.selected.id) : '');
    if (!phrase || !machine || !session) {
      this.model.error = 'request_updated';
      return false;
    }
    const canApproveTarget = (): boolean => {
      if (!this.model.connected || this.model.viewerRole === 'answer_only') return false;
      const targetSession = this.model.sessions.find((item: ResourceRow): boolean =>
        item.machine === machine && (item.session || item.id) === session
      );
      if (targetSession) return this.host.capabilities(targetSession).canApprove;
      const selectedTargetMatches = this.model.selected.kind === 'session' &&
        this.model.selected.machine === machine &&
        (this.model.selected.session || this.model.selected.id) === session;
      return selectedTargetMatches ? this.model.canApprove() : true;
    };
    if (!canApproveTarget()) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const id = decision.id, raw = decision.raw, revision = decision.revision;
    const matches = (item: Decision): boolean => item.id === id && item.raw === raw && item.revision === revision;
    const dispatch = (): boolean => this.model.owns(generation, scope) && this.repository === repo &&
      decision.status === 'pending' && matches(decision) && canApproveTarget() && (!admit || admit());
    this.model.error = '';
    let opId: string;
    try { opId = util.generateRandomUUID().toLowerCase(); }
    catch (error) { this.host.failure(error as Error); return false; }
    const replyBody = buildOwnerApprovalReplyBody(decision.id, Wire.text(rawData, 'created_at'), phrase, opId);
    decision.status = 'pending';
    try {
      const reply = await repo.replyOwnerApproval(machine, session, replyBody, opId, dispatch);
      if (!this.model.owns(generation, scope) || this.repository !== repo) return false;
      if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== id) {
        throw new HttpFailure(502, 'owner_approval_unconfirmed');
      }
      if (matches(decision)) decision.status = 'resolved';
      this.model.pendingDecisions = this.model.pendingDecisions.filter((item: Decision): boolean => !matches(item));
      if (this.model.decision && matches(this.model.decision)) this.model.decision = undefined;
      this.host.queueRefresh();
      return true;
    } catch (error) {
      if (!this.model.owns(generation, scope) || this.repository !== repo || !matches(decision)) return false;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : 'open';
      this.host.failure(error as Error);
      return false;
    }
  }

  /** Asks about an assistant-owned approval without answering it (`POST /api/v1/interactions/{id}/clarify`,
   *  `can_clarify`). `clientMsgId` stays the same for a retry of the same words. Throws when it was not delivered. */
  async askAboutApproval(decision: Decision, text: string, clientMsgId: string): Promise<void> {
    const length = Array.from(text.trim()).length; // core/ApprovalQuestion.ts approvalQuestionReady
    if (!this.model.connected || length === 0 || length > 1000) throw new Error('request_updated');
    const createdAt = Wire.text(interactionRawData(decision), 'created_at');
    const headers: Record<string, string> | undefined = createdAt ? { 'X-Persona-Interaction-Created-At': createdAt } : undefined;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    try {
      await repo.call('/api/v1/interactions/' + encodeURIComponent(decision.id) + '/clarify', 'POST',
        Wire.payload(['text', 'client_msg_id'], [text, clientMsgId]), clientMsgId, current, false, undefined, false, undefined, headers);
    } catch (error) {
      if (current()) throw error as Error;
    }
    if (!current()) throw new Error('request_updated');
  }
  async answer(option: string, values: Record<string, Object>, expected?: Decision, admit?: () => boolean, fromCard: boolean = false): Promise<void> {
    if (admit && !admit()) return;
    if (!this.model.canApprove()) return;
    const row = this.model.selected, target = this.model.target();
    let decision = expected ? this.model.pendingDecisions.find((item: Decision): boolean => item.id === expected.id && item.raw === expected.raw) : this.model.decision;
    if (!decision && expected && !this.pendingDecisionTarget && this.model.pendingDecisions.length === 0 && this.model.decision === expected) decision = expected;
    if (!decision || expected && (expected.id !== decision.id || expected.raw !== decision.raw || expected.machine !== decision.machine || expected.session !== decision.session)) { this.model.error = 'request_updated'; return; }
    const session = row.session || row.id;
    let envelope: Record<string, Object> = {};
    if (this.pendingDecisionTarget && (decision.machine !== row.machine || decision.session !== session)) {
      // Folding metadata can be on the envelope rather than inside `interaction`.
      try { envelope = Wire.parse(decision.raw); }
      catch (_) { this.model.error = 'request_updated'; return; }
    }
    if (this.pendingDecisionTarget && (this.pendingDecisionTarget !== target || !this.model.pendingDecisions.some((item: Decision): boolean => item === decision) ||
      !this.requestAtHome(row, decision.machine, decision.session, envelope) || row.manager && row.manager !== (this.model.profile.manager || this.model.rosterDefaultId))) {
      this.model.error = 'request_updated'; return;
    }
    if (!interactionCanSubmit(decision)) return;
    this.model.error = '';
    const personaQuestion = isPersonaAskUserQuestion(decision, row.kind);
    const request = new Decision();
    request.id = decision.id; request.raw = decision.raw; request.kind = decision.kind; request.revision = decision.revision;
    request.machine = decision.machine; request.session = decision.session; request.prompt = decision.prompt;
    request.options = decision.options.slice(); request.fields = decision.fields.slice(); request.status = decision.status;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const current = (): boolean => this.model.owns(generation, scope) && this.model.target() === target && this.repository === repo &&
      (this.pendingDecisionTarget === target ? this.model.pendingDecisions.some((item: Decision): boolean => item === decision) :
        !this.pendingDecisionTarget && this.model.pendingDecisions.length === 0 && this.model.decision === decision);
    const ownedDecision = decision, previousState = this.model.operationState; let retiredBeforeSend = false;
    const dispatch = (): boolean => {
      const allowed = current() && ownedDecision.status === 'pending' && ownedDecision.raw === request.raw &&
        (!this.pendingDecisionTarget || this.requestAtHome(this.model.selected, request.machine, request.session, envelope)) &&
        this.model.canApprove() && (!admit || admit());
      if (!allowed) retiredBeforeSend = true;
      return allowed;
    };
    if (option === 'owner_reply') {
      const rawData = interactionRawData(decision);
      const phrase = extractOwnerApprovalPhrase(rawData);
      const requestedPhrase = Wire.text(values, 'phrase');
      const targetMachine = decision.machine || Wire.text(rawData, 'machine_id') || row.machine;
      const targetSession = decision.session || Wire.text(rawData, 'session_id') || session;
      const selectedSender = typeof values['selected_sender'] === 'string' ? (values['selected_sender'] as string) : '';
      const editedText = typeof values['edited_text'] === 'string' ? (values['edited_text'] as string) : undefined;
      const denyReason = Wire.text(values, 'message') || Wire.text(values, 'feedback');
      const ackHardBlocks = values['ack_hard_blocks'] === true;
      if (!phrase || !interactionCanUseOwnerApprovalPhrase(decision, selectedSender, editedText, denyReason, ackHardBlocks) ||
        (requestedPhrase && requestedPhrase !== phrase) || !targetMachine || !targetSession) {
        this.model.error = 'request_updated';
        return;
      }
      let opId: string;
      try { opId = util.generateRandomUUID().toLowerCase(); }
      catch (error) { this.host.failure(error as Error); return; }
      const createdAt = Wire.text(rawData, 'created_at');
      const replyBody = buildOwnerApprovalReplyBody(decision.id, createdAt, phrase, opId);
      decision.status = 'pending';
      this.model.operationState = 'pending';
      try {
        const reply = await repo.replyOwnerApproval(targetMachine, targetSession, replyBody, opId, dispatch);
        if (!current()) return;
        if (reply['approval_reply'] !== true || Wire.text(reply, 'interaction_id') !== decision.id) {
          throw new HttpFailure(502, 'owner_approval_unconfirmed');
        }
      } catch (error) {
        if (!current()) return;
        if (retiredBeforeSend) {
          if (decision.status === 'pending' && decision.raw === request.raw) {
            decision.status = 'open';
            if (this.model.operationState === 'pending') this.model.operationState = previousState;
          }
          return;
        }
        const gone = error instanceof HttpFailure && error.status === 410;
        decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
        this.model.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
        this.host.failure(error as Error);
        if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.model.loadChat(row);
        return;
      }
      if (!current()) return;
      decision.status = 'resolved';
      this.model.operationState = 'done';
      if (this.model.demo && this.demoRepository === repo) this.host.refreshDemo();
      try { await this.model.loadChat(row); } catch (error) { if (this.model.owns(generation, scope) && this.repository === repo && this.model.target() === target) this.host.failure(error as Error); }
      return;
    }
    let submittedResolution: Record<string, Object> | undefined = undefined;
    try { submittedResolution = interactionResolution(request, option, values); } catch (_) {}
    decision.status = 'pending';
    if (!personaQuestion) this.model.operationState = 'pending';
    let resolveResult: Record<string, Object> = {};
    try {
      resolveResult = await repo.resolve(request, option, values, util.generateRandomUUID(), dispatch, fromCard);
    } catch (error) {
      if (!current()) return;
      if (retiredBeforeSend) {
        if (decision.status === 'pending' && decision.raw === request.raw) {
          decision.status = 'open';
          if (!personaQuestion && this.model.operationState === 'pending') this.model.operationState = previousState;
        }
        return;
      }
      const gone = error instanceof HttpFailure && error.status === 410;
      decision.status = error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && error.resultUnknown ? 'unknown' : gone ? 'cancelled' : 'open';
      if (!personaQuestion) this.model.operationState = ['pending', 'unknown'].includes(decision.status) ? decision.status : 'failed';
      this.host.failure(error as Error);
      if (error instanceof HttpFailure && (error.status === 409 || error.status === 410)) await this.model.loadChat(row);
      return;
    }
    if (!current()) return;
    if (resolveResult['already'] === true && decision.kind === 'question') {
      const resInfo = parseResolutionInfo(resolveResult);
      if (resInfo.answered_by === 'assistant') {
        this.keepDelegatedAnswer(decision, resInfo.answered_by, resInfo.reason, resInfo.answers);
      }
    }
    const serverResolution = Wire.object(resolveResult, 'resolution');
    const authoritativeResolution = resolveResult['already'] === true && Object.keys(serverResolution).length > 0
      ? serverResolution
      : submittedResolution;
    if (authoritativeResolution) {
      decision.resolution = authoritativeResolution;
      if (expected && expected !== decision) expected.resolution = authoritativeResolution;
    }
    const viaWire = answeredViaToWire(parseAnsweredVia(resolveResult['answered_via']));
    if (viaWire) {
      const parsedRaw = Wire.parse(decision.raw);
      parsedRaw['answered_via'] = viaWire;
      try { decision.raw = JSON.stringify(parsedRaw); } catch (_) { /* Keep the acknowledged decision. */ }
      if (expected && expected !== decision) expected.raw = decision.raw;
    }
    decision.status = 'resolved';
    if (expected && expected !== decision) expected.status = 'resolved';
    if (!personaQuestion) this.model.operationState = 'done';
    if (this.model.demo && this.demoRepository === repo) this.host.refreshDemo();
    // A refresh failure cannot turn an acknowledged approval into another sendable decision.
    try { await this.model.loadChat(row); } catch (error) { if (this.model.owns(generation, scope) && this.repository === repo && this.model.target() === target) this.host.failure(error as Error); }
  }
}

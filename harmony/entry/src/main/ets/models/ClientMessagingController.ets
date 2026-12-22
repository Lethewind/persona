import { HUB_DICTATION_PATH, isHubDictationAvailable } from '../core/HubDictationWire';
import type { HubDictationSocket } from '../core/HubDictationSession';
import { ChatSendFeedback } from '../core/ChatSendFeedback';
import { utf8Bytes } from '../core/TranscriptCache';
import { ChatDraftStore, ChatDraft, ChatOutboxEntry, draftForwardRows } from './ChatDraftStore';
import { ChatAttachments } from './ChatAttachments';
import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { type HubTransport, HttpFailure } from '../platform/HubTransport';
import type { LocalStore } from '../platform/LocalStore';
import { type HubRepository, segment } from './HubRepository';
import { OwnSendsBook, restorableTextForOwnSend } from '../core/WithdrawnMessages';
import type { WithdrawnPendingRef } from '../core/WithdrawnMessages';
import { Wire, type ResourceRow, type ChatMessage, HeldAgentMessage } from './Wire';
import { tr } from '../design/Strings';
import type { MutationRecord } from './MutationStore';
import { isAgentInput } from '../core/AgentEvents';
import type { EffectiveSessionCapabilities, TranscriptItem } from '../core/Domain';
import {
  type OfflineOutboxQueue,
  canAutoSendOfflineItem,
  canManualSendOfflineItem
} from '../core/OfflineOutboxQueue';
import type { OfflineOutboxItem } from '../core/OfflineOutboxQueue';
import type { ClientModel } from './ClientModel';

export interface ClientMessagingHost {
  sendFeedbackRevision: () => number;
  setSendFeedbackRevision: (value: number) => void;
  sendAttempts: () => Map<string, ChatSendFeedback>;
  renderedMessages: () => ChatMessage[];
  feedbackTimer: () => number;
  setFeedbackTimer: (value: number) => void;
  sessionRow: (row?: ResourceRow) => ResourceRow;
  local: () => LocalStore;
  draftTimer: () => number;
  setDraftTimer: (value: number) => void;
  repository: () => HubRepository | undefined;
  localMessages: () => ChatOutboxEntry[];
  setLocalMessages: (value: ChatOutboxEntry[]) => void;
  activeMessages: () => Set<string>;
  reconcileMessageCopies: () => void;
  echoedMessageIdsLower: () => Set<string>;
  activeWithdrawnQueuedIds: () => Set<string>;
  revisionItems: () => TranscriptItem[];
  cancelDraftTimer: () => void;
  publishMessages: () => void;
  context: () => common.UIAbilityContext | undefined;
  allowsAssistantHeld: (row: ResourceRow, sourceData?: Record<string, Object>) => boolean;
  heldChanged: (scope: string) => void;
  heldSourceRow: (row?: ResourceRow) => ResourceRow;
  queueRefresh: (background?: boolean) => void;
  failure: (error: Error) => void;
  offlineOutbox: () => OfflineOutboxQueue;
  capabilities: (row?: ResourceRow) => EffectiveSessionCapabilities;
  appendContextEntries: (existingJson: string, additionJson: string) => string;
}

// Views sharing a LocalStore serialize whole-book writes, without retaining another view's images.
class OwnSendsLane {
  tail: Promise<void> = Promise.resolve();
  version: number = 0;
  readonly pairing: number;
  constructor(pairing: number) { this.pairing = pairing; }
}

interface OwnSendsCommitPlan {
  publish: () => void;
  extraValues?: Map<string, string>;
  expected?: Map<string, string>;
  commitAdmit?: () => boolean;
  onLoadingRollback?: () => void;
}

interface DeferredWithdrawnRestore {
  scope: string;
  target: string;
  rawItems: TranscriptItem[];
  withdrawnIds: string[];
}

export class ClientMessagingController {
  private readonly model: ClientModel;
  private readonly host: ClientMessagingHost;
  private static readonly ownSendsLanes: WeakMap<LocalStore, Map<string, OwnSendsLane>> = new WeakMap();
  private ownSendsLane?: OwnSendsLane;
  private ownSendsVersion: number = -1;
  private ownSends: OwnSendsBook = new OwnSendsBook();
  private feedbackDeadline: number = 0;
  private drainingRepository: HubRepository | undefined;
  private offlineOperation: number = 0;
  private readonly stagingDrafts: Set<string> = new Set<string>();
  private readonly deferredWithdrawnRestores: Map<string, DeferredWithdrawnRestore[]> = new Map<string, DeferredWithdrawnRestore[]>();

  constructor(model: ClientModel, host: ClientMessagingHost) {
    this.model = model;
    this.host = host;
  }

  private get sendFeedbackRevision(): number { return this.host.sendFeedbackRevision(); }
  private set sendFeedbackRevision(value: number) { this.host.setSendFeedbackRevision(value); }
  private get sendAttempts(): Map<string, ChatSendFeedback> { return this.host.sendAttempts(); }
  private get renderedMessages(): ChatMessage[] { return this.host.renderedMessages(); }
  private get feedbackTimer(): number { return this.host.feedbackTimer(); }
  private set feedbackTimer(value: number) { this.host.setFeedbackTimer(value); }
  private get local(): LocalStore { return this.host.local(); }
  private get draftTimer(): number { return this.host.draftTimer(); }
  private set draftTimer(value: number) { this.host.setDraftTimer(value); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get localMessages(): ChatOutboxEntry[] { return this.host.localMessages(); }
  private set localMessages(value: ChatOutboxEntry[]) { this.host.setLocalMessages(value); }
  private get activeMessages(): Set<string> { return this.host.activeMessages(); }
  private get revisionItems(): TranscriptItem[] { return this.host.revisionItems(); }
  private get context(): common.UIAbilityContext | undefined { return this.host.context(); }
  private get offlineOutbox(): OfflineOutboxQueue { return this.host.offlineOutbox(); }

  sendFeedbackPhase(): string {
    if (!this.sendFeedbackRevision) return '';
    const current = this.sendAttempts.get(this.model.target());
    const phase = current?.visible(Date.now()) || '';
    // After its own echo, actual running work has its own status line.
    if (phase === 'processing' && current && current.echoSequence >= 0 && this.renderedMessages.some((m: ChatMessage): boolean => m.role === 'work' && m.running)) return '';
    return phase;
  }
  isSendingMessage(id: string): boolean { return this.model.sendFeedbackPhase() === 'sending' && this.sendAttempts.get(this.model.target())?.id === id; }
  sendFeedbackWorkHeader(): boolean {
    return this.model.sendFeedbackPhase() === 'processing' && (this.sendAttempts.get(this.model.target())?.echoSequence ?? -1) >= 0;
  }
  sendFeedbackStartedAt(): number {
    if (!this.sendFeedbackRevision) return 0;
    const current = this.sendAttempts.get(this.model.target());
    return current ? (current.startedAt || current.acceptedAt || 0) : 0;
  }
  feedbackChanged(): void {
    this.sendFeedbackRevision++;
    const current = this.sendAttempts.get(this.model.target()), now = Date.now();
    const deadline = this.model.isForegroundChat() && current?.visible(now) === 'processing' ? current.acceptedAt + ChatSendFeedback.acceptedWindow : 0;
    if (deadline === this.feedbackDeadline) return;
    if (this.feedbackTimer !== -1) clearTimeout(this.feedbackTimer);
    this.feedbackTimer = -1; this.feedbackDeadline = deadline;
    if (deadline) this.feedbackTimer = setTimeout((): void => { this.feedbackTimer = -1; this.feedbackDeadline = 0; this.feedbackChanged(); }, Math.max(1, deadline-now));
  }
  private makeSendFeedback(row: ResourceRow, entry: ChatOutboxEntry): ChatSendFeedback {
    const current = this.host.sessionRow(row), data = current.data();
    return new ChatSendFeedback(entry.id, row.machine, row.session || row.id, entry.afterSequence, entry.at,
      Wire.text(data,'status',current.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
  }
  updateSendFeedbackSessions(rows: ResourceRow[]): void {
    if (!this.sendAttempts.size) return;
    const now = Date.now();
    for (const target of this.sendAttempts.keys()) {
      const attempt = this.sendAttempts.get(target); if (!attempt) continue;
      if (!attempt.visible(now) && now - Math.max(attempt.acceptedAt,attempt.startedAt) >= ChatSendFeedback.acceptedWindow) {
        this.sendAttempts.delete(target); continue;
      }
      const row = rows.find((r: ResourceRow): boolean => r.machine === attempt.machine && (r.session || r.id) === attempt.session);
      if (row) {
        const data = row.data();
        const wasProcessing = attempt.visible(now) === 'processing';
        attempt.observeSession(Wire.text(data,'status',row.state), Wire.text(data,'failure_reason'), Wire.text(data,'state_since'));
        if (wasProcessing && !attempt.visible(now)) this.endSendFeedback(this.model.scope(),target,attempt);
      }
    }
    this.feedbackChanged();
  }
  async endSendFeedback(scope: string, target: string, attempt: ChatSendFeedback): Promise<void> {
    const generation = this.model.connectionGeneration();
    attempt.finish(); this.feedbackChanged();
    try { await new ChatDraftStore(this.local).finishFeedback(scope,attempt.id); } catch (_) {
      if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'cache_unavailable';
    }
  }

  private newId(): string {
    try { return util.generateRandomUUID(); } catch (_) { throw new Error('cache_unavailable'); }
  }

  updateDraft(text: string): void {
    if (this.model.draftLoading || text === this.model.draft) return;
    const maxBytes = 100000;
    // A UTF-16 code unit contributes at most three UTF-8 bytes. Only count exactly near the limit.
    if (text.length > maxBytes || (text.length * 3 > maxBytes && utf8Bytes(text) > maxBytes)) {
      this.model.error = 'chat_attachment_text_too_large';
      return;
    }
    this.model.draft = text;
    // Never leave newly typed text attached to a revision an older acknowledgement can clear.
    try { this.model.draftRevision = this.newId(); }
    catch (_) { this.model.draftRevision = ''; this.model.error = 'cache_unavailable'; }
    if (this.draftTimer !== -1) clearTimeout(this.draftTimer);
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const current = (): boolean => this.model.owns(generation, scope) && this.model.target() === target;
    const timer = setTimeout((): void => {
      if (this.draftTimer !== timer) return;
      this.draftTimer = -1;
      if (current()) this.model.persistDraft().catch((): void => { if (current()) this.model.error = 'cache_unavailable'; });
    }, 200);
    this.draftTimer = timer;
  }
  async persistDraft(): Promise<void> {
    if (!this.model.profile.id || !this.model.selected.id || this.model.draftLoading) return;
    if (!this.model.draftRevision && (this.model.draft || this.model.sourceContext)) this.model.draftRevision = this.newId();
    const draft = new ChatDraft(); draft.text = this.model.draft; draft.context = this.model.sourceContext; draft.revision = this.model.draftRevision;
    await new ChatDraftStore(this.local).save(this.model.target(), draft);
  }
  async restoreLocalDelivery(): Promise<void> { await this.restoreOutbox(this.model.connectionGeneration(), this.model.scope()); }
  async restoreOutbox(generation: number, scope: string): Promise<void> {
    void this.restoreOwnSendsForScope(scope);
    const epoch = this.local.revision('outbox:' + scope), target = this.model.target(), repository = this.repository;
    const current = (): boolean => this.model.owns(generation, scope) && this.repository === repository &&
      target === this.model.target() && this.local.accepts('outbox:' + scope, epoch);
    const store = new ChatDraftStore(this.local);
    const entries = await store.list(scope);
    if (!current()) return;
    this.localMessages = entries;
    if (!this.sendAttempts.has(target)) {
      const now = Date.now(), last = entries.filter((entry: ChatOutboxEntry): boolean => entry.target === target).pop();
      if (last && last.state === 'done' && last.acceptedAt > 0 && now < last.acceptedAt + ChatSendFeedback.acceptedWindow) {
        const attempt = this.makeSendFeedback(this.model.selected,last); attempt.accept(last.acceptedAt);
        this.sendAttempts.set(target,attempt); this.feedbackChanged();
      }
    }
    for (const entry of entries) {
      if (!current()) return;
      if (entry.state === 'pending' && !entry.confirmedPending && !this.activeMessages.has(entry.id) &&
        !this.model.unresolvedWrites.some((record: MutationRecord): boolean => record.id === entry.id)) {
        entry.state = 'unknown';
        await store.settle(scope, entry.id, 'unknown');
      }
    }
    for (const entry of entries) {
      if (!current()) return;
      if (entry.target === target && entry.state === 'done') await this.completeLocalDelivery(entry, scope, repository, generation);
    }
    if (!current()) return;
    this.syncOutboxState(); this.host.reconcileMessageCopies();
  }
  syncOutboxState(): void {
    const target = this.model.target();
    const echoedLower = this.host.echoedMessageIdsLower();
    const withdrawn = this.host.activeWithdrawnQueuedIds();
    const entries = this.localMessages.filter((entry: ChatOutboxEntry): boolean => {
      if (entry.target !== target) return false;
      const lower = entry.id.trim().toLowerCase();
      return !echoedLower.has(lower) && !withdrawn.has(lower);
    });
    const blocking = entries.find((entry: ChatOutboxEntry): boolean => ['pending', 'unknown'].includes(entry.state));
    this.model.operationState = blocking?.state || (entries.length ? entries[entries.length - 1].state : '');
    this.model.localOutboxRevision++;
  }
  prepareHubDictationSocketFactory(): () => HubDictationSocket | undefined {
    if (this.model.demo || !this.model.connected || !this.repository) {
      return (): HubDictationSocket | undefined => undefined;
    }
    if (!isHubDictationAvailable(this.model.dictationTranscriptionMode, this.model.dictationTranscriptionReady)) {
      return (): HubDictationSocket | undefined => undefined;
    }
    const generation = this.model.connectionGeneration();
    const scope = this.model.scope();
    const repo = this.repository;
    const ownsAdmitted = (): boolean => !this.model.demo && this.model.connected && this.model.owns(generation, scope) && this.repository === repo;
    return (): HubDictationSocket | undefined => {
      if (!ownsAdmitted()) return undefined;
      let stream: HubTransport;
      try {
        stream = repo.transport.stream(HUB_DICTATION_PATH);
      } catch (_) {
        return undefined;
      }
      let closedNotified = false;
      let activeOnClosed: (() => void) | undefined = undefined;
      const closeOnce = (): void => {
        try { stream.close(); } catch (_) {}
      };
      const notifyClosedOnce = (): void => {
        if (closedNotified) return;
        closedNotified = true;
        const cb = activeOnClosed;
        activeOnClosed = undefined;
        if (cb) cb();
      };
      const failStale = (): void => {
        closeOnce();
        notifyClosedOnce();
      };
      const wrapper: HubDictationSocket = {
        connect: async (onText: (payload: string) => void, onClosed: () => void): Promise<void> => {
          activeOnClosed = onClosed;
          if (!ownsAdmitted()) {
            failStale();
            throw new Error('connection_closed');
          }
          await stream.connect(
            (payload: string): void => {
              if (!ownsAdmitted()) {
                failStale();
                return;
              }
              onText(payload);
            },
            (state: string): void => {
              if (state === 'ready') return;
              if (state === 'closed' || state === 'offline' || state === 'error' || !ownsAdmitted()) {
                closeOnce();
                notifyClosedOnce();
              }
            }
          );
          if (!ownsAdmitted()) {
            failStale();
            throw new Error('connection_closed');
          }
        },
        sendText: (payload: string): boolean => {
          if (!ownsAdmitted()) {
            failStale();
            return false;
          }
          return stream.send(payload);
        },
        sendBinary: (payload: ArrayBuffer): boolean => {
          if (!ownsAdmitted()) {
            failStale();
            return false;
          }
          return stream.sendBinary(payload);
        },
        close: (): void => {
          closedNotified = true;
          activeOnClosed = undefined;
          closeOnce();
        }
      };
      return wrapper;
    };
  }
  openHubDictationSocket(): HubDictationSocket | undefined {
    return this.model.prepareHubDictationSocketFactory()();
  }
  canCheckLocalMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry): boolean => value.id === id && value.target === this.model.target());
    return this.model.connected && !!entry && entry.state === 'unknown' && !this.activeMessages.has(id) && !this.model.unresolvedWrites.some((record: MutationRecord): boolean => record.id === id);
  }
  canRestoreMessage(id: string): boolean {
    const entry = this.localMessages.find((value: ChatOutboxEntry): boolean => value.id === id && value.target === this.model.target());
    return !!entry && entry.state === 'failed' && (this.model.draft !== entry.draft || this.model.sourceContext !== entry.context);
  }
  async restoreMessageDraft(id: string): Promise<void> {
    const entry = this.localMessages.find((value: ChatOutboxEntry): boolean => value.id === id && value.target === this.model.target());
    if (!entry || entry.state !== 'failed') return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    this.host.cancelDraftTimer(); this.model.draft = entry.draft; this.model.sourceContext = entry.context; this.model.draftRevision = this.newId();
    try { await this.model.persistDraft(); } catch (_) { if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'cache_unavailable'; }
  }
  async completeLocalDelivery(entry: ChatOutboxEntry, scope: string, repository: HubRepository | undefined = this.repository,
    generation: number = this.model.connectionGeneration()): Promise<void> {
    const valid = (): boolean => !repository?.mutations?.scopeRetired && this.local.accepts('outbox:' + scope, entry.localEpoch);
    if (!valid()) return;
    if (entry.attachmentSnapshot) ChatAttachments.suppressStoredSnapshot(entry.attachmentSnapshot, entry.target);
    entry.state = 'done';
    // A late receipt still settles its captured storage, never a replacement view.
    if (this.model.owns(generation, scope) && this.repository === repository && this.model.target() === entry.target) {
      this.model.operationState = 'done';
      if (entry.revision && this.model.draftRevision === entry.revision) { this.host.cancelDraftTimer(); this.model.draft = ''; this.model.sourceContext = ''; this.model.draftRevision = ''; }
      this.host.publishMessages();
    }
    const store = new ChatDraftStore(this.local);
    const journal = repository?.mutations?.blocked().find((record: MutationRecord): boolean => record.id === entry.id);
    if (journal) await repository?.mutations?.finish(journal, 'done');
    if (!valid()) return;
    await store.settle(scope, entry.id, 'done', entry.acceptedAt);
    if (!valid()) return;
    await store.acknowledge(entry.target, entry.revision);
    if (!valid()) return;
    if (entry.attachmentSnapshot) {
      if (!this.context) throw new Error('chat_attachment_storage_unavailable');
      await ChatAttachments.commitStoredSnapshot(this.context, entry.attachmentSnapshot, entry.target, valid);
      if (!valid()) return;
      await store.attachmentsCommitted(scope, entry.id); entry.attachmentSnapshot = '';
    }
  }
  notifyMessageStaged(onStaged?: () => void): void {
    // A detached view must not interrupt delivery of an already staged message.
    try { onStaged?.(); } catch (_) {}
  }
  async dispatchMessage(repo: HubRepository, row: ResourceRow, text: string, images: Object[], generation: number, scope: string, target: string, draft: string | undefined, context: string, attachmentSnapshot: string = '', admit?: () => boolean, presetId: string = '', onStaged?: () => void,
    onUncertain?: () => void): Promise<boolean> {
    const owns = (): boolean => this.model.owns(generation, scope) && this.repository === repo;
    const current = (): boolean => owns() && this.model.target() === target;
    if (!current()) return false;
    if ((row.session || row.id).includes('@') || Wire.bool(this.host.sessionRow(row).data(), 'is_subagent')) {
      this.model.error = 'relation_transcript_notice';
      return false;
    }
    const store = new ChatDraftStore(this.local), entry = new ChatOutboxEntry();
    const hub = this.model.profile.id, pairing = this.model.pairingRevision();
    const paired = (): boolean => this.model.pairingRevision(hub) === pairing && this.local.accepts('outbox:' + scope, entry.localEpoch);
    entry.id = presetId || this.newId(); entry.target = target; entry.text = text; entry.context = context;
    entry.draft = draft ?? text; entry.imageCount = images.length; entry.attachmentSnapshot = attachmentSnapshot;
    entry.at = Date.now(); entry.localEpoch = this.local.revision('outbox:' + scope);
    if (draft !== undefined) {
      if (!this.model.draftRevision) this.model.draftRevision = this.newId();
      entry.revision = this.model.draftRevision; this.host.cancelDraftTimer();
    }
    const draftCurrent = (): boolean => draft === undefined || this.model.draftRevision === entry.revision;
    entry.afterSequence = this.revisionItems.length ? this.revisionItems[this.revisionItems.length-1].seq : 0;
    const feedback = this.makeSendFeedback(row,entry);
    this.sendAttempts.set(target, feedback);
    this.feedbackChanged();
    const publishFeedback = (): void => {
      if (owns() && this.sendAttempts.get(target) === feedback) this.feedbackChanged();
    };
    this.activeMessages.add(entry.id); this.model.operationState = 'pending'; this.model.error = ''; let dispatched = false, staged = false;
    try {
      if (draft !== undefined) {
        const captured = new ChatDraft(); captured.text = draft; captured.context = context; captured.revision = entry.revision;
        await store.save(target, captured);
      }
      if (!current() || (admit && !admit())) {
        feedback.finish(); publishFeedback(); this.activeMessages.delete(entry.id);
        if (current()) { this.model.operationState = 'failed'; this.model.error = 'request_updated'; }
        return false;
      }
      if (context.includes('"forward"') && draftForwardRows(context).length) {
        const allowed = (): boolean => current() && draftCurrent() && (!admit || admit());
        const extras = await store.forwardedImages(target, context, 4 - images.length, allowed);
        if (!allowed()) throw new Error('request_updated');
        images = images.concat(extras); entry.imageCount = images.length;
        if (utf8Bytes(JSON.stringify(Wire.payload(['text', 'images'], [text, images]))) >= 4 * 1024 * 1024) {
          throw new Error('chat_attachment_request_too_large');
        }
      }
      await store.stage(scope, entry); staged = true;
      if (!current() || (admit && !admit()) || !draftCurrent() || this.model.decisionBlocksMessage() || !this.model.canSend()) {
        feedback.finish(); publishFeedback();
        await store.settle(scope, entry.id, 'failed');
        this.activeMessages.delete(entry.id); entry.state = 'failed';
        if (current()) { this.model.operationState = 'failed'; this.model.error = 'request_updated'; this.host.publishMessages(); }
        return false;
      }
      this.localMessages = this.localMessages.filter((old: ChatOutboxEntry): boolean => old.id !== entry.id).concat([entry]); this.host.publishMessages();
      // Notify the originating view once the local row exists, before waiting for transport.
      this.notifyMessageStaged(onStaged);
      const ownImageData = images.map((img: Object): string => {
        const rec = img as Record<string, Object>;
        const data = typeof rec['data'] === 'string' ? rec['data'] as string : '';
        const mime = typeof rec['mime'] === 'string' && (rec['mime'] as string).trim() ? (rec['mime'] as string).trim() : 'image/jpeg';
        return data ? (mime + '\n' + data) : '';
      }).filter((v: string): boolean => !!v);
      const ownSendText = restorableTextForOwnSend(
        text,
        draft,
        context,
        attachmentSnapshot,
        images.length,
        ClientMessagingController.withdrawnStandInNotes()
      );
      if (!owns()) throw new Error('request_updated');
      await this.restoreOwnSendsForScope(scope, (staged: OwnSendsBook): OwnSendsCommitPlan | undefined => {
        if (!current() || !paired() || !draftCurrent() || (admit && !admit())) return undefined;
        const note = (book: OwnSendsBook): void => book.noteSend(target, entry.id, ownSendText, images.length, ownImageData, context, entry.at);
        note(staged);
        return { publish: (): void => note(this.ownSends) };
      });
      if (!current() || !paired() || !draftCurrent() || (admit && !admit()) || this.model.decisionBlocksMessage() ||
        !this.model.canSend()) throw new Error('request_updated');
      dispatched = true;
      const currentRow = this.host.sessionRow(row);
      const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
      const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
      const followUpPlan = this.model.followUpSendPlanFor(row, text);
      const reply = await repo.send(row, text, entry.id, '', images, (): boolean => (!admit || admit()) && current() && draftCurrent() && !this.model.decisionBlocksMessage() && this.model.canSend(), this.model.imageLimits(row).requestBytes, '', '', '', applySwitch, followUpPlan.steer);
      if (reply && Wire.text(reply,'delivered') === 'later') feedback.finish();
      else if (paired()) {
        const now = Date.now(); feedback.accept(now);
        if (feedback.visible(now) === 'processing') entry.acceptedAt = now;
      }
      publishFeedback();
      if (reply && (row.kind === 'session' || row.kind === 'conversation') && Wire.text(reply, 'delivered') === 'later') {
        const raw = Wire.object(reply, 'undelivered'), held = HeldAgentMessage.from(raw);
        if (held?.id === entry.id && (this.host.allowsAssistantHeld(row) || !!held.computer.trim())) {
          if (!paired()) { this.activeMessages.delete(entry.id); return true; }
          this.host.heldChanged(scope);
          if (entry.state !== 'done' && owns()) {
            const source = this.host.heldSourceRow(row), data = source.data(), list = Wire.rows(data, 'undelivered');
            if (!list.some((item: Record<string, Object>): boolean => Wire.text(item, 'id') === entry.id)) {
              data['undelivered'] = list.concat([raw]); source.raw = JSON.stringify(data);
            }
            // The other device may already have canceled this operation while its initial reply was in flight.
            this.host.queueRefresh();
          }
          this.activeMessages.delete(entry.id);
          // The manager now owns this operation. A later cancellation must not resurrect a local "sent" bubble.
          let cached = true;
          try { await store.cacheHeldMessage(scope, target, row, entry.id, raw, paired); }
          catch (_) { cached = false; if (owns()) this.model.error = 'cache_unavailable'; }
          try {
            await this.completeLocalDelivery(entry, scope, repo, generation);
            if (cached && owns() && paired()) await store.discardEchoed(scope, [entry.id]);
            if (current()) {
              this.localMessages = this.localMessages.filter((item: ChatOutboxEntry): boolean => item.id !== entry.id);
              this.syncOutboxState(); this.host.publishMessages();
            }
          } catch (_) { if (current()) this.model.error = 'cache_unavailable'; }
          return true;
        }
      }
    } catch (error) {
      feedback.finish(); publishFeedback();
      if (entry.state === 'done') {
        this.activeMessages.delete(entry.id);
        try { await this.completeLocalDelivery(entry, scope, repo, generation); } catch (_) { if (current()) this.model.error = 'cache_unavailable'; }
        return true;
      }
      const preDispatchPendingAction = error instanceof HttpFailure && error.code === 'pending_action';
      const pending = !preDispatchPendingAction && error instanceof HttpFailure && error.resultPending;
      const uncertain = !preDispatchPendingAction && (error instanceof HttpFailure ? error.resultUnknown : dispatched);
      if (pending || uncertain) onUncertain?.();
      this.activeMessages.delete(entry.id); entry.state = pending ? 'pending' : uncertain ? 'unknown' : 'failed'; entry.confirmedPending = pending;
      if (staged) { try { await store.settle(scope, entry.id, entry.state); } catch (_) {} }
      if (current()) {
        this.model.operationState = entry.state; this.host.failure(error as Error); if (uncertain) this.model.error = pending ? 'pending' : 'result_unknown'; this.host.publishMessages();
      }
      return false;
    }
    this.activeMessages.delete(entry.id);
    // The acknowledgement belongs to the captured draft even if its destination is no longer on screen.
    try { await this.completeLocalDelivery(entry, scope, repo, generation); } catch (_) { if (current()) this.model.error = 'cache_unavailable'; }
    if (current()) {
      try { await this.model.loadChat(row); } catch (error) { if (current()) this.host.failure(error as Error); }
    }
    return true;
  }

  private ownedItems(items: OfflineOutboxItem[], scope: string, target: string): OfflineOutboxItem[] {
    return items.filter((item: OfflineOutboxItem): boolean => item.scope === scope && item.targetKey === target);
  }

  async loadOfflineQueueForCurrentChat(generation: number, scope: string, target: string): Promise<void> {
    if (!this.model.profile.id || !this.model.selected.id || this.model.demo) {
      if (this.model.owns(generation, scope) && this.model.target() === target) {
        this.model.offlineQueueItems = [];
        this.model.offlineQueueOptIn = false;
      }
      return;
    }
    try {
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (!this.model.owns(generation, scope) || this.model.target() !== target) return;
      this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      this.model.offlineQueueOptIn = state.optIn;
    } catch (_) {}
  }

  async setOfflineQueueOptIn(enabled: boolean): Promise<void> {
    if (this.model.demo || !this.model.profile.id || !this.model.selected.id || !this.model.isChat()) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    try {
      const state = await this.offlineOutbox.setOptIn(scope, target, enabled);
      if (this.model.owns(generation, scope) && this.model.target() === target) {
        this.model.offlineQueueOptIn = state.optIn;
        this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      }
    } catch (_) {
      if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'cache_unavailable';
    }
  }

  private beginOfflineOperation(generation: number, scope: string, target: string): () => boolean {
    const operation = ++this.offlineOperation;
    this.model.offlineQueueBusy = true;
    return (): boolean => this.offlineOperation === operation && this.model.owns(generation, scope) && this.model.target() === target;
  }

  async queueOfflineMessage(rawText: string, autoSendOnReconnect: boolean = false): Promise<boolean> {
    const text = (rawText || '').trim();
    if (!text || this.model.demo || !this.model.profile.id || !this.model.selected.id || !this.model.isChat() || !this.model.canCompose() || this.model.decisionBlocksMessage()) {
      return false;
    }
    if (utf8Bytes(text) > 100000) {
      this.model.error = 'chat_attachment_text_too_large';
      return false;
    }
    if (this.model.offlineQueueBusy || this.model.draftLoading) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const revision = this.model.draftRevision;
    // Re-selecting this chat can reset the UI busy flag while the same revision is still staging.
    const key = target + '\0' + this.model.pairingRevision() + '\0' + (revision || text);
    if (this.stagingDrafts.has(key)) return false;
    this.stagingDrafts.add(key);
    const current = this.beginOfflineOperation(generation, scope, target);
    try {
      try {
        await this.offlineOutbox.stage(scope, target, this.newId(), text, autoSendOnReconnect);
      } catch (error) {
        if (current()) this.model.error = error instanceof Error ? error.message : 'cache_unavailable';
        return false;
      }
      // Staging is the commit point. Cleanup and presentation failures must not invite another send.
      if (current() && revision === this.model.draftRevision && this.model.draft.trim() === text) {
        this.host.cancelDraftTimer();
        this.model.draft = '';
        this.model.draftRevision = '';
        try { await this.model.persistDraft(); } catch (_) { if (current()) this.model.error = 'cache_unavailable'; }
      }
      if (current()) await this.loadOfflineQueueForCurrentChat(generation, scope, target);
      return true;
    } finally {
      this.stagingDrafts.delete(key);
      if (current()) this.model.offlineQueueBusy = false;
    }
  }

  async editOfflineQueueItem(id: string): Promise<boolean> {
    const item = this.model.offlineQueueItems.find((entry: OfflineOutboxItem): boolean => entry.id === id);
    if (!item || item.status === 'sending' || item.receiptState === 'unknown' || item.dispatchedBefore ||
      this.model.offlineQueueBusy || this.model.draftLoading || !this.model.selected.id || !this.model.profile.id) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const current = this.beginOfflineOperation(generation, scope, target);
    let persisted = false;
    try {
      const state = await this.offlineOutbox.transferToDraft(scope, target, id, async (source: OfflineOutboxItem): Promise<boolean> => {
        if (!current() || this.model.draftLoading) return false;
        const previous = this.model.draft, previousRevision = this.model.draftRevision;
        const merged = previous ? source.text + '\n' + previous : source.text;
        if (utf8Bytes(merged) > 100000) {
          this.model.error = 'chat_attachment_text_too_large';
          return false;
        }
        const revision = this.newId();
        this.model.draft = merged;
        this.model.draftRevision = revision;
        try { await this.model.persistDraft(); }
        catch (error) {
          if (current() && this.model.draftRevision === revision) {
            this.model.draft = previous;
            this.model.draftRevision = previousRevision;
          }
          throw error as Error;
        }
        persisted = true;
        if (current() && this.model.draftRevision === revision) this.host.cancelDraftTimer();
        return true;
      });
      if (current()) this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      return persisted;
    } catch (_) {
      if (current()) {
        this.model.error = 'cache_unavailable';
        if (persisted) this.model.offlineQueueItems = this.model.offlineQueueItems.filter((row: OfflineOutboxItem): boolean => row.id !== id);
      }
      return persisted;
    } finally {
      if (current()) this.model.offlineQueueBusy = false;
    }
  }

  async removeOfflineQueueItem(id: string): Promise<void> {
    const item = this.model.offlineQueueItems.find((entry: OfflineOutboxItem): boolean => entry.id === id);
    if (!item || item.status === 'sending') return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    try {
      const state = await this.offlineOutbox.remove(scope, target, id);
      if (this.model.owns(generation, scope) && this.model.target() === target) {
        this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      }
    } catch (_) {
      if (this.model.owns(generation, scope) && this.model.target() === target) this.model.error = 'cache_unavailable';
    }
  }

  async toggleOfflineItemAutoSend(id: string, enabled: boolean): Promise<void> {
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    try {
      await this.offlineOutbox.setAutoSend(scope, target, id, enabled);
      if (!this.model.owns(generation, scope) || this.model.target() !== target) return;
      const state = await this.offlineOutbox.loadChat(scope, target);
      if (this.model.owns(generation, scope) && this.model.target() === target) {
        this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      }
    } catch (_) {}
  }

  private offlineMessagePath(row: ResourceRow): string {
    return '/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/messages';
  }

  canSendOfflineQueuedNow(): boolean {
    if (!this.model.canSend() || this.model.demo || !this.model.selected.id) return false;
    if (['pending', 'unknown'].includes(this.model.operationState)) return false;
    const msgPath = this.offlineMessagePath(this.model.selected);
    if (this.model.operationBlocked(msgPath)) return false;
    if (this.repository?.mutations?.blocked().some((r: MutationRecord): boolean => r.path === msgPath && r.method === 'POST')) return false;
    return true;
  }

  async sendOfflineQueueItemNow(id: string): Promise<boolean> {
    if (this.model.offlineQueueBusy || !this.model.connected || this.model.demo || !this.model.canSendOfflineQueuedNow()) return false;
    const item = this.model.offlineQueueItems.find((entry: OfflineOutboxItem): boolean => entry.id === id);
    if (!item || !canManualSendOfflineItem(item, this.model.connected)) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    const current = this.beginOfflineOperation(generation, scope, target);
    try {
      return await this.dispatchOfflineQueueItem(item, this.model.selected, generation, scope, target, 'manual');
    } finally {
      if (current()) this.model.offlineQueueBusy = false;
    }
  }

  private resolveOfflineTargetRow(targetKey: string): ResourceRow | undefined {
    if (this.model.selected.id && this.model.target(this.model.selected) === targetKey) {
      return this.model.selected;
    }
    try {
      const parsed = JSON.parse(targetKey) as Object;
      if (!Array.isArray(parsed) || parsed.length !== 4 || parsed[0] !== this.model.scope()) return undefined;
      const kind = typeof parsed[1] === 'string' ? parsed[1] : '';
      const machine = typeof parsed[2] === 'string' ? parsed[2] : '';
      const id = typeof parsed[3] === 'string' ? parsed[3] : '';
      const pool = kind === 'session' ? this.model.sessions : this.model.conversations;
      return pool.find((r: ResourceRow): boolean => r.kind === kind && r.machine === machine && r.id === id);
    } catch (_) {
      return undefined;
    }
  }

  private async dispatchOfflineQueueItem(
    item: OfflineOutboxItem,
    row: ResourceRow,
    generation: number,
    scope: string,
    target: string,
    mode: 'automatic' | 'manual'
  ): Promise<boolean> {
    if (!this.model.connected || this.model.demo || !this.repository || !this.model.owns(generation, scope)) return false;
    if (item.scope !== scope || item.targetKey !== target || this.model.target(row) !== target) return false;
    if (!this.host.capabilities(row).canSend || Wire.bool(row.data(), 'archived') || Wire.bool(row.data(), 'deleted')) return false;
    if (target === this.model.target() && (this.model.decisionBlocksMessage() || !this.model.canSend() || ['pending', 'unknown'].includes(this.model.operationState))) return false;

    const repo = this.repository;
    const owns = (): boolean => this.model.owns(generation, scope) && this.repository === repo && this.model.connected;
    const current = (): boolean => owns() && this.model.target() === target;
    const msgPath = this.offlineMessagePath(row);
    if (this.model.operationBlocked(msgPath)) return false;
    if (repo.mutations?.blocked().some((r: MutationRecord): boolean => r.path === msgPath && r.method === 'POST')) return false;

    const draftStore = new ChatDraftStore(this.local);
    let draftEntries: ChatOutboxEntry[] = [];
    try {
      draftEntries = await draftStore.list(scope);
    } catch (_) {
      return false;
    }
    if (!owns()) return false;
    if (draftEntries.some((entry: ChatOutboxEntry): boolean => entry.target === target && ['pending', 'unknown'].includes(entry.state))) {
      return false;
    }

    const hasFailedAttempt =
      draftEntries.some((entry: ChatOutboxEntry): boolean => entry.id === item.id && entry.state === 'failed') ||
      repo.mutations?.record(item.id)?.state === 'failed';
    const dispatchId = hasFailedAttempt ? this.newId() : item.id;
    if (hasFailedAttempt) {
      await draftStore.discardEchoed(scope, [item.id]).catch((): void => {});
      if (current()) {
        this.localMessages = this.localMessages.filter((entry: ChatOutboxEntry): boolean => entry.id !== item.id);
      }
    }

    if (!owns()) return false;
    const marked = await this.offlineOutbox.claimForDispatch(scope, target, item.id, mode);
    if (!marked) return false;
    // A failed UI read cannot strand a committed sending marker before transport.
    if (current()) {
      try {
        const state = await this.offlineOutbox.loadChat(scope, target);
        if (current()) this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
      } catch (_) {}
    }

    let ok = false;
    let unknownOutcome = false;
    let errorCode = '';

    if (!owns()) {
      // Retire the captured sending marker without touching the next profile's queue.
      errorCode = 'request_updated';
    } else if (current() && this.model.selected.id) {
      ok = await this.dispatchMessage(
        repo,
        row,
        marked.text,
        [],
        generation,
        scope,
        target,
        undefined,
        '',
        '',
        (): boolean => current() && this.model.canSend(),
        dispatchId,
        undefined,
        (): void => { unknownOutcome = true; }
      );
      if (!ok) {
        errorCode = (current() ? this.model.error : '') || (unknownOutcome ? 'result_unknown' : 'send_failed');
      }
    } else {
      let dispatched = false;
      try {
        const currentRow = this.host.sessionRow(row);
        const isAssistant = row.kind === 'conversation' || Wire.bool(currentRow.data(), 'assistant');
        const applySwitch = !isAssistant && (!!Wire.text(Wire.object(currentRow.data(), 'pending_switch'), 'launcher') || !!Wire.text(Wire.object(row.data(), 'pending_switch'), 'launcher'));
        dispatched = true;
        await repo.send(
          row,
          marked.text,
          dispatchId,
          '',
          [],
          (): boolean => this.model.owns(generation, scope) && this.model.connected && this.repository === repo && this.host.capabilities(row).canSend,
          this.model.imageLimits(row).requestBytes,
          '',
          '',
          '',
          applySwitch
        );
        ok = true;
      } catch (error) {
        errorCode = error instanceof HttpFailure ? error.code : (error instanceof Error && error.message === 'pending_action' ? 'pending_action' : 'send_failed');
        if (errorCode === 'pending_action') {
          unknownOutcome = false;
        } else {
          unknownOutcome = error instanceof HttpFailure ? (error.resultUnknown || error.resultPending) : dispatched;
        }
      }
    }

    const nextState = await this.offlineOutbox.settleDispatchResult(
      scope,
      target,
      item.id,
      ok ? 'sent' : (unknownOutcome ? 'failed_unknown' : 'failed_pre_dispatch'),
      errorCode
    );
    if (current()) {
      this.model.offlineQueueItems = this.ownedItems(nextState.items, scope, target);
    }
    return ok;
  }

  async drainAutoSendOfflineQueue(): Promise<void> {
    if (!this.model.connected || this.model.demo || !this.model.profile.id || !this.repository || this.drainingRepository === this.repository) return;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const repo = this.repository;
    this.drainingRepository = repo;
    try {
      const targets = await this.offlineOutbox.listScopeTargets(scope);
      for (let t = 0; t < targets.length; t++) {
        if (!this.model.owns(generation, scope) || this.repository !== repo || !this.model.connected) return;
        const target = targets[t];
        const row = this.resolveOfflineTargetRow(target);
        if (!row) continue;
        const state = await this.offlineOutbox.loadChat(scope, target);
        if (!this.model.owns(generation, scope) || this.repository !== repo || !this.model.connected) return;
        if (target === this.model.target()) {
          this.model.offlineQueueItems = this.ownedItems(state.items, scope, target);
          this.model.offlineQueueOptIn = state.optIn;
        }
        for (let i = 0; i < state.items.length; i++) {
          const item = state.items[i];
          if (!canAutoSendOfflineItem(item)) continue;
          if (!this.model.owns(generation, scope) || this.repository !== repo || !this.model.connected) return;
          await this.dispatchOfflineQueueItem(item, row, generation, scope, target, 'automatic');
        }
      }
    } finally {
      if (this.drainingRepository === repo) this.drainingRepository = undefined;
    }
  }

  private laneFor(local: LocalStore, scope: string, pairing: number): OwnSendsLane {
    let lanes = ClientMessagingController.ownSendsLanes.get(local);
    if (!lanes) {
      lanes = new Map<string, OwnSendsLane>();
      ClientMessagingController.ownSendsLanes.set(local, lanes);
    }
    let lane = lanes.get(scope);
    if (!lane || lane.pairing !== pairing) {
      lane = new OwnSendsLane(pairing);
      lanes.set(scope, lane);
    }
    return lane;
  }

  // Hydration, noteSend and withdrawal claims are one read/modify/write sequence per pairing.
  private async restoreOwnSendsForScope(scope: string,
    prepare?: (staged: OwnSendsBook, local: LocalStore, current: () => boolean) => Promise<OwnSendsCommitPlan | undefined> | OwnSendsCommitPlan | undefined): Promise<void> {
    if (!scope || this.model.scope() !== scope) return;
    const local = this.local, generation = this.model.connectionGeneration(), key = 'own-sends:' + scope;
    const lane = this.laneFor(local, scope, this.model.pairingRevision());
    const owner = (): boolean => this.model.owns(generation, scope) && this.local === local && this.model.pairingRevision() === lane.pairing;
    const failed = (): void => { if (owner()) this.model.error = 'cache_unavailable'; };
    let epoch: number;
    try { epoch = local.revision(key); } catch (_) { failed(); return; }
    const current = (): boolean => owner() && local.accepts(key, epoch);
    const task = lane.tail.then(async (): Promise<void> => {
      if (!current()) return;
      if (this.ownSendsLane !== lane || this.ownSendsVersion !== lane.version) {
        const raw = await local.get(key);
        if (!current()) return;
        if (this.ownSendsLane !== lane) this.ownSends = new OwnSendsBook();
        if (raw) this.ownSends.adoptJson(raw);
        this.ownSendsLane = lane;
        this.ownSendsVersion = lane.version;
      }
      if (!prepare) return;
      // Stage only the durable projection. The live book also holds memory-only images,
      // which must survive both a rejected write and unrelated successful claims.
      const staged = new OwnSendsBook(), snapshot = this.ownSends.exportJson();
      staged.adoptJson(snapshot);
      if (staged.exportJson() !== snapshot) throw new Error('cache_unavailable');
      const commit = await prepare(staged, local, current);
      if (!commit || !current()) return;
      const admitCommit = (): boolean => current() && (!commit.commitAdmit || commit.commitAdmit());
      if (!admitCommit()) {
        if (commit.onLoadingRollback) commit.onLoadingRollback();
        return;
      }
      const serialized = staged.exportJson();
      if (commit.extraValues && commit.extraValues.size > 0) {
        const values = new Map<string, string>();
        values.set(key, serialized);
        commit.extraValues.forEach((value: string, recordKey: string): void => { values.set(recordKey, value); });
        try {
          await local.updateRecords(key, epoch, values, [], admitCommit, commit.expected);
        } catch (error) {
          if (commit.onLoadingRollback && this.model.draftLoading) {
            commit.onLoadingRollback();
            return;
          }
          throw error as Error;
        }
      } else {
        await local.put(key, serialized, epoch);
      }
      lane.version++;
      if (!current() || this.ownSendsLane !== lane) return;
      commit.publish();
      this.ownSendsVersion = lane.version;
    });
    lane.tail = task.catch(failed);
    await lane.tail;
  }

  private enqueueDeferredWithdrawnRestore(scope: string, target: string, rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): void {
    const pairKey = scope + '\n' + target;
    const queue = this.deferredWithdrawnRestores.get(pairKey) || [];
    queue.push({ scope, target, rawItems: rawItems.slice(), withdrawnIds: withdrawnIds.slice() });
    this.deferredWithdrawnRestores.set(pairKey, queue.length > 16 ? queue.slice(queue.length - 16) : queue);
  }

  flushDeferredWithdrawnRestore(): void {
    if (!this.deferredWithdrawnRestores.size || this.model.draftLoading) return;
    const scope = this.model.scope(), target = this.model.target();
    const pairKey = scope + '\n' + target;
    const queued = this.deferredWithdrawnRestores.get(pairKey);
    if (!queued || !queued.length) return;
    this.deferredWithdrawnRestores.delete(pairKey);
    for (let i = 0; i < queued.length; i++) {
      const entry = queued[i];
      this.scheduleWithdrawnRestore(entry.scope, entry.target, entry.rawItems, entry.withdrawnIds);
    }
  }

  private agentLabelForWithdrawn(): string {
    const data = this.host.sessionRow().data();
    return Wire.text(data, 'agent_label') || Wire.text(data, 'agent') || this.model.selected?.title || 'Claude';
  }

  private static readonly withdrawnStandInKeys: readonly string[] = [
    'chat_context_only_note',
    'chat_forward_single_note',
    'chat_forward_several_note',
    'chat_context_image_note',
    'chat_context_files_note'
  ];

  private static withdrawnStandInNotes(): string[] {
    return ClientMessagingController.withdrawnStandInKeys.map((key: string): string => tr(key)).filter((v: string): boolean => !!v.trim());
  }

  private static mergeWithdrawnDraft(currentDraft: string, restoredText: string): string {
    const cur = currentDraft.trim();
    const back = restoredText.trim();
    if (!cur) return back;
    if (!back) return cur;
    return back + '\n' + cur;
  }

  scheduleWithdrawnRestore(scope: string, target: string, rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): void {
    if (this.model.draftLoading && scope === this.model.scope() && target === this.model.target()) {
      this.enqueueDeferredWithdrawnRestore(scope, target, rawItems, withdrawnIds);
      return;
    }
    void this.restoreOwnSendsForScope(scope, (staged: OwnSendsBook, local: LocalStore, current: () => boolean): Promise<OwnSendsCommitPlan | undefined> =>
      this.processWithdrawnMessages(scope, staged, local, current, target, rawItems, withdrawnIds));
  }

  private async processWithdrawnMessages(scope: string, staged: OwnSendsBook, local: LocalStore, current: () => boolean, target: string,
    rawItems: readonly TranscriptItem[], withdrawnIds: readonly string[]): Promise<OwnSendsCommitPlan | undefined> {
    if (target !== this.model.target()) return undefined;
    if (this.model.draftLoading) {
      this.enqueueDeferredWithdrawnRestore(scope, target, rawItems, withdrawnIds);
      return undefined;
    }
    const pending: WithdrawnPendingRef[] = this.localMessages
      .filter((entry: ChatOutboxEntry): boolean => entry.target === target && entry.state !== 'done')
      .map((entry: ChatOutboxEntry): WithdrawnPendingRef => ({ id: entry.id, createdAt: entry.at }));
    const plan = this.ownSends.peekNewestRestore(
      target,
      rawItems,
      withdrawnIds,
      pending,
      (item: TranscriptItem): boolean => isAgentInput(item),
      ClientMessagingController.withdrawnStandInNotes()
    );
    if (target !== this.model.target() || !plan.handledIds.length) return undefined;
    if (this.model.draftLoading) {
      this.enqueueDeferredWithdrawnRestore(scope, target, rawItems, withdrawnIds);
      return undefined;
    }
    staged.commitRestoreClaim(target, plan.handledIds);
    const restored = plan.candidate;
    if (!restored) {
      return {
        publish: (): void => {
          this.ownSends.commitRestoreClaim(target, plan.handledIds);
        }
      };
    }
    const draftKey = 'draft:' + target;
    const prevDraftRaw = await local.get(draftKey);
    if (!current() || target !== this.model.target()) return undefined;
    if (this.model.draftLoading) {
      this.enqueueDeferredWithdrawnRestore(scope, target, rawItems, withdrawnIds);
      return undefined;
    }
    const baseText = this.model.draft;
    const baseContext = this.model.sourceContext;
    const baseRevision = this.model.draftRevision;
    const nextDraft = new ChatDraft();
    nextDraft.text = restored.text.trim()
      ? ClientMessagingController.mergeWithdrawnDraft(baseText, restored.text)
      : baseText;
    nextDraft.context = restored.context
      ? (baseContext.trim() ? this.host.appendContextEntries(baseContext, restored.context) : restored.context)
      : baseContext;
    nextDraft.revision = this.newId();
    const extraValues = new Map<string, string>();
    extraValues.set(draftKey, JSON.stringify(nextDraft));
    const expected = new Map<string, string>();
    expected.set(draftKey, prevDraftRaw);
    const hasMemoryImages = restored.images.length > 0;
    return {
      extraValues,
      expected,
      commitAdmit: hasMemoryImages
        ? (): boolean => target === this.model.target() && !this.model.draftLoading
        : undefined,
      onLoadingRollback: hasMemoryImages
        ? (): void => {
          if (this.model.draftLoading && scope === this.model.scope() && target === this.model.target()) {
            this.enqueueDeferredWithdrawnRestore(scope, target, rawItems, withdrawnIds);
          }
        }
        : undefined,
      publish: (): void => {
        this.ownSends.commitRestoreClaim(target, plan.handledIds);
        if (target !== this.model.target() || this.model.draftLoading) return;
        if (this.model.draftRevision === baseRevision) {
          this.host.cancelDraftTimer();
          this.model.draft = nextDraft.text;
          this.model.sourceContext = nextDraft.context;
          this.model.draftRevision = nextDraft.revision;
        } else {
          if (restored.text.trim()) {
            this.model.updateDraft(ClientMessagingController.mergeWithdrawnDraft(this.model.draft, restored.text));
          }
          if (restored.context) {
            this.model.sourceContext = this.model.sourceContext.trim()
              ? this.host.appendContextEntries(this.model.sourceContext, restored.context)
              : restored.context;
          }
          void this.model.persistDraft().catch((): void => {});
        }
        this.model.withdrawnRestoreImages = restored.images.slice();
        const agent = this.agentLabelForWithdrawn();
        this.model.withdrawnNoticeId = restored.id;
        this.model.withdrawnNoticeText = tr('chat_withdrawn_restored').replace('{agent}', agent);
      }
    };
  }

  clearWithdrawnNotice(id: string): void {
    if (this.model.withdrawnNoticeId === id) {
      this.model.withdrawnNoticeId = '';
      this.model.withdrawnNoticeText = '';
      this.model.withdrawnRestoreImages = [];
    }
  }
}

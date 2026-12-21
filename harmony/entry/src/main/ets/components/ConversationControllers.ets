import { promptAction, UIContext } from '@kit.ArkUI';
import { unifiedDataChannel } from '@kit.ArkData';
import { ClientModel } from '../models/ClientModel';
import { ChatMessage, ResourceRow, Wire } from '../models/Wire';
import { HttpFailure } from '../platform/HubTransport';
import { Haptics } from '../platform/Haptics';
import { NativeNlpEntities } from '../platform/NativeNlpEntities';
import { NativeVisionTools } from '../platform/NativeVisionTools';
import { buildTextSharedData, nativeHarmonyShare } from '../platform/NativeHarmonyShare';
import { toastCenter } from '../models/ToastCenter';
import { StarredStore } from '../models/StarredStore';
import type { StarredSnapshot, StarredSource } from '../core/StarredMessages';
import type { TranscriptItem } from '../core/Domain';
import type { ConversationPhotoRequest } from '../core/MessageImageGallery';
import { ChatAttachments } from '../models/ChatAttachments';
import { SessionRevision, SessionRevisionOutcome } from '../models/SessionRevision';
import type { SessionRevisionRestore } from '../core/SessionRevision';
import { ConversationRevisionLease } from '../core/ConversationRevisionLease';
import { classifyClaudeTakeoverError, claudeTakeoverReasonMessageKey } from '../core/ClaudeTakeover';
import { canMoveQueueItem, canMutateQueueItem, mergeQueuedTakeBackDraft, queueKeepSwapped, queueKeepWithout } from '../core/ComposerQueue';
import type { ComposerQueueState } from '../core/ComposerQueue';
import { btwQuestion } from '../core/SideChat';
import type { SideQuestionQuote } from '../core/SideChat';
import { SlashCommandChoice, SlashContext, typedLocalCommand } from '../core/SlashCommands';
import { pickerAvailable } from '../core/AssistantModelSwitchLogic';
import { sideQuestionTabsStore } from '../models/SideSessions';
import {
  applyComposerDropToDraft,
  crossPaneDropIdentityKey,
  CrossPaneDropPayload,
  formatCrossPaneDropChipLabel,
  normalizeExternalDropToComposer,
  RawDropRecord
} from '../core/DragDropPayload';
import { extractUnifiedDropRecords } from '../models/ConversationWave38Support';
import { Colors } from '../design/Colors';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { tr } from '../design/Strings';

export interface ConversationSlashHost {
  active: boolean;
  model: ClientModel;
  usesSideSplitPane: boolean;
  isAssistantConversationRow: () => boolean;
  slashContext: () => SlashContext;
  executeSlashCommand: (local: SlashCommandChoice) => void;
  setActiveSide: (row: ResourceRow, tabId: string) => void;
  openSideQuestionTab: (quote?: SideQuestionQuote, btw?: string) => void;
  openAssistantModelSheet: (switchMode: boolean) => void;
  openSessionModeMenu: () => void;
}

export function runConversationSlashSubmit(host: ConversationSlashHost, draftText: string): boolean {
  const btw = btwQuestion(draftText);
  if (btw !== undefined && host.model.canAskOnTheSide(host.model.selected)) {
    host.model.updateDraft('');
    if (btw) {
      const owner = host.model, parent = owner.selected;
      owner.askOnTheSide(parent, btw).then((created: ResourceRow) => {
        if (host.active && host.model === owner) {
          host.setActiveSide(created, sideQuestionTabsStore.rememberLiveTab(owner, parent, created));
        }
      }).catch(() => { host.openSideQuestionTab(undefined, btw); });
    } else {
      host.openSideQuestionTab();
    }
    return true;
  }
  const local = typedLocalCommand(host.slashContext(), draftText);
  if (local) { host.executeSlashCommand(local); return true; }
  const trimmed = draftText.trim().toLowerCase();
  if (trimmed !== '/model' && trimmed !== '/switch') return false;
  if (host.isAssistantConversationRow() && pickerAvailable(true, host.model.features)) {
    host.model.updateDraft('');
    host.openAssistantModelSheet(trimmed === '/switch');
    return true;
  }
  if (host.model.selected.kind === 'session') {
    const canSwitch = host.model.features.includes('engine_switch') || host.model.features.includes('launcher_switch');
    if (trimmed === '/switch' && !canSwitch) return false;
    host.model.updateDraft('');
    host.openSessionModeMenu();
    return true;
  }
  return false;
}

export async function runConversationTakeOver(
  uiContext: UIContext,
  model: ClientModel,
  sendCurrent: () => boolean,
  takingOver: boolean,
  setTakingOver: (v: boolean) => void,
  current: () => boolean,
  onOpenResource: (row: ResourceRow) => void
): Promise<void> {
  if (!sendCurrent() || takingOver) return;
  setTakingOver(true);
  try {
    const next = await model.takeOverSession(false, (fresh: boolean): Promise<boolean> => new Promise<boolean>((resolve) => {
      if (!current()) { resolve(false); return; }
      const label = tr(fresh ? 'agent_continue_session' : 'agent_resume_session');
      uiContext.showAlertDialog({
        title: label,
        message: tr(fresh ? 'agent_confirm_continue' : 'agent_confirm_resume'),
        primaryButton: { value: tr('cancel'), action: () => resolve(false) },
        secondaryButton: { value: label, action: () => resolve(current()) },
        cancel: () => resolve(false)
      });
    }), current);
    if (next && current()) onOpenResource(next);
  } catch (error) {
    if (current()) model.reportError(error as Error);
  } finally {
    setTakingOver(false);
  }
}

export async function runConversationTakeOverContinue(
  uiContext: UIContext,
  model: ClientModel,
  sendCurrent: () => boolean,
  takingOver: boolean,
  setTakingOver: (v: boolean) => void,
  current: () => boolean,
  onOpenResource: (row: ResourceRow) => void
): Promise<void> {
  if (!sendCurrent() || takingOver) return;
  setTakingOver(true);
  try {
    const next = await model.takeOverSession(true, (fresh: boolean): Promise<boolean> => new Promise<boolean>((resolve) => {
      if (!current()) { resolve(false); return; }
      const label = tr(fresh ? 'agent_continue_session' : 'agent_resume_session');
      uiContext.showAlertDialog({
        title: label,
        message: tr(fresh ? 'agent_confirm_continue' : 'agent_confirm_resume'),
        primaryButton: { value: tr('cancel'), action: () => resolve(false) },
        secondaryButton: { value: label, action: () => resolve(current()) },
        cancel: () => resolve(false)
      });
    }), current);
    if (next && current()) onOpenResource(next);
  } catch (error) {
    if (current()) model.reportError(error as Error);
  } finally {
    setTakingOver(false);
  }
}

export function showConversationClaudeForkFallbackDialog(
  uiContext: UIContext,
  model: ClientModel,
  messageKey: string,
  current: () => boolean,
  onFork: () => void
): void {
  if (!current()) return;
  if (!model.claudeTakeoverCanForkFallback()) {
    toastCenter.error(tr(messageKey));
    return;
  }
  uiContext.showAlertDialog({
    title: tr('claude_takeover_title'),
    message: tr(messageKey),
    primaryButton: { value: tr('cancel'), action: () => {} },
    secondaryButton: { value: tr('claude_takeover_fork_action'), action: onFork },
    cancel: () => {}
  });
}

export async function runConversationTakeOverClaude(
  uiContext: UIContext,
  model: ClientModel,
  sendCurrent: () => boolean,
  takingOver: boolean,
  setTakingOver: (v: boolean) => void,
  current: () => boolean,
  onOpenResource: (row: ResourceRow) => void,
  onFork: () => void
): Promise<void> {
  if (!sendCurrent() || takingOver) return;
  setTakingOver(true);
  try {
    const plan = await model.prepareClaudeTakeover(current);
    if (!plan || !current()) return;
    if (!plan.can_resume) {
      setTakingOver(false);
      showConversationClaudeForkFallbackDialog(uiContext, model, claudeTakeoverReasonMessageKey(plan.reason), current, onFork);
      return;
    }
    const confirmed = await new Promise<boolean>((resolve) => {
      if (!current()) { resolve(false); return; }
      uiContext.showAlertDialog({
        title: tr('claude_takeover_title'),
        message: tr(plan.running ? 'claude_takeover_running_confirm' : 'claude_takeover_stopped_confirm'),
        primaryButton: { value: tr('cancel'), action: () => resolve(false) },
        secondaryButton: { value: tr('claude_takeover_confirm'), action: () => resolve(current()) },
        cancel: () => resolve(false)
      });
    });
    if (!confirmed || !current()) return;
    const resumed = await model.commitClaudeTakeover(plan.token, true, current);
    if (resumed && current()) {
      Haptics.success();
      toastCenter.success(tr('claude_takeover_done'));
      onOpenResource(resumed);
    }
  } catch (error) {
    if (!current()) return;
    if (error instanceof Error && error.message === 'pending_action' || (error instanceof HttpFailure && error.resultUnknown)) {
      model.reportError(error as Error);
      return;
    }
    const status = error instanceof HttpFailure ? error.status : 0;
    const code = error instanceof HttpFailure ? error.code : '';
    const info = classifyClaudeTakeoverError(status, code);
    if (info.offerForkFallback && model.claudeTakeoverCanForkFallback()) {
      setTakingOver(false);
      showConversationClaudeForkFallbackDialog(uiContext, model, info.messageKey, current, onFork);
      return;
    }
    toastCenter.error(tr(info.messageKey));
  } finally {
    setTakingOver(false);
  }
}

export async function runConversationForkClaudeFallback(
  model: ClientModel,
  sendCurrent: () => boolean,
  takingOver: boolean,
  setTakingOver: (v: boolean) => void,
  current: () => boolean,
  onOpenResource: (row: ResourceRow) => void
): Promise<void> {
  if (!sendCurrent() || takingOver) return;
  setTakingOver(true);
  try {
    const branched = await model.forkClaudeTakeoverFallback(current);
    if (branched && current()) {
      Haptics.success();
      toastCenter.success(tr('claude_takeover_forked'));
      onOpenResource(branched);
    }
  } catch (error) {
    if (current()) model.reportError(error as Error);
  } finally {
    setTakingOver(false);
  }
}

export interface ConversationRewindHost {
  uiContext: UIContext;
  model: ClientModel;
  revisions: SessionRevision;
  isAssistantConversationRow: () => boolean;
  revisionLeaseCurrent: (lease: ConversationRevisionLease, message: ChatMessage) => boolean;
  clearRevisionNotices: () => void;
  onRewindFinished: (outcome: SessionRevisionOutcome, lease: ConversationRevisionLease, message: ChatMessage) => Promise<void>;
}

export function runConversationConfirmRewind(
  host: ConversationRewindHost,
  message: ChatMessage,
  restore: SessionRevisionRestore,
  lease: ConversationRevisionLease
): void {
  const id = lease.itemId, fingerprint = lease.fingerprint;
  if (!host.revisionLeaseCurrent(lease, message) || !host.revisions.canRewind(id)) return;
  if (restore === 'code_and_conversation' && !host.revisions.canRewindCode(id)) return;
  const notice = host.revisions.confirmNotice(id);
  const isAssistant = notice === 'assistant_baseline' || host.isAssistantConversationRow();
  const counts = host.revisions.laterTurnCounts(id);
  const titleKey = restore === 'code_and_conversation' ? 'rewind_code_chat' : 'rewind_to_here';
  const consequenceKey = restore === 'code_and_conversation'
    ? 'rewind_code_consequence'
    : isAssistant ? 'rewind_assistant_consequence' : 'rewind_chat_consequence';
  const header = isAssistant
    ? (host.model.selected.title || tr('persona'))
    : (host.model.machineName(host.model.selected.machine) + (host.model.selected.path ? '\n' + host.model.selected.path : ''));
  const hiddenNote = counts.hiddenBackgroundTurns > 0
    ? '\n' + tr('edit_notice_hidden_turns').replace('{count}', String(counts.hiddenBackgroundTurns))
    : '';
  host.uiContext.showAlertDialog({
    title: tr(titleKey),
    message: header + '\n\n' + tr(consequenceKey) + hiddenNote + (message.text ? '\n\n' + message.text : ''),
    primaryButton: { value: tr('cancel'), action: () => {} },
    secondaryButton: {
      value: tr('confirm'),
      fontColor: restore === 'code_and_conversation' ? Colors.danger : undefined,
      action: () => {
        if (!host.revisionLeaseCurrent(lease, message) || !host.revisions.canRewind(id)) return;
        host.clearRevisionNotices();
        host.revisions.rewind(id, restore, fingerprint, 'rewind').then((outcome: SessionRevisionOutcome) => {
          void host.onRewindFinished(outcome, lease, message);
        });
      }
    }
  });
}

export async function runConversationCreateTodoFromSelection(
  model: ClientModel,
  selectedText: string
): Promise<void> {
  const prefill = await NativeNlpEntities.extractTodoPrefill(selectedText);
  const applyAuto = prefill.source === 'native_nlp';
  const dueDate = applyAuto ? prefill.dueDate : '';
  const dueAt = applyAuto ? prefill.dueAt : '';
  const location = applyAuto ? prefill.location : '';
  const created = await model.createTodoFromText(
    selectedText,
    model.selected.title || tr('persona'),
    dueDate,
    dueAt,
    location,
    tr('nlp_location_note_prefix')
  );
  if (created) {
    Haptics.success();
    const dueShown = dueAt ? dueAt.slice(0, 16).replace('T', ' ') : dueDate;
    toastCenter.success(dueShown ? tr('todo_created_with_due_toast').replace('{value}', dueShown) : tr('todo_created_toast'));
  } else {
    Haptics.error();
    toastCenter.error(tr('failed'));
  }
}

export async function runConversationOcr(
  owner: ClientModel,
  isCurrent: (generation: number, scope: string, target: string) => boolean,
  onInsertText: (text: string) => void
): Promise<void> {
  const generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
  const res = await NativeVisionTools.pickImageAndRecognizeText();
  if (!isCurrent(generation, scope, target) || res.cancelled) return;
  if (!res.supported) { toastCenter.show(tr('vision_unavailable')); return; }
  if (!res.text) { toastCenter.show(tr('image_inspector_no_text')); return; }
  Haptics.success();
  onInsertText(res.text);
  toastCenter.success(tr('vision_ocr_inserted'));
}

export async function runConversationQueueSendNow(
  owner: ClientModel,
  row: ResourceRow,
  busyKey: string,
  getBusyTarget: () => string,
  setBusyTarget: (v: string) => void,
  stillCurrent: (gen: number, scope: string, target: string) => boolean
): Promise<void> {
  if (!row || !row.machine || !(row.session || row.id)) return;
  if (!busyKey || getBusyTarget() === busyKey) return;
  const generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
  const admit = (): boolean => stillCurrent(generation, scope, target);
  setBusyTarget(busyKey);
  let sent = false;
  try {
    await owner.repo().call(
      '/api/v1/sessions/' + encodeURIComponent(row.machine) + '/' + encodeURIComponent(row.session || row.id) + '/queue/send-now',
      'POST', {}, '', admit, false, undefined, true
    );
    sent = true;
  } catch (error) {
    if (stillCurrent(generation, scope, target)) {
      owner.reportError(error as Error);
      toastCenter.error(tr(owner.error || 'failed'));
    }
  } finally {
    if (getBusyTarget() === busyKey) setBusyTarget('');
  }
  if (sent && stillCurrent(generation, scope, target)) {
    try { await owner.refresh(); } catch (_) {}
  }
}

export async function runConversationMutateQueued(
  owner: ClientModel,
  row: ResourceRow,
  queueState: ComposerQueueState,
  index: number,
  action: 'edit' | 'delete' | 'move',
  delta: -1 | 1,
  busyKey: string,
  getBusyTarget: () => string,
  setBusyTarget: (v: string) => void,
  stillCurrent: (gen: number, scope: string, target: string) => boolean
): Promise<void> {
  if (!row || !row.machine || !(row.session || row.id)) return;
  if (index < 0 || index >= queueState.items.length) return;
  const srcItem = queueState.items[index];
  if (!srcItem || srcItem.relayed || !canMutateQueueItem(queueState.ownCount, index, srcItem.unconfirmed === true)) return;
  if ((action === 'edit' || action === 'delete') && !queueState.editableQueue) return;
  if (action === 'move' && !canMoveQueueItem(queueState, index, delta)) return;
  const keep = action === 'move' ? queueKeepSwapped(queueState.ownCount, index, delta) : queueKeepWithout(queueState.ownCount, index);
  if (action === 'move' && !keep.length) return;
  const path = '/api/v1/sessions/' + encodeURIComponent(row.machine) + '/' + encodeURIComponent(row.session || row.id) + '/queue';
  if (owner.operationBlocked(path)) { toastCenter.error(tr('pending_action')); return; }
  if (!busyKey || getBusyTarget() === busyKey) return;
  const generation = owner.connectionGeneration(), scope = owner.scope(), target = owner.target();
  const admit = (): boolean => stillCurrent(generation, scope, target);
  setBusyTarget(busyKey);
  let mutated = false;
  try {
    const response = await owner.repo().call(path, 'POST', Wire.payload(['keep'], [keep]), '', admit, false, undefined, true);
    mutated = true;
    if (stillCurrent(generation, scope, target)) {
      if (action === 'edit') {
        const pulled = Wire.strings(response, 'queue');
        const taken = (index < pulled.length ? pulled[index] : '') || queueState.items[index]?.text || '';
        owner.updateDraft(mergeQueuedTakeBackDraft(owner.draft, taken));
        Haptics.success();
        toastCenter.success(tr('composer_queue_taken_back'));
      } else if (action === 'delete') {
        Haptics.success();
        toastCenter.success(tr('composer_queue_deleted'));
      } else {
        Haptics.tap();
      }
    }
  } catch (error) {
    if (stillCurrent(generation, scope, target)) {
      owner.reportError(error as Error);
      Haptics.error();
      toastCenter.error(tr(owner.error || 'failed'));
    }
  } finally {
    if (getBusyTarget() === busyKey) setBusyTarget('');
  }
  if (mutated && stillCurrent(generation, scope, target)) {
    try { await owner.refresh(); } catch (_) {}
  }
}

export interface ConversationDropHost {
  model: ClientModel;
  attachments: ChatAttachments;
  canAcceptDrop: boolean;
  getDroppedChipsTargetKey: () => string;
  setDroppedChipsTargetKey: (v: string) => void;
  getDroppedRefChips: () => CrossPaneDropPayload[];
  setDroppedRefChips: (chips: CrossPaneDropPayload[]) => void;
  droppedRefSnippets: Map<string, string>;
  dropChipKey: (item: CrossPaneDropPayload) => string;
}

export function runConversationComposerDrop(host: ConversationDropHost, event: DragEvent): void {
  if (!host.canAcceptDrop) {
    event.setResult(DragResult.DRAG_FAILED);
    return;
  }
  let rawRecords: RawDropRecord[] = [];
  try {
    rawRecords = extractUnifiedDropRecords(event.getData() as unifiedDataChannel.UnifiedData | undefined);
  } catch (_) {
    rawRecords = [];
  }
  const currentKey = host.model.selected?.key() || '';
  const sameTarget = currentKey === host.getDroppedChipsTargetKey();
  const existingKeys: Set<string> = new Set();
  if (sameTarget) {
    const currentChips = host.getDroppedRefChips();
    for (let i = 0; i < currentChips.length; i++) {
      existingKeys.add(host.dropChipKey(currentChips[i]));
    }
  }
  const norm = normalizeExternalDropToComposer(rawRecords, existingKeys);
  let nextChips: CrossPaneDropPayload[] = [];
  if (norm.structured.length > 0) {
    if (!sameTarget) {
      host.setDroppedChipsTargetKey(currentKey);
      host.setDroppedRefChips([]);
      host.droppedRefSnippets.clear();
    }
    nextChips = host.getDroppedRefChips().slice();
  }
  const applied = applyComposerDropToDraft(host.model.draft, norm, Tokens.maxMessage, existingKeys);
  let handled = 0;
  let firstStructured: CrossPaneDropPayload | undefined = undefined;
  if (applied.acceptedStructured.length > 0) {
    for (let i = 0; i < applied.acceptedStructured.length; i++) {
      const item = applied.acceptedStructured[i];
      const snippet = applied.acceptedSnippets[i];
      const chipKey = host.dropChipKey(item);
      host.droppedRefSnippets.set(chipKey, snippet);
      existingKeys.add(chipKey);
      nextChips.push(item);
      if (!firstStructured) firstStructured = item;
      handled++;
    }
    host.setDroppedRefChips(nextChips);
  }
  if (applied.acceptedPlainCount > 0) {
    handled += applied.acceptedPlainCount;
  }
  if (handled > 0 && applied.nextDraft !== host.model.draft) {
    host.model.updateDraft(applied.nextDraft);
  }
  if (norm.attachments.length > 0 && !host.model.demo) {
    host.attachments.addDroppedUris(norm.attachments).catch(() => {});
    handled++;
  }
  const totalRejected = norm.rejectedCount;
  if (handled === 0) {
    if (applied.capacityRejectedCount > 0) {
      event.setResult(DragResult.DRAG_FAILED);
      Haptics.semantic('drop_limit_hit');
      toastCenter.info(tr('composer_drop_limit_reached'));
      return;
    }
    if (norm.duplicateExistingCount > 0 && totalRejected === 0 && !(host.model.demo && norm.attachments.length > 0)) {
      // Supported repeat drop of already-present references is an intentional quiet no-op.
      event.setResult(DragResult.DRAG_SUCCESSFUL);
      return;
    }
    event.setResult(DragResult.DRAG_FAILED);
    if (totalRejected > 0 || (host.model.demo && norm.attachments.length > 0)) {
      Haptics.semantic('action_blocked');
      toastCenter.error(tr('composer_drop_rejected'));
    }
    return;
  }
  if (applied.capacityRejectedCount > 0) {
    Haptics.semantic('drop_limit_hit');
    toastCenter.info(tr('composer_drop_limit_reached'));
  } else {
    Haptics.semantic('drop_accept');
    if (firstStructured && firstStructured.kind === 'code_file') {
      toastCenter.success(tr('dnd_dropped_file_toast').replace('{file}', formatCrossPaneDropChipLabel(firstStructured)));
    } else if (firstStructured) {
      toastCenter.success(tr('dnd_dropped_context_toast').replace('{title}', formatCrossPaneDropChipLabel(firstStructured)));
    } else {
      toastCenter.success(tr('composer_drop_added'));
    }
  }
  event.setResult(DragResult.DRAG_SUCCESSFUL);
}

export async function runConversationToggleMessageStar(
  model: ClientModel,
  starred: StarredStore,
  source: StarredSource,
  message: ChatMessage,
  composerAgentName: string
): Promise<void> {
  if (starred.isStarred(model, source)) {
    await starred.remove(model, source);
    return;
  }
  const speaker = message.role === 'user'
    ? tr('chat_lift_me')
    : (composerAgentName || tr(model.selected.kind === 'conversation' ? 'persona' : 'assistant'));
  const writtenAt = message.at > 0 ? new Date(message.at).toISOString() : undefined;
  const itemSeq = model.transcriptItems().find((it: TranscriptItem) => it.id === source.item_id)?.seq;
  const draft: StarredSnapshot = {
    id: '',
    machine_id: source.machine_id,
    session_id: source.session_id,
    item_id: source.item_id,
    conversation: source.conversation,
    source_fingerprint: source.source_fingerprint,
    seq: itemSeq,
    role: message.role,
    title: model.selected.title || tr('conversation'),
    speaker,
    source_manager: model.profile.manager || undefined,
    written_at: writtenAt,
    text: message.text
  };
  await starred.add(model, draft);
}

export function runConversationEditMessageAsNew(
  uiContext: UIContext,
  model: ClientModel,
  message: ChatMessage,
  stillCurrent: () => boolean,
  onApplied: () => void,
  onCacheError: () => void
): void {
  const text = message.text;
  if (!text || message.ownerTarget !== model.target()) return;
  const apply = (): void => {
    model.updateDraft(text);
    model.persistDraft().catch(() => { onCacheError(); });
    onApplied();
  };
  if (!model.draft.trim() || model.draft === text) {
    apply();
    return;
  }
  const target = model.target(), generation = model.connectionGeneration(), scope = model.scope();
  uiContext.showAlertDialog({
    title: tr('edit_as_new'),
    message: tr('replace_draft'),
    primaryButton: { value: tr('cancel'), action: () => {} },
    secondaryButton: {
      value: tr('confirm'),
      action: () => {
        if (stillCurrent() && model.owns(generation, scope) && model.target() === target) apply();
      }
    }
  });
}

export interface ConversationSharePayloadLike {
  readonly title: string;
  readonly text: string;
}

export function runConversationSyncHarmonyShare(
  uiContext: UIContext,
  providerId: string,
  mounted: boolean,
  active: boolean,
  demo: boolean,
  buildPayload: () => ConversationSharePayloadLike | undefined
): void {
  if (!mounted || !active) {
    nativeHarmonyShare.unregister(providerId);
    return;
  }
  const winId = nativeHarmonyShare.resolveWindowId(uiContext);
  if (winId <= 0) return;
  nativeHarmonyShare.register(providerId, winId, async () => {
    const payload = buildPayload();
    if (!payload) {
      return { clarifyMessage: tr(demo ? 'harmony_share_demo_blocked' : 'harmony_share_empty') };
    }
    const data = buildTextSharedData(payload.title, payload.text);
    if (!data) return { clarifyMessage: tr('harmony_share_empty') };
    return { data };
  });
}

export interface ConversationAnnotationDialogHost {
  uiContext: UIContext;
  reduceMotion: boolean;
  setDialog: (d: promptAction.DialogController) => void;
  getDialog: () => promptAction.DialogController | undefined;
  setDialogId: (id: number) => void;
  isStillMountedActive: () => boolean;
  onDidDisappear: (d: promptAction.DialogController) => void;
  onContent: (d: promptAction.DialogController, u: UIContext) => void;
}

export function presentConversationAnnotationDialog(host: ConversationAnnotationDialogHost): void {
  const uiContext = host.uiContext;
  const dialog = new promptAction.DialogController();
  host.setDialog(dialog);
  host.setDialogId(-1);
  uiContext.getPromptAction().presentCustomDialog(
    () => host.onContent(dialog, uiContext),
    dialog,
    {
      width: '100%',
      height: '100%',
      alignment: DialogAlignment.Center,
      cornerRadius: 0,
      maskColor: Color.Transparent,
      backgroundColor: Color.Transparent,
      backgroundBlurStyle: BlurStyle.NONE,
      transition: host.reduceMotion ? TransitionEffect.IDENTITY : TransitionEffect.OPACITY.animation({ duration: 160 }),
      onDidDisappear: () => host.onDidDisappear(dialog)
    }
  ).then((dialogId: number) => {
    if (host.getDialog() !== dialog) {
      try { uiContext.getPromptAction().closeCustomDialog(dialogId); } catch (_) {}
      return;
    }
    host.setDialogId(dialogId);
  }).catch(() => {
    if (host.getDialog() !== dialog) return;
    host.onDidDisappear(dialog);
    if (host.isStillMountedActive()) {
      uiContext.getPromptAction().showToast({ message: tr('preview_unavailable') });
    }
  });
}

export function presentConversationPhotoDialog(
  uiContext: UIContext,
  request: ConversationPhotoRequest,
  reduceMotion: boolean,
  revealDurationMs: number,
  setDialog: (d: promptAction.DialogController) => void,
  getDialog: () => promptAction.DialogController | undefined,
  onDidDisappear: (d: promptAction.DialogController) => void,
  isStillMountedActive: () => boolean,
  onContent: (d: promptAction.DialogController) => void
): void {
  const dialog = new promptAction.DialogController();
  setDialog(dialog);
  uiContext.getPromptAction().presentCustomDialog(() => onContent(dialog), dialog, {
    width: '100%',
    height: '100%',
    alignment: DialogAlignment.Center,
    cornerRadius: 0,
    maskColor: Color.Transparent,
    backgroundColor: Color.Transparent,
    backgroundBlurStyle: BlurStyle.NONE,
    transition: reduceMotion
      ? TransitionEffect.IDENTITY
      : TransitionEffect.OPACITY.combine(TransitionEffect.scale({ x: 0.94, y: 0.94 })).animation({ duration: revealDurationMs }),
    onDidDisappear: () => onDidDisappear(dialog)
  }).then(() => {
    if (getDialog() !== dialog) dialog.close();
  }).catch(() => {
    if (getDialog() !== dialog) return;
    onDidDisappear(dialog);
    if (isStillMountedActive()) uiContext.getPromptAction().showToast({ message: tr('preview_unavailable') });
  });
}

export function stripConversationDroppedSnippet(draft: string, snippet: string): string {
  if (!snippet || !draft.includes(snippet)) return draft;
  const idx = draft.indexOf(snippet);
  const before = draft.slice(0, idx);
  const after = draft.slice(idx + snippet.length);
  return (before.replace(/[ \t]+$/, '') +
    (before.trim() && after.trim() && !before.endsWith('\n') && !after.startsWith('\n') ? '\n' : '') +
    after.replace(/^[ \t]+/, '')).replace(/\n{3,}/g, '\n\n').trim();
}

export function conversationDropChipKey(payload: CrossPaneDropPayload): string {
  return crossPaneDropIdentityKey(payload);
}

export function conversationDropChipSymbol(payload: CrossPaneDropPayload): Resource {
  if (payload.kind === 'code_file') return Symbols.document;
  if (payload.kind === 'inbox_item') return Symbols.inbox;
  if (payload.kind === 'meeting_item') return Symbols.calendar;
  if (payload.kind === 'agent_session' || payload.kind === 'swarm_worker') return Symbols.agents;
  return $r('sys.symbol.list_checkmark');
}


import { common } from '@kit.AbilityKit';
import { KeyCode } from '@kit.InputKit';
import { UIContext } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { photoAccessHelper } from '@kit.MediaLibraryKit';
import { detectBarcode, scanBarcode, scanCore } from '@kit.ScanKit';
import { BusinessError } from '@kit.BasicServicesKit';
import type { OutboundVoiceStartRequest } from '../core/UrgentCallSession';
import { ClientModel } from '../models/ClientModel';
import { ResourceRow, Wire } from '../models/Wire';
import { ProjectCatalog, ProjectWorktree } from '../models/ProjectCatalog';
import { NavigationContext } from '../models/NavigationContext';
import { AgentReconnectRetryCoordinator, AgentStartBlocker, resolveDefaultAgentFolder } from '../core/NewAgentStart';
import { Pairing, PairingTarget } from '../platform/Pairing';
import { PairingSsh } from '../models/PairingSsh';
import { phonePasswordLogin } from '../platform/PhonePasswordLogin';
import { isPairingAddress } from '../core/WireCompatibility';
import { deviceFeatures } from '../models/DeviceFeatures';
import { urgentCallCenter } from '../models/UrgentCallCenter';
import { nativeVoipCall } from '../platform/NativeVoipCall';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { tr, trError } from '../design/Strings';
import { CONTINUATION_STATE_VERSION, decodeContinuationState, restoreContinuationScroll } from '../core/ContinuationState';
import { formatSharedDraftText } from '../core/XiaoYiRoutes';
import type { ShareHandoffClaim, ShareHandoffEnvelope } from '../core/ShareExtensionFlow';
import { formatSharedMediaUrisSummary } from '../core/ShareExtensionFlow';
import type { StarredSnapshot } from '../core/StarredMessages';
import type { ExtensionUINavigationEffect } from '../models/ExtensionUI';
import type { ExtensionOpenTarget } from '../core/ExtensionLinks';

export function resolveIndexShortcutKeyName(keyCode: number): string {
  if (keyCode === KeyCode.KEYCODE_ESCAPE) return 'escape';
  if (keyCode === KeyCode.KEYCODE_F6) return 'f6';
  if (keyCode === KeyCode.KEYCODE_TAB) return 'tab';
  if (keyCode === KeyCode.KEYCODE_SLASH) return '/';
  if (keyCode === KeyCode.KEYCODE_A) return 'a';
  if (keyCode === KeyCode.KEYCODE_E) return 'e';
  if (keyCode === KeyCode.KEYCODE_F) return 'f';
  if (keyCode === KeyCode.KEYCODE_J) return 'j';
  if (keyCode === KeyCode.KEYCODE_SPACE) return 'space';
  if (keyCode === KeyCode.KEYCODE_K) return 'k';
  if (keyCode === KeyCode.KEYCODE_N) return 'n';
  if (keyCode === KeyCode.KEYCODE_I) return 'i';
  if (keyCode === KeyCode.KEYCODE_1) return '1';
  if (keyCode === KeyCode.KEYCODE_2) return '2';
  if (keyCode === KeyCode.KEYCODE_3) return '3';
  if (keyCode === KeyCode.KEYCODE_0) return '0';
  if (keyCode === KeyCode.KEYCODE_LEFT_BRACKET) return '[';
  if (keyCode === KeyCode.KEYCODE_RIGHT_BRACKET) return ']';
  return '';
}

export interface PairFailureResolution {
  readonly diagnosticCode: string;
  readonly errorKey: string;
  readonly expandAccess: boolean;
}

export function classifyIndexPairFailure(error: Error): PairFailureResolution {
  const cause = error as Object as Record<string, Object>;
  const raw = cause['code'];
  const name = typeof raw === 'string' && raw ? raw : error.message;
  const diagnosticCode = name && /^[a-z_0-9]{1,64}$/.test(name) ? name :
    typeof raw === 'number' ? String(raw) : 'pairing_failed';
  if (['cloudflare_access_required', 'cloudflare_access_rejected', 'cloudflare_access_incomplete', 'cloudflare_access_invalid'].includes(name)) {
    return { diagnosticCode, errorKey: name, expandAccess: true };
  }
  return {
    diagnosticCode,
    errorKey: name && name.startsWith('ssh_') && tr(name) !== name ? name : 'connection_failed',
    expandAccess: false
  };
}

export function resolveStarredRowForOpen(star: StarredSnapshot, model: ClientModel): ResourceRow {
  const pool = star.conversation === 'agent' ? model.sessions : model.conversations;
  const existing = pool.find((row: ResourceRow) =>
    row.machine === star.machine_id && (row.session || row.id) === star.session_id
  );
  if (existing) return existing;
  const kind = star.conversation === 'agent' ? 'session' : 'conversation';
  const data = Wire.payload(
    ['id', 'session_id', 'machine_id', 'manager', 'title'],
    [star.session_id, star.session_id, star.machine_id, star.source_manager || model.profile.manager, star.title || tr('conversation')]
  );
  const fallbackRow = ResourceRow.from(data, kind);
  fallbackRow.group = model.profile.id;
  fallbackRow.manager = star.source_manager || model.profile.manager;
  fallbackRow.machine = star.machine_id;
  fallbackRow.session = star.session_id;
  return fallbackRow;
}

export async function runForkCurrentChat(
  owner: ClientModel,
  isCurrent: (targetOwner: ClientModel, gen: number, scope: string, key: string) => boolean,
  getBusyKey: () => string,
  setBusyKey: (k: string) => void,
  stillCurrentModel: (targetOwner: ClientModel, gen: number, scope: string) => boolean,
  onForked: (row: ResourceRow) => void
): Promise<void> {
  const row = owner.selected;
  const machine = row.machine, sid = row.session || row.id;
  if (!owner.connected || !owner.isChat() || !machine || !sid) return;
  const data = row.data();
  const isSubagent = sid.includes('@') || Wire.bool(data, 'is_subagent') || Wire.text(data, 'source_kind') === 'subagent_transcript';
  const isMain = row.kind === 'conversation' && sid === owner.mainId && (!owner.mainMachineId || machine === owner.mainMachineId);
  if (isMain || isSubagent || (!owner.demo && !Wire.bool(data, 'can_fork'))) return;
  const path = '/api/v1/sessions/' + encodeURIComponent(machine) + '/' + encodeURIComponent(sid) + '/fork';
  if (owner.operationBlocked(path)) {
    toastCenter.error(tr('pending_action'));
    return;
  }
  const busyKey = JSON.stringify([owner.scope(), owner.connectionGeneration(), machine, sid]);
  if (getBusyKey() === busyKey) return;
  const generation = owner.connectionGeneration(), scope = owner.scope(), selectedKey = row.key();
  const admit = (): boolean => isCurrent(owner, generation, scope, selectedKey);
  setBusyKey(busyKey);
  try {
    const response = await owner.repo().call(path, 'POST', {}, util.generateRandomUUID(), admit);
    if (!stillCurrentModel(owner, generation, scope)) return;
    const forkedId = Wire.text(response, 'session_id');
    if (!forkedId || forkedId === sid) {
      toastCenter.error(tr('result_unknown'));
      return;
    }
    const payload = Wire.payload(
      ['id', 'session_id', 'machine_id', 'manager', 'title', 'cwd', 'status', 'state', 'can_fork'],
      [forkedId, forkedId, machine, owner.profile.manager, Wire.text(response, 'title') || row.title, row.path, 'idle', 'idle', true]
    );
    const forkedRow = ResourceRow.from(payload, row.kind);
    forkedRow.group = row.group || owner.profile.id;
    forkedRow.manager = row.manager || owner.profile.manager;
    forkedRow.machine = machine;
    forkedRow.session = forkedId;
    forkedRow.path = row.path;
    Haptics.success();
    toastCenter.success(tr('fork_chat_done_toast'));
    owner.refresh().catch(() => {});
    onForked(forkedRow);
  } catch (error) {
    if (stillCurrentModel(owner, generation, scope)) {
      owner.reportError(error as Error);
      Haptics.error();
      toastCenter.error(trError(owner.error || 'failed'));
    }
  } finally {
    if (getBusyKey() === busyKey) setBusyKey('');
  }
}

export async function runInterruptSessionFromWorkbench(
  model: ClientModel,
  row: ResourceRow,
  getBusyKey: () => string,
  setBusyKey: (k: string) => void
): Promise<void> {
  if (row.kind !== 'session') return;
  const rowKey = row.key();
  if (!rowKey || getBusyKey() === rowKey) return;
  setBusyKey(rowKey);
  let owner: ClientModel = model;
  try {
    owner = row.manager || (row.group && row.group !== model.profile.id)
      ? await model.viewFor(row)
      : model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const sessionId = row.session || row.id;
    if (!owner.owns(generation, scope) || !owner.canInterruptSession(row)) return;
    if (owner.selected.key() === rowKey && owner.canStop()) {
      const stopped = await owner.stop((): boolean => owner.owns(generation, scope));
      if (stopped && owner.owns(generation, scope)) {
        toastCenter.show(tr('fold_interrupt_agent'), 'info');
      } else if (!stopped && owner.owns(generation, scope) && owner.error) {
        toastCenter.error(trError(owner.error));
      }
      return;
    }
    const path = '/api/v1/sessions/' + encodeURIComponent(row.machine) + '/' + encodeURIComponent(sessionId) + '/interrupt';
    if (owner.operationBlocked(path)) return;
    const admit = (): boolean => owner.owns(generation, scope) && owner.connected && owner.canInterruptSession(row);
    await owner.repo().call(path, 'POST', Wire.payload([], []), '', admit);
    if (!owner.owns(generation, scope)) return;
    await owner.refresh();
    if (!owner.owns(generation, scope)) return;
    toastCenter.show(tr('fold_interrupt_agent'), 'info');
  } catch (error) {
    owner.reportError(error as Error);
    toastCenter.error(trError(owner.error || (error as Error).message || 'failed'));
  } finally {
    if (getBusyKey() === rowKey) {
      setBusyKey('');
    }
  }
}

export interface IndexXiaoYiRouteHost {
  model: ClientModel;
  navigationRestoredScope: string;
  wide: () => boolean;
  closeOverlays: () => void;
  openTokenUsage: () => void;
  openFullSearch: () => void;
  openSpace: (space: string) => void;
  newConversation: () => void;
  routeOverview: (place: string, tab: string) => void;
  openLinkedResource: (row: ResourceRow) => void;
  openSpeechSetup: () => void;
  openSettings: (page: string, fromPlace?: boolean) => void;
  openPhoneSettingsPage: (page: string) => void;
  openInboxHistory: (focus?: string) => void;
  showToast: (message: string) => void;
  openMain: () => Promise<void>;
}

export function dispatchXiaoYiRoute(host: IndexXiaoYiRouteHost): void {
  const model = host.model;
  if (!model.pendingXiaoYiRoute || !model.ready) return;
  const parsed = Wire.parse(model.pendingXiaoYiRoute);
  const dest = Wire.text(parsed, 'dest');
  if (!dest) { model.pendingXiaoYiRoute = ''; return; }
  if (dest !== 'settings_xiaoyi' && (!model.profile.id || host.navigationRestoredScope !== model.scope())) return;
  model.pendingXiaoYiRoute = '';
  // Session and meetings resolve the addressed owner below. Other destinations operate on
  // the current model only: neither a delayed XiaoYi receipt nor an old widget card may open
  // another workspace or manager.
  const card = Wire.bool(parsed, 'cardRoute');
  const profile = Wire.text(parsed, 'profile');
  const manager = Wire.text(parsed, 'manager');
  if (card && (profile || manager) && !profile) return;
  if (dest !== 'session' && dest !== 'meetings') {
    if ((profile && profile !== model.profile.id) ||
      (manager && (!profile || manager !== (model.profile.manager || '')))) return;
    if (card && profile && (model.profile.manager || '') !== manager) return;
  }
  host.closeOverlays();
  if (dest === 'usage') { host.openTokenUsage(); return; }
  if (dest === 'search') { host.openFullSearch(); return; }
  if (dest === 'assistant') { host.openSpace('persona'); return; }
  if (dest === 'new_chat') { host.openSpace('persona'); host.newConversation(); return; }
  if (dest === 'machines') { host.routeOverview('resources', 'computers'); return; }
  if (dest === 'agents') { host.openSpace('agents'); return; }
  if (dest === 'session') {
    const machine = Wire.text(parsed, 'machine'), session = Wire.text(parsed, 'session');
    const targetProfile = profile || (card ? '' : model.profile.id);
    const targetManager = manager || (!card && targetProfile === model.profile.id ? model.profile.manager : '');
    if (targetProfile && machine && session) {
      model.openNotification(Wire.payload(['profile', 'manager', 'machine', 'session'], [targetProfile, targetManager, machine, session])).catch(() => {});
    }
    return;
  }
  if (dest === 'todos' && model.todosPageVisible()) {
    const todoId = Wire.text(parsed, 'todoId');
    if (todoId) {
      const todo = model.todos.find((r: ResourceRow) => r.id === todoId);
      if (todo) { host.openLinkedResource(todo); return; }
    }
  }
  if (dest === 'todos') { host.openSpace(model.todosPageVisible() ? 'todo' : 'persona'); return; }
  if (dest === 'meetings') {
    if (manager && !profile) return;
    if (profile && (model.profile.id !== profile || ((card || manager) && (model.profile.manager || '') !== manager))) {
      model.prepareShareHandoffTarget(profile, manager).then((ok: boolean) => {
        // The generic handoff treats an absent manager as the saved default, but a scoped card does not.
        if (ok && (!card || (model.profile.id === profile && (model.profile.manager || '') === manager))) host.openSpace('recordings');
      }).catch(() => {});
      return;
    }
    host.openSpace('recordings');
    return;
  }
  if (dest === 'knowledge') { host.openSpace(model.knowledgePageVisible() ? 'knowledge' : 'persona'); return; }
  if (dest === 'health') { host.openSpace('health'); return; }
  if (dest === 'voice' || dest === 'call') {
    if (!deviceFeatures.canStartVoice() && !model.demo && deviceFeatures.voiceCallsOffer) {
      host.openSpeechSetup();
    } else {
      host.openSettings('voice', true);
    }
    return;
  }
  if (dest === 'inbox_history' || dest === 'notifications') { host.openInboxHistory(Wire.text(parsed, 'focus')); return; }
  if (dest === 'inbox') { host.openSpace(model.inboxPageVisible() ? 'inbox' : 'persona'); return; }
  if (dest === 'recording') {
    if (!model.isRecordingModuleAllowed()) {
      // Fail closed on recording starts when the Hub's recording module is off (#15985 / #15978);
      // stored recordings stay readable and an active recording stays stoppable.
      host.showToast(tr('xiaoyi_recording_module_off'));
    }
    host.openSpace('recordings');
    return;
  }
  if (dest === 'dictate') { host.openSpace('persona'); host.newConversation(); return; }
  if (dest === 'settings_xiaoyi' || dest === 'watches') {
    const page = dest === 'settings_xiaoyi' ? 'phone_xiaoyi' : 'assistant_watches';
    if (!host.wide() || !model.profile.id) host.openPhoneSettingsPage(page);
    else host.openSettings(page);
    return;
  }
  if (dest === 'share') {
    const sharedText = formatSharedDraftText(Wire.text(parsed, 'title'), Wire.text(parsed, 'text'), Wire.text(parsed, 'url'));
    host.openSpace('persona');
    if (sharedText) {
      const scope = model.scope(), generation = model.connectionGeneration();
      host.openMain().then(() => {
        if (host.model === model && model.owns(generation, scope)) {
          const current = model.draft.trim();
          const next = !current ? sharedText : current.includes(sharedText) ? model.draft : current + '\n\n' + sharedText;
          model.updateDraft(next);
        }
      }).catch(() => {});
    }
  }
}

export interface IndexContinuationHost {
  model: ClientModel;
  navigationRestoredScope: string;
  supportsFoldInspector: boolean;
  closeOverlays: () => void;
  openPickedChat: (row: ResourceRow) => void;
  openSpace: (space: string) => void;
  switchFoldWorkbenchTab: (tab: number) => void;
  setFoldInspectorOpen?: (open: boolean) => void;
  setFoldWorkbenchTab?: (tab: number) => void;
}

export function dispatchPendingContinuation(host: IndexContinuationHost): void {
  const model = host.model;
  if (!model.pendingContinuation || !model.ready) return;
  restoreContinuationScroll();
  const state = decodeContinuationState(model.pendingContinuation);
  if (!state || state.version !== CONTINUATION_STATE_VERSION || (state.demoMode !== model.demo && (model.demo || !!model.profile.id))) {
    model.pendingContinuation = '';
    model.clearPendingContinuationDraft();
    return;
  }
  if (state.demoMode && !model.demo) model.useDemo();
  const currentScope = model.demo ? 'demo' : model.profile.id;
  const currentManager = model.demo ? '' : model.profile.manager;
  if (model.profile.id && (state.demoMode !== model.demo || state.profileScope !== currentScope || state.managerId !== currentManager)) {
    model.pendingContinuation = '';
    model.clearPendingContinuationDraft();
    return;
  }
  if (!model.profile.id || host.navigationRestoredScope !== model.scope()) return;
  model.pendingContinuation = '';
  host.closeOverlays();
  const sectionSpaces: readonly string[] = ['persona', 'agents', 'inbox', 'settings', 'projects', 'todo', 'knowledge', 'health', 'devices', 'schedules', 'recordings', 'applications', 'overview', 'resources'];
  const guardHiddenSpace = (space: string): string => {
    if (space === 'inbox' && !model.inboxPageVisible()) return 'persona';
    if (space === 'todo' && !model.todosPageVisible()) return 'persona';
    if (space === 'knowledge' && !model.knowledgePageVisible()) return 'persona';
    return space;
  };
  const explicitChatTarget = state.routeKind === 'session' ||
    state.routeKind === 'conversation' ||
    state.machineId.length > 0 ||
    state.sessionId.length > 0;
  let matchedTarget: ResourceRow | undefined = undefined;
  if ((state.routeKind === 'session' || state.routeKind === 'conversation') && state.machineId && state.sessionId) {
    const pool = state.routeKind === 'session' ? model.sessions : model.conversations;
    matchedTarget = pool.find((item: ResourceRow) => item.machine === state.machineId && (item.session || item.id) === state.sessionId);
  }
  if (matchedTarget) {
    restoreContinuationScroll(state);
    const targetSid = matchedTarget.session || matchedTarget.id;
    const alreadySelected = model.selected.machine === matchedTarget.machine &&
      (model.selected.session || model.selected.id) === targetSid;
    if (alreadySelected && !model.draftLoading) {
      if (state.draftPreview && !model.draft.trim()) model.updateDraft(state.draftPreview);
    } else {
      if (state.draftPreview) model.setPendingContinuationDraft(currentScope, matchedTarget.machine, targetSid, state.draftPreview, currentManager);
      host.openPickedChat(matchedTarget);
    }
  } else if (state.routeKind === 'meetings') {
    host.openSpace('recordings');
  } else if (state.routeKind === 'swarm') {
    host.openSpace('agents');
  } else if (state.routeKind === 'overview') {
    host.openSpace('overview');
  } else if (state.routeKind === 'resources') {
    host.openSpace('resources');
  } else if (explicitChatTarget) {
    // Never fall back an unresolved session/conversation draft into the main conversation.
    model.clearPendingContinuationDraft();
    const fallbackSpace = state.routeKind === 'session' ? 'agents' :
      state.routeKind === 'conversation' ? 'persona' :
        (state.section >= 0 && state.section < sectionSpaces.length ? guardHiddenSpace(sectionSpaces[state.section]) : 'persona');
    host.openSpace(fallbackSpace);
  } else if (state.section >= 0 && state.section < sectionSpaces.length) {
    const targetSpace = guardHiddenSpace(sectionSpaces[state.section]);
    if (state.draftPreview && state.section === 0 && targetSpace === 'persona') {
      if (model.mainId && model.selected.id && model.selected.id === model.mainId && !model.draftLoading) {
        if (!model.draft.trim()) model.updateDraft(state.draftPreview);
      } else if (model.mainId) {
        model.setPendingContinuationDraft(currentScope, model.mainMachineId, model.mainId, state.draftPreview, currentManager);
      }
    }
    host.openSpace(targetSpace);
  }
  if (host.supportsFoldInspector) {
    if (state.version >= 2) {
      const shouldOpen = state.inspectorOpen || state.routeKind === 'swarm';
      if (host.setFoldWorkbenchTab && host.setFoldInspectorOpen) {
        host.setFoldWorkbenchTab(state.workbenchTab);
        host.setFoldInspectorOpen(shouldOpen);
      } else if (shouldOpen) {
        host.switchFoldWorkbenchTab(state.workbenchTab);
      }
    } else if (state.workbenchTab > 0) {
      host.switchFoldWorkbenchTab(state.workbenchTab);
    }
  }
}

export interface IndexExtensionNavHost {
  model: ClientModel;
  detailModel: ClientModel;
  openRow: (row: ResourceRow, animate: boolean) => void;
  openPhoneConnectorSettings: () => void;
  openExtension: (owner: ClientModel, extId: string, uiId: string, title: string, state: string, context: Record<string, Object>, navExt: string, navUi: string) => void;
  openPickedChat: (row: ResourceRow) => void;
  openLinkedResource: (row: ResourceRow) => void;
  handoffComposeToAssistant: (owner: ClientModel, draftText: string) => Promise<void>;
  showToast: (message: string) => void;
}

export function runIndexExtensionNavigate(
  host: IndexExtensionNavHost,
  param: Object,
  effect: ExtensionUINavigationEffect
): void {
  if (effect.kind === 'conversation' && effect.conversationRow) {
    const row = effect.conversationRow;
    if (row.group === host.detailModel.profile.id && row.manager === host.detailModel.profile.manager) host.openRow(row, false);
    return;
  }
  if (effect.kind === 'phone_settings') {
    host.openPhoneConnectorSettings();
    return;
  }
  if (effect.kind === 'push') {
    const source = NavigationContext.rowFrom(param as string).data();
    host.openExtension(host.detailModel, effect.extensionId, effect.uiId, effect.title, effect.state, effect.context, Wire.text(source, 'navigation_extension'), Wire.text(source, 'navigation_ui'));
    return;
  }
  if (effect.kind === 'open' && effect.openTarget) {
    void openExtensionOpenTarget(host, host.detailModel, effect.openTarget);
    return;
  }
  if (effect.kind === 'compose' && effect.composeText) {
    void host.handoffComposeToAssistant(host.detailModel, effect.composeText);
  }
}

async function openExtensionOpenTarget(host: IndexExtensionNavHost, owner: ClientModel, target: ExtensionOpenTarget): Promise<void> {
  const scope = owner.scope(), generation = owner.connectionGeneration();
  if (target.kind === 'session') {
    try {
      const row = await owner.resolveSessionByIds(target.machine, target.session, true);
      if (!owner.owns(generation, scope)) return;
      if (!row) { host.showToast(tr('request_updated')); return; }
      if (host.model !== owner && owner.isDirectoryChildOf(host.model)) {
        host.model.selectListedManager(owner.profile.manager, host.model.scope()).catch(() => {});
      }
      host.openPickedChat(row);
    } catch (_) {
      if (owner.owns(generation, scope)) host.showToast(tr('request_updated'));
    }
    return;
  }
  if (target.kind === 'task') {
    let todo = owner.todos.find((item: ResourceRow) => item.id === target.id);
    if (!todo && owner.connected) {
      try {
        await owner.listResources('todo');
        if (!owner.owns(generation, scope)) return;
        todo = owner.todos.find((item: ResourceRow) => item.id === target.id);
      } catch (_) {}
    }
    if (!owner.owns(generation, scope)) return;
    if (todo) host.openLinkedResource(todo);
    else host.showToast(tr('request_updated'));
  }
}

export function bindIndexDeviceAndUrgentCalls(
  uiContext: UIContext,
  model: ClientModel,
  openWeeklyReviewSheet: (reviewId: string, callId: string, autoStart?: boolean) => void,
  onConversationDeleted: (id: string) => void
): void {
  const host = uiContext.getHostContext() as common.UIAbilityContext | undefined;
  if (host) {
    deviceFeatures.bind(model, host,
      (title: string, message: string, approve: () => void, deny: () => void): void => {
        uiContext.showAlertDialog({
          title,
          message,
          primaryButton: { value: tr('cancel'), action: deny },
          secondaryButton: { value: tr('confirm'), action: approve }
        });
      });
  }
  deviceFeatures.setVoiceCallSessionHooks({
    onStart: (ctx: common.UIAbilityContext | undefined, title: string, muted: boolean): void => {
      nativeVoipCall.activateVoiceCallSession(ctx, title, 'active', muted, 'voice-call').catch(() => {});
    },
    onMute: (muted: boolean): void => {
      nativeVoipCall.reportAudioEvent('voice-call', muted).catch(() => {});
    },
    onEnd: (): void => {
      nativeVoipCall.deactivateVoiceCallSession().catch(() => {});
    }
  });
  urgentCallCenter.bind(
    model,
    host,
    (reviewId: string, callId: string): void => {
      openWeeklyReviewSheet(reviewId, callId, true);
    },
    (_endIds: string[]): void => {
      if (deviceFeatures.voiceActive) {
        deviceFeatures.endVoice().catch(() => {});
      }
    },
    (mid: string, sid: string, outbound: OutboundVoiceStartRequest, onEnded: (seconds: number, transcript: string) => void): void => {
      const title = outbound.contextPacket?.title || tr('urgent_call_badge');
      deviceFeatures.startVoiceForTarget(model, mid, sid, title, 'conversation', outbound, onEnded).catch(() => {});
    }
  );
  model.setCallEvents((type: string, data: Record<string, Object>): void => {
    if (type === 'urgent_call') urgentCallCenter.receiveUrgentCallEvent(model, data).catch(() => {});
    else if (type === 'live_calls') urgentCallCenter.receiveLiveCallsEvent(model, data).catch(() => {});
    else if (type === 'conversation_deleted') {
      const id = Wire.text(data, 'conversation_id', Wire.text(data, 'id'));
      if (id) onConversationDeleted(id);
    }
  });
  if (model.connected || model.demo) {
    urgentCallCenter.refreshLiveCalls(model).catch(() => {});
  }
}

export interface IndexPairingHost {
  uiContext: UIContext;
  model: ClientModel;
  pairSsh: PairingSsh;
  address: string;
  pairCode: string;
  accessID: string;
  accessSecret: string;
  getScanning: () => boolean;
  setScanning: (v: boolean) => void;
  nextScanRevision: () => number;
  getScanRevision: () => number;
  getPasswordAuthorizing: () => boolean;
  setPasswordAuthorizing: (v: boolean) => void;
  getConfirmingScan: () => boolean;
  setConfirmingScan: (v: boolean) => void;
  isPasswordActive: (addr: string) => boolean;
  isScanActive: (rev: number) => boolean;
  isPhotoActive: (rev: number) => boolean;
  isConnectCurrent: (addr: string, code: string, aid: string, asec: string) => boolean;
  stillSamePairingRevision: () => boolean;
  onPasswordSuccess: (addr: string) => void;
  onScannedConfirmed: (value: string) => void;
  redeemPairing: (pairing: Pairing, target: PairingTarget, admit: () => boolean) => Promise<void>;
  onPairFailure: (err: Error) => void;
}

export async function runIndexPasswordConnect(host: IndexPairingHost): Promise<void> {
  const abilityCtx = host.uiContext.getHostContext() as common.UIAbilityContext;
  if (!abilityCtx || host.model.busy || host.getPasswordAuthorizing()) return;
  const addr = host.address;
  const active = (): boolean => host.isPasswordActive(addr);
  host.setPasswordAuthorizing(true);
  host.model.error = '';
  try {
    const endpoint = await phonePasswordLogin.authorize(
      addr,
      tr('phone'),
      (page: string): Promise<void> => abilityCtx.startAbility({ action: 'ohos.want.action.viewData', uri: page }),
      active
    );
    if (!active()) return;
    await host.model.useEndpoint(endpoint, endpoint.baseUrl, active);
    if (host.model.profile.id === endpoint.hubId && host.stillSamePairingRevision()) {
      host.onPasswordSuccess(addr);
    }
  } catch (err) {
    const message = (err as Error).message;
    if (active() && message !== 'request_updated') {
      host.model.error = ['phone_password_address', 'phone_password_expired', 'phone_password_browser', 'pairing_response_invalid'].includes(message)
        ? message
        : 'connection_failed';
    }
  } finally {
    if (host.stillSamePairingRevision()) host.setPasswordAuthorizing(false);
  }
}

export function runIndexConfirmScannedPairing(host: IndexPairingHost, value: string): void {
  if (host.getConfirmingScan() || host.model.busy) return;
  const pairing = Pairing.parse(value);
  const revision = host.nextScanRevision();
  const active = (): boolean => host.isScanActive(revision);
  const cancel = (): void => { if (active()) host.setConfirmingScan(false); };
  host.setConfirmingScan(true);
  host.uiContext.showAlertDialog({
    title: tr('phone_pair_title'),
    message: pairing.initialAddress,
    cancel,
    primaryButton: { value: tr('cancel'), action: cancel },
    secondaryButton: {
      value: tr('connect'),
      action: () => {
        if (!active()) return;
        host.setConfirmingScan(false);
        host.onScannedConfirmed(value);
      }
    }
  });
}

export async function runIndexChoosePairingPhoto(host: IndexPairingHost): Promise<void> {
  if (host.getScanning() || host.model.busy) return;
  const revision = host.nextScanRevision();
  const active = (): boolean => host.isPhotoActive(revision);
  host.setScanning(true);
  host.model.error = '';
  try {
    const options = new photoAccessHelper.PhotoSelectOptions();
    options.MIMEType = photoAccessHelper.PhotoViewMIMETypes.IMAGE_TYPE;
    options.maxSelectNumber = 1;
    const selected = await new photoAccessHelper.PhotoViewPicker().select(options);
    if (!active() || !selected.photoUris.length) return;
    const found = await detectBarcode.decode({ uri: selected.photoUris[0] }, { scanTypes: [scanCore.ScanType.QR_CODE] });
    if (!active()) return;
    const codes = Array.from(new Set<string>(found.map((item: scanBarcode.ScanResult) => item.originalValue)));
    if (codes.length !== 1) throw new Error('phone_pair_photo_invalid');
    host.setScanning(false);
    runIndexConfirmScannedPairing(host, codes[0]);
  } catch (err) {
    if (active() && (err as BusinessError).code !== 13900012) host.model.error = 'phone_pair_photo_invalid';
  } finally {
    if (revision === host.getScanRevision()) host.setScanning(false);
  }
}

export async function runIndexConnectPairing(host: IndexPairingHost): Promise<void> {
  const generation = host.model.connectionGeneration();
  const scope = host.model.scope();
  const addr = host.address;
  const code = host.pairCode;
  const aid = host.accessID;
  const asec = host.accessSecret;
  const current = (): boolean => host.isConnectCurrent(addr, code, aid, asec);
  host.model.busy = true;
  host.model.error = '';
  try {
    const input = isPairingAddress(addr.trim()) ? Pairing.parse(addr.trim()) : Pairing.manual(addr.trim(), code.trim());
    input.setCloudflareAccess(aid, asec);
    const pairing = host.pairSsh.prepare(input, current);
    const target: PairingTarget = await pairing.inspect();
    if (!current()) return;
    host.model.busy = false;
    host.uiContext.showAlertDialog({
      title: tr('verify'),
      message: target.name + '\n' + target.baseUrl + '\n' + target.hubId,
      cancel: () => { if (current()) host.pairSsh.cancelAttempt(); },
      primaryButton: { value: tr('cancel'), action: () => { if (current()) host.pairSsh.cancelAttempt(); } },
      secondaryButton: {
        value: tr('trust'),
        action: () => {
          if (current()) void host.redeemPairing(pairing, target, current);
        }
      }
    });
  } catch (error) {
    if (!current()) return;
    host.pairSsh.cancelAttempt();
    host.onPairFailure(error as Error);
  } finally {
    if (host.model.owns(generation, scope)) host.model.busy = false;
  }
}

export interface IndexAgentBlockerHost {
  agentModel: ClientModel;
  agentMachines: () => ResourceRow[];
  chosenAgentMachine: () => ResourceRow | undefined;
  agentMachineOnline: (row: ResourceRow) => boolean;
  agentFingerprint: () => string;
  agentWaitingForReconnect: boolean;
  setAgentWaitingForReconnect: (v: boolean) => void;
  agentReconnectRetry: AgentReconnectRetryCoordinator | undefined;
  pickAgentMachine: (row: ResourceRow) => Promise<void>;
  openAgentPicker: (kind: string) => void;
  focusPrompt: () => void;
}

export function executeIndexBlockerAction(host: IndexAgentBlockerHost, blocker: AgentStartBlocker): void {
  if (blocker.recovery === 'waitReconnect') {
    if (host.agentWaitingForReconnect) {
      host.setAgentWaitingForReconnect(false);
      host.agentReconnectRetry?.disarm();
    } else {
      const machine = host.chosenAgentMachine();
      const online = host.agentModel.connected && !!machine && host.agentMachineOnline(machine);
      host.setAgentWaitingForReconnect(true);
      host.agentReconnectRetry?.arm(host.agentFingerprint(), online, host.agentModel.connectionGeneration());
    }
    return;
  }
  if (blocker.recovery === 'pickOnlineMachine') {
    const online = host.agentMachines().find((m: ResourceRow) => host.agentMachineOnline(m));
    if (online) void host.pickAgentMachine(online);
    return;
  }
  if (blocker.recovery === 'pickFolder') { host.openAgentPicker('folder'); return; }
  if (blocker.recovery === 'pickLauncher') { host.openAgentPicker('launcher'); return; }
  if (blocker.recovery === 'focusPrompt') host.focusPrompt();
}

export interface IndexAgentConnectivityHost {
  agentModel: ClientModel;
  chosenAgentMachine: () => ResourceRow | undefined;
  agentMachineOnline: (row: ResourceRow) => boolean;
  switchingAgentMachine: boolean;
  creatingAgent: boolean;
  launchListReady: boolean;
  loadingLaunchers: boolean;
  directory: string;
  pickedAgentTree: string;
  agentPanelOpen: boolean;
  recentDirs: string[];
  agentWaitingForReconnect: boolean;
  agentReconnectRetry: AgentReconnectRetryCoordinator | undefined;
  agentFingerprint: () => string;
  loadAgentLaunchers: () => void;
  setDefaultDirectory: (dir: string) => void;
  loadInitialAgentDirectory: () => void;
  onAutoStartReady: () => void;
}

export function handleIndexAgentConnectivityChanged(host: IndexAgentConnectivityHost): void {
  const machine = host.chosenAgentMachine();
  const online = host.agentModel.connected && !!machine && host.agentMachineOnline(machine);
  if (online && !host.switchingAgentMachine && !host.creatingAgent) {
    if (!host.launchListReady && !host.loadingLaunchers) {
      host.loadAgentLaunchers();
    }
    if (!host.directory && !host.pickedAgentTree && !host.agentPanelOpen && machine) {
      const home = Wire.text(machine.data(), 'home');
      const fallback = resolveDefaultAgentFolder({
        saved: host.directory,
        recentDirs: host.recentDirs,
        machineId: machine.id,
        machineManager: host.agentModel.profile.manager,
        machineGroup: host.agentModel.profile.id,
        machineHome: home
      });
      if (fallback) host.setDefaultDirectory(fallback);
      host.loadInitialAgentDirectory();
    }
  }
  if (!host.agentWaitingForReconnect) return;
  if (host.agentReconnectRetry?.shouldAutoRetry(online, host.agentModel.connectionGeneration(), host.agentFingerprint())) {
    host.onAutoStartReady();
  }
}

export function indexPermissionChoiceTitle(id: string): string {
  if (!id) return tr('phone_launcher_default');
  if (['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions'].includes(id)) {
    return tr('assistant_feed_permission_' + id);
  }
  return id;
}

export interface IndexShareHandoffHost {
  currentModel: () => ClientModel;
  closeDrawerOverlays: () => void;
  openSpace: (space: string) => void;
  changeSection: (section: number) => void;
  openRow: (row: ResourceRow, animate: boolean) => void;
  clearStackAndSave: () => void;
  pushChat: (row: ResourceRow) => void;
}

export async function runIndexApplyShareHandoff(
  host: IndexShareHandoffHost,
  claim: ShareHandoffClaim
): Promise<void> {
  const handoff = claim.envelope;
  let transferred = false;
  try {
    if (handoff.autoSend !== false || handoff.mode !== 'draft' || claim.until <= Date.now()) return;
    if (!handoff.targetProfileId) return;
    const initialOwner = host.currentModel();
    if (!await initialOwner.prepareShareHandoffTarget(
      handoff.targetProfileId, handoff.targetManagerId).catch(() => false)) return;
    const targetOwner = host.currentModel();
    if (claim.until <= Date.now() || targetOwner !== initialOwner) return;
    if (targetOwner.demo || targetOwner.profile.id !== handoff.targetProfileId) return;
    if (targetOwner.profile.manager !== handoff.targetManagerId) return;
    const stagedText = handoff.draftText ||
      formatSharedDraftText(handoff.title, handoff.text, handoff.url) ||
      formatSharedMediaUrisSummary(handoff.mediaUris);
    if (!stagedText) return;
    const result = await targetOwner.setPendingShareDraft(claim, stagedText);
    if (result === 'delivered') {
      transferred = true;
      await claim.acknowledge();
      return;
    }
    if (result !== 'staged') return;
    transferred = true;
    if (host.currentModel() !== targetOwner || targetOwner.profile.id !== handoff.targetProfileId ||
      targetOwner.profile.manager !== handoff.targetManagerId || targetOwner.demo) {
      targetOwner.clearPendingShareDraft();
      return;
    }
    host.closeDrawerOverlays();
    await openShareDestination(host, targetOwner, handoff);
  } catch (_) {
    host.currentModel().error = transferred ? 'request_updated' : 'cache_unavailable';
  } finally {
    // Once staged, the model owns the claim until the matching chat saves the draft.
    if (!transferred) await claim.release();
  }
}

async function openShareDestination(host: IndexShareHandoffHost, targetOwner: ClientModel, handoff: ShareHandoffEnvelope): Promise<void> {
  const scope = targetOwner.scope();
  const generation = targetOwner.connectionGeneration();
  if (handoff.targetMachineId && handoff.targetSessionId) {
    const targetProfile = handoff.targetProfileId || targetOwner.profile.id;
    const targetManager = handoff.targetManagerId || targetOwner.profile.manager;
    if (targetOwner.consumePendingShareDraftNow()) {
      host.changeSection(1);
      return;
    }
    if (!targetOwner.connected) {
      const cached = targetOwner.sessions.find(
        (s: ResourceRow) => s.machine === handoff.targetMachineId && (s.session || s.id) === handoff.targetSessionId
      );
      if (cached) {
        host.changeSection(1);
        host.openRow(cached, false);
        return;
      }
    }
    if (targetProfile) {
      await targetOwner.openNotification(
        Wire.payload(['profile', 'manager', 'machine', 'session'], [targetProfile, targetManager, handoff.targetMachineId, handoff.targetSessionId])
      ).catch(() => {});
    }
    return;
  }
  if (targetOwner.section !== 0) host.changeSection(0);
  else host.clearStackAndSave();
  if (targetOwner.consumePendingShareDraftNow()) return;
  try {
    if (targetOwner.connected) {
      const mainRow = await targetOwner.openMain();
      if (host.currentModel() === targetOwner && targetOwner.owns(generation, scope)) {
        host.pushChat(mainRow);
        targetOwner.consumePendingShareDraftNow();
      }
    } else {
      const cachedMain = targetOwner.conversations.find(
        (item: ResourceRow) => item.id === targetOwner.mainId && (!targetOwner.mainMachineId || item.machine === targetOwner.mainMachineId)
      );
      if (cachedMain) {
        await targetOwner.select(cachedMain);
        if (host.currentModel() === targetOwner && targetOwner.owns(generation, scope)) {
          host.pushChat(cachedMain);
        }
      }
    }
  } catch (_) {}
}



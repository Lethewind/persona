import { ConfigurationConstant, InsightIntentEntryExecutor, common, skillManager } from '@kit.AbilityKit';
import { relationalStore } from '@kit.ArkData';
import { util } from '@kit.ArkTS';
import { MockKit, describe, expect, it, when } from '@ohos/hypium';
import {
  buildInlineCardResolution,
  nextInlineConfirmStep,
  parseAgentCardPayload
} from '../../../main/ets/core/AgentCardPayload';
import { parseShareRecords } from '../../../main/ets/core/SharePayload';
import {
  A2AArtifactUpdate,
  A2AAskResult,
  A2AContextBinding,
  A2AHubBridge,
  A2AKnowledgeHit,
  A2ARequestSnapshot,
  A2ASendTaskResult,
  A2ATaskSink,
  A2ATaskState,
  A2ATaskStateValue,
  A2ATodoResult,
  A2AWaterResult,
  XiaoYiA2AEngine
} from '../../../main/ets/core/XiaoYiA2AEngine';
import {
  XiaoYiStatusSummary,
  selectMachine,
  selectWatchRule,
  extractPublishedModules,
  isRecordingModuleAllowed,
  parseStoredHubModules,
  serializeStoredHubModules
} from '../../../main/ets/core/XiaoYiActions';
import { buildXiaoYiRouteUri, createXiaoYiRoute, parseXiaoYiUri } from '../../../main/ets/core/XiaoYiRoutes';
import { scopeKey } from '../../../main/ets/core/Domain';
import { CredentialVault } from '../../../main/ets/platform/CredentialVault';
import { EndpointConfig, HubTransport } from '../../../main/ets/platform/HubTransport';
import { LocalStore } from '../../../main/ets/platform/LocalStore';
import { Wire } from '../../../main/ets/models/Wire';
import { HeadlessHubFailure, HeadlessHubService } from '../../../main/ets/xiaoyi/HeadlessHubService';
import { XIAOYI_INTENT_CATALOG } from '../../../main/ets/core/XiaoYiIntentCatalog';
import { XiaoYiRuntimeContext } from '../../../main/ets/xiaoyi/XiaoYiRuntimeContext';
import { PersonaActionResultEntity } from '../../../main/ets/xiaoyi/intents/PersonaIntentEntities';
import AskPersonaIntent from '../../../main/ets/xiaoyi/intents/AskPersonaIntent';
import CheckPersonaStatusIntent from '../../../main/ets/xiaoyi/intents/CheckPersonaStatusIntent';
import SendAgentTaskIntent from '../../../main/ets/xiaoyi/intents/SendAgentTaskIntent';
import ApproveFirstPendingIntent from '../../../main/ets/xiaoyi/intents/ApproveFirstPendingIntent';
import AddPersonaTodoIntent from '../../../main/ets/xiaoyi/intents/AddPersonaTodoIntent';
import LogPersonaWaterIntent from '../../../main/ets/xiaoyi/intents/LogPersonaWaterIntent';
import PushPersonaItemIntent from '../../../main/ets/xiaoyi/intents/PushPersonaItemIntent';
import StartPersonaRecordingIntent from '../../../main/ets/xiaoyi/intents/StartPersonaRecordingIntent';
import OpenPersonaDestinationIntent from '../../../main/ets/xiaoyi/intents/OpenPersonaDestinationIntent';
import SearchPersonaKnowledgeIntent from '../../../main/ets/xiaoyi/intents/SearchPersonaKnowledgeIntent';
import QueryPersonaWatchesIntent from '../../../main/ets/xiaoyi/intents/QueryPersonaWatchesIntent';
import TogglePersonaWatchIntent from '../../../main/ets/xiaoyi/intents/TogglePersonaWatchIntent';
import CheckNextMeetingIntent from '../../../main/ets/xiaoyi/intents/CheckNextMeetingIntent';
import ManageMeetingJoinIntent from '../../../main/ets/xiaoyi/intents/ManageMeetingJoinIntent';
import CheckSwarmStatusIntent from '../../../main/ets/xiaoyi/intents/CheckSwarmStatusIntent';
import QuickVoiceCaptureIntent from '../../../main/ets/xiaoyi/intents/QuickVoiceCaptureIntent';
import { nativeTestContext } from './NativeContext';
import { fixtureArgument } from './NativeTransport.test';

class StubA2ABridge implements A2AHubBridge {
  interrupted: string = '';
  recordingAllowed: boolean = true;
  locked: boolean = false;
  ambiguous: boolean = false;
  calls: number = 0;
  binding?: A2AContextBinding;
  lastConversation: string = '';

  async isDeviceLocked(): Promise<boolean> { return this.locked; }

  async askPersona(
    question: string,
    _conversationId: string,
    _machineId: string,
    onProgress: (text: string, done: boolean) => void,
    _isCancelled: () => boolean
  ): Promise<A2AAskResult> {
    this.calls++;
    this.lastConversation = _conversationId;
    const reply = 'Echo: ' + question;
    onProgress('Echo: ', false);
    onProgress(reply, true);
    return {
      answer: reply,
      pending: false,
      machineId: 'm-native',
      sessionId: 's-native',
      deepLinkUri: 'persona://open?dest=session&machine=m-native&session=s-native',
      askUserPrompt: ''
    };
  }

  async checkStatus(): Promise<XiaoYiStatusSummary> {
    return {
      workingCount: 1,
      pendingCount: 1,
      unreadPersonalCount: 0,
      profileId: 'hub-native',
      managerId: 'personal',
      topPending: {
        id: 'native-dec-1',
        machineId: 'm-native',
        sessionId: 's-native',
        kind: 'permission',
        status: 'open',
        summary: 'Run verification check',
        toolName: 'Bash',
        createdAt: '2026-11-26T06:00:00Z',
        delegating: false,
        muted: false,
        quiet: false,
        planThen: '',
        hasRequiredFields: false
      },
      headline: '1 working, 1 need you.',
      detail: 'First pending: Run verification check',
      spokenText: '1 working, 1 need you. First pending: Run verification check'
    };
  }

  async isRecordingAllowed(): Promise<boolean> {
    return this.recordingAllowed;
  }

  async addTodo(title: string, _notes: string): Promise<A2ATodoResult> {
    return { id: 'todo-native', title: title, deepLinkUri: 'persona://open?dest=todos' };
  }

  async logWater(amountMl?: number): Promise<A2AWaterResult> {
    return { recordedMl: amountMl ?? 250, todayMl: 500, goalMl: 2000, deepLinkUri: 'persona://open?dest=health' };
  }

  async searchKnowledge(_query: string): Promise<A2AKnowledgeHit[]> {
    return [{ path: 'docs/xiaoyi.md', line: 'Native test hit' }];
  }

  async sendAgentTask(_prompt: string, _machineName: string, _sessionName: string): Promise<A2ASendTaskResult> {
    if (this.ambiguous) throw new HeadlessHubFailure('xiaoyi_ambiguous', '', '', 0, '', ['m1', 'm2']);
    return {
      machineId: 'm-native',
      machineName: 'Studio',
      sessionId: 's-native',
      sessionTitle: 'Native',
      deepLinkUri: 'persona://open?dest=session&machine=m-native&session=s-native'
    };
  }

  async interruptSession(machineId: string, sessionId: string): Promise<void> {
    this.interrupted = machineId + '/' + sessionId;
  }

  async getContextConversation(_contextId: string): Promise<A2AContextBinding | undefined> {
    return this.binding;
  }

  async setContextConversation(_contextId: string, machineId: string, sessionId: string): Promise<void> {
    this.binding = { machineId: machineId, sessionId: sessionId };
  }

  formatError(error: Error): string {
    return error.message || 'failed';
  }
}

class RecordingSink implements A2ATaskSink {
  states: A2ATaskStateValue[] = [];
  artifacts: A2AArtifactUpdate[] = [];

  updateStatus(_taskId: string, state: A2ATaskStateValue, _messageText?: string): void {
    this.states.push(state);
  }

  addArtifact(_taskId: string, artifact: A2AArtifactUpdate): void {
    this.artifacts.push(artifact);
  }
}

class IntentFixtureHub extends HeadlessHubService {
  locked: boolean = true;
  async isDeviceLocked(): Promise<boolean> { return this.locked; }
}

function nativeTurn(id: string, text: string): A2ARequestSnapshot {
  return { taskId: id, contextId: 'native-context', userInput: text, parts: [], locale: 'en' };
}

export default function nativeXiaoYiTests(): void {
  describe('NativeXiaoYi', (): void => {
    it('all_sixteen_api26_executors_hide_details_on_an_unpaired_locked_device', 0, async (): Promise<void> => {
      const hub = new IntentFixtureHub(nativeTestContext().getApplicationContext(), 'intent-' + util.generateRandomUUID() + '.db');
      const mock = new MockKit();
      try {
        when(mock.mockFunc(XiaoYiRuntimeContext, XiaoYiRuntimeContext.openHub))().afterReturn(hub);
        expect(XiaoYiRuntimeContext.openHub() === hub).assertTrue();
        const executors: InsightIntentEntryExecutor<PersonaActionResultEntity>[] = [
          new AskPersonaIntent(),
          new CheckPersonaStatusIntent(),
          new SendAgentTaskIntent(),
          new ApproveFirstPendingIntent(),
          new AddPersonaTodoIntent(),
          new LogPersonaWaterIntent(),
          new PushPersonaItemIntent(),
          new StartPersonaRecordingIntent(),
          new OpenPersonaDestinationIntent(),
          new SearchPersonaKnowledgeIntent(),
          new QueryPersonaWatchesIntent(),
          new TogglePersonaWatchIntent(),
          new CheckNextMeetingIntent(),
          new ManageMeetingJoinIntent(),
          new CheckSwarmStatusIntent(),
          new QuickVoiceCaptureIntent()
        ];
        expect(XIAOYI_INTENT_CATALOG.length).assertEqual(16);
        const reads: string[] = ['CheckPersonaStatus', 'CheckNextMeeting', 'CheckSwarmStatus', 'QueryPersonaWatches'];
        for (let i = 0; i < executors.length; i++) {
          const descriptor = XIAOYI_INTENT_CATALOG[i];
          const readOnly = reads.includes(descriptor.intentName);
          expect(descriptor.requiresUnlock).assertEqual(!readOnly);
          const response = await executors[i].onExecute();
          // This isolated store has no paired Hub from which to obtain safe counts.
          expect(response.result?.status).assertEqual('needs_screen');
          expect(response.result?.deepLinkUri).assertEqual('');
          expect(response.result?.choices.length).assertEqual(0);
          expect(response.result?.machine).assertEqual('');
          expect(response.result?.session).assertEqual('');
        }
        await expectHeadlessFailure(async (): Promise<void> => { await hub.approveFirstPending(false); }, 'xiaoyi_unlock_required');
        await expectHeadlessFailure(async (): Promise<void> => { await hub.logWater(200); }, 'xiaoyi_unlock_required');
        await expectHeadlessFailure(async (): Promise<void> => { await hub.prepareRecordingStart(); }, 'xiaoyi_unlock_required');
      } finally {
        mock.clearAll();
        await hub.close();
      }
    });

    it('ambiguous_accounts_and_targets_return_choices_without_opening_a_transport', 0, async (): Promise<void> => {
      const machines = selectMachine([
        { id: 'a', name: 'Desk', online: true, trusted: true, manager: 'office' },
        { id: 'b', name: 'Desk', online: true, trusted: true, manager: 'home' }
      ], 'Desk');
      expect(machines.ok).assertFalse();
      expect(machines.choices?.length).assertEqual(2);
      const watches = selectWatchRule([
        { id: 'w1', title: 'Updates', status: 'active', triggerCount: 0, sourceLabel: '' },
        { id: 'w2', title: 'Updates', status: 'paused', triggerCount: 1, sourceLabel: '' }
      ], 'Updates');
      expect(watches.errorCode).assertEqual('xiaoyi_ambiguous');
      expect(watches.choices?.length).assertEqual(2);
      const app = nativeTestContext().getApplicationContext();
      const name = 'choices-' + util.generateRandomUUID() + '.db';
      const store = new LocalStore(name);
      const hub = new IntentFixtureHub(app, name);
      hub.locked = false;
      const mock = new MockKit();
      try {
        await store.open(app);
        await store.put('profiles', '{"active":"missing","profiles":[{"id":"home"},{"id":"office"}]}');
        when(mock.mockFunc(XiaoYiRuntimeContext, XiaoYiRuntimeContext.openHub))().afterReturn(hub);
        expect(XiaoYiRuntimeContext.openHub() === hub).assertTrue();
        const intent = new SendAgentTaskIntent();
        intent.prompt = 'Review';
        const response = await intent.onExecute();
        expect(response.result?.status).assertEqual('disambiguation');
        expect(response.result?.choices.join(',')).assertEqual('home,office');
        const invalid = new LogPersonaWaterIntent();
        invalid.amountMl = -1;
        expect((await invalid.onExecute()).result?.status).assertEqual('error');
      } finally {
        mock.clearAll();
        await hub.close();
        await store.close();
        await relationalStore.deleteRdbStore(app, name);
      }
    });

    it('a2a_round_trips_bind_context_and_fence_cancel_replay_lock_and_choice_states', 0, async (): Promise<void> => {
      const bridge = new StubA2ABridge();
      const engine = new XiaoYiA2AEngine(bridge);
      const first = nativeTurn('first', 'Hello');
      const sink = new RecordingSink();
      await engine.handleMethod('Execute', first, sink);
      expect(sink.states[sink.states.length - 1]).assertEqual(A2ATaskState.COMPLETED);
      await engine.handleMethod('Execute', nativeTurn('next', 'Continue'), sink);
      expect(bridge.lastConversation).assertEqual('s-native');
      await engine.handleMethod('Execute', first, sink);
      expect(sink.states[sink.states.length - 1]).assertEqual(A2ATaskState.REJECTED);
      expect(bridge.calls).assertEqual(2);
      bridge.locked = true;
      await engine.handleMethod('Execute', nativeTurn('locked', 'Hello'), sink);
      expect(sink.states[sink.states.length - 1]).assertEqual(A2ATaskState.REJECTED);
      expect(bridge.calls).assertEqual(2);
      bridge.locked = false;
      bridge.ambiguous = true;
      await engine.handleMethod('Execute', nativeTurn('pick', 'Send to agent: Review'), sink);
      expect(sink.states[sink.states.length - 1]).assertEqual(A2ATaskState.INPUT_REQUIRED);
      expect(sink.artifacts[sink.artifacts.length - 1].parts[0].text?.includes('m2')).assertTrue();
      const turn = nativeTurn('cancel', 'Hello');
      const cancelSink = new RecordingSink();
      const running = engine.handleMethod('Execute', turn, cancelSink);
      const foreign = nativeTurn('cancel', '');
      foreign.contextId = 'other';
      const other = new RecordingSink();
      const refused = engine.handleMethod('Cancel', foreign, other);
      await engine.handleMethod('Cancel', turn, cancelSink);
      await refused;
      await running;
      expect(other.states[0]).assertEqual(A2ATaskState.REJECTED);
      expect(cancelSink.states[cancelSink.states.length - 1]).assertEqual(A2ATaskState.CANCELED);
      expect(cancelSink.artifacts.length).assertEqual(0);
      expect(engine.activeTaskCount()).assertEqual(0);
    });

    it('application_context_supports_credential_vault_local_store_and_xiaoyi_purge', 0, async (): Promise<void> => {
      const appContext: common.Context = nativeTestContext().getApplicationContext();
      const dbName = 'xiaoyi-native-' + util.generateRandomUUID() + '.db';
      const hubId = 'xiaoyi-hub-' + util.generateRandomUUID();
      const vault = new CredentialVault(appContext);
      const store = new LocalStore(dbName);
      const ownKey = 'xiaoyi:' + JSON.stringify([hubId, 'personal']) + ':a2a-contexts';
      const otherKey = 'xiaoyi:' + JSON.stringify([hubId + '-other', 'personal']) + ':a2a-contexts';
      try {
        await vault.put(hubId, 'synthetic-xiaoyi-token');
        expect(await vault.get(hubId)).assertEqual('synthetic-xiaoyi-token');

        await store.open(appContext);
        await store.put(ownKey, '{"ctx":"s1"}');
        await store.put(otherKey, '{"ctx":"s2"}');
        expect(await store.get(ownKey)).assertEqual('{"ctx":"s1"}');

        await store.purgeHub(hubId);
        expect(await store.get(ownKey)).assertEqual('');
        expect(await store.get(otherKey)).assertEqual('{"ctx":"s2"}');
      } finally {
        await vault.remove(hubId);
        await store.close();
        await relationalStore.deleteRdbStore(appContext, dbName);
      }
    });

    it('skill_manager_discovers_declared_persona_skills_when_available', 0, async (): Promise<void> => {
      const flags = skillManager.SkillInfoFlag.GET_SKILL_INFO_WITH_DESCRIPTION |
        skillManager.SkillInfoFlag.GET_SKILL_INFO_WITH_SRC_ENTRIES;
      const infos = await skillManager.getSkillInfosForSelf(flags);
      const names = infos.map((info: skillManager.SkillInfo): string => info.skillName);
      expect(names.includes('persona-assistant')).assertTrue();
      expect(names.includes('persona-workspace')).assertTrue();
    });

    it('a2a_engine_executes_streaming_approvals_and_perception_suggest_on_arkts', 0, async (): Promise<void> => {
      const engine = new XiaoYiA2AEngine(new StubA2ABridge());
      const sinkExec = new RecordingSink();
      await engine.handleMethod('Execute', {
        taskId: 'native-t1',
        contextId: 'native-c1',
        userInput: 'Hello Persona',
        parts: [{ text: 'Hello Persona' }],
        locale: 'en'
      }, sinkExec);
      expect(sinkExec.states[0]).assertEqual(A2ATaskState.SUBMITTED);
      expect(sinkExec.states[1]).assertEqual(A2ATaskState.WORKING);
      expect(sinkExec.states[sinkExec.states.length - 1]).assertEqual(A2ATaskState.COMPLETED);
      expect(sinkExec.artifacts.length).assertEqual(2);

      const sinkSuggest = new RecordingSink();
      await engine.handleMethod('PerceptionSuggest', {
        taskId: 'native-t2',
        contextId: '',
        userInput: '',
        parts: [],
        locale: 'zh-CN'
      }, sinkSuggest);
      expect(sinkSuggest.states[sinkSuggest.states.length - 1]).assertEqual(A2ATaskState.COMPLETED);
      expect(sinkSuggest.artifacts.length).assertEqual(1);
    });

    it('deep_link_routes_share_payload_and_agent_card_round_trip', 0, (): void => {
      const route = createXiaoYiRoute('session');
      route.profile = 'hub-1';
      route.manager = 'personal';
      route.machine = 'm1';
      route.session = 's1';
      const uri = buildXiaoYiRouteUri(route);
      const decoded = parseXiaoYiUri(uri);
      expect(decoded !== undefined).assertTrue();
      expect(decoded?.dest).assertEqual('session');
      expect(decoded?.session).assertEqual('s1');

      const shared = parseShareRecords([{ title: 'Note', content: 'Body', uri: 'https://example.com/a' }]);
      expect(shared.hasContent).assertTrue();
      expect(shared.route?.dest).assertEqual('share');

      const card = parseAgentCardPayload({
        cardType: 'approval',
        decisionId: 'd1',
        decisionKind: 'plan',
        canApproveInline: true,
        deepLinkUri: 'persona://open?dest=session&profile=hub-1&manager=personal&machine=m1&session=s1'
      });
      expect(card.canApproveInline).assertTrue();
      expect(card.profileId).assertEqual('hub-1');
      expect(card.managerId).assertEqual('personal');
      expect(buildInlineCardResolution('plan') !== undefined).assertTrue();
      expect(nextInlineConfirmStep('idle', 'request')).assertEqual('confirming');
    });

    it('recording_module_guard_fails_closed_on_arkts_for_live_stored_and_a2a', 0, async (): Promise<void> => {
      expect(isRecordingModuleAllowed(['modules', 'module.voice'])).assertFalse();
      expect(isRecordingModuleAllowed(['modules', 'module.recording'])).assertTrue();
      expect(isRecordingModuleAllowed(['file_upload'])).assertTrue();

      const storedOff = serializeStoredHubModules(extractPublishedModules(['modules']));
      expect(isRecordingModuleAllowed([], parseStoredHubModules(storedOff))).assertFalse();

      const stub = new StubA2ABridge();
      stub.recordingAllowed = false;
      const engine = new XiaoYiA2AEngine(stub);
      const sinkRec = new RecordingSink();
      await engine.handleMethod('Execute', {
        taskId: 'native-rec-off',
        contextId: '',
        userInput: 'Start meeting recording',
        parts: [{ text: 'Start meeting recording' }],
        locale: 'en'
      }, sinkRec);
      expect(sinkRec.states[sinkRec.states.length - 1]).assertEqual(A2ATaskState.REJECTED);
      expect(sinkRec.artifacts[0].parts[0].text).assertEqual('Meeting recording is off on this hub.');
    });
  });
}

export function nativeXiaoYiPreviewHold(): void {
  describe('NativeXiaoYiPreview', (): void => {
    it('holds_visual_preview_window_for_inspection', 0, async (): Promise<void> => {
      const holdSec = Math.max(5, Math.min(45, Number(fixtureArgument('cardHoldSeconds') || '10')));
      const appCtx = nativeTestContext().getApplicationContext();
      const dark = fixtureArgument('cardDark') === '1';
      try {
        if (fixtureArgument('settingsPreview') === '1') {
          await new Promise<void>((resolve) => setTimeout(resolve, 2000));
          appCtx.setColorMode(dark ? ConfigurationConstant.ColorMode.COLOR_MODE_DARK : ConfigurationConstant.ColorMode.COLOR_MODE_LIGHT);
        }
        await new Promise<void>((resolve) => setTimeout(resolve, holdSec * 1000));
      } finally {
        appCtx.setColorMode(ConfigurationConstant.ColorMode.COLOR_MODE_NOT_SET);
      }
    });
  });
}

async function expectHeadlessFailure(action: () => Promise<void>, expectedCode: string): Promise<void> {
  let caughtCode = '';
  try {
    await action();
  } catch (error) {
    if (error instanceof HeadlessHubFailure) {
      caughtCode = error.code;
    } else {
      caughtCode = (error as Error).message || 'unexpected_error';
    }
  }
  expect(caughtCode).assertEqual(expectedCode);
}

/**
 * Live HarmonyOS 7 HTTP E2E suite exercising real HubTransport + HeadlessHubService + CredentialVault + LocalStore
 * against a disposable local TLS mock Hub (`-s xiaoYiHubUrl https://<fixture-host>:<port> -s xiaoYiHubPin <pin>`).
 */
export function nativeXiaoYiHubE2ETests(): void {
  describe('NativeXiaoYiHubE2E', (): void => {
    it('exercises_real_headless_hub_http_stack_guard_outbox_ssh_and_auth_on_harmonyos7', 0, async (): Promise<void> => {
      const hubUrl = fixtureArgument('xiaoYiHubUrl');
      const hubPin = fixtureArgument('xiaoYiHubPin');
      expect(hubUrl.length > 0).assertTrue();

      const appContext: common.Context = nativeTestContext().getApplicationContext();
      const dbName = 'xiaoyi-e2e-' + util.generateRandomUUID() + '.db';
      const hubId = 'xiaoyi-e2e-' + util.generateRandomUUID();
      const scopeRoot = scopeKey({ groupId: hubId, managerId: '' });
      const scopePersonal = scopeKey({ groupId: hubId, managerId: 'personal' });
      const vault = new CredentialVault(appContext);
      const store = new LocalStore(dbName);
      const hub = new HeadlessHubService(appContext, dbName);
      const control = new HubTransport(new EndpointConfig(hubUrl, hubId, 'valid-e2e-token', hubPin, 'personal'));

      const saveProfiles = async (urlToUse: string): Promise<void> => {
        const profilesDoc: Record<string, Object> = {};
        profilesDoc['active'] = hubId;
        const row: Record<string, Object> = {};
        row['id'] = hubId;
        row['hubId'] = hubId;
        row['name'] = 'Studio Mock Hub';
        row['baseUrl'] = urlToUse;
        row['manager'] = 'personal';
        row['pin'] = hubPin;
        row['addresses'] = [];
        profilesDoc['profiles'] = [row];
        await store.put('profiles', JSON.stringify(profilesDoc));
      };

      try {
        await vault.put(hubId, 'valid-e2e-token');
        await store.open(appContext);
        await saveProfiles(hubUrl);

        // 1. Diagnostics
        const diag = await hub.runDiagnostics();
        expect(diag.paired).assertTrue();
        expect(diag.credentialReadable).assertTrue();
        expect(diag.hubReachable).assertTrue();
        expect(diag.recordingAllowed).assertTrue();
        expect(diag.onlineMachines).assertEqual(1);
        expect(diag.errorCode).assertEqual('');

        // 2. Status, Todo, Water, Knowledge Search, Agent Task
        const status = await hub.checkStatus();
        expect(status.workingCount).assertEqual(1);
        expect(status.pendingCount).assertEqual(1);

        const todo = await hub.addTodo('Verify Harmony E2E');
        expect(todo.title).assertEqual('Verify Harmony E2E');
        expect(parseXiaoYiUri(todo.deepLinkUri)?.dest).assertEqual('todos');

        const water = await hub.logWater(300);
        expect(water.recordedMl).assertEqual(300);
        expect(water.todayMl >= 300).assertTrue();

        const hits = await hub.searchKnowledge('xiaoyi');
        expect(hits.length > 0).assertTrue();
        expect(hits[0].path).assertEqual('docs/harmony/xiaoyi.md');

        const sent = await hub.sendAgentTask('Run native E2E');
        expect(sent.machineId).assertEqual('m1');
        expect(sent.sessionId).assertEqual('s1');
        expect(parseXiaoYiUri(sent.deepLinkUri)?.dest).assertEqual('session');

        // 3. Ask Persona + stale context refusal (never resend a private follow-up to main)
        const ask = await hub.askPersona('What is the release status?', { timeoutMs: 5000 });
        expect(ask.answer.includes('Mock Hub reply')).assertTrue();
        expect(ask.sessionId).assertEqual('main-1');

        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.askPersona('Stale context', { conversationId: 'stale-404', machineId: 'm1', timeoutMs: 5000 });
        }, 'xiaoyi_needs_screen');

        // 4. Lock-screen fail-closed + unlocked approval + 410/404 already-handled
        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.approveFirstPending(true);
        }, 'xiaoyi_unlock_required');

        const approved = await hub.approveFirstPending(false);
        expect(approved.approved).assertTrue();
        expect(approved.decisionId).assertEqual('dec-e2e-1');

        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.resolveDecision('gone-id', Wire.payload(['allow'], [true]), false);
        }, 'xiaoyi_already_handled');

        // 5. Recording module fail-closed (live + offline remembered persistence)
        await control.request('/api/v1/test/control', 'POST', JSON.stringify(Wire.payload(['recordingEnabled'], [false])));
        expect(await hub.isRecordingModuleAllowed()).assertFalse();
        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.assertRecordingModuleAllowed();
        }, 'xiaoyi_recording_module_off');
        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.prepareRecordingStart();
        }, 'xiaoyi_recording_module_off');

        // Offline fallback must STILL refuse using persisted xiaoyi:<scope>:hub-modules
        await saveProfiles('https://127.0.0.1:1/');
        expect(await hub.isRecordingModuleAllowed()).assertFalse();
        await saveProfiles(hubUrl);
        await control.request('/api/v1/test/control', 'POST', JSON.stringify(Wire.payload(['recordingEnabled'], [true])));
        expect(await hub.isRecordingModuleAllowed()).assertTrue();

        // 6. Push offline outbox queue (503 -> queued -> 200 -> drained)
        await control.request('/api/v1/test/control', 'POST', JSON.stringify(Wire.payload(['pushStatus'], [503])));
        const queuedPush = await hub.pushSubscriptionItem('Queued Note', 'Offline body', 'Mail');
        expect(queuedPush.status).assertEqual('queued');
        expect(queuedPush.queuedCount).assertEqual(1);

        await control.request('/api/v1/test/control', 'POST', JSON.stringify(Wire.payload(['pushStatus'], [200])));
        const flushedPush = await hub.pushSubscriptionItem('Online Note', 'Online body', 'Mail');
        expect(flushedPush.status).assertEqual('sent');
        expect(flushedPush.newCount).assertEqual(2);
        expect(flushedPush.queuedCount).assertEqual(0);

        // 7. SSH routePolicy ('always' fails closed, 'fallback' succeeds directly) & expired token (401)
        const sshKey = 'view:' + scopeRoot + ':ssh-tunnel';
        await store.put(sshKey, JSON.stringify(Wire.payload(['enabled', 'routePolicy'], [true, 'always'])));
        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.checkStatus();
        }, 'xiaoyi_ssh_open_app');

        await store.put(sshKey, JSON.stringify(Wire.payload(['enabled', 'routePolicy'], [true, 'fallback'])));
        const fallbackStatus = await hub.checkStatus();
        expect(fallbackStatus.workingCount).assertEqual(1);
        await store.remove(sshKey);

        await vault.put(hubId, 'expired-token');
        await expectHeadlessFailure(async (): Promise<void> => {
          await hub.checkStatus();
        }, 'xiaoyi_auth_expired');

        // 8. Tenant cleanup wipes xiaoyi:* state for this Hub cleanly
        await hub.setContextConversation('ctx-e2e', 'm1', 'main-1');
        expect((await hub.getContextConversation('ctx-e2e')) !== undefined).assertTrue();
        await store.purgeHub(hubId);
        expect(await store.get('xiaoyi:' + scopeRoot + ':hub-modules')).assertEqual('');
        expect(await store.get('xiaoyi:' + scopePersonal + ':a2a-contexts')).assertEqual('');
      } finally {
        control.close();
        await hub.close();
        await vault.remove(hubId);
        await store.close();
        await relationalStore.deleteRdbStore(appContext, dbName);
      }
    });
  });
}

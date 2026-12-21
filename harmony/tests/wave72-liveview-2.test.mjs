import test, { afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const liveState = {
  systemEnabled: true,
  started: [],
  updated: [],
  stopped: [],
  stopAttempts: 0,
  nativeViews: new Map(),
  startErrorCode: 0,
  startErrorPredicate: null,
  updateErrorCode: 0,
  updateErrorPredicate: null,
  stopErrorCode: 0,
  wants: [],
  delayIsEnabled: null,
  delayStartLiveView: null,
  delayUpdateLiveView: null,
  delayStopLiveView: null,
  delayWantAgent: null,
  onIsEnabledEntered: null,
  onStartEntered: null,
  onUpdateEntered: null,
  onStopEntered: null,
  onWantAgentEntered: null
};
globalThis.__wave72LiveViewMock = liveState;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.LiveViewKit') return { url: 'w72-lv:kit', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w72-lv:ability', shortCircuit: true };
    if (specifier === '@ohos.wantAgent') return { url: 'w72-lv:want', shortCircuit: true };
    if (specifier.endsWith('/design/Strings')) return { url: 'w72-lv:strings', shortCircuit: true };
    if (specifier.endsWith('/core/FleetLiveState')) {
      return { url: new URL('../core/FleetLiveState.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier.endsWith('/core/HubModules')) {
      return { url: new URL('../core/HubModules.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (
      context.parentURL?.startsWith('file://') &&
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.(ts|mts|cts|ets|js|mjs|cjs|json)$/.test(specifier)
    ) {
      const candidate = new URL(`${specifier}.ts`, context.parentURL);
      if (existsSync(fileURLToPath(candidate))) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w72-lv:kit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__wave72LiveViewMock;
          export const liveViewManager = {
            LayoutType: { LAYOUT_TYPE_DEFAULT: -1, LAYOUT_TYPE_PROGRESS: 3, LAYOUT_TYPE_PICKUP: 4, LAYOUT_TYPE_CUSTOM: 100 },
            ExtensionType: { EXTENSION_TYPE_CAPSULE_TEXT: 2 },
            LineType: { LINE_TYPE_NORMAL_SOLID_LINE: 1 },
            IndicatorType: { INDICATOR_TYPE_UNDISPLAYED: 0 },
            CapsuleType: { CAPSULE_TYPE_TEXT: 1, CAPSULE_TYPE_TIMER: 2, CAPSULE_TYPE_PROGRESS: 3 },
            LifeCycleMode: { STOP_BY_APP: 0, AUTO_STOP_WHEN_APP_TERMINATE: 1 },
            async isLiveViewEnabled() {
              if (s.onIsEnabledEntered) { const fn = s.onIsEnabledEntered; s.onIsEnabledEntered = null; fn(); }
              if (s.delayIsEnabled) await s.delayIsEnabled;
              return s.systemEnabled;
            },
            async startLiveView(view) {
              if (s.onStartEntered) {
                const fn = s.onStartEntered;
                if (fn(view) !== false) s.onStartEntered = null;
              }
              if (s.delayStartLiveView) await s.delayStartLiveView;
              if (s.startErrorPredicate && s.startErrorPredicate(view)) {
                const e = new Error('start');
                e.code = s.startErrorCode || 1003500099;
                s.startErrorPredicate = null;
                s.startErrorCode = 0;
                throw e;
              }
              if (s.startErrorCode && !s.startErrorPredicate) { const e = new Error('start'); e.code = s.startErrorCode; s.startErrorCode = 0; throw e; }
              s.started.push(view);
              s.nativeViews.set(view.id, view);
              return { resultCode: 0, message: 'ok' };
            },
            async updateLiveView(view) {
              if (s.onUpdateEntered) { const fn = s.onUpdateEntered; s.onUpdateEntered = null; fn(view); }
              if (s.delayUpdateLiveView) await s.delayUpdateLiveView;
              if (s.updateErrorPredicate && s.updateErrorPredicate(view)) {
                const e = new Error('update');
                e.code = s.updateErrorCode || 1003500099;
                s.updateErrorPredicate = null;
                s.updateErrorCode = 0;
                throw e;
              }
              if (s.updateErrorCode && !s.updateErrorPredicate) { const e = new Error('update'); e.code = s.updateErrorCode; s.updateErrorCode = 0; throw e; }
              s.updated.push(view);
              s.nativeViews.set(view.id, view);
              return { resultCode: 0, message: 'ok' };
            },
            async stopLiveView(view) {
              s.stopAttempts++;
              if (s.onStopEntered) { const fn = s.onStopEntered; s.onStopEntered = null; fn(view); }
              if (s.delayStopLiveView) await s.delayStopLiveView;
              if (s.stopErrorCode) { const e = new Error('stop'); e.code = s.stopErrorCode; s.stopErrorCode = 0; throw e; }
              s.stopped.push(view);
              s.nativeViews.delete(view.id);
              return { resultCode: 0, message: 'ok' };
            }
          };
        `
      };
    }
    if (url === 'w72-lv:ability') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__wave72LiveViewMock;
          export const common = {};
          export const bundleManager = {
            BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
            getBundleInfoForSelfSync: () => ({ name: 'dev.example.persona' })
          };
          export const wantAgent = {
            OperationType: { START_ABILITY: 0 },
            WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 },
            async getWantAgent(info) {
              if (s.onWantAgentEntered) {
                const fn = s.onWantAgentEntered;
                if (fn(info) !== false) s.onWantAgentEntered = null;
              }
              if (s.delayWantAgent) await s.delayWantAgent;
              s.wants.push(info);
              return info;
            }
          };
        `
      };
    }
    if (url === 'w72-lv:want') return { format: 'module', shortCircuit: true, source: 'export {};' };
    if (url === 'w72-lv:strings') return { format: 'module', shortCircuit: true, source: 'export const tr = key => key;' };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
    }
    return next(url, context);
  }
});

const {
  MAX_MEETING_TIMER_DELAY_MS,
  MEETING_LIVE_VIEW_ID,
  SWARM_LIVE_VIEW_ID,
  buildMeetingLiveViewSpec,
  buildSwarmLiveViewSpec,
  computeSwarmProgressPercent,
  deriveMeetingLiveStateFromSchedule,
  deriveSwarmLiveStateFromSessions,
  emptyMeetingLiveState,
  emptySwarmLiveState,
  nextMeetingTransitionDelayMs,
  parseLiveViewOpenRoute,
  projectOverviewMeetingsForLiveView
} = await import('../entry/src/main/ets/core/FleetLiveState.ts');
const { parseLockScreenState, sanitizeLockScreenText } = await import('../entry/src/main/ets/core/LockScreenLiveFormState.ts');
const { NativeLiveView: RawNativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');

const createdControllers = [];
class NativeLiveView extends RawNativeLiveView {
  constructor() {
    super();
    createdControllers.push(this);
  }
}

afterEach(async () => {
  resetMock();
  for (const c of createdControllers) {
    try {
      await c.stopNow();
    } catch (_) {}
  }
  createdControllers.length = 0;
  resetMock();
});

const meetingStrings = {
  upcomingTitle: 'Upcoming meeting',
  startingSoonTitle: 'Meeting starting soon',
  liveTitle: 'Meeting in progress',
  defaultTitle: 'Meeting',
  capsuleUpcoming: 'Soon',
  capsuleLive: 'Live',
  autoJoinBadge: 'Auto-join',
  redactedTopic: 'Scheduled meeting'
};

const swarmStrings = {
  activeTitle: 'Swarm running',
  waitingTitle: 'Swarm waiting',
  doneTitle: 'Swarm completed',
  defaultTitle: 'Swarm',
  capsuleSwarm: 'Swarm',
  workersSummary: '{working}/{total} active',
  threadsSummary: '{done}/{total} threads',
  redactedTitle: 'Team run'
};

function readRepoFile(relPath) {
  return readFileSync(new URL(`../${relPath}`, import.meta.url), 'utf8');
}

function resetMock() {
  liveState.systemEnabled = true;
  liveState.started.length = 0;
  liveState.updated.length = 0;
  liveState.stopped.length = 0;
  liveState.stopAttempts = 0;
  liveState.nativeViews.clear();
  liveState.startErrorCode = 0;
  liveState.startErrorPredicate = null;
  liveState.updateErrorCode = 0;
  liveState.updateErrorPredicate = null;
  liveState.stopErrorCode = 0;
  liveState.wants.length = 0;
  liveState.delayIsEnabled = null;
  liveState.delayStartLiveView = null;
  liveState.delayUpdateLiveView = null;
  liveState.delayStopLiveView = null;
  liveState.delayWantAgent = null;
  liveState.onIsEnabledEntered = null;
  liveState.onStartEntered = null;
  liveState.onUpdateEntered = null;
  liveState.onStopEntered = null;
  liveState.onWantAgentEntered = null;
}

test('buildMeetingLiveViewSpec handles countdown, starting_soon, live timer, ended teardown, and privacy redaction', () => {
  const now = 1_700_000_000_000;

  // Upcoming with lockDetails=false MUST redact title and provider
  const upcomingRedacted = buildMeetingLiveViewSpec({
    phase: 'upcoming',
    meetingId: 'mtg-1',
    title: 'Q4 Board Confidential',
    provider: 'Zoom',
    startsAtMs: now + 600_000,
    elapsedMs: 0,
    autoJoinEnabled: true,
    participantCount: 6,
    lockDetails: false
  }, meetingStrings, now);
  assert.equal(upcomingRedacted.id, MEETING_LIVE_VIEW_ID);
  assert.equal(upcomingRedacted.timerCountdown, true);
  assert.equal(upcomingRedacted.timerElapsedMs, 600_000);
  assert.equal(upcomingRedacted.pickupTitle, 'Scheduled meeting');
  assert.equal(upcomingRedacted.targetDest, 'meetings');
  assert.equal(upcomingRedacted.customAbilityParams?.mode, 'meeting');
  assert.equal(upcomingRedacted.customAbilityParams?.autoJoin, '1');
  assert.doesNotMatch(JSON.stringify(upcomingRedacted), /Confidential|Zoom/);

  // Starting soon uses amber capsule and countdown
  const soon = buildMeetingLiveViewSpec({
    phase: 'starting_soon',
    meetingId: 'mtg-2',
    title: 'Daily Standup',
    provider: 'Feishu',
    startsAtMs: now + 120_000,
    elapsedMs: 0,
    autoJoinEnabled: false,
    participantCount: 4,
    lockDetails: true
  }, meetingStrings, now);
  assert.equal(soon.timerCountdown, true);
  assert.equal(soon.capsuleBackgroundColor, '#FFB35400');
  assert.equal(soon.pickupTitle, 'Daily Standup');
  assert.match(soon.content[0].text, /Feishu/);

  // Secret/SSH/token in title/provider redacts EVEN when lockDetails=true
  for (const secret of [
    'Review sk-live1234567890abcd',
    'ssh -i id_ed25519 root@prod.internal',
    'https://meet.example.com?token=abc123secret',
    'bypassPermissions sync'
  ]) {
    const redacted = buildMeetingLiveViewSpec({
      phase: 'live',
      meetingId: 'mtg-secret',
      title: secret,
      provider: 'Meet',
      startsAtMs: now - 60_000,
      elapsedMs: 60_000,
      autoJoinEnabled: false,
      participantCount: 2,
      lockDetails: true
    }, meetingStrings, now);
    assert.equal(redacted.pickupTitle, 'Scheduled meeting', `expected redaction for ${secret}`);
    assert.equal(redacted.customAbilityParams?.topic, 'Scheduled meeting');
    assert.equal(redacted.customAbilityParams?.status, '');
  }

  // Live uses elapsed count-up timer
  const live = buildMeetingLiveViewSpec({
    phase: 'live',
    meetingId: 'mtg-3',
    title: 'Design Critique',
    provider: 'Teams',
    startsAtMs: now - 90_000,
    elapsedMs: 0,
    autoJoinEnabled: false,
    participantCount: 3,
    lockDetails: true
  }, meetingStrings, now);
  assert.equal(live.timerCountdown, false);
  assert.equal(live.timerElapsedMs, 90_000);
  assert.equal(live.capsuleBackgroundColor, '#FF1F8F54');

  // Ended / none tears down cleanly
  const ended = buildMeetingLiveViewSpec(emptyMeetingLiveState(false), meetingStrings, now);
  assert.equal(ended.keepTimeSec, 0);
  assert.equal(ended.customAbilityName, undefined);
  assert.equal(ended.timerPaused, true);
});

test('buildSwarmLiveViewSpec & computeSwarmProgressPercent handle determinate/indeterminate progress, privacy, and deep links', () => {
  assert.equal(computeSwarmProgressPercent(emptySwarmLiveState()), 0);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'done' }), 100);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'waiting', totalThreads: 0 }), 50);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'active', totalThreads: 0 }), 0);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'active', doneThreads: 3, totalThreads: 8 }), 38);

  // Determinate progress + session deep link + redacted title
  const active = buildSwarmLiveViewSpec({
    phase: 'active',
    swarmId: 'sw-1',
    title: 'Deploy bearer abcdef1234567890',
    machine: 'mac-studio',
    session: 'sess-72',
    workingCount: 2,
    waitingCount: 1,
    totalCount: 4,
    doneThreads: 2,
    totalThreads: 4,
    lockDetails: true
  }, swarmStrings);
  assert.equal(active.id, SWARM_LIVE_VIEW_ID);
  assert.equal(active.progressPercent, 50);
  assert.equal(active.targetDest, 'session');
  assert.equal(active.targetMachine, 'mac-studio');
  assert.equal(active.targetSession, 'sess-72');
  assert.equal(active.customAbilityParams?.title, 'Team run');
  assert.equal(active.customAbilityParams?.progress, '50');

  // Missing session falls back to agents list deep link
  const fallback = buildSwarmLiveViewSpec({
    phase: 'waiting',
    swarmId: 'sw-2',
    title: 'Release Audit',
    machine: 'mac-studio',
    session: '',
    workingCount: 1,
    waitingCount: 1,
    totalCount: 2,
    doneThreads: 0,
    totalThreads: 0,
    lockDetails: true
  }, swarmStrings);
  assert.equal(fallback.targetDest, 'agents');
  assert.equal(fallback.progressPercent, 50);
  assert.equal(fallback.capsuleBackgroundColor, '#FFB35400');
  assert.equal(fallback.customAbilityParams?.title, 'Release Audit');
});

test('parseLiveViewOpenRoute routes meetings, agents, session notifications, and rejects oversized input', () => {
  assert.deepEqual(
    parseLiveViewOpenRoute({ dest: 'meetings', profile: 'hub-1', manager: 'm1', meetingId: 'mtg-9' }),
    { kind: 'route', routeJson: JSON.stringify({ dest: 'meetings', profile: 'hub-1', manager: 'm1', meetingId: 'mtg-9' }) }
  );
  assert.deepEqual(
    parseLiveViewOpenRoute({ dest: 'agents', profile: 'hub-1', manager: 'm1' }),
    { kind: 'route', routeJson: JSON.stringify({ dest: 'agents', profile: 'hub-1', manager: 'm1' }) }
  );
  assert.deepEqual(
    parseLiveViewOpenRoute({ profile: 'hub-1', manager: 'm1', machine: 'mac', session: 's1' }),
    { kind: 'notification', routeJson: '' }
  );
  assert.deepEqual(
    parseLiveViewOpenRoute({ dest: 'meetings', meetingId: 'x'.repeat(300) }),
    { kind: 'none', routeJson: '' }
  );
  assert.deepEqual(parseLiveViewOpenRoute(undefined), { kind: 'none', routeJson: '' });
  assert.deepEqual(parseLiveViewOpenRoute([]), { kind: 'none', routeJson: '' });
});

test('LockScreenLiveFormState projects meeting/swarm summaries with strict privacy redaction', () => {
  const safe = parseLockScreenState({
    workingCount: 2,
    pendingCount: 1,
    meetingPhase: 'live',
    meetingLabel: 'Weekly Sync',
    swarmWorkingCount: 3,
    swarmTotalCount: 5,
    lockDetails: true
  });
  assert.equal(safe.meetingPhase, 'live');
  assert.equal(safe.meetingLabel, 'Weekly Sync');
  assert.equal(safe.swarmWorkingCount, 3);
  assert.equal(safe.swarmTotalCount, 5);
  assert.equal(safe.canApproveOnLockScreen, false);
  assert.equal(safe.unlockRequiredForActions, true);
  assert.equal(safe.redacted, false);

  // lockDetails=false suppresses meetingLabel even when non-sensitive
  const locked = parseLockScreenState({
    meetingPhase: 'upcoming',
    meetingLabel: 'Board Sync',
    lockDetails: false
  });
  assert.equal(locked.meetingPhase, 'upcoming');
  assert.equal(locked.meetingLabel, '');

  // Secret in meetingLabel sets redacted=true and blanks both statusLabel and meetingLabel
  const leaked = parseLockScreenState({
    statusLabel: 'Normal status',
    meetingPhase: 'live',
    meetingLabel: 'ssh -i id_rsa root@secret.internal',
    lockDetails: true
  });
  assert.equal(leaked.redacted, true);
  assert.equal(leaked.meetingLabel, '');
  assert.equal(leaked.statusLabel, '');
});

test('NativeLiveView manages Meeting & Swarm lifecycle, error recovery, epoch guards, lockDetails, and scoped Forget Hub', async () => {
  resetMock();
  const lv = new NativeLiveView();
  lv.enabled = true;
  lv.lockDetails = true;

  // Start meeting with 1003500006 recovery -> falls back to updateLiveView
  liveState.startErrorCode = 1003500006;
  const mOk = await lv.startOrUpdateMeeting({
    phase: 'upcoming',
    meetingId: 'mtg-a',
    title: 'Design Review',
    provider: 'Feishu',
    startsAtMs: 1_700_000_300_000,
    elapsedMs: 0,
    autoJoinEnabled: true,
    participantCount: 5,
    lockDetails: true
  }, 1_700_000_000_000, 'hub-a');
  assert.equal(mOk, true);
  assert.equal(lv.meetingActive, true);
  assert.equal(liveState.updated.length, 1);
  assert.equal(liveState.updated[0].id, MEETING_LIVE_VIEW_ID);
  assert.equal(liveState.updated[0].timer.isCountdown, true);
  assert.equal(liveState.wants.at(-1).wants[0].parameters.dest, 'meetings');

  // Start swarm with determinate progress -> indeterminate=false
  const sOk = await lv.startOrUpdateSwarm({
    phase: 'active',
    swarmId: 'sw-b',
    title: 'Refactor Squad',
    machine: 'mac-studio',
    session: 'sess-b',
    workingCount: 2,
    waitingCount: 0,
    totalCount: 4,
    doneThreads: 1,
    totalThreads: 4,
    lockDetails: true
  }, 1_700_000_000_000, 'hub-b');
  assert.equal(sOk, true);
  assert.equal(lv.swarmActive, true);
  assert.equal(liveState.started.at(-1).id, SWARM_LIVE_VIEW_ID);
  assert.equal(liveState.started.at(-1).liveViewData.capsule.indeterminate, false);
  assert.equal(liveState.started.at(-1).liveViewData.capsule.progress, 25);

  // Scoped Forget Hub('hub-a') stops hub-a meeting while keeping hub-b swarm alive
  await lv.stopNow('hub-a');
  assert.equal(lv.meetingActive, false);
  assert.equal(lv.swarmActive, true);
  assert.equal(liveState.stopped.some((v) => v.id === MEETING_LIVE_VIEW_ID), true);
  assert.equal(liveState.stopped.some((v) => v.id === SWARM_LIVE_VIEW_ID), false);

  // setLockDetails(false) re-renders active swarm with redacted title
  await lv.setLockDetails(false);
  assert.equal(liveState.updated.at(-1).id, SWARM_LIVE_VIEW_ID);
  assert.equal(liveState.updated.at(-1).liveViewData.primary.layoutData.abilityParameters.title, 'live_view_swarm_redacted');

  // Stale start epoch dropped if stopSwarm fires mid-flight
  let resolveDelay;
  liveState.delayIsEnabled = new Promise((r) => { resolveDelay = r; });
  const staleStart = lv.startOrUpdateSwarm({
    phase: 'active',
    swarmId: 'sw-stale',
    title: 'Stale',
    machine: '',
    session: '',
    workingCount: 1,
    waitingCount: 0,
    totalCount: 1,
    doneThreads: 0,
    totalThreads: 0,
    lockDetails: false
  }, 1_700_000_000_000, 'hub-b');
  await lv.stopSwarm('hub-b');
  resolveDelay();
  liveState.delayIsEnabled = null;
  assert.equal(await staleStart, false);
  assert.equal(lv.swarmActive, false);

  // setEnabled(false) stops meeting if re-started
  assert.equal(await lv.startOrUpdateMeeting({
    phase: 'live',
    meetingId: 'mtg-c',
    title: 'Live Call',
    provider: 'Zoom',
    startsAtMs: 0,
    elapsedMs: 1000,
    autoJoinEnabled: false,
    participantCount: 2,
    lockDetails: false
  }, 1_700_000_000_000, 'hub-b'), true);
  await lv.setEnabled(false);
  assert.equal(lv.meetingActive, false);
  assert.equal(lv.swarmActive, false);
});

test('Wave 72 wiring, 4-locale string parity, zero interactive controls on LiveView cards, and line ratchets', () => {
  const entry = readRepoFile('entry/src/main/ets/entryability/EntryAbility.ets');
  assert.match(entry, /parseLiveViewOpenRoute\(/);

  const routeHelpers = readRepoFile('entry/src/main/ets/pages/IndexRouteHelpers.ets');
  assert.match(routeHelpers, /if \(dest === 'meetings'\)/);

  const cardAbility = readRepoFile('entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');
  assert.match(cardAbility, /setOrCreate\('total'/);
  assert.match(cardAbility, /setOrCreate\('progress'/);
  assert.match(cardAbility, /setOrCreate\('autoJoin'/);

  const cardPage = readRepoFile('entry/src/main/ets/pages/LiveViewCardPage.ets');
  assert.match(cardPage, /this\.mode === 'meeting'/);
  assert.match(cardPage, /this\.mode === 'swarm'/);
  assert.doesNotMatch(cardPage, /\bButton\s*\(|\.onClick\s*\(/);

  const lockPage = readRepoFile('entry/src/main/ets/pages/LiveViewLockScreenPage.ets');
  assert.match(lockPage, /id\('lockscreen\.meeting'\)/);
  assert.match(lockPage, /xy2_lockscreen_swarm/);
  assert.doesNotMatch(lockPage, /\bButton\s*\(|\.onClick\s*\(/);

  for (const fname of ['background_push_perf.json', 'xiaoyi2_lockscreen.json']) {
    const baseKeys = new Set(JSON.parse(readRepoFile(`entry/src/main/resources/base/element/${fname}`)).string.map((e) => e.name));
    for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
      const locKeys = new Set(JSON.parse(readRepoFile(`entry/src/main/resources/${locale}/element/${fname}`)).string.map((e) => e.name));
      assert.deepEqual(Array.from(locKeys).sort(), Array.from(baseKeys).sort(), `${locale}/${fname} parity mismatch`);
    }
  }

  const indexLines = readRepoFile('entry/src/main/ets/pages/Index.ets').split('\n').length;
  const convLines = readRepoFile('entry/src/main/ets/components/Conversation.ets').split('\n').length;
  assert.ok(indexLines < 6800, `Index.ets line count ${indexLines} must stay < 6800`);
  assert.ok(convLines < 6500, `Conversation.ets line count ${convLines} must stay < 6500`);
});

test('Wave 72 hardening: pre-truncation redaction, ID sanitization, starting_soon mapping, and lockDetails=false status redaction', () => {
  const paddedSecret = 'A'.repeat(110) + ' sk-live1234567890abcd';
  assert.deepEqual(sanitizeLockScreenText(paddedSecret), { text: '', redacted: true });

  const startingSoon = parseLockScreenState({
    statusLabel: 'Sync ready',
    meetingPhase: 'starting_soon',
    meetingLabel: 'Architecture Sync',
    lockDetails: true
  });
  assert.equal(startingSoon.meetingPhase, 'upcoming');
  assert.equal(startingSoon.meetingLabel, 'Architecture Sync');
  assert.equal(startingSoon.statusLabel, 'Sync ready');

  const lockHidden = parseLockScreenState({
    statusLabel: 'Sensitive task name',
    meetingPhase: 'live',
    meetingLabel: 'Private 1:1',
    lockDetails: false
  });
  assert.equal(lockHidden.statusLabel, '');
  assert.equal(lockHidden.meetingLabel, '');

  const meetingSpec = buildMeetingLiveViewSpec({
    phase: 'upcoming',
    meetingId: 'mtg?token=supersecretvalue',
    title: 'Planning',
    provider: 'Feishu',
    startsAtMs: 1_700_000_300_000,
    elapsedMs: 0,
    autoJoinEnabled: false,
    participantCount: 3,
    lockDetails: true
  }, meetingStrings, 1_700_000_000_000);
  assert.equal(meetingSpec.customAbilityParams?.meetingId, '');

  const swarmSpec = buildSwarmLiveViewSpec({
    phase: 'active',
    swarmId: 'ssh -i id_ed25519 root@prod',
    title: 'Refactor',
    machine: 'mac-studio',
    session: 's1',
    workingCount: 1,
    waitingCount: 0,
    totalCount: 1,
    doneThreads: 0,
    totalThreads: 1,
    lockDetails: true
  }, swarmStrings);
  assert.equal(swarmSpec.customAbilityParams?.swarmId, '');
});

test('Wave 72 hardening: owner-scoped teardown, raw lockDetails preservation, manager isolation, and in-flight orphan stop cleanup', async () => {
  resetMock();
  const lv = new NativeLiveView();
  lv.enabled = true;
  lv.lockDetails = false;

  // Meeting published with caller lockDetails=false MUST stay redacted when global lockDetails turns true
  assert.equal(await lv.startOrUpdateMeeting({
    phase: 'upcoming',
    meetingId: 'mtg-private',
    title: 'Secret Board Meeting',
    provider: 'Zoom',
    startsAtMs: 1_700_000_300_000,
    elapsedMs: 0,
    autoJoinEnabled: false,
    participantCount: 2,
    lockDetails: false
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);

  // Swarm published with caller lockDetails=true starts redacted under global false, then restores on global true
  assert.equal(await lv.startOrUpdateSwarm({
    phase: 'active',
    swarmId: 'sw-public',
    title: 'Build Squad',
    machine: 'mac-studio',
    session: 'sess-a',
    workingCount: 1,
    waitingCount: 0,
    totalCount: 2,
    doneThreads: 1,
    totalThreads: 2,
    lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);

  assert.equal(liveState.wants.at(-1).wants[0].parameters.profile, 'hub-a');
  assert.equal(liveState.wants.at(-1).wants[0].parameters.manager, 'mgr-a');

  await lv.setLockDetails(true);
  const meetingUpdate = liveState.updated.filter((v) => v.id === MEETING_LIVE_VIEW_ID).at(-1);
  const swarmUpdate = liveState.updated.filter((v) => v.id === SWARM_LIVE_VIEW_ID).at(-1);
  assert.equal(meetingUpdate.liveViewData.primary.layoutData.abilityParameters.topic, 'live_view_meeting_redacted');
  assert.equal(swarmUpdate.liveViewData.primary.layoutData.abilityParameters.title, 'Build Squad');

  // hub-b sending phase:'none' MUST NOT stop hub-a's active meeting or swarm
  assert.equal(await lv.startOrUpdateMeeting(emptyMeetingLiveState(false), 1_700_000_000_000, 'hub-b', 'mgr-b'), true);
  assert.equal(await lv.startOrUpdateSwarm(emptySwarmLiveState(false), 1_700_000_000_000, 'hub-b', 'mgr-b'), true);
  assert.equal(lv.meetingActive, true);
  assert.equal(lv.swarmActive, true);

  // Stop both, then verify stopMeeting() arriving while startLiveView() is in-flight deterministically stops the native view
  await lv.stopMeeting('hub-a');
  await lv.stopSwarm('hub-a');
  resetMock();

  let startEntered;
  const startEnteredPromise = new Promise((r) => { startEntered = r; });
  let releaseStart;
  liveState.onStartEntered = () => startEntered();
  liveState.delayStartLiveView = new Promise((r) => { releaseStart = r; });
  const inFlight = lv.startOrUpdateMeeting({
    phase: 'live',
    meetingId: 'mtg-race',
    title: 'Race Call',
    provider: 'Feishu',
    startsAtMs: 0,
    elapsedMs: 1000,
    autoJoinEnabled: false,
    participantCount: 2,
    lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a');
  await startEnteredPromise;
  const stopPromise = lv.stopMeeting('hub-a');
  releaseStart();
  liveState.delayStartLiveView = null;
  assert.equal(await inFlight, false);
  await stopPromise;
  assert.equal(lv.meetingActive, false);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
  assert.equal(liveState.stopped.some((v) => v.id === MEETING_LIVE_VIEW_ID), true);
});

test('Wave 72 R2: compound/URL/invisible/full-width secret redaction, swarm lockDetails=false, surrogate-safe clipping, uncapped progress & strict routing', () => {
  const secretSamples = [
    'https://meet.example.com/join?access_token=abcdefgh12345678',
    'https://meet.example.com/join?refresh_token=abcdefgh12345678',
    'https://meet.example.com/join?client_secret=abcdefgh12345678',
    'https://alice:examplePassword@meet.example.com/',
    'token\u200B=supersecret123',
    'sk-\u00ADabcdefgh123456',
    'ｓｕｄｏ rm -rf /tmp/x'
  ];
  const now = 1_700_000_000_000;
  for (const s of secretSamples) {
    // title
    const mTitle = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm1', title: s, provider: 'Meet',
      startsAtMs: 0, elapsedMs: 1000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mTitle.pickupTitle, 'Scheduled meeting', `meeting title leaked: ${s}`);
    assert.equal(mTitle.customAbilityParams?.status, '', `meeting status leaked for title: ${s}`);

    // provider
    const mProv = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm1', title: 'Weekly', provider: s,
      startsAtMs: 0, elapsedMs: 1000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mProv.pickupTitle, 'Scheduled meeting', `meeting provider leaked: ${s}`);

    // meetingId
    const mId = buildMeetingLiveViewSpec({
      phase: 'upcoming', meetingId: s, title: 'Weekly', provider: 'Feishu',
      startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mId.customAbilityParams?.meetingId, '', `meetingId leaked: ${s}`);

    // swarm title & swarmId
    const sw = buildSwarmLiveViewSpec({
      phase: 'active', swarmId: s, title: s, machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, swarmStrings, now);
    assert.equal(sw.customAbilityParams?.title, 'Team run', `swarm title leaked: ${s}`);
    assert.equal(sw.customAbilityParams?.swarmId, '', `swarmId leaked: ${s}`);

    // lock screen sanitizer
    assert.deepEqual(sanitizeLockScreenText(s), { text: '', redacted: true }, `lockscreen leaked: ${s}`);
  }

  // Numeric lockDetails: 0 hides labels
  const numZero = parseLockScreenState({
    statusLabel: 'Private status', meetingPhase: 'live', meetingLabel: 'Private call', lockDetails: 0
  });
  assert.equal(numZero.statusLabel, '');
  assert.equal(numZero.meetingLabel, '');

  // Swarm lockDetails=false redacts title
  const swHidden = buildSwarmLiveViewSpec({
    phase: 'active', swarmId: 'sw-h', title: 'Top Secret Launch', machine: 'mac', session: 's1',
    workingCount: 2, waitingCount: 0, totalCount: 4, doneThreads: 1, totalThreads: 4, lockDetails: false
  }, swarmStrings, now);
  assert.doesNotMatch(JSON.stringify(swHidden), /Top Secret Launch/);
  assert.equal(swHidden.customAbilityParams?.title, 'Team run');

  // Surrogate-pair emoji truncation preserves valid UTF-16 & trailing ellipsis
  const emojiTitle = '🚀'.repeat(80);
  const emojiSpec = buildMeetingLiveViewSpec({
    phase: 'upcoming', meetingId: 'm-emoji', title: emojiTitle, provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, meetingStrings, now);
  assert.ok(emojiSpec.capsuleContent.endsWith('…'));
  assert.doesNotMatch(emojiSpec.capsuleContent, /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/);

  // Uncapped large swarm thread counts + 999+ display formatting
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'active', doneThreads: 500, totalThreads: 2000 }), 25);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'active', doneThreads: 1000, totalThreads: 2000 }), 50);
  assert.equal(computeSwarmProgressPercent({ ...emptySwarmLiveState(), phase: 'active', doneThreads: 1000, totalThreads: 10000 }), 10);
  const largeSw = buildSwarmLiveViewSpec({
    phase: 'active', swarmId: 'sw-lg', title: 'Big Run', machine: 'mac', session: 's1',
    workingCount: 1200, waitingCount: 0, totalCount: 1500, doneThreads: 1000, totalThreads: 2000, lockDetails: true
  }, swarmStrings, now);
  assert.equal(largeSw.progressPercent, 50);
  assert.equal(largeSw.customAbilityParams?.working, '999+');
  assert.equal(largeSw.customAbilityParams?.total, '999+');

  // Strict route validation: unknown dest rejected, explicit dest:'session' and legacy empty dest accepted, 256/257 boundary
  assert.deepEqual(
    parseLiveViewOpenRoute({ dest: 'unsupported', profile: 'hub-a', machine: 'mac', session: 's1' }),
    { kind: 'none', routeJson: '' }
  );
  assert.deepEqual(
    parseLiveViewOpenRoute({ dest: 'session', profile: 'hub-a', machine: 'mac', session: 's1' }),
    { kind: 'notification', routeJson: '' }
  );
  assert.deepEqual(
    parseLiveViewOpenRoute({ profile: 'hub-a', machine: 'mac', session: 's1' }),
    { kind: 'notification', routeJson: '' }
  );
  assert.equal(parseLiveViewOpenRoute({ dest: 'meetings', meetingId: 'a'.repeat(256) }).kind, 'route');
  assert.equal(parseLiveViewOpenRoute({ dest: 'meetings', meetingId: 'a'.repeat(257) }).kind, 'none');

  // Oversized machine/session falls back to 'agents' instead of truncating IDs
  const oversized = buildSwarmLiveViewSpec({
    phase: 'active', swarmId: 'sw-ov', title: 'Long ID', machine: 'm'.repeat(300), session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
  }, swarmStrings, now);
  assert.equal(oversized.targetDest, 'agents');
  assert.equal(oversized.targetMachine, '');
  assert.equal(oversized.targetSession, '');
});

test('Wave 72 R2: privacy toggle during in-flight initial start, failed cross-hub replace, serialized updates, timer advance, stopNow all, status isolation & NaN guard', async () => {
  // 1. setLockDetails(false) while initial start is suspended in isLiveViewEnabled -> final native view is redacted
  resetMock();
  const lv = new NativeLiveView();
  lv.enabled = true;
  lv.lockDetails = true;

  let isEnEntered;
  const isEnEnteredP = new Promise((r) => { isEnEntered = r; });
  let releaseIsEn;
  liveState.onIsEnabledEntered = () => isEnEntered();
  liveState.delayIsEnabled = new Promise((r) => { releaseIsEn = r; });

  const initMtg = lv.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'mtg-inflight', title: 'Confidential Q4', provider: 'Zoom',
    startsAtMs: 1_700_000_300_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a');
  await isEnEnteredP;
  const privacyOff = lv.setLockDetails(false);
  releaseIsEn();
  liveState.delayIsEnabled = null;
  await initMtg;
  await privacyOff;
  const finalMtgView = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
  assert.ok(finalMtgView, 'meeting view should be published redacted');
  assert.equal(finalMtgView.liveViewData.primary.layoutData.abilityParameters.topic, 'live_view_meeting_redacted');
  assert.doesNotMatch(JSON.stringify(finalMtgView), /Confidential|Zoom/);
  assert.doesNotMatch(JSON.stringify(liveState.started), /Confidential|Zoom/);

  // 2. setLockDetails(false) while initial swarm start is suspended in startLiveView -> final native view is redacted
  resetMock();
  const lv2 = new NativeLiveView();
  lv2.enabled = true;
  lv2.lockDetails = true;
  let swStartEntered;
  const swStartEnteredP = new Promise((r) => { swStartEntered = r; });
  let releaseSwStart;
  liveState.onStartEntered = () => swStartEntered();
  liveState.delayStartLiveView = new Promise((r) => { releaseSwStart = r; });

  const initSw = lv2.startOrUpdateSwarm({
    phase: 'active', swarmId: 'sw-inflight', title: 'Secret Swarm', machine: 'mac', session: 's1',
    workingCount: 2, waitingCount: 0, totalCount: 4, doneThreads: 1, totalThreads: 4, lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a');
  await swStartEnteredP;
  const swPrivOff = lv2.setLockDetails(false);
  releaseSwStart();
  liveState.delayStartLiveView = null;
  await initSw;
  await swPrivOff;
  const finalSwView = liveState.nativeViews.get(SWARM_LIVE_VIEW_ID);
  assert.ok(finalSwView);
  assert.equal(finalSwView.liveViewData.primary.layoutData.abilityParameters.title, 'live_view_swarm_redacted');
  assert.doesNotMatch(JSON.stringify(finalSwView), /Secret Swarm/);

  // 3. Failed cross-hub replacement preserves Hub A ownership so Forget Hub A stops Hub A
  resetMock();
  const lv3 = new NativeLiveView();
  lv3.enabled = true;
  lv3.lockDetails = true;
  assert.equal(await lv3.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-a', title: 'Hub A Call', provider: 'Feishu',
    startsAtMs: 0, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099; // unrecoverable
  assert.equal(await lv3.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-b', title: 'Hub B Call', provider: 'Zoom',
    startsAtMs: 0, elapsedMs: 5_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_000_000, 'hub-b', 'mgr-b'), false);
  assert.equal(lv3.meetingStatusCode, 'live_view_unavailable');
  assert.equal(lv3.statusCode, ''); // Fleet statusCode untouched
  await lv3.stopNow('hub-b');
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
  assert.equal(lv3.meetingActive, true);
  await lv3.stopNow('hub-a');
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
  assert.equal(lv3.meetingActive, false);

  // 4. Serialized competing updates: A (unredacted, deferred) followed by B (redacted) -> final native payload is B
  resetMock();
  const lv4 = new NativeLiveView();
  lv4.enabled = true;
  lv4.lockDetails = true;
  assert.equal(await lv4.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-s', title: 'Initial', provider: 'Meet',
    startsAtMs: 0, elapsedMs: 1000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);
  let updEntered;
  const updEnteredP = new Promise((r) => { updEntered = r; });
  let releaseUpd;
  liveState.onUpdateEntered = () => updEntered();
  liveState.delayUpdateLiveView = new Promise((r) => { releaseUpd = r; });
  const updA = lv4.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-s', title: 'Update A Unredacted', provider: 'Meet',
    startsAtMs: 0, elapsedMs: 2000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_001_000, 'hub-a', 'mgr-a');
  await updEnteredP;
  const updB = lv4.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-s', title: 'Update B Redacted', provider: 'Meet',
    startsAtMs: 0, elapsedMs: 3000, autoJoinEnabled: false, participantCount: 2, lockDetails: false
  }, 1_700_000_002_000, 'hub-a', 'mgr-a');
  releaseUpd();
  liveState.delayUpdateLiveView = null;
  await updA;
  await updB;
  assert.equal(
    liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).liveViewData.primary.layoutData.abilityParameters.topic,
    'live_view_meeting_redacted'
  );

  // 5. Failed update (1003500009) + stopMeeting before recovery -> recovery startLiveView is NOT called
  let recUpdEntered;
  const recUpdEnteredP = new Promise((r) => { recUpdEntered = r; });
  let releaseRecUpd;
  liveState.updateErrorCode = 1003500009;
  liveState.onUpdateEntered = () => recUpdEntered();
  liveState.delayUpdateLiveView = new Promise((r) => { releaseRecUpd = r; });
  const startedBefore = liveState.started.length;
  const failingUpd = lv4.startOrUpdateMeeting({
    phase: 'live', meetingId: 'mtg-s', title: 'Should Not Recreate', provider: 'Meet',
    startsAtMs: 0, elapsedMs: 4000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, 1_700_000_003_000, 'hub-a', 'mgr-a');
  await recUpdEnteredP;
  const stopAfterFail = lv4.stopMeeting('hub-a');
  releaseRecUpd();
  liveState.delayUpdateLiveView = null;
  assert.equal(await failingUpd, false);
  await stopAfterFail;
  assert.equal(liveState.started.length, startedBefore);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

  // 6. Live meeting elapsed timer advances across setLockDetails (never rewinds)
  resetMock();
  const origDateNow = Date.now;
  let fakeNow = 1_700_000_000_000;
  Date.now = () => fakeNow;
  try {
    const lv5 = new NativeLiveView();
    lv5.enabled = true;
    lv5.lockDetails = true;
    assert.equal(await lv5.startOrUpdateMeeting({
      phase: 'live', meetingId: 'mtg-t', title: 'Timer Test', provider: 'Meet',
      startsAtMs: 0, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, fakeNow, 'hub-a', 'mgr-a'), true);
    fakeNow += 60_000;
    await lv5.setLockDetails(false);
    assert.equal(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).timer.time, 120_000);
  } finally {
    Date.now = origDateNow;
  }

  // 7. stopNow() with empty hubId stops Fleet (7001), Meeting (7003) AND Swarm (7004)
  resetMock();
  const lv6 = new NativeLiveView();
  lv6.enabled = true;
  lv6.lockDetails = true;
  assert.equal(await lv6.publishSample('working', 1_700_000_000_000), true);
  assert.equal(await lv6.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-all', title: 'All Stop', provider: 'Meet',
    startsAtMs: 1_700_000_300_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: false
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);
  assert.equal(await lv6.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-all', title: 'All Stop', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false
  }, 1_700_000_000_000, 'hub-a', 'mgr-a'), true);
  assert.equal(liveState.nativeViews.size, 3);
  await lv6.stopNow();
  assert.equal(liveState.nativeViews.size, 0);
  assert.equal(lv6.active, false);
  assert.equal(lv6.meetingActive, false);
  assert.equal(lv6.swarmActive, false);

  // 8. Static checks for LockScreen all-clear guard, Card a11y labels, and NaN indeterminate guard
  const lockPage = readRepoFile('entry/src/main/ets/pages/LiveViewLockScreenPage.ets');
  assert.match(lockPage, /swarmWorkingCount === 0/);
  const cardPage = readRepoFile('entry/src/main/ets/pages/LiveViewCardPage.ets');
  assert.match(cardPage, /\.accessibilityText\(/);
  assert.match(cardPage, /\.accessibilityLevel\(/);
  const nativeLv = readRepoFile('entry/src/main/ets/platform/NativeLiveView.ets');
  assert.match(nativeLv, /indeterminate:\s*!\(spec\.progressPercent > 0\)/);
  assert.match(cardPage, /private swarmTotalLabel\(\)/);
});

test('Wave 72 R3: separator/isolate redaction, meetingId round-trip lengths, fail-closed privacy downgrade, retryable stop, cancelled cross-hub replace, queued Forget-A, !systemOn, latency timer & atomic manager pair', async () => {
  const now = 1_700_000_000_000;

  // 1. Tab/newline Bearer tokens & directional isolate U+2066 redacted everywhere
  for (const tricky of [
    'Bearer\tabcdefgh12345678',
    'Bearer\nabcdefgh12345678',
    'to\u2066ken=abcdefgh12345678'
  ]) {
    const mTitle = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm-tr', title: tricky, provider: 'Meet',
      startsAtMs: 0, elapsedMs: 1000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mTitle.pickupTitle, 'Scheduled meeting', `title leaked: ${JSON.stringify(tricky)}`);
    const mProv = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm-tr', title: 'Sync', provider: tricky,
      startsAtMs: 0, elapsedMs: 1000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mProv.pickupTitle, 'Scheduled meeting', `provider leaked: ${JSON.stringify(tricky)}`);
    const swTitle = buildSwarmLiveViewSpec({
      phase: 'active', swarmId: 'sw-tr', title: tricky, machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, swarmStrings, now);
    assert.equal(swTitle.customAbilityParams?.title, 'Team run', `swarm leaked: ${JSON.stringify(tricky)}`);
    assert.deepEqual(sanitizeLockScreenText(tricky), { text: '', redacted: true });
  }

  // 2. meetingId producer-to-Want round-trip lengths: 128, 129, 256 exact; 257 omitted
  for (const len of [128, 129, 256]) {
    const id = 'm'.repeat(len);
    const spec = buildMeetingLiveViewSpec({
      phase: 'upcoming', meetingId: id, title: 'Len Test', provider: 'Meet',
      startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(spec.customAbilityParams?.meetingId, id, `length ${len} must be preserved verbatim`);
    const route = parseLiveViewOpenRoute({ dest: 'meetings', profile: 'hub-a', manager: 'mgr-a', meetingId: spec.customAbilityParams?.meetingId });
    assert.equal(route.kind, 'route');
    assert.equal(JSON.parse(route.routeJson).meetingId, id);
  }
  const over257 = buildMeetingLiveViewSpec({
    phase: 'upcoming', meetingId: 'm'.repeat(257), title: 'Too Long', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, meetingStrings, now);
  assert.equal(over257.customAbilityParams?.meetingId, '');

  // 3a. Failed privacy downgrade on Meeting stops unredacted view; stop error keeps ownership for retry
  resetMock();
  const lvFail = new NativeLiveView();
  lvFail.enabled = true;
  lvFail.lockDetails = true;
  assert.equal(await lvFail.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-fc', title: 'Private Call', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  liveState.stopErrorCode = 1003500099; // meeting stop fails first -> remains tracked & retryable
  await lvFail.setLockDetails(false);
  assert.equal(lvFail.meetingActive, true);
  assert.equal(lvFail.meetingStatusCode, 'live_view_unavailable');
  // Retry stop removes the still-tracked meeting
  await lvFail.stopNow('hub-a');
  assert.equal(lvFail.meetingActive, false);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

  // 3b. Failed privacy downgrade on Swarm stops unredacted view (fail-closed)
  resetMock();
  const lvFailSw = new NativeLiveView();
  lvFailSw.enabled = true;
  lvFailSw.lockDetails = true;
  assert.equal(await lvFailSw.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-fc', title: 'Private Swarm', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  await lvFailSw.setLockDetails(false);
  assert.equal(lvFailSw.swarmActive, false);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);

  // 4. Cancelled cross-hub replacement restores hub-a desired state so subsequent setLockDetails(false) redacts hub-a
  resetMock();
  const lvCancel = new NativeLiveView();
  lvCancel.enabled = true;
  lvCancel.lockDetails = true;
  assert.equal(await lvCancel.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-a', title: 'Hub A Confidential', provider: 'Feishu',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  let enEntered;
  const enEnteredP = new Promise((r) => { enEntered = r; });
  let releaseEn;
  liveState.onIsEnabledEntered = () => enEntered();
  liveState.delayIsEnabled = new Promise((r) => { releaseEn = r; });
  const repB = lvCancel.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-b', title: 'Hub B', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-b', '');
  await enEnteredP;
  const cancelB = lvCancel.stopMeeting('hub-b');
  releaseEn();
  liveState.delayIsEnabled = null;
  await repB;
  await cancelB;
  await lvCancel.setLockDetails(false);
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Confidential|Feishu/);

  // 5. Queued Forget-A followed by failing Hub-B update leaves NO Hub-A view (both Meeting & Swarm)
  resetMock();
  const lvForget = new NativeLiveView();
  lvForget.enabled = true;
  lvForget.lockDetails = true;
  assert.equal(await lvForget.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-fa', title: 'Forget A', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  assert.equal(await lvForget.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-fa', title: 'Forget A Swarm', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  // Queue Forget-A then immediately queue Hub-B that fails non-recoverably
  liveState.startErrorCode = 1003500099;
  const fMtg = lvForget.stopMeeting('hub-a');
  const bMtg = lvForget.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-fb', title: 'Hub B Fail', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-b', 'mgr-b');
  await fMtg;
  await bMtg;
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
  assert.equal(lvForget.meetingActive, false);

  liveState.startErrorCode = 1003500099;
  const fSw = lvForget.stopSwarm('hub-a');
  const bSw = lvForget.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-fb', title: 'Hub B Fail', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
  }, now, 'hub-b', 'mgr-b');
  await fSw;
  await bSw;
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);
  assert.equal(lvForget.swarmActive, false);

  // 6. !systemOn preserves published tracking WITHOUT manual state repair (both Meeting & Swarm)
  resetMock();
  const lvSys = new NativeLiveView();
  lvSys.enabled = true;
  lvSys.lockDetails = true;
  assert.equal(await lvSys.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-sa', title: 'Sys A', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  assert.equal(await lvSys.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-sa', title: 'Sys Swarm A', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  liveState.systemEnabled = false;
  assert.equal(await lvSys.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-sb', title: 'Sys B', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-b', 'mgr-b'), false);
  assert.equal(lvSys.meetingStatusCode, 'live_view_system_disabled');
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
  assert.equal(lvSys.meetingActive, true);
  assert.equal(lvSys.swarmActive, true);
  liveState.systemEnabled = true;
  await lvSys.setLockDetails(false);
  assert.equal(liveState.wants.filter((w) => w.requestCode === MEETING_LIVE_VIEW_ID).at(-1).wants[0].parameters.profile, 'hub-a');
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Sys A/);
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(SWARM_LIVE_VIEW_ID)), /Sys Swarm A/);
  await lvSys.stopMeeting('hub-a');
  await lvSys.stopSwarm('hub-a');
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);

  // 7. Queue-latency timer advancement (suspended in isLiveViewEnabled for +30s -> timer.time === 90_000)
  resetMock();
  const origDateNow = Date.now;
  let fakeNow = now;
  Date.now = () => fakeNow;
  try {
    const lvLat = new NativeLiveView();
    lvLat.enabled = true;
    lvLat.lockDetails = true;
    let latEntered;
    const latEnteredP = new Promise((r) => { latEntered = r; });
    let releaseLat;
    liveState.onIsEnabledEntered = () => latEntered();
    liveState.delayIsEnabled = new Promise((r) => { releaseLat = r; });
    const startP = lvLat.startOrUpdateMeeting({
      phase: 'live', meetingId: 'm-lat', title: 'Latency', provider: 'Meet',
      startsAtMs: 0, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, fakeNow, 'hub-a', 'mgr-a');
    await latEnteredP;
    fakeNow += 30_000;
    releaseLat();
    liveState.delayIsEnabled = null;
    assert.equal(await startP, true);
    assert.equal(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).timer.time, 90_000);
  } finally {
    Date.now = origDateNow;
  }

  // 8. Atomic (owner, manager) pair in setLockDetails: hub-b with empty manager must NOT inherit mgr-a
  resetMock();
  const lvPair = new NativeLiveView();
  lvPair.enabled = true;
  lvPair.lockDetails = true;
  assert.equal(await lvPair.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-pa', title: 'Pair A', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  let pairEntered;
  const pairEnteredP = new Promise((r) => { pairEntered = r; });
  let releasePair;
  liveState.onIsEnabledEntered = () => pairEntered();
  liveState.delayIsEnabled = new Promise((r) => { releasePair = r; });
  const repPairB = lvPair.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-pb', title: 'Pair B', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-b', '');
  await pairEnteredP;
  const wantsBeforePriv = liveState.wants.length;
  const privPair = lvPair.setLockDetails(false);
  releasePair();
  liveState.delayIsEnabled = null;
  await repPairB;
  await privPair;
  assert.ok(liveState.wants.length > wantsBeforePriv, 'privacy refresh must emit an updated Want');
  const lastWant = liveState.wants.at(-1).wants[0].parameters;
  assert.equal(lastWant.profile, 'hub-b');
  assert.equal(lastWant.manager, '');
});

test('Wave 72 R4: production wiring (schedule + syncFromModel), in-flight updateLiveView cancel, no stop resurrection, stopNow vs unrelated scoped stop, new start during suspended stop & raw route ID rejection', async () => {
  const now = 1_700_000_000_000;

  // 1. Raw route ID rejection BEFORE trimming (R3-P2-02)
  for (const badId of ['\nmtg-123', 'mtg-123\t', '\uFEFFmtg-123', 'm'.repeat(256) + '\n', ' mtg-123', 'mtg-123 ']) {
    const mSpec = buildMeetingLiveViewSpec({
      phase: 'upcoming', meetingId: badId, title: 'Bad ID', provider: 'Meet',
      startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mSpec.customAbilityParams?.meetingId, '', `meetingId should reject ${JSON.stringify(badId)}`);
    const swSpec = buildSwarmLiveViewSpec({
      phase: 'active', swarmId: badId, title: 'Bad Swarm', machine: badId, session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, swarmStrings, now);
    assert.equal(swSpec.customAbilityParams?.swarmId, '', `swarmId should reject ${JSON.stringify(badId)}`);
    assert.equal(swSpec.targetDest, 'agents');
    assert.deepEqual(parseLiveViewOpenRoute({ dest: 'meetings', profile: 'hub-a', manager: 'mgr-a', meetingId: badId }), { kind: 'none', routeJson: '' });
  }

  // 2. Production Meeting schedule derivation & wiring (R3-P1-01)
  const overviewSrc = readRepoFile('entry/src/main/ets/models/OverviewModel.ets');
  assert.match(overviewSrc, /nativeLiveView\.syncMeetingsFromSchedule\(/);

  const liveMtg = deriveMeetingLiveStateFromSchedule([
    { id: 'allday', title: 'Holiday', provider: '', startMs: now - 1000, endMs: now + 86_400_000, allDay: true, autoJoinEnabled: false, isPrivate: false },
    { id: 'live-1', title: 'Private Live', provider: 'Feishu', startMs: now - 120_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: true },
    { id: 'soon-1', title: 'Soon', provider: 'Zoom', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false }
  ], true, now);
  assert.equal(liveMtg.phase, 'live');
  assert.equal(liveMtg.elapsedMs, 120_000);
  assert.equal(liveMtg.lockDetails, false); // isPrivate forces redaction even when lockDetails=true

  const soonMtg = deriveMeetingLiveStateFromSchedule([
    { id: 'soon-1', title: 'Design Sync', provider: 'Zoom', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false }
  ], true, now);
  assert.equal(soonMtg.phase, 'starting_soon');
  const upMtg = deriveMeetingLiveStateFromSchedule([
    { id: 'up-1', title: 'Roadmap', provider: 'Meet', startMs: now + 2_400_000, endMs: now + 4_200_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
  ], true, now);
  assert.equal(upMtg.phase, 'upcoming');

  resetMock();
  const lvProd = new NativeLiveView();
  lvProd.enabled = true;
  lvProd.lockDetails = true;
  assert.equal(await lvProd.syncMeetingsFromSchedule([
    { id: 'mtg-prod', title: 'Prod Standup', provider: 'Feishu', startMs: now + 180_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
  ], now, 'hub-p', 'mgr-p'), true);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
  assert.equal(await lvProd.syncMeetingsFromSchedule([], now, 'hub-p', 'mgr-p'), true);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

  // 3. Production Swarm wiring via syncFromModel (R3-P1-01)
  const swDerived = deriveSwarmLiveStateFromSessions([
    { machine: 'mac', session: 's1', swarmId: 'sw-1', title: 'Squad 1', active: true, workingCount: 2, waitingCount: 0, totalCount: 3, doneThreads: 1, totalThreads: 4 }
  ], true);
  assert.equal(swDerived.phase, 'active');
  assert.equal(swDerived.machine, 'mac');
  const swMulti = deriveSwarmLiveStateFromSessions([
    { machine: 'mac', session: 's1', swarmId: 'sw-1', title: 'Squad 1', active: true, workingCount: 1, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2 },
    { machine: 'mac', session: 's2', swarmId: 'sw-2', title: 'Squad 2', active: true, workingCount: 0, waitingCount: 1, totalCount: 1, doneThreads: 0, totalThreads: 2 }
  ], true);
  assert.equal(swMulti.machine, '');
  assert.equal(swMulti.session, '');

  const makeModel = (rows) => ({
    profile: { id: 'hub-p', manager: 'mgr-p' },
    directoryReady: true,
    directorySessions: rows,
    sessions: rows,
    machineName: (id) => id,
    assistantReplyWorking: () => false
  });
  const swarmRow = {
    kind: 'session',
    id: 's1',
    machine: 'mac-studio',
    session: 's1',
    title: 'Squad Alpha',
    state: 'working',
    detail: '',
    data: () => ({
      swarm: { present: true, swarm_id: 'sw-prod', title: 'Squad Alpha', active: true, working_count: 2, waiting_count: 1, worker_count: 4, done_threads: 1, total_threads: 4 }
    })
  };
  await lvProd.syncFromModel(makeModel([swarmRow]), now);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), true);
  assert.equal(liveState.nativeViews.get(SWARM_LIVE_VIEW_ID).liveViewData.capsule.progress, 25);
  await lvProd.syncFromModel(makeModel([]), now);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);
  await lvProd.stopNow();

  // 4. In-flight updateLiveView cross-hub cancellation stops forgotten Hub B (R3-P1-02)
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'ma', title: 'A', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    } else {
      await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 'sa', title: 'A', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    }
    let updEntered;
    const updEnteredP = new Promise((r) => { updEntered = r; });
    let releaseUpd;
    liveState.onUpdateEntered = () => updEntered();
    liveState.delayUpdateLiveView = new Promise((r) => { releaseUpd = r; });
    const repB = kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'mb', title: 'Hub B Secret', provider: 'Zoom', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-b', 'mgr-b')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 'sb', title: 'Hub B Secret', machine: 'mac', session: 's2', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-b', 'mgr-b');
    await updEnteredP;
    const stopB = kind === 'meeting' ? lv.stopMeeting('hub-b') : lv.stopSwarm('hub-b');
    releaseUpd();
    liveState.delayUpdateLiveView = null;
    await repB;
    await stopB;
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.equal(liveState.nativeViews.has(id), false, `${kind} forgotten Hub B must not remain published`);
  }

  // 5. No resurrection on concurrent stop + setLockDetails(false/true) or unconditional stop + setLockDetails(false) (R3-P1-04)
  for (const kind of ['meeting', 'swarm']) {
    for (const mode of ['scoped_off', 'scoped_on', 'all_off']) {
      resetMock();
      const lv = new NativeLiveView();
      lv.enabled = true;
      lv.lockDetails = mode !== 'scoped_on';
      if (kind === 'meeting') {
        await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-nr', title: 'No Resurrect', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
      } else {
        await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-nr', title: 'No Resurrect', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
      }
      const stopP = mode === 'all_off'
        ? (kind === 'meeting' ? lv.stopMeeting() : lv.stopSwarm())
        : (kind === 'meeting' ? lv.stopMeeting('hub-a') : lv.stopSwarm('hub-a'));
      const privP = lv.setLockDetails(mode === 'scoped_on');
      await Promise.all([stopP, privP]);
      const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
      assert.equal(liveState.nativeViews.has(id), false, `${kind} ${mode} must not resurrect stopped view`);
    }
  }

  // 6. Unrelated scoped stop does NOT cancel pending unconditional stop (RevB R3 shard_03 P1)
  resetMock();
  const lvUnc = new NativeLiveView();
  lvUnc.enabled = true;
  lvUnc.lockDetails = true;
  let stEntered;
  const stEnteredP = new Promise((r) => { stEntered = r; });
  let releaseSt;
  liveState.onStartEntered = () => stEntered();
  liveState.delayStartLiveView = new Promise((r) => { releaseSt = r; });
  const initA = lvUnc.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'mu', title: 'Uncond', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
  await stEnteredP;
  const stopAll = lvUnc.stopNow();
  const stopOther = lvUnc.stopNow('hub-x');
  releaseSt();
  liveState.delayStartLiveView = null;
  await Promise.all([initA, stopAll, stopOther]);
  assert.equal(liveState.nativeViews.size, 0);

  // 7. New Hub B start arriving while native stopLiveView is suspended is NOT wiped out (R3-P2-01)
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'ma', title: 'Hub A', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    } else {
      await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 'sa', title: 'Hub A', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    }
    let stopEntered;
    const stopEnteredP = new Promise((r) => { stopEntered = r; });
    let releaseStop;
    liveState.onStopEntered = () => stopEntered();
    liveState.delayStopLiveView = new Promise((r) => { releaseStop = r; });
    const stopA = kind === 'meeting' ? lv.stopMeeting('hub-a') : lv.stopSwarm('hub-a');
    await stopEnteredP;
    const startB = kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'mb', title: 'Hub B New', provider: 'Zoom', startsAtMs: now + 120_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-b', 'mgr-b')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 'sb', title: 'Hub B New', machine: 'mac', session: 's2', workingCount: 2, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2, lockDetails: true }, now, 'hub-b', 'mgr-b');
    releaseStop();
    liveState.delayStopLiveView = null;
    await stopA;
    assert.equal(await startB, true, `${kind} Hub B starting during suspended stop must succeed`);
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.match(JSON.stringify(liveState.nativeViews.get(id)), /Hub B New/);
  }
});

test('Wave 72 R5: fail-closed overview projection, bounded unknown-end meetings, superseding failing publish privacy, unconditional stop + failing replace, failed stop_all retry, syncFromModel Swarm race & false->true restore', async () => {
  const now = 1_700_000_000_000;

  // 1. projectOverviewMeetingsForLiveView: fail-closed isPrivate + safe provider allowlist (R4-P1-01, RevB shard_01 P2-2)
  const overviewSrc = readRepoFile('entry/src/main/ets/models/OverviewModel.ets');
  assert.match(overviewSrc, /projectOverviewMeetingsForLiveView\(/);

  const projected = projectOverviewMeetingsForLiveView([
    { id: 'm-default', title: 'Unknown Privacy', location: 'Room 301, 123 Main St', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false },
    { id: 'm-priv', title: 'Private 1:1', location: 'https://zoom.us/j/999?pwd=secret', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: true },
    { id: 'm-pub', title: 'Public Sync', location: 'https://zoom.us/j/999?pwd=secret', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]);
  assert.equal(projected[0].isPrivate, true);
  assert.equal(projected[0].provider, '');
  assert.equal(projected[1].isPrivate, true);
  assert.equal(projected[1].provider, 'Zoom');
  assert.equal(projected[2].isPrivate, false);
  assert.equal(projected[2].provider, 'Zoom');
  assert.doesNotMatch(JSON.stringify(projected), /pwd=secret|123 Main St/);

  // 2. Bounded unknown-end (1h) & malformed-end meetings (R4-P2-02, RevB shard_01 P2-1)
  const vsOld = deriveMeetingLiveStateFromSchedule([
    { id: 'old-null', title: 'Old Null End', provider: '', startMs: now - 2 * 3_600_000, endMs: null, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'soon', title: 'Next Up', provider: 'Zoom', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
  ], true, now);
  assert.equal(vsOld.phase, 'starting_soon');
  assert.equal(vsOld.meetingId, 'soon');

  const recentNull = deriveMeetingLiveStateFromSchedule([
    { id: 'recent-null', title: 'Recent Null End', provider: '', startMs: now - 10 * 60_000, endMs: null, allDay: false, autoJoinEnabled: false, isPrivate: false }
  ], true, now);
  assert.equal(recentNull.phase, 'live');

  const malformed = deriveMeetingLiveStateFromSchedule([
    { id: 'nan-end', title: 'NaN', provider: '', startMs: now - 1000, endMs: Number.NaN, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'inv-end', title: 'Inverted', provider: '', startMs: now - 1000, endMs: now - 5000, allDay: false, autoJoinEnabled: false, isPrivate: false }
  ], true, now);
  assert.equal(malformed.phase, 'none');

  // 3. Superseding failing publish after setLockDetails(false) leaves NO unredacted view (R4-P1-02)
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-a', title: 'Unredacted A', provider: 'Zoom', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    } else {
      await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-a', title: 'Unredacted Swarm A', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    }
    liveState.updateErrorCode = 1003500099;
    liveState.updateErrorPredicate = (view) => {
      const params = view?.liveViewData?.primary?.layoutData?.abilityParameters;
      return kind === 'meeting'
        ? params?.meetingId === 'm-b'
        : params?.swarmId === 's-b';
    };
    const privOff = lv.setLockDetails(false);
    const replaceB = kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-b', title: 'Fail B', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-b', 'mgr-b')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-b', title: 'Fail B', machine: 'mac', session: 's2', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-b', 'mgr-b');
    await Promise.all([privOff, replaceB]);
    assert.equal(await replaceB, false, `${kind} replacement B must fail via targeted predicate`);
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    const view = liveState.nativeViews.get(id);
    if (view) {
      assert.doesNotMatch(JSON.stringify(view), /Unredacted|Zoom/, `${kind} must not leave unredacted A visible`);
    }
  }

  // 4. Unconditional stop followed by failing Hub B publish removes Hub A (R4-P1-03, RevB shard_05 P1-01)
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-a', title: 'Stop Me A', provider: 'Zoom', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    } else {
      await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-a', title: 'Stop Me Swarm A', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    }
    liveState.startErrorCode = 1003500099;
    const stopAll = kind === 'meeting' ? lv.stopMeeting() : lv.stopSwarm();
    const failB = kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-b', title: 'Fail B', provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-b', 'mgr-b')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-b', title: 'Fail B', machine: 'mac', session: 's2', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-b', 'mgr-b');
    await Promise.all([stopAll, failB]);
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.equal(liveState.nativeViews.has(id), false, `${kind} Hub A must be removed even when subsequent B fails`);
  }

  // 5. Failed stop_all resets intentKind so subsequent scoped stop retries and succeeds (RevB shard_04 P2-1, shard_05 P2-1)
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      await lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-r', title: 'Retry A', provider: 'Zoom', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    } else {
      await lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-r', title: 'Retry Swarm A', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    }
    liveState.stopErrorCode = 1003500099;
    await (kind === 'meeting' ? lv.stopMeeting('') : lv.stopSwarm(''));
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, true);
    await (kind === 'meeting' ? lv.stopMeeting('hub-a') : lv.stopSwarm('hub-a'));
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, false);
    assert.equal(liveState.nativeViews.has(id), false);
  }

  // 6. syncFromModel registers Swarm BEFORE awaiting Fleet so concurrent stopNow('hub-a') cancels it (R4-P1-04)
  resetMock();
  const lvSync = new NativeLiveView();
  lvSync.enabled = true;
  lvSync.lockDetails = true;
  let fleetEntered;
  const fleetEnteredP = new Promise((r) => { fleetEntered = r; });
  let releaseFleet;
  liveState.onStartEntered = (view) => {
    if (view.id === SWARM_LIVE_VIEW_ID) return false;
    fleetEntered();
    return true;
  };
  liveState.delayStartLiveView = new Promise((r) => { releaseFleet = r; });
  const swarmRow = {
    kind: 'session', id: 's1', machine: 'mac', session: 's1', title: 'Race Swarm', state: 'working', detail: '',
    data: () => ({ swarm: { present: true, swarm_id: 'sw-race', title: 'Race Swarm', active: true, working_count: 1, waiting_count: 0, worker_count: 1, done_threads: 0, total_threads: 1 } })
  };
  const syncP = lvSync.syncFromModel({
    profile: { id: 'hub-a', manager: 'mgr-a' },
    directoryReady: true, directorySessions: [swarmRow], sessions: [swarmRow],
    machineName: (id) => id, assistantReplyWorking: () => false
  }, now);
  await fleetEnteredP;
  const stopRace = lvSync.stopNow('hub-a');
  releaseFleet();
  liveState.delayStartLiveView = null;
  await Promise.all([syncP, stopRace]);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);
  await lvSync.stopNow();

  // 7. Production false -> true privacy restoration (public meeting & swarm restore, private stays redacted) (R4-P2-01)
  resetMock();
  const lvRest = new NativeLiveView();
  lvRest.enabled = true;
  lvRest.lockDetails = false;
  await lvRest.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm-pub', title: 'Public All Hands', location: 'https://zoom.us/j/123?pwd=hide', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]), now, 'hub-a', 'mgr-a');
  await lvRest.syncFromModel({
    profile: { id: 'hub-a', manager: 'mgr-a' },
    directoryReady: true, directorySessions: [swarmRow], sessions: [swarmRow],
    machineName: (id) => id, assistantReplyWorking: () => false
  }, now);
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Public All Hands/);
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(SWARM_LIVE_VIEW_ID)), /Race Swarm/);
  await lvRest.setLockDetails(true);
  assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Public All Hands/);
  assert.match(JSON.stringify(liveState.nativeViews.get(SWARM_LIVE_VIEW_ID)), /Race Swarm/);

  // Private meeting stays redacted even when global lockDetails=true
  await lvRest.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm-priv', title: 'Confidential Review', location: '123 Main St', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: true }
  ]), now, 'hub-a', 'mgr-a');
  assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Confidential Review|123 Main St/);
  await lvRest.stopNow();
});

test('Wave 72 R6: source-level privacy downgrade fail-closed, failed-teardown disclosure lock, empty refresh sync outside calendar gate & concurrent scoped stop retry', async () => {
  const now = 1_700_000_000_000;

  // 1. R5-P1-01: same (hub-a, m-pub) public -> isPrivate: true and public -> missing isPrivate with update failure stops fail-closed
  for (const mode of ['explicit_private', 'missing_privacy']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    assert.equal(await lv.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
      { id: 'm-pub', title: 'Public Quarterly Sync', location: 'https://zoom.us/j/123', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
    ]), now, 'hub-a', 'mgr-a'), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Public Quarterly Sync/);

    liveState.updateErrorCode = 1003500099;
    const entry = {
      id: 'm-pub',
      title: 'Public Quarterly Sync',
      location: 'https://zoom.us/j/123',
      startMs: now + 60_000,
      endMs: now + 1_800_000,
      allDay: false
    };
    if (mode === 'explicit_private') entry.isPrivate = true;
    const downgradeOk = await lv.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([entry]), now, 'hub-a', 'mgr-a');
    assert.equal(downgradeOk, false, `meeting downgrade (${mode}) update should fail`);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false, `meeting downgrade (${mode}) must stop fail-closed`);
    assert.equal(lv.meetingActive, false);

    // Subsequent global false -> true toggle must NOT restore the previously public title
    await lv.setLockDetails(false);
    await lv.setLockDetails(true);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.doesNotMatch(JSON.stringify(liveState.updated), /Public Quarterly Sync/);
  }

  // Same (hub-a, m-pub) public -> private where BOTH update and stop fail must NOT restore title on false -> true
  resetMock();
  const lvDoubleFail = new NativeLiveView();
  lvDoubleFail.enabled = true;
  lvDoubleFail.lockDetails = true;
  assert.equal(await lvDoubleFail.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm-pub', title: 'Revoked Public Sync', location: 'https://zoom.us/j/123', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]), now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  liveState.stopErrorCode = 1003500099;
  assert.equal(await lvDoubleFail.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm-pub', title: 'Revoked Public Sync', location: 'https://zoom.us/j/123', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: true }
  ]), now, 'hub-a', 'mgr-a'), false);
  const updatesBeforeToggle = liveState.updated.length;
  await lvDoubleFail.setLockDetails(false);
  await lvDoubleFail.setLockDetails(true);
  assert.equal(liveState.updated.length, updatesBeforeToggle, 'pending failed teardown must never send disclosure update');
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false, 'retry during setLockDetails removes revoked view');

  // Same (hub-a, s-pub) swarm source downgrade with update failure stops fail-closed
  resetMock();
  const lvSwDown = new NativeLiveView();
  lvSwDown.enabled = true;
  lvSwDown.lockDetails = true;
  assert.equal(await lvSwDown.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-pub', title: 'Public Swarm', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  assert.equal(await lvSwDown.startOrUpdateSwarm({
    phase: 'active', swarmId: 's-pub', title: 'Public Swarm', machine: 'mac', session: 's1',
    workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false
  }, now, 'hub-a', 'mgr-a'), false);
  assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);
  assert.equal(lvSwDown.swarmActive, false);

  // Unrelated Hub B failing with lockDetails=false must NOT stop Hub A's valid public view
  resetMock();
  const lvCross = new NativeLiveView();
  lvCross.enabled = true;
  lvCross.lockDetails = true;
  assert.equal(await lvCross.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-a', title: 'Hub A Valid Public', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  assert.equal(await lvCross.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-a', title: 'Hub B Private Fail', provider: 'Meet',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: false
  }, now, 'hub-b', 'mgr-b'), false);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
  assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Hub A Valid Public/);
  assert.equal(lvCross.meetingActive, true);

  // 2. R5-P1-02: redacted Hub A -> failed stopNow('hub-a') -> setLockDetails(true) NEVER discloses A; subsequent retry removes view
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = false;
    if (kind === 'meeting') {
      assert.equal(await lv.startOrUpdateMeeting({
        phase: 'upcoming', meetingId: 'm-forget', title: 'Forgotten Hub A Secret', provider: 'Zoom',
        startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
      }, now, 'hub-a', 'mgr-a'), true);
    } else {
      assert.equal(await lv.startOrUpdateSwarm({
        phase: 'active', swarmId: 's-forget', title: 'Forgotten Hub A Secret', machine: 'mac', session: 's1',
        workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
      }, now, 'hub-a', 'mgr-a'), true);
    }
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(id)), /Forgotten Hub A Secret/);

    liveState.stopErrorCode = 1003500099;
    await lv.stopNow('hub-a');
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, true);
    assert.equal(liveState.nativeViews.has(id), true);

    // Keep stop failing while enabling lockDetails so update behavior is strictly verified
    liveState.stopErrorCode = 1003500099;
    const updBefore = liveState.updated.length;
    await lv.setLockDetails(true);
    assert.equal(liveState.updated.length, updBefore, `${kind} setLockDetails(true) must not update retained view after failed stop`);
    assert.doesNotMatch(JSON.stringify(liveState.updated), /Forgotten Hub A Secret/);

    // Subsequent retry succeeds and removes the view
    await lv.stopNow('hub-a');
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, false);
    assert.equal(liveState.nativeViews.has(id), false);
  }

  // 3. R5-P2-01: OverviewModel syncMeetingsFromSchedule is outside the calendar rebuild gate
  const overviewSrc = readRepoFile('entry/src/main/ets/models/OverviewModel.ets');
  const gateIdx = overviewSrc.indexOf('if (todosOk || routinesOk || liveMeetings.length > 0 || this.lastLoadedMs === 0)');
  const closeIdx = overviewSrc.indexOf('}', gateIdx);
  const syncIdx = overviewSrc.indexOf('nativeLiveView.syncMeetingsFromSchedule(');
  assert.ok(gateIdx > 0 && closeIdx > gateIdx, 'calendar rebuild gate must exist');
  assert.ok(syncIdx > closeIdx, 'syncMeetingsFromSchedule must be invoked outside the calendar rebuild condition');

  // 4. R5-P2-02: scoped stop submitted during suspended failing unconditional stop still removes native view
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    if (kind === 'meeting') {
      assert.equal(await lv.startOrUpdateMeeting({
        phase: 'upcoming', meetingId: 'm-conc', title: 'Concurrent Stop', provider: 'Zoom',
        startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true
      }, now, 'hub-a', 'mgr-a'), true);
    } else {
      assert.equal(await lv.startOrUpdateSwarm({
        phase: 'active', swarmId: 's-conc', title: 'Concurrent Stop', machine: 'mac', session: 's1',
        workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
      }, now, 'hub-a', 'mgr-a'), true);
    }
    let stopEntered;
    const stopEnteredP = new Promise((r) => { stopEntered = r; });
    let releaseStop;
    liveState.onStopEntered = () => stopEntered();
    liveState.delayStopLiveView = new Promise((r) => { releaseStop = r; });
    liveState.stopErrorCode = 1003500099; // fail first (unconditional) stop only

    const stopAll = kind === 'meeting' ? lv.stopMeeting('') : lv.stopSwarm('');
    await stopEnteredP;
    const stopScoped = kind === 'meeting' ? lv.stopMeeting('hub-a') : lv.stopSwarm('hub-a');
    releaseStop();
    liveState.delayStopLiveView = null;
    await Promise.all([stopAll, stopScoped]);

    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, false, `${kind} scoped retry queued during stop_all must clear active state`);
    assert.equal(liveState.nativeViews.has(id), false, `${kind} scoped retry queued during stop_all must remove native view`);
  }
});

test('Wave 72 R7: monotonic identity-scoped revocation across stale native commits and schedule winner change', async () => {
  const now = 1_700_000_000_000;

  // 1. R6-P1-01: suspended public updateLiveView() AND initial startLiveView() followed by failing same-identity private update B
  for (const kind of ['meeting', 'swarm']) {
    for (const phase of ['update', 'initial_start', 'update_stop_fail_then_b_fail']) {
      resetMock();
      const lv = new NativeLiveView();
      lv.enabled = true;
      lv.lockDetails = true;
      const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
      const entityId = kind === 'meeting' ? 'm-stale' : 's-stale';
      const secretTitle = kind === 'meeting' ? 'Stale Public Call' : 'Stale Public Swarm';
      const isUpdatePhase = phase !== 'initial_start';

      if (isUpdatePhase) {
        assert.equal(await (kind === 'meeting'
          ? lv.startOrUpdateMeeting({ phase: 'live', meetingId: entityId, title: secretTitle, provider: 'Zoom', startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true }, now, 'hub-a', 'mgr-a')
          : lv.startOrUpdateSwarm({ phase: 'active', swarmId: entityId, title: secretTitle, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a')), true);
      }

      let entered;
      const enteredP = new Promise((r) => { entered = r; });
      let release;
      if (isUpdatePhase) {
        liveState.onUpdateEntered = () => entered();
        liveState.delayUpdateLiveView = new Promise((r) => { release = r; });
      } else {
        liveState.onStartEntered = () => entered();
        liveState.delayStartLiveView = new Promise((r) => { release = r; });
      }

      const staleA = kind === 'meeting'
        ? lv.startOrUpdateMeeting({ phase: 'live', meetingId: entityId, title: secretTitle, provider: 'Zoom', startsAtMs: now - 60_000, elapsedMs: 90_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true }, now, 'hub-a', 'mgr-a')
        : lv.startOrUpdateSwarm({ phase: 'active', swarmId: entityId, title: secretTitle, machine: 'mac', session: 's1', workingCount: 2, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2, lockDetails: true }, now, 'hub-a', 'mgr-a');
      await enteredP;

      const isRedactedTarget = (view) => {
        const params = view?.liveViewData?.primary?.layoutData?.abilityParameters;
        return kind === 'meeting'
          ? params?.topic === 'live_view_meeting_redacted'
          : params?.title === 'live_view_swarm_redacted';
      };
      // Fail private update B's redacted payload on both startLiveView and updateLiveView paths
      liveState.startErrorCode = 1003500099;
      liveState.startErrorPredicate = isRedactedTarget;
      liveState.updateErrorCode = 1003500099;
      liveState.updateErrorPredicate = isRedactedTarget;
      if (phase === 'update_stop_fail_then_b_fail') {
        liveState.stopErrorCode = 1003500099; // first fail-closed stop fails so B enters updateLiveView()
      }

      const privateB = kind === 'meeting'
        ? lv.startOrUpdateMeeting({ phase: 'live', meetingId: entityId, title: secretTitle, provider: 'Zoom', startsAtMs: now - 60_000, elapsedMs: 120_000, autoJoinEnabled: false, participantCount: 2, lockDetails: false }, now, 'hub-a', 'mgr-a')
        : lv.startOrUpdateSwarm({ phase: 'active', swarmId: entityId, title: secretTitle, machine: 'mac', session: 's1', workingCount: 2, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2, lockDetails: false }, now, 'hub-a', 'mgr-a');

      release();
      liveState.delayUpdateLiveView = null;
      liveState.delayStartLiveView = null;
      const [, bOk] = await Promise.all([staleA, privateB]);

      assert.equal(bOk, false, `${kind} (${phase}) private B must fail via targeted predicate`);
      assert.equal(liveState.nativeViews.has(id), false, `${kind} (${phase}) must not keep unredacted view after stale commit + failing private downgrade`);

      const updatesBeforeToggle = liveState.updated.length;
      await lv.setLockDetails(false);
      await lv.setLockDetails(true);
      assert.equal(liveState.nativeViews.has(id), false, `${kind} (${phase}) global false->true must not restore revoked content`);
      assert.doesNotMatch(JSON.stringify(liveState.updated.slice(updatesBeforeToggle)), new RegExp(secretTitle));
    }
  }

  // Newer authoritative public update (privacySeq > revSeq) CAN legitimately publish again
  resetMock();
  const lvReg = new NativeLiveView();
  lvReg.enabled = true;
  lvReg.lockDetails = true;
  assert.equal(await lvReg.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-regrant', title: 'Initial Public', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  assert.equal(await lvReg.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-regrant', title: 'Temp Private', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: false
  }, now, 'hub-a', 'mgr-a'), true);
  assert.equal(await lvReg.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm-regrant', title: 'Regranted Public', provider: 'Zoom',
    startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a'), true);
  assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Regranted Public/);

  // 2. R6-P1-02: schedule winner changes from public M1 to higher-priority public M2 while M1 becomes private / loses metadata
  for (const mode of ['explicit_private', 'missing_privacy']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    assert.equal(await lv.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
      { id: 'm1', title: 'Quarterly Review M1', location: 'https://zoom.us/j/111', startMs: now - 600_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
    ]), now, 'hub-a', 'mgr-a'), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Quarterly Review M1/);

    liveState.updateErrorCode = 1003500099;
    liveState.updateErrorPredicate = (view) => view?.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId === 'm2';

    const m1Entry = {
      id: 'm1',
      title: 'Quarterly Review M1',
      location: 'https://zoom.us/j/111',
      startMs: now - 600_000,
      endMs: now + 1_800_000,
      allDay: false
    };
    if (mode === 'explicit_private') m1Entry.isPrivate = true;
    const ok = await lv.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
      m1Entry,
      { id: 'm2', title: 'Daily Sync M2', location: 'https://meet.google.com/abc', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
    ]), now, 'hub-a', 'mgr-a');
    assert.equal(ok, false, `M2 replacement (${mode}) must fail via targeted predicate`);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false, `M1 (${mode}) must not stay visible when revoked before winner selection`);

    await lv.setLockDetails(false);
    await lv.setLockDetails(true);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false, `M1 (${mode}) must not be restored by global false->true`);
  }

  // Unrelated Hub B schedule marking same meetingId 'm1' private must NOT revoke Hub A's valid public M1
  resetMock();
  const lvIso = new NativeLiveView();
  lvIso.enabled = true;
  lvIso.lockDetails = true;
  assert.equal(await lvIso.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm1', title: 'Hub A Public M1', location: 'https://zoom.us/j/111', startMs: now - 600_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]), now, 'hub-a', 'mgr-a'), true);
  liveState.updateErrorCode = 1003500099;
  liveState.updateErrorPredicate = (view) => view?.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId === 'm2';
  assert.equal(await lvIso.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm1', title: 'Hub B Private M1', location: '', startMs: now - 600_000, endMs: now + 1_800_000, allDay: false, isPrivate: true },
    { id: 'm2', title: 'Hub B M2 Fail', location: '', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]), now, 'hub-b', 'mgr-b'), false);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
  assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Hub A Public M1/);

  // In-flight M1 revoked via syncMeetingsFromSchedule([M1 private, M2 public]) even after meetingIntentState was overwritten
  resetMock();
  const lvFlight = new NativeLiveView();
  lvFlight.enabled = true;
  lvFlight.lockDetails = true;
  let m1StartEntered;
  const m1StartEnteredP = new Promise((r) => { m1StartEntered = r; });
  let releaseM1Start;
  liveState.onStartEntered = () => m1StartEntered();
  liveState.delayStartLiveView = new Promise((r) => { releaseM1Start = r; });
  const m1StartP = lvFlight.startOrUpdateMeeting({
    phase: 'live', meetingId: 'm1', title: 'InFlight M1 Secret', provider: 'Zoom',
    startsAtMs: now - 600_000, elapsedMs: 600_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
  }, now, 'hub-a', 'mgr-a');
  await m1StartEnteredP;
  // Overwrite meetingIntentState with M3 so only inFlightMeeting* identifies M1
  const m3ReplaceP = lvFlight.startOrUpdateMeeting({
    phase: 'upcoming', meetingId: 'm3', title: 'Interim M3', provider: 'Meet',
    startsAtMs: now + 300_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: true
  }, now, 'hub-a', 'mgr-a');
  // Fail M2 and M3 so only revocation of in-flight M1 can clear the view
  liveState.startErrorPredicate = (view) => view?.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId !== 'm1';
  liveState.startErrorCode = 1003500099;
  liveState.updateErrorPredicate = (view) => view?.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId !== 'm1';
  liveState.updateErrorCode = 1003500099;
  const schedRevokeP = lvFlight.syncMeetingsFromSchedule(projectOverviewMeetingsForLiveView([
    { id: 'm1', title: 'InFlight M1 Secret', location: 'https://zoom.us/j/111', startMs: now - 600_000, endMs: now + 1_800_000, allDay: false, isPrivate: true },
    { id: 'm2', title: 'M2 Winner Fail', location: '', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, isPrivate: false }
  ]), now, 'hub-a', 'mgr-a');
  releaseM1Start();
  liveState.delayStartLiveView = null;
  await Promise.all([m1StartP, m3ReplaceP, schedRevokeP]);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false, 'in-flight M1 revoked while intent was overwritten must not survive');
  await lvFlight.setLockDetails(false);
  await lvFlight.setLockDetails(true);
  assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
});

test('Wave 72 R8: revocation eviction watermark, direct schedule missing/null isPrivate & pwd/passcode redaction', async () => {
  const now = 1_700_000_000_000;

  // 1. R7-P1-01: bounded 64-entry map eviction watermark preserves revocation for suspended initial start
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    const targetId = kind === 'meeting' ? 'm-evict-orig' : 's-evict-orig';
    const finalId = kind === 'meeting' ? 'm-evict-64' : 's-evict-64';
    const secretTitle = kind === 'meeting' ? 'Evicted Secret Call' : 'Evicted Secret Swarm';

    let startEntered;
    const startEnteredP = new Promise((r) => { startEntered = r; });
    let releaseStart;
    liveState.onStartEntered = () => startEntered();
    liveState.delayStartLiveView = new Promise((r) => { releaseStart = r; });

    const origStart = kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'live', meetingId: targetId, title: secretTitle, provider: 'Zoom', startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true }, now, 'hub-a', 'mgr-a')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: targetId, title: secretTitle, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a');
    await startEnteredP;

    // Revoke original identity, then push 65 distinct additional revocations to force eviction past 64
    const pending = [origStart];
    pending.push(kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'live', meetingId: targetId, title: secretTitle, provider: 'Zoom', startsAtMs: now - 60_000, elapsedMs: 65_000, autoJoinEnabled: false, participantCount: 2, lockDetails: false }, now, 'hub-a', 'mgr-a')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: targetId, title: secretTitle, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false }, now, 'hub-a', 'mgr-a'));

    // Fail the final replacement on both startLiveView and updateLiveView
    const isFinalTarget = (view) => {
      const params = view?.liveViewData?.primary?.layoutData?.abilityParameters;
      return kind === 'meeting' ? params?.meetingId === finalId : params?.swarmId === finalId;
    };
    liveState.startErrorCode = 1003500099;
    liveState.startErrorPredicate = isFinalTarget;
    liveState.updateErrorCode = 1003500099;
    liveState.updateErrorPredicate = isFinalTarget;

    for (let i = 0; i < 65; i++) {
      const eid = kind === 'meeting' ? `m-evict-${i}` : `s-evict-${i}`;
      pending.push(kind === 'meeting'
        ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: eid, title: `Evict ${i}`, provider: 'Meet', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 1, lockDetails: false }, now, 'hub-a', 'mgr-a')
        : lv.startOrUpdateSwarm({ phase: 'active', swarmId: eid, title: `Evict ${i}`, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false }, now, 'hub-a', 'mgr-a'));
    }

    releaseStart();
    liveState.delayStartLiveView = null;
    await Promise.all(pending);

    const view = liveState.nativeViews.get(id);
    if (view) {
      assert.doesNotMatch(JSON.stringify(view), new RegExp(secretTitle), `${kind} evicted revocation must not leave raw original view visible`);
    }

    const updatesBeforeToggle = liveState.updated.length;
    await lv.setLockDetails(false);
    await lv.setLockDetails(true);
    const postToggleView = liveState.nativeViews.get(id);
    if (postToggleView) {
      assert.doesNotMatch(JSON.stringify(postToggleView), new RegExp(secretTitle), `${kind} global false->true must not restore evicted raw content`);
    }
    assert.doesNotMatch(JSON.stringify(liveState.updated.slice(updatesBeforeToggle)), new RegExp(secretTitle));

    // A fresh authoritative public publish (privacySeq > watermark) must still succeed unredacted
    const freshTitle = kind === 'meeting' ? 'Fresh Authorized Call' : 'Fresh Authorized Swarm';
    assert.equal(await (kind === 'meeting'
      ? lv.startOrUpdateMeeting({ phase: 'upcoming', meetingId: 'm-fresh-after-evict', title: freshTitle, provider: 'Zoom', startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true }, now, 'hub-a', 'mgr-a')
      : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-fresh-after-evict', title: freshTitle, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a')), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(id)), new RegExp(freshTitle));
  }

  // 2. R7-P1-02: direct deriveMeetingLiveStateFromSchedule & syncMeetingsFromSchedule WITHOUT projectOverviewMeetingsForLiveView
  for (const privacyVal of [undefined, null]) {
    const liveEntry = { id: 'm-raw-live', title: 'Missing Meta Live', provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false };
    const upEntry = { id: 'm-raw-up', title: 'Missing Meta Upcoming', provider: 'Zoom', startMs: now + 1_800_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false };
    if (privacyVal === null) {
      liveEntry.isPrivate = null;
      upEntry.isPrivate = null;
    }
    assert.equal(deriveMeetingLiveStateFromSchedule([liveEntry], true, now).lockDetails, false);
    assert.equal(deriveMeetingLiveStateFromSchedule([upEntry], true, now).lockDetails, false);
  }

  // Publish explicitly public M1, then call syncMeetingsFromSchedule directly with missing/null isPrivate -> redacted, never restored on false->true
  for (const mode of ['missing', 'null']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    assert.equal(await lv.syncMeetingsFromSchedule([
      { id: 'm1', title: 'Explicit Public M1', provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-a', 'mgr-a'), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Explicit Public M1/);

    const revokedEntry = { id: 'm1', title: 'Explicit Public M1', provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false };
    if (mode === 'null') revokedEntry.isPrivate = null;
    assert.equal(await lv.syncMeetingsFromSchedule([revokedEntry], now, 'hub-a', 'mgr-a'), true);
    assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Explicit Public M1|Zoom/);

    const updatesBefore = liveState.updated.length;
    await lv.setLockDetails(false);
    await lv.setLockDetails(true);
    assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Explicit Public M1|Zoom/);
    assert.doesNotMatch(JSON.stringify(liveState.updated.slice(updatesBefore)), /Explicit Public M1|Zoom/);

    // Explicit isPrivate: false re-authorizes disclosure
    assert.equal(await lv.syncMeetingsFromSchedule([
      { id: 'm1', title: 'Explicit Public M1', provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-a', 'mgr-a'), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Explicit Public M1/);
  }

  // 3. R7-P2-01: Zoom URL with pwd and passcode redacted in titles, providers, route IDs, and lock-screen text
  const credSamples = [
    { raw: 'https://zoom.us/j/123456789?pwd=AbC123xyz', leak: 'AbC123xyz' },
    { raw: 'Join passcode=987654 now', leak: '987654' },
    { raw: 'https://meet.example.com/room?meeting_passcode=PassCode77', leak: 'PassCode77' }
  ];
  for (const sample of credSamples) {
    const mTitle = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm-cred', title: sample.raw, provider: 'Zoom',
      startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mTitle.pickupTitle, 'Scheduled meeting');
    assert.doesNotMatch(JSON.stringify(mTitle), new RegExp(sample.leak));

    const mProv = buildMeetingLiveViewSpec({
      phase: 'live', meetingId: 'm-cred', title: 'Weekly Sync', provider: sample.raw,
      startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mProv.pickupTitle, 'Scheduled meeting');
    assert.doesNotMatch(JSON.stringify(mProv), new RegExp(sample.leak));

    const mRoute = buildMeetingLiveViewSpec({
      phase: 'upcoming', meetingId: sample.raw, title: 'Weekly Sync', provider: 'Zoom',
      startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
    }, meetingStrings, now);
    assert.equal(mRoute.customAbilityParams?.meetingId, '');
    assert.doesNotMatch(JSON.stringify(mRoute), new RegExp(sample.leak));

    const sw = buildSwarmLiveViewSpec({
      phase: 'active', swarmId: sample.raw, title: sample.raw, machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, swarmStrings, now);
    assert.equal(sw.customAbilityParams?.title, 'Team run');
    assert.equal(sw.customAbilityParams?.swarmId, '');
    assert.doesNotMatch(JSON.stringify(sw), new RegExp(sample.leak));

    assert.deepEqual(sanitizeLockScreenText(sample.raw), { text: '', redacted: true });
  }
});

test('Wave 72 R9: affirmative lock-screen meeting auth, WantAgent privacy-refresh revalidation & queued meeting expiration', async () => {
  const now = 1_700_000_000_000;

  // 1. R8-P1-01: omitted/null/empty/malformed/falsy lockDetails suppress meetingLabel while keeping phase/counts
  for (const raw of [undefined, null, '', 'yes', false, 0, '0', 'false']) {
    const input = { workingCount: 2, pendingCount: 1, meetingPhase: 'live', meetingLabel: 'Confidential Acquisition Review' };
    if (raw !== undefined) input.lockDetails = raw;
    const parsed = parseLockScreenState(input);
    assert.equal(parsed.meetingPhase, 'live');
    assert.equal(parsed.workingCount, 2);
    assert.equal(parsed.pendingCount, 1);
    assert.equal(parsed.meetingLabel, '', `expected meetingLabel withheld for lockDetails=${JSON.stringify(raw)}`);
  }
  for (const allowed of [true, 1, '1', 'true']) {
    const parsed = parseLockScreenState({ meetingPhase: 'live', meetingLabel: 'Weekly Sync', lockDetails: allowed });
    assert.equal(parsed.meetingLabel, 'Weekly Sync', `expected meetingLabel allowed for lockDetails=${JSON.stringify(allowed)}`);
  }
  const sensEvenAuth = parseLockScreenState({ meetingPhase: 'live', meetingLabel: 'https://zoom.us/j/123?pwd=SecretVal99', lockDetails: true });
  assert.equal(sensEvenAuth.meetingLabel, '');
  assert.equal(sensEvenAuth.redacted, true);

  // 2. R8-P1-02: privacy refresh suspended inside wantAgent.getWantAgent() does NOT emit stale raw update after revocation
  for (const kind of ['meeting', 'swarm']) {
    resetMock();
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = false;
    const secretTitle = kind === 'meeting' ? 'Revoked During WantAgent Call' : 'Revoked During WantAgent Swarm';
    if (kind === 'meeting') {
      assert.equal(await lv.syncMeetingsFromSchedule([
        { id: 'm-wa', title: secretTitle, provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
      ], now, 'hub-a', 'mgr-a'), true);
    } else {
      assert.equal(await lv.startOrUpdateSwarm({
        phase: 'active', swarmId: 's-wa', title: secretTitle, machine: 'mac', session: 's1',
        workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
      }, now, 'hub-a', 'mgr-a'), true);
    }
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(id)), new RegExp(secretTitle));

    let waEntered;
    const waEnteredP = new Promise((r) => { waEntered = r; });
    let releaseWa;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== id) return false;
      waEntered();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseWa = r; });

    const refreshOnP = lv.setLockDetails(true);
    await waEnteredP;
    const updatesAtRevoke = liveState.updated.length;

    // Revoke same identity BEFORE WantAgent finishes
    const revokeP = kind === 'meeting'
      ? lv.syncMeetingsFromSchedule([
          { id: 'm-wa', title: secretTitle, provider: 'Zoom', startMs: now - 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
        ], now, 'hub-a', 'mgr-a')
      : lv.startOrUpdateSwarm({
          phase: 'active', swarmId: 's-wa', title: secretTitle, machine: 'mac', session: 's1',
          workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false
        }, now, 'hub-a', 'mgr-a');

    releaseWa();
    liveState.delayWantAgent = null;
    await Promise.all([refreshOnP, revokeP]);

    // Inspect FULL update history after revocation, not only final nativeViews
    const postRevokeUpdates = liveState.updated.slice(updatesAtRevoke);
    assert.doesNotMatch(JSON.stringify(postRevokeUpdates), new RegExp(secretTitle), `${kind} must not submit raw update after WantAgent revocation`);
    assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(id)), new RegExp(secretTitle));
  }

  // 3. R8-P2-01: meeting phase and expiration revalidated after queue latency
  const origDateNow = Date.now;
  try {
    // 3a. Live meeting expires during 30s delay -> returns false, not published
    resetMock();
    let fakeNow = now;
    Date.now = () => fakeNow;
    const lvExp = new NativeLiveView();
    lvExp.enabled = true;
    lvExp.lockDetails = true;
    let enEntered;
    const enEnteredP = new Promise((r) => { enEntered = r; });
    let releaseEn;
    liveState.onIsEnabledEntered = () => enEntered();
    liveState.delayIsEnabled = new Promise((r) => { releaseEn = r; });
    const expP = lvExp.syncMeetingsFromSchedule([
      { id: 'm-exp', title: 'Expiring Call', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await enEnteredP;
    fakeNow += 30_000;
    releaseEn();
    liveState.delayIsEnabled = null;
    assert.equal(await expP, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 3b. Upcoming meeting crosses startMs during 25s delay -> transitions to live with elapsed 15_000
    resetMock();
    fakeNow = now;
    const lvLive = new NativeLiveView();
    lvLive.enabled = true;
    lvLive.lockDetails = true;
    let enEntered2;
    const enEntered2P = new Promise((r) => { enEntered2 = r; });
    let releaseEn2;
    liveState.onIsEnabledEntered = () => enEntered2();
    liveState.delayIsEnabled = new Promise((r) => { releaseEn2 = r; });
    const upP = lvLive.syncMeetingsFromSchedule([
      { id: 'm-cross', title: 'Starting Now', provider: 'Meet', startMs: fakeNow + 10_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await enEntered2P;
    fakeNow += 25_000;
    releaseEn2();
    liveState.delayIsEnabled = null;
    assert.equal(await upP, true);
    const liveView = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
    assert.equal(liveView.liveViewData.primary.layoutData.abilityParameters.phase, 'live');
    assert.equal(liveView.timer.isCountdown, false);
    assert.equal(liveView.timer.time, 15_000);

    // 3c. Unknown-end meeting crosses its 1h effective deadline during 120s delay -> returns false, not published
    resetMock();
    fakeNow = now;
    const lvNull = new NativeLiveView();
    lvNull.enabled = true;
    lvNull.lockDetails = true;
    let enEntered3;
    const enEntered3P = new Promise((r) => { enEntered3 = r; });
    let releaseEn3;
    liveState.onIsEnabledEntered = () => enEntered3();
    liveState.delayIsEnabled = new Promise((r) => { releaseEn3 = r; });
    const nullP = lvNull.syncMeetingsFromSchedule([
      { id: 'm-null', title: 'Unknown End Call', provider: 'Zoom', startMs: fakeNow - 59 * 60_000, endMs: null, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await enEntered3P;
    fakeNow += 120_000;
    releaseEn3();
    liveState.delayIsEnabled = null;
    assert.equal(await nullP, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 3d. Unrelated Hub B meeting expiring during queue delay does NOT tear down Hub A's valid published meeting
    resetMock();
    fakeNow = now;
    const lvIso = new NativeLiveView();
    lvIso.enabled = true;
    lvIso.lockDetails = true;
    assert.equal(await lvIso.syncMeetingsFromSchedule([
      { id: 'm-a-valid', title: 'Hub A Valid Meeting', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let enEntered4;
    const enEntered4P = new Promise((r) => { enEntered4 = r; });
    let releaseEn4;
    liveState.onIsEnabledEntered = () => enEntered4();
    liveState.delayIsEnabled = new Promise((r) => { releaseEn4 = r; });
    const bExpP = lvIso.syncMeetingsFromSchedule([
      { id: 'm-b-exp', title: 'Hub B Expiring', provider: 'Meet', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b');
    await enEntered4P;
    fakeNow += 30_000;
    releaseEn4();
    liveState.delayIsEnabled = null;
    assert.equal(await bExpP, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Hub A Valid Meeting/);
    assert.equal(lvIso.meetingActive, true);
  } finally {
    Date.now = origDateNow;
  }
});

test('Wave 72 R10: final-boundary meeting phase/expiration reconciliation during WantAgent & post-updateLiveView identity/intent revalidation', async () => {
  const now = 1_700_000_000_000;
  const origDateNow = Date.now;
  try {
    // 1. R9-P2-01a: upcoming meeting crosses startsAtMs during delayWantAgent (not delayIsEnabled)
    resetMock();
    let fakeNow = now;
    Date.now = () => fakeNow;
    const lvCross = new NativeLiveView();
    lvCross.enabled = true;
    lvCross.lockDetails = true;
    let waEntered;
    const waEnteredP = new Promise((r) => { waEntered = r; });
    let releaseWa;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waEntered();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseWa = r; });
    const crossP = lvCross.syncMeetingsFromSchedule([
      { id: 'm-wa-cross', title: 'Starting During WantAgent', provider: 'Zoom', startMs: fakeNow + 10_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await waEnteredP;
    fakeNow += 25_000;
    releaseWa();
    liveState.delayWantAgent = null;
    assert.equal(await crossP, true);
    const crossView = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
    assert.equal(crossView.liveViewData.primary.layoutData.abilityParameters.phase, 'live');
    assert.equal(crossView.timer.isCountdown, false);
    assert.equal(crossView.timer.time, 15_000);
    assert.equal(lvCross.meetingState.phase, 'live');
    assert.equal(lvCross.meetingState.elapsedMs, 15_000);

    // 1b. R9-P2-01b: live meeting timer advances across delayWantAgent
    resetMock();
    fakeNow = now;
    const lvDrift = new NativeLiveView();
    lvDrift.enabled = true;
    lvDrift.lockDetails = true;
    let waDrift;
    const waDriftP = new Promise((r) => { waDrift = r; });
    let releaseDrift;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waDrift();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseDrift = r; });
    const driftP = lvDrift.syncMeetingsFromSchedule([
      { id: 'm-wa-drift', title: 'Live Drift Call', provider: 'Meet', startMs: fakeNow - 60_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await waDriftP;
    fakeNow += 20_000;
    releaseDrift();
    liveState.delayWantAgent = null;
    assert.equal(await driftP, true);
    assert.equal(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).timer.time, 80_000);
    assert.equal(lvDrift.meetingState.elapsedMs, 80_000);

    // 2a. R9-P2-02: setLockDetails(true) crossing endsAtMs during delayWantAgent stops instead of updating expired view
    resetMock();
    fakeNow = now;
    const lvRefExp = new NativeLiveView();
    lvRefExp.enabled = true;
    lvRefExp.lockDetails = false;
    assert.equal(await lvRefExp.syncMeetingsFromSchedule([
      { id: 'm-ref-exp', title: 'Expired Title Must Not Leak', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let waRef;
    const waRefP = new Promise((r) => { waRef = r; });
    let releaseRef;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waRef();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseRef = r; });
    const updBeforeRef = liveState.updated.length;
    const refOnP = lvRefExp.setLockDetails(true);
    await waRefP;
    fakeNow += 30_000;
    releaseRef();
    liveState.delayWantAgent = null;
    await refOnP;
    const postRefUpdates = liveState.updated.slice(updBeforeRef).filter((v) => v.id === MEETING_LIVE_VIEW_ID);
    assert.equal(postRefUpdates.length, 0, 'expired meeting must not emit any update during setLockDetails(true)');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.equal(lvRefExp.meetingActive, false);
    assert.doesNotMatch(JSON.stringify(liveState.updated), /Expired Title Must Not Leak/);

    // 2b. R9-P2-02 (fixed per R10-P2-02): genuinely drives reconcilePublishedMeetingRedaction() via stale refresh + newer Hub B publish
    resetMock();
    fakeNow = now;
    const lvRedExp = new NativeLiveView();
    lvRedExp.enabled = true;
    lvRedExp.lockDetails = true;
    assert.equal(await lvRedExp.syncMeetingsFromSchedule([
      { id: 'm-red-exp', title: 'Redaction Expire Call', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let waRed;
    const waRedP = new Promise((r) => { waRed = r; });
    let releaseRed;
    liveState.onWantAgentEntered = (info) => {
      const p = info?.wants?.[0]?.parameters;
      if (p?.meetingId !== 'm-red-exp') return false;
      waRed();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseRed = r; });
    const updBeforeRed = liveState.updated.length;
    // Queue setLockDetails(false) immediately followed by a newer Hub B publish so meetingIntentKind==='publish' && seq!==meetingIntentSeq
    const privOffP = lvRedExp.setLockDetails(false);
    const hubBNewP = lvRedExp.syncMeetingsFromSchedule([
      { id: 'm-hub-b-new', title: 'Hub B Fresh Meeting', provider: 'Meet', startMs: fakeNow + 120_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b');
    await waRedP;
    fakeNow += 30_000;
    releaseRed();
    liveState.delayWantAgent = null;
    await Promise.all([privOffP, hubBNewP]);
    const postRedHubAUpdates = liveState.updated.slice(updBeforeRed).filter((v) =>
      v.id === MEETING_LIVE_VIEW_ID && v.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId === 'm-red-exp'
    );
    assert.equal(postRedHubAUpdates.length, 0, 'expired Hub A must not emit any update during reconcilePublishedMeetingRedaction');
    const finalBView = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
    assert.equal(finalBView?.liveViewData?.primary?.layoutData?.abilityParameters?.meetingId, 'm-hub-b-new', 'newer Hub B publish must succeed unaffected');

    // 3. RevB P1-R9-01: post-updateLiveView identity & intent revalidation prevents stale state/status overwrite
    resetMock();
    fakeNow = now;
    const lvPost = new NativeLiveView();
    lvPost.enabled = true;
    lvPost.lockDetails = false;
    assert.equal(await lvPost.syncMeetingsFromSchedule([
      { id: 'm-a-post', title: 'Hub A Post', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let updPost;
    const updPostP = new Promise((r) => { updPost = r; });
    let releaseUpdPost;
    liveState.onUpdateEntered = () => updPost();
    liveState.delayUpdateLiveView = new Promise((r) => { releaseUpdPost = r; });
    const refPostP = lvPost.setLockDetails(true);
    await updPostP;
    // Hub B starts publishing while Hub A's privacy refresh is suspended in updateLiveView()
    const hubBP = lvPost.syncMeetingsFromSchedule([
      { id: 'm-b-post', title: 'Hub B Winner', provider: 'Meet', startMs: fakeNow - 30_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b');
    releaseUpdPost();
    liveState.delayUpdateLiveView = null;
    await Promise.all([refPostP, hubBP]);
    assert.equal(lvPost.meetingState.meetingId, 'm-b-post', 'stale refresh completion must not overwrite Hub B state with Hub A');
    assert.match(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /Hub B Winner/);

    // Same guard for stop during suspended updateLiveView()
    resetMock();
    fakeNow = now;
    const lvPostStop = new NativeLiveView();
    lvPostStop.enabled = true;
    lvPostStop.lockDetails = false;
    assert.equal(await lvPostStop.syncMeetingsFromSchedule([
      { id: 'm-a-stop', title: 'Hub A Stop', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let updStop;
    const updStopP = new Promise((r) => { updStop = r; });
    let releaseUpdStop;
    liveState.onUpdateEntered = () => updStop();
    liveState.delayUpdateLiveView = new Promise((r) => { releaseUpdStop = r; });
    const refStopP = lvPostStop.setLockDetails(true);
    await updStopP;
    const stopP = lvPostStop.stopMeeting('hub-a');
    releaseUpdStop();
    liveState.delayUpdateLiveView = null;
    await Promise.all([refStopP, stopP]);
    assert.equal(lvPostStop.meetingActive, false);
    assert.equal(lvPostStop.meetingState.meetingId, '', 'stale refresh completion must not restore stopped meetingState');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // Same post-updateLiveView guard for Swarm (RevB R9-P1-01): Hub B publish during suspended Swarm refresh
    resetMock();
    const lvSwPost = new NativeLiveView();
    lvSwPost.enabled = true;
    lvSwPost.lockDetails = false;
    assert.equal(await lvSwPost.startOrUpdateSwarm({
      phase: 'active', swarmId: 's-a-post', title: 'Swarm A Post', machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, fakeNow, 'hub-a', 'mgr-a'), true);
    let swUpd;
    const swUpdP = new Promise((r) => { swUpd = r; });
    let releaseSwUpd;
    liveState.onUpdateEntered = () => swUpd();
    liveState.delayUpdateLiveView = new Promise((r) => { releaseSwUpd = r; });
    const swRefP = lvSwPost.setLockDetails(true);
    await swUpdP;
    const swBP = lvSwPost.startOrUpdateSwarm({
      phase: 'active', swarmId: 's-b-post', title: 'Swarm B Winner', machine: 'mac', session: 's2',
      workingCount: 2, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 2, lockDetails: true
    }, fakeNow, 'hub-b', 'mgr-b');
    releaseSwUpd();
    liveState.delayUpdateLiveView = null;
    await Promise.all([swRefP, swBP]);
    assert.equal(lvSwPost.swarmState.swarmId, 's-b-post', 'stale swarm refresh completion must not overwrite Hub B state with Swarm A');
    assert.match(JSON.stringify(liveState.nativeViews.get(SWARM_LIVE_VIEW_ID)), /Swarm B Winner/);
  } finally {
    Date.now = origDateNow;
  }
});

test('Wave 72 R11: native surface disclosure tracking, no refresh disclosure widening, redaction-only post-update guard & recovery time reconciliation', async () => {
  const now = 1_700_000_000_000;
  const origDateNow = Date.now;
  try {
    // 1. Astra R10-P1-01 (Meeting & Swarm): invalidated raw refresh + subsequent failing downgrade stops fail-closed
    for (const kind of ['meeting', 'swarm']) {
      for (const invalidator of ['unrelated_stop', 'failing_cross_hub', 'failing_source_downgrade']) {
        resetMock();
        const lv = new NativeLiveView();
        lv.enabled = true;
        lv.lockDetails = false;
        const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
        const secretTitle = kind === 'meeting' ? 'Tracked Native Meeting Secret' : 'Tracked Native Swarm Secret';
        if (kind === 'meeting') {
          assert.equal(await lv.syncMeetingsFromSchedule([
            { id: 'm-trk', title: secretTitle, provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
          ], now, 'hub-a', 'mgr-a'), true);
        } else {
          assert.equal(await lv.startOrUpdateSwarm({
            phase: 'active', swarmId: 's-trk', title: secretTitle, machine: 'mac', session: 's1',
            workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
          }, now, 'hub-a', 'mgr-a'), true);
        }
        let updEntered;
        const updEnteredP = new Promise((r) => { updEntered = r; });
        let releaseUpd;
        liveState.onUpdateEntered = () => updEntered();
        liveState.delayUpdateLiveView = new Promise((r) => { releaseUpd = r; });
        const refOnP = lv.setLockDetails(true);
        await updEnteredP;

        let invP;
        if (invalidator === 'unrelated_stop') {
          invP = kind === 'meeting' ? lv.stopMeeting('hub-b') : lv.stopSwarm('hub-b');
        } else if (invalidator === 'failing_cross_hub') {
          liveState.updateErrorCode = 1003500099;
          liveState.updateErrorPredicate = (view) => {
            const p = view?.liveViewData?.primary?.layoutData?.abilityParameters;
            return kind === 'meeting' ? p?.meetingId === 'm-b-fail' : p?.swarmId === 's-b-fail';
          };
          invP = kind === 'meeting'
            ? lv.syncMeetingsFromSchedule([{ id: 'm-b-fail', title: 'Hub B Fail', provider: 'Meet', startMs: now - 10_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }], now, 'hub-b', 'mgr-b')
            : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-b-fail', title: 'Hub B Fail', machine: 'mac', session: 's2', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-b', 'mgr-b');
        } else {
          liveState.updateErrorCode = 1003500099;
          liveState.updateErrorPredicate = (view) => {
            const p = view?.liveViewData?.primary?.layoutData?.abilityParameters;
            return kind === 'meeting' ? p?.topic === 'live_view_meeting_redacted' : p?.title === 'live_view_swarm_redacted';
          };
          invP = kind === 'meeting'
            ? lv.syncMeetingsFromSchedule([{ id: 'm-trk', title: secretTitle, provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: true }], now, 'hub-a', 'mgr-a')
            : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-trk', title: secretTitle, machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false }, now, 'hub-a', 'mgr-a');
        }
        releaseUpd();
        liveState.delayUpdateLiveView = null;
        await Promise.all([refOnP, invP]);

        // Now fail the subsequent global lockDetails(false) downgrade update -> must stop fail-closed
        liveState.updateErrorCode = 1003500099;
        await lv.setLockDetails(false);
        const remaining = liveState.nativeViews.get(id);
        if (remaining) {
          assert.doesNotMatch(JSON.stringify(remaining), new RegExp(secretTitle), `${kind} (${invalidator}) must not retain unredacted view after failed downgrade`);
        } else {
          assert.equal(liveState.nativeViews.has(id), false);
        }
      }
    }

    // 2. RevB R10 shard_02 P1: redacted meeting refresh must NOT widen to raw if setLockDetails(true) fires during delayWantAgent
    resetMock();
    const lvNoWiden = new NativeLiveView();
    lvNoWiden.enabled = true;
    lvNoWiden.lockDetails = true;
    assert.equal(await lvNoWiden.syncMeetingsFromSchedule([
      { id: 'm-widen', title: 'No Widen Secret', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-a', 'mgr-a'), true);
    let waWiden;
    const waWidenP = new Promise((r) => { waWiden = r; });
    let releaseWiden;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waWiden();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseWiden = r; });
    const updBeforeWiden = liveState.updated.length;
    const redP = lvNoWiden.setLockDetails(false);
    await waWidenP;
    // Flip lockDetails=true while the redacted refresh is suspended in WantAgent creation
    lvNoWiden.lockDetails = true;
    releaseWiden();
    liveState.delayWantAgent = null;
    await redP;
    const widenUpdates = liveState.updated.slice(updBeforeWiden);
    assert.doesNotMatch(JSON.stringify(widenUpdates), /No Widen Secret/, 'redacted refresh must not widen to raw payload during WantAgent await');

    // 3. RevB P1-R10-01 (fixed per Astra R11-P2-02): introduce genuine 3rd intent DURING suspended redaction-only updateLiveView()
    resetMock();
    const lvRedGuard = new NativeLiveView();
    lvRedGuard.enabled = true;
    lvRedGuard.lockDetails = true;
    assert.equal(await lvRedGuard.syncMeetingsFromSchedule([
      { id: 'm-rg', title: 'Redaction Guard Call', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-a', 'mgr-a'), true);
    let updRg;
    const updRgP = new Promise((r) => { updRg = r; });
    let releaseRg;
    liveState.onUpdateEntered = (view) => {
      if (view?.liveViewData?.primary?.layoutData?.abilityParameters?.topic !== 'live_view_meeting_redacted') return;
      updRg();
    };
    liveState.delayUpdateLiveView = new Promise((r) => { releaseRg = r; });
    let enRg;
    const enRgP = new Promise((r) => { enRg = r; });
    let relEnRg;
    liveState.onIsEnabledEntered = () => enRg();
    liveState.delayIsEnabled = new Promise((r) => { relEnRg = r; });
    // Force stale-refresh branch into reconcilePublishedMeetingRedaction() with Hub B queued
    let midMeetingId = '';
    let midMeetingLock = false;
    const offRgP = lvRedGuard.setLockDetails(false).then(() => {
      midMeetingId = lvRedGuard.meetingState.meetingId;
      midMeetingLock = lvRedGuard.meetingState.lockDetails;
    });
    const repBP = lvRedGuard.syncMeetingsFromSchedule([
      { id: 'm-rg-b', title: 'Hub B Queued', provider: 'Meet', startMs: now - 30_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-b', 'mgr-b');
    await updRgP;
    // Genuine 3rd intent while Hub A's redaction-only updateLiveView() is suspended -> advances meetingIntentSeq!
    const repCP = lvRedGuard.syncMeetingsFromSchedule([
      { id: 'm-rg-c', title: 'Hub C Final', provider: 'Meet', startMs: now - 15_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-c', 'mgr-c');
    releaseRg();
    liveState.delayUpdateLiveView = null;
    await offRgP;
    await enRgP;
    // Intermediate state captured right when offRgP settled: stale reconcile MUST NOT have committed Hub A's redacted state
    assert.equal(midMeetingId, 'm-rg', 'stale redaction must not commit logical state after seq changed');
    assert.equal(midMeetingLock, true, 'stale redaction must not flip meetingState.lockDetails when invalidated');
    relEnRg();
    liveState.delayIsEnabled = null;
    await Promise.all([repBP, repCP]);
    assert.equal(lvRedGuard.meetingState.meetingId, 'm-rg-c');
    assert.equal(lvRedGuard.meetingState.lockDetails, false);

    // Swarm counterpart for redaction-only post-update guard
    resetMock();
    const lvSwRg = new NativeLiveView();
    lvSwRg.enabled = true;
    lvSwRg.lockDetails = true;
    assert.equal(await lvSwRg.startOrUpdateSwarm({
      phase: 'active', swarmId: 's-rg-a', title: 'Swarm RG A', machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, now, 'hub-a', 'mgr-a'), true);
    let swUpdRg;
    const swUpdRgP = new Promise((r) => { swUpdRg = r; });
    let relSwRg;
    liveState.onUpdateEntered = (view) => {
      if (view?.liveViewData?.primary?.layoutData?.abilityParameters?.title !== 'live_view_swarm_redacted') return;
      swUpdRg();
    };
    liveState.delayUpdateLiveView = new Promise((r) => { relSwRg = r; });
    let swEnRg;
    const swEnRgP = new Promise((r) => { swEnRg = r; });
    let relSwEnRg;
    liveState.onIsEnabledEntered = () => swEnRg();
    liveState.delayIsEnabled = new Promise((r) => { relSwEnRg = r; });
    let midSwarmId = '';
    let midSwarmLock = false;
    const swOffP = lvSwRg.setLockDetails(false).then(() => {
      midSwarmId = lvSwRg.swarmState.swarmId;
      midSwarmLock = lvSwRg.swarmState.lockDetails;
    });
    const swBP = lvSwRg.startOrUpdateSwarm({
      phase: 'active', swarmId: 's-rg-b', title: 'Swarm RG B', machine: 'mac', session: 's2',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, now, 'hub-b', 'mgr-b');
    await swUpdRgP;
    const swCP = lvSwRg.startOrUpdateSwarm({
      phase: 'active', swarmId: 's-rg-c', title: 'Swarm RG C', machine: 'mac', session: 's3',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, now, 'hub-c', 'mgr-c');
    relSwRg();
    liveState.delayUpdateLiveView = null;
    await swOffP;
    await swEnRgP;
    assert.equal(midSwarmId, 's-rg-a');
    assert.equal(midSwarmLock, true);
    relSwEnRg();
    liveState.delayIsEnabled = null;
    await Promise.all([swBP, swCP]);
    assert.equal(lvSwRg.swarmState.swarmId, 's-rg-c');

    // 4. Astra R10-P2-01: all 4 recovery matrix cases with delayStartLiveView / delayUpdateLiveView
    // 4a. Start 1003500006 + live -> expired: no expired recovery updateLiveView & pre-existing raw view removed
    resetMock();
    let fakeNow = now;
    Date.now = () => fakeNow;
    liveState.nativeViews.set(MEETING_LIVE_VIEW_ID, { id: MEETING_LIVE_VIEW_ID, rawSecret: 'PreExistingExpired' });
    const lvR1 = new NativeLiveView();
    lvR1.enabled = true;
    lvR1.lockDetails = true;
    let s1;
    const s1P = new Promise((r) => { s1 = r; });
    let rel1;
    liveState.onStartEntered = () => s1();
    liveState.delayStartLiveView = new Promise((r) => { rel1 = r; });
    liveState.startErrorCode = 1003500006;
    const r1P = lvR1.syncMeetingsFromSchedule([
      { id: 'm-r1', title: 'Start 06 Expire', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await s1P;
    fakeNow += 30_000;
    rel1();
    liveState.delayStartLiveView = null;
    assert.equal(await r1P, false);
    assert.equal(liveState.updated.length, 0, 'expired 1003500006 recovery must not call updateLiveView');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 4b. Update 1003500009 + live -> expired: no recovery startLiveView
    resetMock();
    fakeNow = now;
    const lvR2 = new NativeLiveView();
    lvR2.enabled = true;
    lvR2.lockDetails = true;
    assert.equal(await lvR2.syncMeetingsFromSchedule([
      { id: 'm-r2', title: 'Update 09 Expire', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    const startsBeforeR2 = liveState.started.length;
    let u2;
    const u2P = new Promise((r) => { u2 = r; });
    let rel2;
    liveState.onUpdateEntered = () => u2();
    liveState.delayUpdateLiveView = new Promise((r) => { rel2 = r; });
    liveState.updateErrorCode = 1003500009;
    const r2P = lvR2.syncMeetingsFromSchedule([
      { id: 'm-r2', title: 'Update 09 Expire', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await u2P;
    fakeNow += 30_000;
    rel2();
    liveState.delayUpdateLiveView = null;
    assert.equal(await r2P, false);
    assert.equal(liveState.started.length, startsBeforeR2, 'expired 1003500009 recovery must not call startLiveView');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 4c. Update 1003500010 + upcoming -> live: fresh live count-up recovery payload
    resetMock();
    fakeNow = now;
    const lvR3 = new NativeLiveView();
    lvR3.enabled = true;
    lvR3.lockDetails = true;
    assert.equal(await lvR3.syncMeetingsFromSchedule([
      { id: 'm-r3', title: 'Update 10 Cross', provider: 'Meet', startMs: fakeNow + 10_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let u3;
    const u3P = new Promise((r) => { u3 = r; });
    let rel3;
    liveState.onUpdateEntered = () => u3();
    liveState.delayUpdateLiveView = new Promise((r) => { rel3 = r; });
    liveState.updateErrorCode = 1003500010;
    const r3P = lvR3.syncMeetingsFromSchedule([
      { id: 'm-r3', title: 'Update 10 Cross', provider: 'Meet', startMs: fakeNow + 10_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await u3P;
    fakeNow += 25_000;
    rel3();
    liveState.delayUpdateLiveView = null;
    assert.equal(await r3P, true);
    const r3View = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
    assert.equal(r3View.liveViewData.primary.layoutData.abilityParameters.phase, 'live');
    assert.equal(r3View.timer.isCountdown, false);
    assert.equal(r3View.timer.time, 15_000);
    assert.equal(lvR3.meetingState.phase, 'live');

    // 4d. Start 1003500006 + live +20s: accurate elapsed timer committed
    resetMock();
    fakeNow = now;
    const lvR4 = new NativeLiveView();
    lvR4.enabled = true;
    lvR4.lockDetails = true;
    let s4;
    const s4P = new Promise((r) => { s4 = r; });
    let rel4;
    liveState.onStartEntered = () => s4();
    liveState.delayStartLiveView = new Promise((r) => { rel4 = r; });
    liveState.startErrorCode = 1003500006;
    const r4P = lvR4.syncMeetingsFromSchedule([
      { id: 'm-r4', title: 'Start 06 Drift', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await s4P;
    fakeNow += 20_000;
    rel4();
    liveState.delayStartLiveView = null;
    assert.equal(await r4P, true);
    assert.equal(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).timer.time, 80_000);
    assert.equal(lvR4.meetingState.elapsedMs, 80_000);
  } finally {
    Date.now = origDateNow;
  }
});

test('Wave 72 R12: discovered 1003500006 native view fail-closed cleanup & quoted JSON credential redaction', async () => {
  const now = 1_700_000_000_000;
  const origDateNow = Date.now;
  try {
    // 1. R11-P1-01 row 1 & 2: Meeting & Swarm 1003500006 -> failed redacted updateLiveView removes pre-existing raw native view
    for (const kind of ['meeting', 'swarm']) {
      resetMock();
      const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
      liveState.nativeViews.set(id, { id, rawSecret: 'PreExistingRawSecret' });
      const lv = new NativeLiveView(); // fresh controller: meetingActive/swarmActive === false
      lv.enabled = true;
      lv.lockDetails = false;
      liveState.startErrorCode = 1003500006;
      liveState.updateErrorCode = 1003500099;
      const ok = await (kind === 'meeting'
        ? lv.syncMeetingsFromSchedule([{ id: 'm-disc', title: 'Redacted Disc', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: true }], now, 'hub-a', 'mgr-a')
        : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-disc', title: 'Redacted Disc', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false }, now, 'hub-a', 'mgr-a'));
      assert.equal(ok, false);
      assert.equal(liveState.nativeViews.has(id), false, `${kind} 1003500006 + failed redacted update must remove pre-existing raw view`);
    }

    // 2. R11-P1-01 row 3: Meeting 1003500006 -> expired before recovery -> zero expired updates & pre-existing raw view removed
    resetMock();
    let fakeNow = now;
    Date.now = () => fakeNow;
    liveState.nativeViews.set(MEETING_LIVE_VIEW_ID, { id: MEETING_LIVE_VIEW_ID, rawSecret: 'PreExistingRawSecret' });
    const lvExp = new NativeLiveView();
    lvExp.enabled = true;
    lvExp.lockDetails = true;
    let sEntered;
    const sEnteredP = new Promise((r) => { sEntered = r; });
    let releaseS;
    liveState.onStartEntered = () => sEntered();
    liveState.delayStartLiveView = new Promise((r) => { releaseS = r; });
    liveState.startErrorCode = 1003500006;
    const expP = lvExp.syncMeetingsFromSchedule([
      { id: 'm-disc-exp', title: 'Disc Expire', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await sEnteredP;
    fakeNow += 30_000;
    releaseS();
    liveState.delayStartLiveView = null;
    assert.equal(await expP, false);
    assert.equal(liveState.updated.length, 0);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 3. R11-P1-01 row 4 & 5: recovery failure + native stop failure keeps discovered view retryable; setLockDetails(true) never discloses; stopNow() removes it
    for (const kind of ['meeting', 'swarm']) {
      resetMock();
      const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
      liveState.nativeViews.set(id, { id, rawSecret: 'PreExistingRawSecret' });
      const lv = new NativeLiveView();
      lv.enabled = true;
      lv.lockDetails = false;
      liveState.startErrorCode = 1003500006;
      liveState.updateErrorCode = 1003500099;
      liveState.stopErrorCode = 1003500099;
      assert.equal(await (kind === 'meeting'
        ? lv.syncMeetingsFromSchedule([{ id: 'm-retry', title: 'Retry Secret', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }], now, 'hub-a', 'mgr-a')
        : lv.startOrUpdateSwarm({ phase: 'active', swarmId: 's-retry', title: 'Retry Secret', machine: 'mac', session: 's1', workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true }, now, 'hub-a', 'mgr-a')), false);
      assert.equal(liveState.nativeViews.has(id), true, `${kind} still exists after initial stop failure`);

      // setLockDetails(true) must retry cleanup and never send a disclosing update
      liveState.stopErrorCode = 1003500099;
      const updBefore = liveState.updated.length;
      await lv.setLockDetails(true);
      assert.equal(liveState.updated.length, updBefore, `${kind} setLockDetails(true) must not update discovered view`);

      // Subsequent stopNow() removes the retained discovered view
      await lv.stopNow();
      assert.equal(liveState.nativeViews.has(id), false, `${kind} subsequent stopNow() must remove retained discovered view`);
    }

    // 4. R11-P1-01 bonus: 1003500006 + intent invalidation during startLiveView still removes discovered view
    resetMock();
    liveState.nativeViews.set(MEETING_LIVE_VIEW_ID, { id: MEETING_LIVE_VIEW_ID, rawSecret: 'PreExistingRawSecret' });
    const lvInv = new NativeLiveView();
    lvInv.enabled = true;
    lvInv.lockDetails = true;
    let invStart;
    const invStartP = new Promise((r) => { invStart = r; });
    let releaseInv;
    liveState.onStartEntered = () => invStart();
    liveState.delayStartLiveView = new Promise((r) => { releaseInv = r; });
    liveState.startErrorCode = 1003500006;
    const p1 = lvInv.syncMeetingsFromSchedule([
      { id: 'm-inv', title: 'Invalidated Disc', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], now, 'hub-a', 'mgr-a');
    await invStartP;
    const cancelP = lvInv.stopMeeting('hub-a');
    releaseInv();
    liveState.delayStartLiveView = null;
    await Promise.all([p1, cancelP]);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 5. R11-P2-01: quoted JSON credential property assignments redacted across Meeting, Swarm, route IDs & lock-screen sanitizer
    const quotedSamples = [
      { raw: '{"password":"exampleValue123"}', leak: 'exampleValue123' },
      { raw: '{"access_token":"exampleValue123"}', leak: 'exampleValue123' },
      { raw: '{"client_secret":"exampleValue123"}', leak: 'exampleValue123' },
      { raw: '{"passcode":123456}', leak: '123456' },
      { raw: "{'refresh_token':'exampleValue123'}", leak: 'exampleValue123' }
    ];
    for (const sample of quotedSamples) {
      const mTitle = buildMeetingLiveViewSpec({
        phase: 'live', meetingId: 'm-q', title: sample.raw, provider: 'Zoom',
        startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
      }, meetingStrings, now);
      assert.equal(mTitle.pickupTitle, 'Scheduled meeting');
      assert.doesNotMatch(JSON.stringify(mTitle), new RegExp(sample.leak));

      const mProv = buildMeetingLiveViewSpec({
        phase: 'live', meetingId: 'm-q', title: 'Weekly Sync', provider: sample.raw,
        startsAtMs: now - 60_000, elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 2, lockDetails: true
      }, meetingStrings, now);
      assert.equal(mProv.pickupTitle, 'Scheduled meeting');
      assert.doesNotMatch(JSON.stringify(mProv), new RegExp(sample.leak));

      const mRoute = buildMeetingLiveViewSpec({
        phase: 'upcoming', meetingId: sample.raw, title: 'Weekly Sync', provider: 'Zoom',
        startsAtMs: now + 60_000, elapsedMs: 0, autoJoinEnabled: false, participantCount: 2, lockDetails: true
      }, meetingStrings, now);
      assert.equal(mRoute.customAbilityParams?.meetingId, '');
      assert.doesNotMatch(JSON.stringify(mRoute), new RegExp(sample.leak));

      const sw = buildSwarmLiveViewSpec({
        phase: 'active', swarmId: sample.raw, title: sample.raw, machine: 'mac', session: 's1',
        workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
      }, swarmStrings, now);
      assert.equal(sw.customAbilityParams?.title, 'Team run');
      assert.equal(sw.customAbilityParams?.swarmId, '');
      assert.doesNotMatch(JSON.stringify(sw), new RegExp(sample.leak));

      assert.deepEqual(sanitizeLockScreenText(sample.raw), { text: '', redacted: true });
    }
  } finally {
    Date.now = origDateNow;
  }
});

test('Wave 72 R13: discovered native view cleanup preserved and retried across hub-scoped stops (P1-R12-01)', async () => {
  const now = 1_700_000_000_000;

  async function seedFailedDiscovery(kind) {
    resetMock();
    const id = kind === 'meeting' ? MEETING_LIVE_VIEW_ID : SWARM_LIVE_VIEW_ID;
    liveState.nativeViews.set(id, { id, rawSecret: 'PreExistingRawSecret' });
    const lv = new NativeLiveView(); // fresh controller: meetingActive/swarmActive === false
    lv.enabled = true;
    lv.lockDetails = false;
    liveState.startErrorCode = 1003500006;
    liveState.updateErrorCode = 1003500099;
    liveState.stopErrorCode = 1003500099;
    const ok = await (kind === 'meeting'
      ? lv.syncMeetingsFromSchedule([
          { id: 'm-r13', title: 'Discovered Secret', provider: 'Zoom', startMs: now - 60_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
        ], now, 'hub-a', 'mgr-a')
      : lv.startOrUpdateSwarm({
          phase: 'active', swarmId: 's-r13', title: 'Discovered Secret', machine: 'mac', session: 's1',
          workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
        }, now, 'hub-a', 'mgr-a'));
    assert.equal(ok, false, `${kind} discovery + failed recovery must return false`);
    assert.equal(kind === 'meeting' ? lv.meetingActive : lv.swarmActive, false, `${kind} must remain inactive`);
    assert.equal(liveState.nativeViews.has(id), true, `${kind} pre-existing view remains after initial stop failure`);
    return { lv, id };
  }

  for (const kind of ['meeting', 'swarm']) {
    // 1. Same-hub scoped stop retries cleanup and removes native view on success
    {
      const { lv, id } = await seedFailedDiscovery(kind);
      await lv.stopNow('hub-a');
      assert.equal(liveState.nativeViews.has(id), false, `${kind} stopNow('hub-a') must remove discovered view`);
    }

    // 2. Unrelated-hub scoped stop retries cleanup and never silently drops discovery tracking when stop fails again
    {
      const { lv, id } = await seedFailedDiscovery(kind);
      liveState.stopErrorCode = 1003500099;
      await lv.stopNow('hub-b');
      assert.equal(liveState.nativeViews.has(id), true, `${kind} view still present when unrelated scoped stop fails`);
      // Discovery must still be tracked so a retry removes it
      await lv.stopNow('hub-b');
      assert.equal(liveState.nativeViews.has(id), false, `${kind} unrelated scoped stop retry must remove discovered view`);
    }

    // 3. Scoped stop fails again, then unconditional stopNow() removes native view cleanly
    {
      const { lv, id } = await seedFailedDiscovery(kind);
      liveState.stopErrorCode = 1003500099;
      await lv.stopNow('hub-a');
      assert.equal(liveState.nativeViews.has(id), true);
      await lv.stopNow();
      assert.equal(liveState.nativeViews.has(id), false, `${kind} subsequent stopNow() must remove discovered view`);
    }

    // 4. Scoped stop fails again, then setLockDetails(true) with stop still failing sends zero disclosure updates and stays retryable
    {
      const { lv, id } = await seedFailedDiscovery(kind);
      liveState.stopErrorCode = 1003500099;
      await lv.stopNow('hub-b');
      assert.equal(liveState.nativeViews.has(id), true);
      liveState.stopErrorCode = 1003500099;
      const updBefore = liveState.updated.length;
      await lv.setLockDetails(true);
      assert.equal(liveState.updated.length, updBefore, `${kind} setLockDetails(true) must not send disclosing update`);
      assert.equal(liveState.nativeViews.has(id), true);
      await lv.stopNow();
      assert.equal(liveState.nativeViews.has(id), false, `${kind} final stopNow() must still remove discovered view`);
    }
  }

  // 5. Meeting empty schedule refresh after failed cleanup retries cleanup and remains retryable across failures
  {
    const { lv, id } = await seedFailedDiscovery('meeting');
    await lv.syncMeetingsFromSchedule([], now, 'hub-a', 'mgr-a');
    assert.equal(liveState.nativeViews.has(id), false, 'empty meeting schedule refresh must remove discovered view');
  }
  {
    const { lv, id } = await seedFailedDiscovery('meeting');
    liveState.stopErrorCode = 1003500099;
    await lv.syncMeetingsFromSchedule([], now, 'hub-a', 'mgr-a');
    assert.equal(liveState.nativeViews.has(id), true);
    await lv.stopNow();
    assert.equal(liveState.nativeViews.has(id), false, 'stopNow() after failing empty refresh must remove discovered view');
  }

  // 6. Swarm empty syncFromModel() refresh after failed cleanup retries cleanup and remains retryable across failures (P1-R13-01)
  const emptyModel = {
    profile: { id: 'hub-a', manager: 'mgr-a' },
    directoryReady: true,
    directorySessions: [],
    sessions: [],
    machineName: (id) => id,
    assistantReplyWorking: () => false
  };
  {
    const { lv, id } = await seedFailedDiscovery('swarm');
    await lv.syncFromModel(emptyModel, now);
    assert.equal(liveState.nativeViews.has(id), false, 'empty syncFromModel() must remove discovered swarm view');
  }
  {
    const { lv, id } = await seedFailedDiscovery('swarm');
    liveState.stopErrorCode = 1003500099;
    await lv.syncFromModel(emptyModel, now);
    assert.equal(liveState.nativeViews.has(id), true, 'discovered swarm view remains when empty syncFromModel() stop fails');
    await lv.stopNow();
    assert.equal(liveState.nativeViews.has(id), false, 'stopNow() after failing empty syncFromModel() must remove discovered swarm view');
  }

  // 7. Meeting early expiration during refreshSystemState() after failed discovery cleanup stops discovered view (P1-R14-01)
  const origDateNow = Date.now;
  try {
    for (const failAgain of [false, true]) {
      let fakeNow = now;
      Date.now = () => fakeNow;
      const { lv, id } = await seedFailedDiscovery('meeting');
      liveState.startErrorCode = 0;
      liveState.updateErrorCode = 0;
      liveState.stopErrorCode = failAgain ? 1003500099 : 0;
      let enEntered;
      const enEnteredP = new Promise((r) => { enEntered = r; });
      let relEn;
      liveState.onIsEnabledEntered = () => enEntered();
      liveState.delayIsEnabled = new Promise((r) => { relEn = r; });
      const pubP = lv.syncMeetingsFromSchedule([
        { id: 'm-r15-exp', title: 'Expiring Follow-Up', provider: 'Zoom', startMs: fakeNow - 60_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
      ], fakeNow, 'hub-a', 'mgr-a');
      await enEnteredP;
      fakeNow += 30_000;
      relEn();
      liveState.delayIsEnabled = null;
      assert.equal(await pubP, false, 'expired meeting publish must return false');
      if (!failAgain) {
        assert.equal(liveState.nativeViews.has(id), false, 'early expiration must remove discovered meeting view');
      } else {
        assert.equal(liveState.nativeViews.has(id), true, 'discovered meeting view retained when early-expiration stop fails');
        await lv.stopNow();
        assert.equal(liveState.nativeViews.has(id), false, 'subsequent stopNow() must remove retained discovered meeting view');
      }
    }
  } finally {
    Date.now = origDateNow;
  }
});

test('Wave 72 R16: deadline-driven meeting phase transitions, expiration, privacy & timer lifecycle (P2-R15-01)', async () => {
  const baseNow = 1_700_000_000_000;

  // 0. Pure unit checks for nextMeetingTransitionDelayMs
  assert.equal(nextMeetingTransitionDelayMs(emptyMeetingLiveState(false), baseNow), -1);
  assert.equal(nextMeetingTransitionDelayMs({
    phase: 'ended', meetingId: 'm-e', title: 'E', provider: '', startsAtMs: baseNow - 60_000, endsAtMs: baseNow - 1000,
    elapsedMs: 0, autoJoinEnabled: false, participantCount: 0, lockDetails: false
  }, baseNow), -1);
  assert.equal(nextMeetingTransitionDelayMs({
    phase: 'live', meetingId: 'm-nots', title: 'N', provider: '', startsAtMs: 0, endsAtMs: 0,
    elapsedMs: 0, autoJoinEnabled: false, participantCount: 0, lockDetails: false
  }, baseNow), -1);
  assert.equal(nextMeetingTransitionDelayMs({
    phase: 'live', meetingId: 'm-past', title: 'P', provider: '', startsAtMs: baseNow - 60_000, endsAtMs: baseNow - 1,
    elapsedMs: 60_000, autoJoinEnabled: false, participantCount: 0, lockDetails: false
  }, baseNow), 0);
  assert.equal(nextMeetingTransitionDelayMs({
    phase: 'upcoming', meetingId: 'm-far', title: 'F', provider: '',
    startsAtMs: baseNow + 40 * 24 * 3_600_000, endsAtMs: baseNow + 41 * 24 * 3_600_000,
    elapsedMs: 0, autoJoinEnabled: false, participantCount: 0, lockDetails: false
  }, baseNow), MAX_MEETING_TIMER_DELAY_MS);
  assert.equal(nextMeetingTransitionDelayMs({
    phase: 'starting_soon', meetingId: 'm-skip', title: 'S', provider: '',
    startsAtMs: baseNow - 1000, endsAtMs: baseNow + 30_000,
    elapsedMs: 0, autoJoinEnabled: false, participantCount: 0, lockDetails: false
  }, baseNow, true), 30_000);

  // Deterministic fake clock + timers
  const origDateNow = Date.now;
  const origSetTimeout = globalThis.setTimeout;
  const origClearTimeout = globalThis.clearTimeout;
  let fakeNow = baseNow;
  let nextId = 1;
  const timers = new Map();

  const flushMicrotasks = async () => {
    for (let i = 0; i < 12; i++) {
      await Promise.resolve();
    }
  };
  const advanceBy = async (deltaMs) => {
    const target = fakeNow + deltaMs;
    let safety = 0;
    while (safety++ < 50) {
      let earliestId = -1;
      let earliestAt = Infinity;
      for (const [id, t] of timers.entries()) {
        if (t.at <= target && t.at < earliestAt) {
          earliestAt = t.at;
          earliestId = id;
        }
      }
      if (earliestId === -1) break;
      const entry = timers.get(earliestId);
      timers.delete(earliestId);
      fakeNow = Math.max(fakeNow, entry.at);
      entry.fn();
      await flushMicrotasks();
    }
    fakeNow = Math.max(fakeNow, target);
    await flushMicrotasks();
  };

  Date.now = () => fakeNow;
  globalThis.setTimeout = (fn, delay = 0) => {
    const id = nextId++;
    timers.set(id, { at: fakeNow + Math.max(0, Number(delay) || 0), fn });
    return id;
  };
  globalThis.clearTimeout = (id) => {
    timers.delete(id);
  };

  try {
    // 1. Full upcoming -> starting_soon -> live -> ended lifecycle WITHOUT any external refresh
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lv = new NativeLiveView();
    lv.enabled = true;
    lv.lockDetails = true;
    assert.equal(await lv.syncMeetingsFromSchedule([
      { id: 'm-life', title: 'Lifecycle Sync', provider: 'Zoom', startMs: fakeNow + 20 * 60_000, endMs: fakeNow + 50 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    assert.equal(lv.meetingState.phase, 'upcoming');
    assert.equal(timers.size, 1);

    await advanceBy(5 * 60_000);
    assert.equal(lv.meetingState.phase, 'starting_soon');
    assert.equal(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID).liveViewData.primary.layoutData.abilityParameters.phase, 'starting_soon');

    await advanceBy(15 * 60_000);
    const liveView = liveState.nativeViews.get(MEETING_LIVE_VIEW_ID);
    assert.equal(lv.meetingState.phase, 'live');
    assert.equal(liveView.liveViewData.primary.layoutData.abilityParameters.phase, 'live');
    assert.equal(liveView.timer.isCountdown, false);
    assert.equal(liveView.timer.time, 0);

    await advanceBy(30 * 60_000);
    assert.equal(lv.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.equal(timers.size, 0);

    // 2a. Redacted/private meeting stays redacted across starting_soon -> live transition
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvPriv = new NativeLiveView();
    lvPriv.enabled = true;
    lvPriv.lockDetails = false;
    assert.equal(await lvPriv.syncMeetingsFromSchedule([
      { id: 'm-priv-b', title: 'SecretBoardCall', provider: 'Zoom', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    const updBeforePriv = liveState.updated.length;
    await advanceBy(60_000);
    assert.equal(lvPriv.meetingState.phase, 'live');
    assert.doesNotMatch(JSON.stringify(liveState.updated.slice(updBeforePriv)), /SecretBoardCall|Zoom/);
    await advanceBy(60_000);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 2b. Privacy revocation during boundary delayWantAgent fails closed (stops view, zero leaked live update)
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvRev = new NativeLiveView();
    lvRev.enabled = true;
    lvRev.lockDetails = true;
    assert.equal(await lvRev.syncMeetingsFromSchedule([
      { id: 'm-rev-b', title: 'BoundaryRevokeSecret', provider: 'Zoom', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let waEntered;
    const waEnteredP = new Promise((r) => { waEntered = r; });
    let releaseWa;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waEntered();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { releaseWa = r; });
    const updBeforeRev = liveState.updated.length;
    const advP = advanceBy(60_000);
    await waEnteredP;
    const offP = lvRev.setLockDetails(false);
    releaseWa();
    liveState.delayWantAgent = null;
    await Promise.all([advP, offP]);
    assert.doesNotMatch(JSON.stringify(liveState.updated.slice(updBeforeRev)), /BoundaryRevokeSecret/);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 3a. stopMeeting('hub-a') cancels pending timer (zero native calls when advancing past start/end)
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvStop = new NativeLiveView();
    lvStop.enabled = true;
    lvStop.lockDetails = true;
    assert.equal(await lvStop.syncMeetingsFromSchedule([
      { id: 'm-stop-t', title: 'Stop Cancel', provider: 'Meet', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    assert.equal(timers.size, 1);
    await lvStop.stopMeeting('hub-a');
    assert.equal(timers.size, 0);
    const callsBefore = liveState.started.length + liveState.updated.length + liveState.stopped.length;
    await advanceBy(180_000);
    assert.equal(liveState.started.length + liveState.updated.length + liveState.stopped.length, callsBefore);

    // 3b. Replacing Hub A with Hub B cancels Hub A's timer and schedules Hub B's timer
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvRep = new NativeLiveView();
    lvRep.enabled = true;
    lvRep.lockDetails = true;
    assert.equal(await lvRep.syncMeetingsFromSchedule([
      { id: 'm-rep-a', title: 'Hub A Short', provider: 'Meet', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    assert.equal(await lvRep.syncMeetingsFromSchedule([
      { id: 'm-rep-b', title: 'Hub B Long', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 300_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b'), true);
    assert.equal(timers.size, 1);
    await advanceBy(120_000);
    assert.equal(lvRep.meetingActive, true);
    assert.equal(lvRep.meetingState.meetingId, 'm-rep-b');
    await advanceBy(180_000);
    assert.equal(lvRep.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 4. Failed cross-hub replacement (!systemOn) preserves Hub A's boundary timer so Hub A still expires
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvSys = new NativeLiveView();
    lvSys.enabled = true;
    lvSys.lockDetails = true;
    assert.equal(await lvSys.syncMeetingsFromSchedule([
      { id: 'm-sys-a', title: 'Sys Keep A', provider: 'Meet', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    liveState.systemEnabled = false;
    assert.equal(await lvSys.syncMeetingsFromSchedule([
      { id: 'm-sys-b', title: 'Sys Fail B', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 300_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b'), false);
    assert.equal(timers.size, 1);
    await advanceBy(60_000);
    assert.equal(lvSys.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 5a. Transient updateLiveView failure (1003500099) does NOT tight-loop, yet still expires cleanly at endsAtMs
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvErr = new NativeLiveView();
    lvErr.enabled = true;
    lvErr.lockDetails = true;
    assert.equal(await lvErr.syncMeetingsFromSchedule([
      { id: 'm-err-b', title: 'Transient Err', provider: 'Zoom', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    liveState.updateErrorCode = 1003500099;
    await advanceBy(60_000);
    assert.equal(lvErr.meetingStatusCode, 'live_view_unavailable');
    assert.equal(lvErr.meetingActive, true);
    assert.equal(timers.size, 1);
    // Advance up to just before endMs -> no tight-loop retry timer
    await advanceBy(59_000);
    assert.equal(lvErr.meetingActive, true);
    await advanceBy(1_000);
    assert.equal(lvErr.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 5b. 1003500009 on boundary transition clears published state without calling startLiveView
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvGone = new NativeLiveView();
    lvGone.enabled = true;
    lvGone.lockDetails = true;
    assert.equal(await lvGone.syncMeetingsFromSchedule([
      { id: 'm-gone-b', title: 'Dismissed View', provider: 'Zoom', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    const startsBeforeGone = liveState.started.length;
    liveState.updateErrorCode = 1003500009;
    await advanceBy(60_000);
    assert.equal(lvGone.meetingActive, false);
    assert.equal(liveState.started.length, startsBeforeGone);
    assert.equal(timers.size, 0);

    // 6a. P2-R16-01: Delayed successful startLiveView crossing endsAtMs schedules immediate expiration (delay 0)
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvLatStart = new NativeLiveView();
    lvLatStart.enabled = true;
    lvLatStart.lockDetails = true;
    let stEnter;
    const stEnterP = new Promise((r) => { stEnter = r; });
    let relSt;
    liveState.onStartEntered = () => stEnter();
    liveState.delayStartLiveView = new Promise((r) => { relSt = r; });
    const pubLatP = lvLatStart.syncMeetingsFromSchedule([
      { id: 'm-lat-start', title: 'Slow Start', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a');
    await stEnterP;
    fakeNow += 30_000;
    relSt();
    liveState.delayStartLiveView = null;
    assert.equal(await pubLatP, true);
    assert.equal(timers.size, 1);
    await advanceBy(0);
    assert.equal(lvLatStart.meetingActive, false, 'expired meeting after slow startLiveView must stop immediately without extra wait');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 6b. P2-R16-01: Delayed successful updateLiveView during boundary crossing endsAtMs stops immediately
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvLatUpd = new NativeLiveView();
    lvLatUpd.enabled = true;
    lvLatUpd.lockDetails = true;
    assert.equal(await lvLatUpd.syncMeetingsFromSchedule([
      { id: 'm-lat-upd', title: 'Slow Boundary Update', provider: 'Zoom', startMs: fakeNow + 60_000, endMs: fakeNow + 65_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let buEnter;
    const buEnterP = new Promise((r) => { buEnter = r; });
    let relBu;
    liveState.onUpdateEntered = () => buEnter();
    liveState.delayUpdateLiveView = new Promise((r) => { relBu = r; });
    const advBuP = advanceBy(60_000);
    await buEnterP;
    fakeNow += 30_000;
    relBu();
    liveState.delayUpdateLiveView = null;
    await advBuP;
    assert.equal(timers.size, 1);
    await advanceBy(0);
    assert.equal(lvLatUpd.meetingActive, false, 'expired meeting after slow boundary updateLiveView must stop immediately');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 7a. P2-R16-02: Unrelated stopMeeting('hub-b') while boundary suspended in WantAgent rearms Hub A's timer
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvUnrelWa = new NativeLiveView();
    lvUnrelWa.enabled = true;
    lvUnrelWa.lockDetails = true;
    assert.equal(await lvUnrelWa.syncMeetingsFromSchedule([
      { id: 'm-unrel-wa', title: 'Hub A Keep WA', provider: 'Meet', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let waU;
    const waUP = new Promise((r) => { waU = r; });
    let relWaU;
    liveState.onWantAgentEntered = (info) => {
      if (info?.requestCode !== MEETING_LIVE_VIEW_ID) return false;
      waU();
      return true;
    };
    liveState.delayWantAgent = new Promise((r) => { relWaU = r; });
    const advUP = advanceBy(60_000);
    await waUP;
    const stopBP = lvUnrelWa.stopMeeting('hub-b');
    relWaU();
    liveState.delayWantAgent = null;
    await Promise.all([advUP, stopBP]);
    assert.equal(lvUnrelWa.meetingActive, true);
    assert.equal(timers.size, 1, 'unrelated scoped stop must rearm consumed boundary timer');
    await advanceBy(60_000);
    assert.equal(lvUnrelWa.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 7b. P2-R16-02: Unrelated stopMeeting('hub-b') while boundary suspended in updateLiveView rearms Hub A's timer
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvUnrelUpd = new NativeLiveView();
    lvUnrelUpd.enabled = true;
    lvUnrelUpd.lockDetails = true;
    assert.equal(await lvUnrelUpd.syncMeetingsFromSchedule([
      { id: 'm-unrel-u', title: 'Hub A Keep Upd', provider: 'Meet', startMs: fakeNow + 60_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let uUn;
    const uUnP = new Promise((r) => { uUn = r; });
    let relUUn;
    liveState.onUpdateEntered = () => uUn();
    liveState.delayUpdateLiveView = new Promise((r) => { relUUn = r; });
    const advUnP = advanceBy(60_000);
    await uUnP;
    const stopBUnP = lvUnrelUpd.stopMeeting('hub-b');
    relUUn();
    liveState.delayUpdateLiveView = null;
    await Promise.all([advUnP, stopBUnP]);
    assert.equal(lvUnrelUpd.meetingActive, true);
    assert.equal(timers.size, 1, 'unrelated scoped stop after updateLiveView must rearm timer');
    await advanceBy(60_000);
    assert.equal(lvUnrelUpd.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 7c. P2-R16-02: Expired cross-hub replacement preserves Hub A's timer so Hub A still expires
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvExpRep = new NativeLiveView();
    lvExpRep.enabled = true;
    lvExpRep.lockDetails = true;
    assert.equal(await lvExpRep.syncMeetingsFromSchedule([
      { id: 'm-keep-a', title: 'Keep A', provider: 'Meet', startMs: fakeNow - 10_000, endMs: fakeNow + 120_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    let enExp;
    const enExpP = new Promise((r) => { enExp = r; });
    let relEnExp;
    liveState.onIsEnabledEntered = () => enExp();
    liveState.delayIsEnabled = new Promise((r) => { relEnExp = r; });
    const repExpP = lvExpRep.syncMeetingsFromSchedule([
      { id: 'm-exp-b', title: 'Expire B', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 5_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b');
    await enExpP;
    fakeNow += 20_000;
    relEnExp();
    liveState.delayIsEnabled = null;
    assert.equal(await repExpP, false);
    assert.equal(lvExpRep.meetingActive, true);
    assert.equal(timers.size, 1);
    await advanceBy(100_000);
    assert.equal(lvExpRep.meetingActive, false);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);

    // 8. P2-R16-03: Transient expiration stopLiveView failure schedules bounded-backoff stop-only retry
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvRetryStop = new NativeLiveView();
    lvRetryStop.enabled = true;
    lvRetryStop.lockDetails = true;
    assert.equal(await lvRetryStop.syncMeetingsFromSchedule([
      { id: 'm-retry-exp', title: 'Retry Stop Expire', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    const startsBeforeRetry = liveState.started.length;
    const updatesBeforeRetry = liveState.updated.length;
    liveState.stopErrorCode = 1003500099;
    await advanceBy(60_000);
    assert.equal(lvRetryStop.meetingActive, true, 'meeting stays tracked after transient expiration stop failure');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true);
    assert.equal(timers.size, 1, 'bounded-backoff stop retry timer must be scheduled');
    await advanceBy(4_999);
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), true, 'retry must wait for backoff delay');
    await advanceBy(1);
    assert.equal(lvRetryStop.meetingActive, false, 'automatic stop-only retry must remove expired view');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.equal(liveState.started.length, startsBeforeRetry, 'stop retry must never call startLiveView');
    assert.equal(liveState.updated.length, updatesBeforeRetry, 'stop retry must never call updateLiveView');
    assert.equal(timers.size, 0);

    // 9. P2-R17-02: Repeated failed explicit teardowns before the first 5s retry do NOT exhaust retry budget
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvNoExhaust = new NativeLiveView();
    lvNoExhaust.enabled = true;
    lvNoExhaust.lockDetails = true;
    assert.equal(await lvNoExhaust.syncMeetingsFromSchedule([
      { id: 'm-noex', title: 'No Exhaust', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    liveState.stopErrorCode = 1003500099;
    await advanceBy(60_000);
    assert.equal(lvNoExhaust.meetingActive, true);
    assert.equal(timers.size, 1);
    const firstDeadline = [...timers.values()][0].at;
    for (let i = 0; i < 5; i++) {
      await advanceBy(500);
      liveState.stopErrorCode = 1003500099;
      await lvNoExhaust.stopNow('hub-a');
      assert.equal(lvNoExhaust.meetingActive, true);
      assert.equal(timers.size, 1);
      assert.equal([...timers.values()][0].at, firstDeadline, 'repeated explicit teardown failure must preserve existing retry deadline');
    }
    liveState.stopErrorCode = 0;
    await advanceBy(firstDeadline - fakeNow);
    assert.equal(lvNoExhaust.meetingActive, false, 'first automatic retry must execute and remove view');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.equal(timers.size, 0);

    // 10. P2-R17-01: Cleanup retry skipped during pending expiring Hub B publish is rearmed when Hub B exits
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvRearm = new NativeLiveView();
    lvRearm.enabled = true;
    lvRearm.lockDetails = true;
    assert.equal(await lvRearm.syncMeetingsFromSchedule([
      { id: 'm-rearm-a', title: 'Rearm A', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-a', 'mgr-a'), true);
    liveState.stopErrorCode = 1003500099;
    await advanceBy(60_000);
    assert.equal(lvRearm.meetingActive, true);
    assert.equal(timers.size, 1);
    let enRearm;
    const enRearmP = new Promise((r) => { enRearm = r; });
    let relEnRearm;
    liveState.onIsEnabledEntered = () => enRearm();
    liveState.delayIsEnabled = new Promise((r) => { relEnRearm = r; });
    const hubBP = lvRearm.syncMeetingsFromSchedule([
      { id: 'm-rearm-b', title: 'Expiring B', provider: 'Meet', startMs: fakeNow - 10_000, endMs: fakeNow + 2_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ], fakeNow, 'hub-b', 'mgr-b');
    await enRearmP;
    // Fire the 5s cleanup retry timer while Hub B publish is suspended in delayIsEnabled -> skips without clearing
    await advanceBy(5_000);
    assert.equal(lvRearm.meetingActive, true);
    assert.equal(timers.size, 0, 'retry fired and skipped while publish pending');
    // Now Hub B expires and exits -> must rearm Hub A's cleanup retry!
    relEnRearm();
    liveState.delayIsEnabled = null;
    assert.equal(await hubBP, false);
    assert.equal(timers.size, 0, 'queued retry remains in-flight behind expiring publish without scheduling a duplicate timer');
    await advanceBy(0);
    assert.equal(lvRearm.meetingActive, false, 'queued stop-only retry must execute after expiring publish and remove Hub A');
    assert.equal(liveState.nativeViews.has(MEETING_LIVE_VIEW_ID), false);
    assert.equal(timers.size, 0);

    // 11. P2-R17-03: Swarm privacy cleanup retries automatically (stop-only, executed-count, rearmed after failed Hub B publish)
    resetMock();
    timers.clear();
    fakeNow = baseNow;
    const lvSwRetry = new NativeLiveView();
    lvSwRetry.enabled = true;
    lvSwRetry.lockDetails = true;
    assert.equal(await lvSwRetry.startOrUpdateSwarm({
      phase: 'active', swarmId: 'sw-r18', title: 'PrivateSwarmR18', machine: 'mac', session: 's1',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
    }, fakeNow, 'hub-a', 'mgr-a'), true);
    const swStartsBefore = liveState.started.length;
    liveState.updateErrorCode = 1003500099;
    liveState.stopErrorCode = 1003500099;
    await lvSwRetry.setLockDetails(false);
    const swUpdatesAfterFail = liveState.updated.length;
    assert.equal(lvSwRetry.swarmActive, true);
    assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), true);
    assert.equal(timers.size, 1, 'swarm cleanup retry must be scheduled after privacy downgrade + stop failure');
    const swDeadline = [...timers.values()][0].at;
    // Repeated failed explicit stops must preserve deadline and not exhaust budget
    for (let i = 0; i < 5; i++) {
      await advanceBy(400);
      liveState.stopErrorCode = 1003500099;
      await lvSwRetry.stopSwarm('hub-a');
      assert.equal(timers.size, 1);
      assert.equal([...timers.values()][0].at, swDeadline);
    }
    // Failing Hub B publish while retry fires -> rearm retry
    let swEnB;
    const swEnBP = new Promise((r) => { swEnB = r; });
    let relSwEnB;
    liveState.onIsEnabledEntered = () => swEnB();
    liveState.delayIsEnabled = new Promise((r) => { relSwEnB = r; });
    liveState.systemEnabled = false;
    const swBP = lvSwRetry.startOrUpdateSwarm({
      phase: 'active', swarmId: 'sw-r18-b', title: 'Fail B', machine: 'mac', session: 's2',
      workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: false
    }, fakeNow, 'hub-b', 'mgr-b');
    await swEnBP;
    await advanceBy(swDeadline - fakeNow);
    assert.equal(timers.size, 0, 'swarm retry skipped while publish pending');
    liveState.stopErrorCode = 1003500099;
    relSwEnB();
    liveState.delayIsEnabled = null;
    assert.equal(await swBP, false);
    assert.equal(timers.size, 0, 'queued swarm retry remains in-flight behind failed publish without scheduling a duplicate timer');
    liveState.systemEnabled = true;
    liveState.stopErrorCode = 0;
    await advanceBy(0);
    assert.equal(lvSwRetry.swarmActive, false, 'queued swarm stop-only retry must execute after failed publish and remove unredacted view');
    assert.equal(liveState.nativeViews.has(SWARM_LIVE_VIEW_ID), false);
    assert.equal(liveState.started.length, swStartsBefore, 'swarm cleanup retry must never call startLiveView');
    assert.equal(liveState.updated.length, swUpdatesAfterFail, 'swarm cleanup retry must never call updateLiveView');
    assert.equal(timers.size, 0);

    // 12. P2-R18-01 & P3-R18-01: Suspended explicit teardown across retry deadline never schedules duplicate timer;
    // exact 5s / 15s / 60s / 300s backoff and stops after exactly 4 automatic executions (both Meeting & Swarm)
    for (const kind of ['meeting', 'swarm']) {
      resetMock();
      timers.clear();
      fakeNow = baseNow;
      const lvBackoff = new NativeLiveView();
      lvBackoff.enabled = true;
      lvBackoff.lockDetails = true;
      if (kind === 'meeting') {
        assert.equal(await lvBackoff.syncMeetingsFromSchedule([
          { id: 'm-bo', title: 'Backoff Meeting', provider: 'Zoom', startMs: fakeNow - 10_000, endMs: fakeNow + 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
        ], fakeNow, 'hub-a', 'mgr-a'), true);
        liveState.stopErrorCode = 1003500099;
        await advanceBy(60_000);
      } else {
        assert.equal(await lvBackoff.startOrUpdateSwarm({
          phase: 'active', swarmId: 'sw-bo', title: 'Backoff Swarm', machine: 'mac', session: 's1',
          workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1, lockDetails: true
        }, fakeNow, 'hub-a', 'mgr-a'), true);
        liveState.updateErrorCode = 1003500099;
        liveState.stopErrorCode = 1003500099;
        await lvBackoff.setLockDetails(false);
      }
      assert.equal(timers.size, 1, `${kind} initial 5s retry armed`);
      assert.equal([...timers.values()][0].at - fakeNow, 5_000);

      // Suspend an explicit teardown across the 5s deadline -> timer fires & queues retry, teardown fails -> NO duplicate 5s timer!
      let stopEnt;
      const stopEntP = new Promise((r) => { stopEnt = r; });
      let relStop;
      liveState.onStopEntered = () => stopEnt();
      liveState.delayStopLiveView = new Promise((r) => { relStop = r; });
      liveState.stopErrorCode = 1003500099;
      const expStopP = lvBackoff.stopNow('hub-a');
      await stopEntP;
      await advanceBy(5_000);
      assert.equal(timers.size, 0, `${kind} queued retry has consumed timer handle`);
      relStop();
      liveState.delayStopLiveView = null;
      liveState.stopErrorCode = 1003500099;
      const stopAttemptsBeforeAuto = liveState.stopAttempts; // includes initiating + in-flight explicit teardown
      // Ensure the queued 1st automatic retry also fails deterministically with 1003500099
      liveState.onStopEntered = () => { liveState.stopErrorCode = 1003500099; };
      await expStopP;
      await advanceBy(0);
      assert.equal(liveState.stopAttempts - stopAttemptsBeforeAuto, 1, `${kind} exactly 1 automatic stop executed`);
      assert.equal(timers.size, 1, `${kind} single backoff timer armed after queued retry failed`);
      assert.equal([...timers.values()][0].at - fakeNow, 15_000, `${kind} 2nd retry delay must be 15s (not reset to 5s)`);

      // Execute retries 2 (15s), 3 (60s), and 4 (300s) -> after 4th execution, budget exhausted (0 timers)
      liveState.stopErrorCode = 1003500099;
      await advanceBy(15_000);
      assert.equal(liveState.stopAttempts - stopAttemptsBeforeAuto, 2, `${kind} 2 automatic stops executed`);
      assert.equal(timers.size, 1);
      assert.equal([...timers.values()][0].at - fakeNow, 60_000, `${kind} 3rd retry delay must be 60s`);

      liveState.stopErrorCode = 1003500099;
      await advanceBy(60_000);
      assert.equal(liveState.stopAttempts - stopAttemptsBeforeAuto, 3, `${kind} 3 automatic stops executed`);
      assert.equal(timers.size, 1);
      assert.equal([...timers.values()][0].at - fakeNow, 300_000, `${kind} 4th retry delay must be 300s`);

      liveState.stopErrorCode = 1003500099;
      await advanceBy(300_000);
      assert.equal(liveState.stopAttempts - stopAttemptsBeforeAuto, 4, `${kind} exactly 4 automatic stop executions occurred`);
      assert.equal(timers.size, 0, `${kind} retry budget must be exhausted after exactly 4 automatic executions`);
      assert.equal(kind === 'meeting' ? lvBackoff.meetingActive : lvBackoff.swarmActive, true);
    }

    // 13. P2-R19-01: Conflicting schedule entries sharing a meeting ID fail closed in both orderings & missing privacy
    const pubEntry = { id: 'm-conflict', title: 'ConflictSecret', provider: 'Zoom', startMs: baseNow - 10_000, endMs: baseNow + 600_000, allDay: false, autoJoinEnabled: false, isPrivate: false };
    const privEntry = { id: 'm-conflict', title: 'ConflictSecret', provider: 'Zoom', startMs: baseNow - 60_000, endMs: baseNow + 300_000, allDay: false, autoJoinEnabled: false, isPrivate: true };
    const missingEntry = { id: 'm-conflict', title: 'ConflictSecret', provider: 'Zoom', startMs: baseNow - 60_000, endMs: baseNow + 300_000, allDay: false, autoJoinEnabled: false };
    const nullEntry = { id: 'm-conflict', title: 'ConflictSecret', provider: 'Zoom', startMs: baseNow - 60_000, endMs: baseNow + 300_000, allDay: false, autoJoinEnabled: false, isPrivate: null };
    for (const [label, entries] of [
      ['pub_then_priv', [pubEntry, privEntry]],
      ['priv_then_pub', [privEntry, pubEntry]],
      ['pub_then_missing', [pubEntry, missingEntry]],
      ['null_then_pub', [nullEntry, pubEntry]]
    ]) {
      const derived = deriveMeetingLiveStateFromSchedule(entries, true, baseNow);
      assert.equal(derived.lockDetails, false, `${label}: conflicting privacy metadata must withhold disclosure`);
      resetMock();
      timers.clear();
      fakeNow = baseNow;
      const lvConf = new NativeLiveView();
      lvConf.enabled = true;
      lvConf.lockDetails = true;
      assert.equal(await lvConf.syncMeetingsFromSchedule(entries, fakeNow, 'hub-a', 'mgr-a'), true);
      assert.doesNotMatch(JSON.stringify(liveState.nativeViews.get(MEETING_LIVE_VIEW_ID)), /ConflictSecret|Zoom/, `${label}: native view must be redacted`);
    }
  } finally {
    Date.now = origDateNow;
    globalThis.setTimeout = origSetTimeout;
    globalThis.clearTimeout = origClearTimeout;
  }
});

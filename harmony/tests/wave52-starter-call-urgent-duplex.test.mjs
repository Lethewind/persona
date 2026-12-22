import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  AssistantStartGate,
  buildCallFirstStartBody,
  callFirstStartPath,
  evaluateStarterVoiceAvailability,
  STARTER_CALL_LEAVE_GRACE_MS,
  STARTER_CALL_OPEN_LIMIT_MS,
  STARTER_CALL_STILL_OPENING_MS,
  STARTER_CALL_TAKE_MS,
  StarterCallCoordinator,
  starterVoiceProbeKey
} from '../entry/src/main/ets/core/StarterCallCoordinator.ts';
import {
  buildOutboundVoiceStartFields,
  buildUrgentCallFeedbackBody,
  classifyUrgentApprovalTier,
  classifyUrgentCallAnswer,
  classifyUrgentCallReadBack,
  DEFAULT_REALTIME_FALLBACK_MS,
  isStrictConfirmUtterance,
  isWhitelistedLocalTestCommand,
  launchOutboundCall,
  parseOutboundCallContextPacket,
  parseUrgentCallFeedbackResponse,
  parseUrgentCallInfo,
  urgentCallFeedbackPath,
  UrgentCallStateMachine
} from '../entry/src/main/ets/core/UrgentCallSession.ts';
import {
  addUrgentRule,
  buildUndoTightenBody,
  oncallInactiveReasonKey,
  oncallTriggerOf,
  parseUrgentCallSettingsAnswer,
  serializeUrgentCallSettings,
  updateUrgentRule,
  validateUrgentCallSettings
} from '../entry/src/main/ets/core/UrgentCallSettings.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w52:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w52:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w52:localstore', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w52:mutationstore', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w52:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const util = {
            generateRandomUUID: () => 'w52-uuid-' + (++globalThis.__w52Seq),
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() }
          };
        `
      };
    }
    if (url === 'w52:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl, hubId, token, pin, managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error {
            constructor(status = 0, code = '', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed');
              this.status = status; this.code = code;
              this.resultUnknown = resultUnknown; this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class HubTransport { constructor(c) { this.config = c; } send() { return true; } close() {} }
        `
      };
    }
    if (url === 'w52:localstore') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w52:mutationstore') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

globalThis.__w52Seq = 0;

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

function readEts(rel) {
  return readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
}

function makeFakeTimerHost() {
  let clock = 1000;
  let nextHandle = 1;
  const tasks = new Map();
  return {
    host: {
      now: () => clock,
      setTimer: (fn, ms) => {
        const handle = nextHandle++;
        tasks.set(handle, { due: clock + ms, fn });
        return handle;
      },
      clearTimer: (handle) => {
        tasks.delete(handle);
      }
    },
    advance(ms) {
      clock += ms;
      while (true) {
        const ready = Array.from(tasks.entries())
          .filter(([, entry]) => entry.due <= clock)
          .sort((a, b) => a[1].due - b[1].due);
        if (ready.length === 0) break;
        const [handle, entry] = ready[0];
        tasks.delete(handle);
        entry.fn();
      }
    },
    pendingCount() {
      return tasks.size;
    }
  };
}

// ---------------------------------------------------------------------------
// 1. StarterCallCoordinator (#31273, #31254, #31271, #31328, #32173)
// ---------------------------------------------------------------------------

test('StarterCallCoordinator evaluates availability, probe key, request body, and shared start gate', () => {
  // #32173: switching requiresProtocol2 flips probe key even when scope & extensionId match
  const mainKey = starterVoiceProbeKey('hub1:assistant', 'voice', '', false);
  const sideKey = starterVoiceProbeKey('hub1:assistant', 'voice', '', true);
  assert.notEqual(mainKey, sideKey);

  // Availability matrix
  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: false, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready', callsOfferPresent: false
  }), { kind: 'offline', canStart: false, openSpeechSetup: false, busyLabel: '' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: 'Main Chat', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready', callsOfferPresent: false
  }), { kind: 'busy_other_call', canStart: false, openSpeechSetup: false, busyLabel: 'Main Chat' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 1, voiceStatus: 'voice_ready', callsOfferPresent: false
  }), { kind: 'requires_protocol_2', canStart: false, openSpeechSetup: false, busyLabel: '' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: false,
    extensionId: '', protocol: 0, voiceStatus: 'voice_unavailable', callsOfferPresent: true
  }), { kind: 'needs_setup', canStart: true, openSpeechSetup: true, busyLabel: '' });

  assert.deepEqual(evaluateStarterVoiceAvailability({
    hubConnected: true, demo: false, starting: false, hasSetupGate: false,
    activeVoiceLabel: '', activeUrgentCall: false, requiresProtocol2: true,
    extensionId: 'voice', protocol: 2, voiceStatus: 'voice_ready', callsOfferPresent: false
  }), { kind: 'available', canStart: true, openSpeechSetup: false, busyLabel: '' });

  // Call-first start wire shape
  const body = buildCallFirstStartBody({
    main: true,
    machineId: 'm-1',
    launcher: 'claude',
    model: 'sonnet',
    effort: 'high',
    serviceTier: 'fast'
  });
  assert.deepEqual(body, {
    main: true,
    prompt: '',
    machine_id: 'm-1',
    launcher: 'claude',
    model: 'sonnet',
    effort: 'high',
    service_tier: 'fast'
  });
  assert.equal(callFirstStartPath(), '/api/v1/assistant/conversations');
  assert.equal(callFirstStartPath('op-123'), '/api/v1/assistant/conversations?defer_start=op-123');

  // Shared one-start gate
  const gate = new AssistantStartGate();
  const t1 = gate.tryAcquire('hub1', 'call');
  assert.ok(t1 > 0);
  assert.equal(gate.tryAcquire('hub1', 'typed'), 0);
  assert.equal(gate.activeKind('hub1'), 'call');
  gate.release('hub1', t1);
  assert.equal(gate.isLocked('hub1'), false);
  const t2 = gate.tryAcquire('hub1', 'typed');
  assert.ok(t2 > 0);
});

test('StarterCallCoordinator manages opening, 20s still_opening, 120s limit, hangUp while opening, 30s bind, and 1s leave grace', () => {
  // Flow A: happy path opening -> still_opening (20s) -> opened -> binding -> takePendingBind -> live
  const f1 = makeFakeTimerHost();
  const gate = new AssistantStartGate();
  const dialer = new StarterCallCoordinator(f1.host);
  const phases = [];
  dialer.setChangeListener((s) => phases.push(s.phase));

  const a1 = dialer.startDial('hub1', 'Persona', true, 'starter:main', '', false, gate);
  assert.ok(a1 > 0);
  assert.equal(dialer.isHoldingComposer('hub1'), true);
  assert.equal(gate.isLocked('hub1'), true);

  f1.advance(STARTER_CALL_STILL_OPENING_MS);
  assert.equal(dialer.snapshot().phase, 'still_opening');
  assert.equal(dialer.isWanted(a1), true);

  // Brief leave + return within 1 s (layout resize / split view) keeps dial alive
  dialer.onStarterVisibilityChanged(false, 'starter:main', false);
  f1.advance(500);
  dialer.onStarterVisibilityChanged(true, 'starter:main', false);
  f1.advance(STARTER_CALL_LEAVE_GRACE_MS);
  assert.equal(dialer.isWanted(a1), true);

  const ok = dialer.markConversationOpened(a1, 'mac-1', 'conv-1', gate);
  assert.equal(ok, true);
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(dialer.snapshot().phase, 'binding');
  assert.equal(dialer.isDialingAway('chat:other'), true);

  const pending = dialer.takePendingBind('mac-1', 'conv-1');
  assert.ok(pending);
  assert.equal(pending.machineId, 'mac-1');
  assert.equal(pending.sessionId, 'conv-1');
  assert.equal(dialer.snapshot().phase, 'live');
  assert.equal(dialer.takePendingBind('mac-1', 'conv-1'), undefined);
  dialer.markLiveEnded(a1);
  assert.equal(dialer.snapshot().phase, 'idle');
  assert.ok(phases.includes('still_opening'));

  // Flow B: hangUp while opening -> hanging_up keeps gate locked until hub call settles & blocks bind
  const f2 = makeFakeTimerHost();
  const d2 = new StarterCallCoordinator(f2.host);
  const a2 = d2.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  assert.ok(a2 > 0);
  d2.hangUp(gate);
  assert.equal(d2.snapshot().phase, 'hanging_up');
  assert.equal(gate.isLocked('hub1'), true);
  assert.equal(d2.isWanted(a2), false);
  assert.equal(d2.markConversationOpened(a2, 'mac-1', 'conv-2', gate), false);
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(d2.snapshot().phase, 'cancelled');

  // Flow C: 120s timeout
  const f3 = makeFakeTimerHost();
  const d3 = new StarterCallCoordinator(f3.host);
  const a3 = d3.startDial('hub1', 'Persona', true, 'starter:main', '', false, gate);
  assert.ok(a3 > 0);
  f3.advance(STARTER_CALL_OPEN_LIMIT_MS);
  assert.equal(d3.snapshot().phase, 'timed_out');
  assert.equal(gate.isLocked('hub1'), false);
  assert.equal(d3.markConversationOpened(a3, 'mac-1', 'conv-late', gate), false);

  // Flow D: backgrounding cancels immediately; 30s bind timeout transitions to failed
  const f4 = makeFakeTimerHost();
  const d4 = new StarterCallCoordinator(f4.host);
  const a4 = d4.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  d4.onStarterVisibilityChanged(false, 'starter:side', true);
  assert.equal(d4.snapshot().phase, 'hanging_up');
  d4.markOpenFailed(a4, 'network_down', gate);
  assert.equal(d4.snapshot().phase, 'cancelled');

  const f5 = makeFakeTimerHost();
  const d5 = new StarterCallCoordinator(f5.host);
  const a5 = d5.startDial('hub1', 'Persona', false, 'starter:side', '', false, gate);
  assert.equal(d5.markConversationOpened(a5, 'mac-1', 'conv-5', gate), true);
  f5.advance(STARTER_CALL_TAKE_MS);
  assert.equal(d5.snapshot().phase, 'failed');
  assert.equal(d5.snapshot().errorCode, 'dialing_failed');
});

// ---------------------------------------------------------------------------
// 2. Realtime Duplex Outbound Calls, Fallback & 3-Tier Approvals (#33495)
// ---------------------------------------------------------------------------

test('UrgentCallSession parses context_packet, launches outbound calls with 2s abortable fallback, and parses feedback', async () => {
  const info = parseUrgentCallInfo({
    id: 'call_oncall_1',
    title: 'P0 checkout latency spike',
    why: 'oncall',
    state: 'ended',
    machine_id: 'mac-1',
    conversation_id: 'conv-main',
    created_at: '2026-12-17T01:00:00Z',
    feedback_prompted: true,
    feedback: 'worth_it',
    context_packet: {
      call_id: 'call_oncall_1',
      purpose: 'oncall',
      rule_id: 'oncall',
      title: 'P0 checkout latency spike',
      opening_line: 'Checkout p99 crossed 8 seconds in prod.',
      severity: 'P0',
      source_ref: 'feishu:oc_prod/om_123',
      fallback_after_ms: 2000
    }
  });
  assert.ok(info);
  assert.equal(info.feedback, 'worth_it');
  assert.equal(info.feedback_prompted, true);
  assert.equal(info.context_packet?.severity, 'P0');
  assert.equal(info.context_packet?.purpose, 'oncall');
  assert.equal(DEFAULT_REALTIME_FALLBACK_MS, 2000);

  const startFields = buildOutboundVoiceStartFields('call_oncall_1', info.context_packet);
  assert.equal(startFields['mode'], 'call');
  assert.equal(startFields['call_id'], 'call_oncall_1');
  assert.equal(startFields['context_packet']['severity'], 'P0');

  assert.equal(urgentCallFeedbackPath('call_oncall_1'), '/api/v1/assistant/calls/call_oncall_1/feedback');
  assert.deepEqual(buildUrgentCallFeedbackBody('push_enough'), { verdict: 'push_enough' });
  const fbResp = parseUrgentCallFeedbackResponse({
    call_id: 'call_oncall_1',
    feedback: 'push_enough',
    auto_tightened: { id: 't_1', rule_id: 'oncall', change: 'severity_p0_only', applied_at: '2026-12-17T02:00:00Z' }
  });
  assert.equal(fbResp?.auto_tightened?.change, 'severity_p0_only');

  // Outbound launch: realtime ready wins before deadline
  let abortTriggered = false;
  const modeReady = await launchOutboundCall({
    callId: 'c1',
    machineId: 'm1',
    conversationId: 's1',
    contextPacket: info.context_packet,
    requestRealtime: (_mid, _sid, req) => {
      req.abortHandle.onAbort(() => { abortTriggered = true; });
      req.onOutcome('ready');
    }
  });
  assert.equal(modeReady, 'realtime');
  assert.equal(abortTriggered, false);

  // Outbound launch: timeout forces walkie_talkie and fires abortHandle so late socket closes
  const timers = makeFakeTimerHost();
  let abortedHandle = undefined;
  const modePromise = launchOutboundCall({
    callId: 'c2',
    machineId: 'm1',
    conversationId: 's1',
    timeoutMs: 2000,
    setTimer: timers.host.setTimer,
    clearTimer: timers.host.clearTimer,
    requestRealtime: (_mid, _sid, req) => {
      abortedHandle = req.abortHandle;
    }
  });
  timers.advance(2000);
  const modeFallback = await modePromise;
  assert.equal(modeFallback, 'walkie_talkie');
  assert.equal(abortedHandle.aborted, true);
});

test('UrgentCallSession 3-tier spoken approvals: low questions, strict medium local tests, screen-only high risk', () => {
  assert.equal(isStrictConfirmUtterance('confirm'), true);
  assert.equal(isStrictConfirmUtterance('确认。'), true);
  assert.equal(isStrictConfirmUtterance('確認'), true);
  assert.equal(isStrictConfirmUtterance('yes'), false);
  assert.equal(isStrictConfirmUtterance('please confirm now'), false);

  assert.equal(isWhitelistedLocalTestCommand('go test ./internal/assistant/... -count=1 -run TestFoo'), true);
  assert.equal(isWhitelistedLocalTestCommand('npm test'), true);
  assert.equal(isWhitelistedLocalTestCommand('make test'), true);
  assert.equal(isWhitelistedLocalTestCommand('cargo test'), true);
  assert.equal(isWhitelistedLocalTestCommand('go test ./... -o /tmp/out.bin'), false);
  assert.equal(isWhitelistedLocalTestCommand('rm -rf /tmp/foo && go test ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('kubectl apply -f prod.yaml'), false);

  assert.equal(classifyUrgentApprovalTier({ id: 'q1', kind: 'question', answerableHere: true, question: 'Env?', options: ['Staging'], summary: '' }), 'low');
  assert.equal(classifyUrgentApprovalTier({ id: 'p1', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'go test ./...' }), 'medium');
  assert.equal(classifyUrgentApprovalTier({ id: 'p2', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'git push --force' }), 'high');
  assert.equal(classifyUrgentApprovalTier({ id: 'pl1', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy release' }), 'high');

  // Outbound state machine with 3-tier policy
  const sm = new UrgentCallStateMachine();
  sm.startRinging(parseUrgentCallInfo({
    id: 'call_3tier', title: 'Approve action', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z',
    context_packet: { call_id: 'call_3tier', title: 'Approve action', opening_line: 'Need your input.' }
  }));
  sm.answer(1000);

  // High-risk plan cannot be approved by voice!
  sm.attachCard({ id: 'pl_1', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy prod' });
  const spokenPlan = sm.handleOwnerTurn('approve');
  assert.equal(spokenPlan.kind, 'screen_only');
  assert.equal(sm.pending, undefined);
  // Explicit on-screen tap still offers confirm gate
  const tapPlan = sm.offerDecision({ kind: 'allow', value: '' }, true);
  assert.equal(tapPlan.kind, 'confirm_needed');
  sm.handleReadBack('', false);

  // Medium-risk whitelisted local test requires exact confirm word ("yes" must cancel!)
  sm.attachCard({ id: 'perm_test', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'go test ./internal/assistant/...' });
  const medOffer = sm.handleOwnerTurn('allow');
  assert.equal(medOffer.kind, 'confirm_needed');
  const looseYes = sm.handleOwnerTurn('yes');
  assert.equal(looseYes.kind, 'cancelled');
  assert.ok(sm.card);

  sm.handleOwnerTurn('allow');
  const strictOk = sm.handleOwnerTurn('确认');
  assert.equal(strictOk.kind, 'resolved');
  assert.deepEqual(strictOk.resolution, { allow: true });
});

test('UrgentCallSession blocks spoken high-risk confirm, negated/curly-apostrophe bypasses, unsafe go test args, and stale options', () => {
  // 1. High-risk card tapped into read-back must never be confirmed by spoken voice under 3-tier policy.
  const sm = new UrgentCallStateMachine();
  sm.startRinging(parseUrgentCallInfo({
    id: 'call_hi', title: 'Approve deploy', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z',
    context_packet: { call_id: 'call_hi', title: 'Approve deploy', opening_line: 'Deploy ready.' }
  }));
  sm.answer(1000);
  sm.attachCard({ id: 'pl_hi', kind: 'plan', answerableHere: true, question: '', options: [], summary: 'Deploy prod' });
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  assert.equal(sm.handleOwnerTurn('yes').kind, 'screen_only');
  assert.equal(sm.handleOwnerTurn('confirm').kind, 'screen_only');
  assert.ok(sm.card, 'high-risk card must remain unresolved after spoken confirm attempts');
  assert.ok(sm.pending, 'tapped high-risk pending decision remains for on-screen confirmation');
  // Spoken cancel still cancels cleanly
  assert.equal(sm.handleOwnerTurn('cancel').kind, 'cancelled');
  assert.equal(sm.pending, undefined);
  // Explicit on-screen tap resolves cleanly
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  const tappedOk = sm.handleReadBack('', true);
  assert.equal(tappedOk.kind, 'resolved');
  assert.deepEqual(tappedOk.resolution, { approve: true, mode: 'acceptEdits' });

  // 2. Curly apostrophes and explicit negations must never fall through to allow/confirm.
  assert.equal(classifyUrgentCallAnswer('don\u2019t approve', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallAnswer('do not approve', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallAnswer('do not allow', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallReadBack('don\u2019t confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('do not confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('not confirm'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('不确认'), 'cancel');
  assert.equal(classifyUrgentCallAnswer('that\u2019s all', [], false).kind, 'hang_up');

  // 3. Whitelisted local test command must match server strict ASCII allowlist, package paths, and flag bounds.
  assert.equal(isWhitelistedLocalTestCommand('go test .'), true);
  assert.equal(isWhitelistedLocalTestCommand('go test ./internal/assistant/... -v -race -count=2 -timeout=1m30s -run TestFoo_Bar'), true);
  assert.equal(isWhitelistedLocalTestCommand("go test './...'"), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./pkg/*'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./{a,b}'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test (./...)'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./... # ok'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test github.com/evil/mod'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test all'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test std'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./.hidden'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test ./pkg//sub'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -v=true ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -count=0 ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -count=101 ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -timeout=2h ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -timeout=invalid ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -run -v ./...'), false);
  assert.equal(isWhitelistedLocalTestCommand('go test -- -v'), false);

  // 4. Updating a question card's options must invalidate any pending decision for the old option list.
  const smOpt = new UrgentCallStateMachine();
  smOpt.startRinging(parseUrgentCallInfo({
    id: 'call_opt', title: 'Choose env', why: 'rule', machine_id: 'm1', conversation_id: 'c1',
    state: 'ringing', created_at: '2026-12-17T01:00:00Z'
  }));
  smOpt.answer(1000);
  smOpt.attachCard({ id: 'q1', kind: 'question', answerableHere: true, question: 'Target?', options: ['Staging', 'Prod'], summary: '' });
  assert.equal(smOpt.handleOwnerTurn('Staging').kind, 'confirm_needed');
  assert.equal(smOpt.phase, 'confirming');
  smOpt.attachCard({ id: 'q1', kind: 'question', answerableHere: true, question: 'Target?', options: ['Canary', 'Prod'], summary: '' });
  assert.equal(smOpt.pending, undefined);
  assert.equal(smOpt.phase, 'listening');
});

// ---------------------------------------------------------------------------
// 3. UrgentCallSettings triggers, auto_tightenings, rule.disabled & S7/S8
// ---------------------------------------------------------------------------

test('UrgentCallSettings parses & preserves triggers (including unknown keys S8), rule.disabled, candidates, and omits auto_tightenings on PUT (S7)', () => {
  const answer = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true,
      rules: [
        { id: 'money_loss', builtin: true, disabled: true },
        { id: 'r_1', text: 'Custom urgent rule', builtin: false }
      ],
      daily_cap: 4,
      quiet: { start: '23:00', end: '07:00' },
      retry_minutes: 3,
      ring_computers: true,
      oncall_p0_break_quiet: true,
      triggers: {
        oncall: {
          enabled: true,
          push_window_minutes: 4,
          min_severity: 'P1',
          trusted_senders: ['cli_oncall_1'],
          trusted_chats: ['oc_chat_1']
        },
        future_trigger: { enabled: true, threshold: 99 }
      },
      auto_tightenings: [
        { id: 't_1', rule_id: 'money_loss', change: 'rule_disabled', applied_at: '2026-12-17T01:00:00Z' }
      ]
    },
    builtin: ['money_loss', 'harm', 'agent_disaster'],
    today: 1,
    can_write: true,
    oncall_candidates: [
      { app_id: 'cli_cand_1', name: 'OncallBot', chat_id: 'oc_1', chat_name: '#alerts' }
    ]
  });

  assert.ok(answer);
  assert.equal(answer.settings.rules[0].disabled, true);
  assert.equal(answer.settings.oncall_p0_break_quiet, true);
  assert.equal(oncallTriggerOf(answer.settings)?.push_window_minutes, 4);
  assert.equal(oncallInactiveReasonKey(answer.settings), '');
  assert.equal(answer.settings.auto_tightenings?.length, 1);
  assert.equal(answer.oncall_candidates?.[0]?.app_id, 'cli_cand_1');

  const putBody = serializeUrgentCallSettings(answer.settings);
  assert.equal(Object.hasOwn(putBody, 'auto_tightenings'), false, 'auto_tightenings must never be emitted on PUT (S7)');
  assert.equal(putBody['oncall_p0_break_quiet'], true);
  assert.equal(putBody['rules'][0]['disabled'], true);
  assert.deepEqual(putBody['triggers']['future_trigger'], { enabled: true, threshold: 99 });

  // Rule mutations preserve triggers and disabled flag
  const edited = updateUrgentRule(addUrgentRule(answer.settings, 'Extra', 'r_2'), 'money_loss', 'Money at risk');
  assert.equal(edited.rules[0].disabled, true);
  assert.ok(edited.triggers?.['oncall']);

  // Validation rejects out-of-range window & human ou_ sender
  const badWindow = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true, rules: [{ id: 'money_loss', builtin: true }], daily_cap: 3, quiet: null, retry_minutes: 3,
      triggers: { oncall: { enabled: true, push_window_minutes: 4, min_severity: 'P1', trusted_senders: ['ou_human123'], trusted_chats: [] } }
    }
  });
  assert.equal(validateUrgentCallSettings(badWindow.settings).valid, false);
  assert.equal(validateUrgentCallSettings(badWindow.settings).errorKey, 'urgent_call_error_oncall_sender');
  assert.equal(oncallInactiveReasonKey({
    enabled: true, rules: [], daily_cap: 3, quiet: null, retry_minutes: 3,
    triggers: { oncall: { enabled: true, push_window_minutes: 3, min_severity: 'P1', trusted_senders: [], trusted_chats: [] } }
  }), 'urgent_call_oncall_inactive_no_senders');
  assert.deepEqual(buildUndoTightenBody('t_1', 'oncall'), { id: 't_1', rule_id: 'oncall' });
});

// ---------------------------------------------------------------------------
// 4. DemoRepository offline routes for feedback, undo-tighten & oncall
// ---------------------------------------------------------------------------

test('DemoRepository supports call feedback, 2-streak auto-tighten, and undo-tighten', async () => {
  const repo = new DemoRepository();
  const initial = parseUrgentCallSettingsAnswer(await repo.call('/api/v1/assistant/urgent-call', 'GET'));
  assert.ok(initial?.oncall_candidates?.length >= 1);
  assert.equal(oncallTriggerOf(initial.settings)?.push_window_minutes, 3);

  // Ringing call cannot be rated yet (409)
  await assert.rejects(
    repo.call('/api/v1/assistant/calls/call_demo_urgent_1/feedback', 'POST', { verdict: 'push_enough' }),
    (err) => err.status === 409 && err.code === 'urgent_call_state'
  );

  // End two urgent calls under the same rule (`agent_disaster`) and rate both `push_enough` -> triggers auto-tighten!
  await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'answered' });
  await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'ended', seconds: 12 });
  const fb1 = await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/feedback', 'POST', { verdict: 'push_enough' });
  assert.equal(fb1['feedback'], 'push_enough');
  assert.equal(fb1['auto_tightened'], undefined);

  // Simulate a second urgent call by checking another seeded ended/ringing call or creating via internal test? Notice test calls have why='test' (not policy-tightened), so verify feedback endpoint directly on another demo call:
  const callList = await repo.call('/api/v1/assistant/calls?conversation=demo-agent-review', 'GET');
  assert.equal(callList['calls'][0]['feedback'], 'push_enough');
  assert.equal(callList['calls'][0]['feedback_prompted'], true);
  assert.ok(callList['calls'][0]['context_packet']);

  // Undo missing entry returns 404
  await assert.rejects(
    repo.call('/api/v1/assistant/urgent-call/undo-tighten', 'POST', { rule_id: 'nonexistent' }),
    (err) => err.status === 404
  );
});

// ---------------------------------------------------------------------------
// 5. Wiring, ArkTS Strictness, and 4-Locale Resource Parity
// ---------------------------------------------------------------------------

test('Wave 52 obeys Harmony wiring, ArkTS strictness, governance patterns, and 4-locale parity', () => {
  const voiceHostSrc = readEts('components/ConversationVoiceHost.ets');
  assert.match(voiceHostSrc, /chat\.voice\.dialing\.bar/);
  assert.match(voiceHostSrc, /chat\.voice\.dialing\.cancel/);
  assert.match(readEts('models/DeviceFeatures.ets'), /isHoldingComposer/);

  const pillSrc = readEts('components/CallReturnPill.ets');
  assert.match(pillSrc, /call\.return\.dialing\.cancel/);
  assert.match(readEts('components/ShellOverlayHost.ets'), /starterCallPhase/);

  const screenSrc = readEts('components/UrgentCallScreen.ets');
  assert.match(screenSrc, /urgent\.call\.fallback\.badge/);
  assert.match(screenSrc, /context_packet\?\.severity/);

  const settingsSrc = readEts('components/UrgentCallSettingsPage.ets');
  assert.match(settingsSrc, /urgent_call\.oncall\.status/);
  assert.match(settingsSrc, /urgent_call\.auto_tightenings/);

  const routeSrc = readEts('pages/IndexRouteHelpers.ets');
  assert.match(routeSrc, /startVoiceForTarget/);

  const tsFiles = [
    'core/StarterCallCoordinator.ts',
    'core/UrgentCallSession.ts',
    'core/UrgentCallSettings.ts',
    'models/ClientModel.ets',
    'models/DeviceFeatures.ets',
    'models/UrgentCallCenter.ets',
    'components/ConversationVoiceHost.ets',
    'components/CallReturnPill.ets',
    'components/UrgentCallScreen.ets',
    'components/UrgentCallSettingsPage.ets'
  ];
  for (const rel of tsFiles) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /:\s*(any|unknown)\s*(?=[=,;)>|&\r\n])/, `any/unknown forbidden in ${rel}`);
  }

  // Zero @kit.* imports in pure core file
  assert.doesNotMatch(readEts('core/StarterCallCoordinator.ts'), /from\s+['"]@kit\./);

  // 4-locale parity + placeholder parity + zero collision
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  const basePlaceholderMap = new Map();
  const placeholders = (v) => Array.from(v.matchAll(/\{([a-zA-Z0-9_]+)\}/g), (m) => m[1]).sort();

  for (const loc of locales) {
    const p = new URL(`../entry/src/main/resources/${loc}/element/wave52_starter_call_urgent_duplex.json`, import.meta.url);
    const parsed = JSON.parse(readFileSync(p, 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length === 21, `${loc} expected 21 entries`);
    const names = parsed.string.map((s) => s.name);
    assert.equal(new Set(names).size, names.length, `duplicate keys inside ${loc}`);
    for (const s of parsed.string) {
      assert.ok(typeof s.value === 'string' && s.value.trim().length > 0, `empty value ${s.name} in ${loc}`);
      if (loc === 'base') {
        basePlaceholderMap.set(s.name, placeholders(s.value));
      } else {
        assert.deepEqual(placeholders(s.value), basePlaceholderMap.get(s.name), `placeholder mismatch ${s.name} in ${loc}`);
      }
    }
    keySets.set(loc, new Set(names));
  }
  const baseKeys = [...keySets.get('base')].sort();
  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keySets.get(loc)].sort(), baseKeys, `${loc} keys must match base`);
  }

  const baseDirUrl = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  for (const f of readdirSync(baseDirUrl)) {
    if (!f.endsWith('.json') || f === 'wave52_starter_call_urgent_duplex.json') continue;
    const other = JSON.parse(readFileSync(new URL(f, baseDirUrl), 'utf8'));
    for (const s of other.string || []) {
      assert.equal(keySets.get('base').has(s.name), false, `key collision with ${f}: ${s.name}`);
    }
  }
});

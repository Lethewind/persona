import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  computeVoiceAudioLevel,
  computeVoiceBarLine,
  computeVoiceBarStatus,
  formatCallElapsed,
  mapDictationAsrLocale,
  parseVoiceVoicesList
} from '../entry/src/main/ets/core/VoiceBarLogic.ts';
import {
  buildUrgentCallStateBody,
  classifyUrgentCallAnswer,
  classifyUrgentCallReadBack,
  clipRunes,
  isReviewUrgentCall,
  parseLiveCallsList,
  parseLiveCallsWsEvent,
  parseUrgentCallInfo,
  parseUrgentCallList,
  parseUrgentCallWsEvent,
  shouldEndLocalVoiceCall,
  URGENT_CALL_MAX_OUTCOME_RUNES,
  URGENT_CALL_MAX_SECONDS,
  URGENT_CALL_MAX_TRANSCRIPT_RUNES,
  UrgentCallStateMachine
} from '../entry/src/main/ets/core/UrgentCallSession.ts';
import {
  applyWeeklyReviewWalkthroughCommand,
  classifyWeeklyReviewCommand,
  classifyWeeklyReviewMeetingError,
  parseWeeklyReview,
  parseWeeklyReviewList,
  parseWeeklyReviewSettings,
  serializeWeeklyReviewMeetingPick,
  serializeWeeklyReviewSettings,
  weeklyReviewPageScript
} from '../entry/src/main/ets/core/WeeklyReview.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w28b:arkts', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w28b:ability', shortCircuit: true };
    if (specifier === '@kit.AVSessionKit') return { url: 'w28b:avsession', shortCircuit: true };
    if (specifier === '@kit.CallServiceKit') return { url: 'w28b:callservice', shortCircuit: true };
    if (specifier === '@kit.ImageKit') return { url: 'w28b:image', shortCircuit: true };
    if (specifier === '@kit.AudioKit') return { url: 'w28b:audio', shortCircuit: true };
    if (specifier === '@kit.CoreSpeechKit') return { url: 'w28b:speech', shortCircuit: true };
    if (specifier === './NativeRecording') return { url: 'w28b:recording', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w28b:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w28b:localstore', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w28b:mutationstore', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('./') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w28b:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: v => new URL(v) } };
          export const util = {
            generateRandomUUID: () => 'w28b-uuid-' + (++globalThis.__w28bSeq),
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() }
          };
        `
      };
    }
    if (url === 'w28b:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'w28b:avsession') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const avSession = {
          CallState: { CALL_STATE_IDLE: 0, CALL_STATE_INCOMING: 1, CALL_STATE_ACTIVE: 2, CALL_STATE_HOLDING: 5 },
          createAVSession: async () => globalThis.__w28bCreateAvSession()
        };`
      };
    }
    if (url === 'w28b:callservice') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const voipCall = {
          VoipCallType: { VOIP_CALL_VOICE: 0 },
          VoipCallState: { VOIP_CALL_STATE_RINGING: 1, VOIP_CALL_STATE_ACTIVE: 2, VOIP_CALL_STATE_HOLDING: 3, VOIP_CALL_STATE_DISCONNECTED: 4, VOIP_CALL_STATE_ANSWERED: 6 },
          VoipCallUiEvent: { VOIP_CALL_EVENT_VOICE_ANSWER: 1, VOIP_CALL_EVENT_VIDEO_ANSWER: 2, VOIP_CALL_EVENT_REJECT: 3, VOIP_CALL_EVENT_HANGUP: 4, VOIP_CALL_EVENT_MUTED: 5, VOIP_CALL_EVENT_UNMUTED: 6, VOIP_CALL_EVENT_SPEAKER_ON: 7, VOIP_CALL_EVENT_SPEAKER_OFF: 8 },
          ErrorReason: { ERROR_NONE: 0 },
          CallAudioEvent: { AUDIO_EVENT_MUTED: 0, AUDIO_EVENT_UNMUTED: 1, AUDIO_EVENT_SPEAKER_ON: 2, AUDIO_EVENT_SPEAKER_OFF: 3 },
          on() {}, off() {},
          reportIncomingCall: async () => 0,
          reportCallStateChange: async () => {},
          reportCallAudioEventChange: async () => {}
        };`
      };
    }
    if (url === 'w28b:image') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const image = { PixelMapFormat: { RGBA_8888: 3 }, createPixelMap: async () => ({ async release() {} }) };`
      };
    }
    if (url === 'w28b:audio') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const audio = {
          AudioSamplingRate: { SAMPLE_RATE_16000: 16000 },
          AudioChannel: { CHANNEL_1: 1 },
          AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
          AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
          SourceType: { SOURCE_TYPE_MIC: 0 },
          createAudioCapturer: async () => ({
            on() {}, off() {}, async start() {}, async release() {}
          })
        };`
      };
    }
    if (url === 'w28b:speech') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const speechRecognizer = {
          createEngine: async (opts) => globalThis.__w28bCreateSpeechEngine(opts)
        };`
      };
    }
    if (url === 'w28b:recording') {
      return { format: 'module', shortCircuit: true, source: 'export const requestRecordingMicrophone = async () => {};' };
    }
    if (url === 'w28b:transport') {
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
    if (url === 'w28b:localstore') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w28b:mutationstore') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

globalThis.__w28bSeq = 0;
globalThis.__w28bCreateSpeechEngine = async () => ({
  setListener() {}, startListening() {}, writeAudio() {}, finish() {}, cancel() {}, shutdown() {}
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { NativeDictation, normalizeDictationAsrLocale } = await import('../entry/src/main/ets/platform/NativeDictation.ets');
const { NativeVoipCallBridge } = await import('../entry/src/main/ets/platform/NativeVoipCall.ets');

function readEts(rel) {
  return readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
}

// ---------------------------------------------------------------------------
// 1. VoiceBarLogic & VoiceRuns actions
// ---------------------------------------------------------------------------

test('VoiceBarLogic computes orb status, elapsed timer, PCM RMS level, and voice timbre catalog', () => {
  assert.deepEqual(computeVoiceBarStatus('voice_connecting', true, false, false, false, false, false, ''), {
    textKey: 'voicebar_status_connecting', orbPhase: 'connecting', toolLabel: ''
  });
  assert.deepEqual(computeVoiceBarStatus('voice_listening', true, false, false, true, false, true, ''), {
    textKey: 'voicebar_status_speaking', orbPhase: 'speaking', toolLabel: ''
  });
  assert.deepEqual(computeVoiceBarStatus('voice_listening', true, false, true, false, false, false, ''), {
    textKey: 'voicebar_status_on_hold', orbPhase: 'paused', toolLabel: ''
  });
  assert.deepEqual(computeVoiceBarStatus('voice_listening', true, true, false, false, false, false, ''), {
    textKey: 'voicebar_status_muted', orbPhase: 'muted', toolLabel: ''
  });
  assert.deepEqual(computeVoiceBarStatus('voice_listening', true, false, false, false, false, true, 'Searching logs'), {
    textKey: 'voicebar_status_tool', orbPhase: 'working', toolLabel: 'Searching logs'
  });
  assert.equal(formatCallElapsed(0), '00:00');
  assert.equal(formatCallElapsed(125), '02:05');
  assert.equal(formatCallElapsed(3661), '1:01:01');

  const silent = new Uint8Array(64);
  assert.equal(computeVoiceAudioLevel(silent), 0);
  const loud = new Uint8Array(64);
  for (let i = 0; i < 64; i += 2) { loud[i] = 0x00; loud[i + 1] = 0x40; } // +16384
  assert.ok(computeVoiceAudioLevel(loud) > 0.8);

  const voices = parseVoiceVoicesList({
    voices: [{ id: 'alloy', name: 'Alloy' }, { id: 'nova' }, { id: 'alloy', name: 'Dup' }],
    default: 'alloy',
    stale: false
  });
  assert.deepEqual(voices, {
    voices: [{ id: 'alloy', name: 'Alloy' }, { id: 'nova', name: 'nova' }],
    defaultId: 'alloy',
    stale: false
  });
});

test('VoiceBarLogic exposes Resend, Clear and Send, Send Anyway, Return Plan, and Stop Agent actions', () => {
  const base = {
    voiceStatus: 'voice_listening',
    voiceActive: true,
    muted: false,
    held: false,
    speaking: false,
    hearing: false,
    askingId: '',
    notice: '',
    agentWorking: false,
    agentCanInterrupt: true,
    agentActivity: '',
    label: 'Claude',
    runs: [],
    dismissedRunIds: [],
    cards: []
  };

  // Clear and Send on input_draft with clearable
  const draftLine = computeVoiceBarLine({
    ...base,
    runs: [{
      id: 'r1', task: 'Run tests', state: 'refused', code: 'input_draft', message: '',
      draft: 'half typed', clearable: 'half typed', resendable: true, canResendNow: true
    }]
  });
  assert.equal(draftLine.kind, 'not_sent');
  assert.deepEqual(draftLine.actions.map((a) => a.kind), ['clear_and_send', 'dismiss']);

  // Return Plan on dialog_open with answerable plan card (ignores supervisor-held plan cards)
  const planLine = computeVoiceBarLine({
    ...base,
    runs: [{
      id: 'r2', task: 'Add rollback step first', state: 'refused', code: 'dialog_open', message: '',
      draft: '', clearable: '', resendable: false, canResendNow: false
    }],
    cards: [
      { id: 'plan-held', kind: 'plan', answerableHere: false },
      { id: 'plan-open', kind: 'plan', answerableHere: true }
    ]
  });
  assert.deepEqual(planLine.actions.map((a) => a.kind), ['return_plan', 'dismiss']);
  assert.equal(planLine.actions[0].cardId, 'plan-open');
  assert.equal(planLine.actions[0].feedback, 'Add rollback step first');

  // Send Anyway on unprompted gate holdback
  const unpromptedLine = computeVoiceBarLine({
    ...base,
    runs: [{
      id: 'r3', task: 'Ship release now', state: 'refused', code: 'unprompted', message: '',
      draft: '', clearable: '', resendable: true, canResendNow: true
    }]
  });
  assert.deepEqual(unpromptedLine.actions.map((a) => a.kind), ['send_anyway', 'dismiss']);

  // Generic Resend
  const resendLine = computeVoiceBarLine({
    ...base,
    runs: [{
      id: 'r4', task: 'Retry task', state: 'refused', code: 'busy', message: '',
      draft: '', clearable: '', resendable: true, canResendNow: true
    }]
  });
  assert.deepEqual(resendLine.actions.map((a) => a.kind), ['resend', 'dismiss']);

  // Stop Agent while working
  const workingLine = computeVoiceBarLine({ ...base, agentWorking: true, agentActivity: 'running tests' });
  assert.equal(workingLine.kind, 'working');
  assert.deepEqual(workingLine.actions.map((a) => a.kind), ['stop_agent']);
});

// ---------------------------------------------------------------------------
// 2. Urgent Calls wire contracts & mandatory "confirm" read-back gate
// ---------------------------------------------------------------------------

test('UrgentCallSession parses calls, WS urgent_call & live_calls, and enforces state report limits', () => {
  const info = parseUrgentCallInfo({
    id: 'call_42', title: 'Deploy sign-off', body: 'Need decision', why: 'rule',
    happening: 'Release waiting', machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix1',
    state: 'ringing', attempt: 1, created_at: '2026-12-04T09:00:00Z', seconds: 0, outcome: '', transcript: '',
    rule: { id: 'agent_disaster', text: 'Call before production deploy' },
    kind: 'review', review: '2026-W49', max_seconds: 600
  });
  assert.ok(info);
  assert.equal(info.id, 'call_42');
  assert.equal(info.rule?.id, 'agent_disaster');
  assert.equal(isReviewUrgentCall(info), true);
  assert.equal(parseUrgentCallList({ calls: [info] }).length, 1);

  const wsUrgent = parseUrgentCallWsEvent({ type: 'urgent_call', id: 'call_42', state: 'ringing', conversation: 'c1' });
  assert.deepEqual(wsUrgent, { id: 'call_42', state: 'ringing', conversation: 'c1' });

  const wsLive = parseLiveCallsWsEvent({ type: 'live_calls', end: ['call_42', 'voice_9'] });
  assert.deepEqual(wsLive, { end: ['call_42', 'voice_9'] });

  const liveList = parseLiveCallsList({
    calls: [{
      id: 'live-1', kind: 'voice', device: { id: 'd1', name: 'iPhone', kind: 'phone' },
      machine_id: 'm1', session_id: 's1', started_at: '2026-12-04T09:00:00Z', ending: false, here: false
    }]
  });
  assert.equal(liveList.length, 1);
  assert.equal(liveList[0].device.name, 'iPhone');

  // Strict server limits: seconds <= 14400, outcome <= 500 runes, transcript <= 20000 runes
  const longOutcome = '👍'.repeat(600);
  const longTranscript = '字'.repeat(21000);
  const body = buildUrgentCallStateBody('ended', 99999, longOutcome, longTranscript);
  assert.equal(body['state'], 'ended');
  assert.equal(body['seconds'], URGENT_CALL_MAX_SECONDS);
  assert.equal(Array.from(body['outcome']).length, URGENT_CALL_MAX_OUTCOME_RUNES);
  assert.equal(Array.from(body['transcript']).length, URGENT_CALL_MAX_TRANSCRIPT_RUNES);
  assert.equal(clipRunes('hello', 3), 'hel');
});

test('UrgentCallStateMachine enforces mandatory confirm read-back gate across EN/ZH/JA and tap flows', () => {
  assert.equal(classifyUrgentCallAnswer('approve', [], true).kind, 'allow');
  assert.equal(classifyUrgentCallAnswer('拒绝', [], true).kind, 'deny');
  assert.equal(classifyUrgentCallAnswer('承認', [], true).kind, 'allow');
  assert.equal(classifyUrgentCallAnswer('the second one', ['Roll back', 'Keep live'], false).value, 'Keep live');
  assert.equal(classifyUrgentCallReadBack('confirm'), 'confirm');
  assert.equal(classifyUrgentCallReadBack('确认'), 'confirm');
  assert.equal(classifyUrgentCallReadBack('はい'), 'confirm');
  assert.equal(classifyUrgentCallReadBack('cancel'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('不对'), 'cancel');
  assert.equal(classifyUrgentCallReadBack('maybe later'), 'cancel'); // anything non-confirm cancels safely!

  const sm = new UrgentCallStateMachine();
  const info = parseUrgentCallInfo({
    id: 'call_gate', title: 'Approve migration', body: '', why: 'rule', happening: '',
    machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix_perm_1',
    state: 'ringing', attempt: 1, created_at: '2026-12-04T09:00:00Z'
  });
  sm.startRinging(info);
  sm.attachCard({
    id: 'ix_perm_1', kind: 'permission', answerableHere: true,
    question: '', options: [], summary: 'Run DB migration'
  });
  sm.answer(1000);

  // Step 1: Owner says "approve" -> MUST enter confirming phase, NOT resolve immediately!
  const first = sm.handleOwnerTurn('approve');
  assert.equal(first.kind, 'confirm_needed');
  assert.equal(sm.phase, 'confirming');
  assert.ok(sm.pending);
  assert.ok(sm.card, 'card must remain unresolved until confirm');

  // Step 2: Owner says "no, wait" -> cancels pending decision, card STILL unresolved!
  const cancelRes = sm.handleOwnerTurn('no');
  assert.equal(cancelRes.kind, 'cancelled');
  assert.equal(sm.pending, undefined);
  assert.equal(sm.phase, 'listening');
  assert.ok(sm.card, 'card stays pending after cancel');

  // Step 3: Owner taps or says "批准", then confirms with "确认" -> resolves cleanly!
  const second = sm.handleOwnerTurn('批准');
  assert.equal(second.kind, 'confirm_needed');
  assert.equal(sm.phase, 'confirming');
  const confirmed = sm.handleOwnerTurn('确认');
  assert.equal(confirmed.kind, 'resolved');
  assert.equal(confirmed.resolvedCardId, 'ix_perm_1');
  assert.deepEqual(confirmed.resolution, { allow: true });
  assert.equal(sm.card, undefined);

  const report = sm.end(43000, 'You');
  assert.equal(report['state'], 'ended');
  assert.equal(report['seconds'], 42);
  assert.equal(report['outcome'], 'Allow');
  assert.match(String(report['transcript']), /You: 确认/);
});

// ---------------------------------------------------------------------------
// 3. Weekly Review wire contracts, strict DisallowUnknownFields & EN/ZH/JA commands
// ---------------------------------------------------------------------------

test('WeeklyReview serializes meeting pick strictly without unknown fields and classifies 409/503 errors', () => {
  const slotPick = serializeWeeklyReviewMeetingPick('slot', '2026-12-05T10:00:00Z');
  assert.deepEqual(Object.keys(slotPick).sort(), ['at', 'choice']);
  assert.deepEqual(slotPick, { choice: 'slot', at: '2026-12-05T10:00:00Z' });

  const callPick = serializeWeeklyReviewMeetingPick('call', '2026-12-05T10:00:00Z');
  assert.deepEqual(Object.keys(callPick), ['choice']);
  assert.deepEqual(callPick, { choice: 'call' });

  assert.equal(classifyWeeklyReviewMeetingError(409, 'weekly-review.call_on'), 'weekly_review_err_call_on');
  assert.equal(classifyWeeklyReviewMeetingError(409, 'weekly-review.call_quiet'), 'weekly_review_err_call_quiet');
  assert.equal(classifyWeeklyReviewMeetingError(409, 'weekly-review.meeting_slot_gone'), 'weekly_review_err_slot_gone');
  assert.equal(classifyWeeklyReviewMeetingError(503, 'weekly-review.call_unavailable'), 'weekly_review_err_call_unavailable');

  // Voice commands in EN/ZH/JA + long phrase treated as open-question detour
  assert.equal(classifyWeeklyReviewCommand('next').kind, 'next');
  assert.equal(classifyWeeklyReviewCommand('下一页').kind, 'next');
  assert.equal(classifyWeeklyReviewCommand('次').kind, 'next');
  assert.equal(classifyWeeklyReviewCommand('back').kind, 'back');
  assert.equal(classifyWeeklyReviewCommand('上一页').kind, 'back');
  assert.equal(classifyWeeklyReviewCommand('戻って').kind, 'back');
  assert.equal(classifyWeeklyReviewCommand('again').kind, 'again');
  assert.equal(classifyWeeklyReviewCommand('再讲一遍').kind, 'again');
  assert.equal(classifyWeeklyReviewCommand('もう一度').kind, 'again');
  assert.equal(classifyWeeklyReviewCommand('stop').kind, 'stop');
  assert.equal(classifyWeeklyReviewCommand('先到这').kind, 'stop');
  assert.equal(classifyWeeklyReviewCommand('ここまで').kind, 'stop');

  const q = classifyWeeklyReviewCommand("what's first up next week for ReleaseDesk?");
  assert.equal(q.kind, 'question');
  assert.match(q.question, /ReleaseDesk/);

  const walk = applyWeeklyReviewWalkthroughCommand(2, 5, '上一页');
  assert.deepEqual(walk, { nextIndex: 1, action: 'rewind', question: '' });
  const detour = applyWeeklyReviewWalkthroughCommand(2, 5, 'Why did ReleaseDesk slip?');
  assert.equal(detour.action, 'detour');
  assert.equal(detour.nextIndex, 2);

  const settings = parseWeeklyReviewSettings({
    enabled: true, weekday: 5, time: '18:30',
    sources: { todos: true, assistant: false, conversations: true, agents: true, chats: false, knowledge: true },
    call: 'notify'
  });
  assert.deepEqual(serializeWeeklyReviewSettings(settings), {
    enabled: true, weekday: 5, time: '18:30',
    sources: { todos: true, assistant: false, conversations: true, agents: true, chats: false, knowledge: true },
    call: 'notify'
  });
});

// ---------------------------------------------------------------------------
// 4. Multi-Locale Dictation (en-US / ja-JP / zh-CN + ASR fallback)
// ---------------------------------------------------------------------------

test('NativeDictation accepts en-US / ja-JP / system locales and falls back cleanly when engine lacks locale', async () => {
  assert.equal(mapDictationAsrLocale('en-US'), 'en-US');
  assert.equal(mapDictationAsrLocale('en-GB'), 'en-US');
  assert.equal(mapDictationAsrLocale('ja-JP'), 'ja-JP');
  assert.equal(mapDictationAsrLocale('zh-Hans'), 'zh-CN');
  assert.equal(normalizeDictationAsrLocale('en-US'), 'en-US');
  assert.equal(normalizeDictationAsrLocale('ja-JP'), 'ja-JP');

  // Case A: device ASR supports en-US directly
  const seenLocales = [];
  globalThis.__w28bCreateSpeechEngine = async (opts) => {
    seenLocales.push(opts.language);
    return {
      setListener(l) { this.l = l; },
      startListening(p) { this.l.onStart(p.sessionId, ''); },
      writeAudio() {}, finish() {}, cancel() {}, shutdown() {}
    };
  };
  let listenedLocale = '';
  const enRun = new NativeDictation({
    listening: (loc) => { listenedLocale = loc || ''; },
    preview: () => {}, completed: () => {}, failed: () => {}, cancelled: () => {}
  }, 'en-owner');
  await enRun.start({}, 'en-US');
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(seenLocales, ['en-US']);
  assert.equal(listenedLocale, 'en-US');
  enRun.cancel();

  // Case B: device ASR rejects ja-JP -> gracefully falls back to zh-CN
  const attempts = [];
  globalThis.__w28bCreateSpeechEngine = async (opts) => {
    attempts.push(opts.language);
    if (opts.language === 'ja-JP') throw new Error('unsupported_locale');
    return {
      setListener(l) { this.l = l; },
      startListening(p) { this.l.onStart(p.sessionId, ''); },
      writeAudio() {}, finish() {}, cancel() {}, shutdown() {}
    };
  };
  let fallbackLocale = '';
  const jaRun = new NativeDictation({
    listening: (loc) => { fallbackLocale = loc || ''; },
    preview: () => {}, completed: () => {}, failed: () => {}, cancelled: () => {}
  }, 'ja-owner');
  await jaRun.start({}, 'ja-JP');
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(attempts, ['ja-JP', 'zh-CN']);
  assert.equal(fallbackLocale, 'zh-CN');
  jaRun.cancel();
});

// ---------------------------------------------------------------------------
// 5. DemoRepository offline routes for Urgent Calls, Live Calls, Weekly Reviews, Voice
// ---------------------------------------------------------------------------

test('DemoRepository serves full offline Urgent Calls, Live Calls, Weekly Review, and Voice Timbre routes', async () => {
  const repo = new DemoRepository();

  // Urgent call fetch + state lifecycle + bounds clamping
  const call1 = parseUrgentCallInfo(await repo.call('/api/v1/assistant/calls/call_demo_urgent_1', 'GET'));
  assert.ok(call1);
  assert.equal(call1.state, 'ringing');

  const answered = await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'answered' });
  assert.equal(answered['state'], 'answered');

  const ended = await repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', {
    state: 'ended', seconds: 99999, outcome: 'Approved', transcript: 'Persona: hi\nYou: confirm'
  });
  assert.equal(ended['state'], 'ended');
  assert.equal(ended['seconds'], 14400);

  // Invalid transition returns 409 urgent_call_state
  await assert.rejects(
    repo.call('/api/v1/assistant/calls/call_demo_urgent_1/state', 'POST', { state: 'declined' }),
    (err) => err.status === 409 && err.code === 'urgent_call_state'
  );

  // Test call registers itself for GET /calls/{id}
  const testCallRes = await repo.call('/api/v1/assistant/urgent-call/test', 'POST', {});
  const testCallId = testCallRes['call']['id'];
  const fetchedTest = await repo.call('/api/v1/assistant/calls/' + testCallId, 'GET');
  assert.equal(fetchedTest['id'], testCallId);

  // Live calls list & remote end
  const liveBefore = parseLiveCallsList(await repo.call('/api/v1/assistant/live-calls', 'GET'));
  assert.equal(liveBefore.length, 1);
  await repo.call('/api/v1/assistant/live-calls/' + liveBefore[0].id + '/end', 'POST', {});
  const liveAfter = parseLiveCallsList(await repo.call('/api/v1/assistant/live-calls', 'GET'));
  assert.equal(liveAfter.length, 0);

  // Weekly reviews list, detail, prepare, strict meeting pick, settings
  const reviews = parseWeeklyReviewList(await repo.call('/api/v1/weekly-reviews', 'GET'));
  assert.ok(reviews.length >= 2);
  const w49 = parseWeeklyReview(await repo.call('/api/v1/weekly-reviews/2026-W49', 'GET'));
  assert.ok(w49);
  assert.ok(w49.pages.length >= 6);
  assert.ok(weeklyReviewPageScript(w49.pages[0]).length > 10);

  // Strict DisallowUnknownFields check on POST /weekly-reviews/{id}/meeting
  await assert.rejects(
    repo.call('/api/v1/weekly-reviews/2026-W49/meeting', 'POST', { choice: 'document', extra_bad: 1 }),
    (err) => err.status === 400
  );
  // Stale slot -> 409 meeting_slot_gone
  await assert.rejects(
    repo.call('/api/v1/weekly-reviews/2026-W49/meeting', 'POST', { choice: 'slot', at: '2099-01-01T00:00:00Z' }),
    (err) => err.status === 409 && err.code === 'weekly-review.meeting_slot_gone'
  );
  // Valid slot -> booked, then call -> ringing, then second call -> 409 call_on!
  const firstSlot = w49.meeting.slots[0];
  const booked = parseWeeklyReview(await repo.call('/api/v1/weekly-reviews/2026-W49/meeting', 'POST', { choice: 'slot', at: firstSlot }));
  assert.equal(booked.meeting.state, 'booked');
  const rung = parseWeeklyReview(await repo.call('/api/v1/weekly-reviews/2026-W49/meeting', 'POST', { choice: 'call' }));
  assert.equal(rung.meeting.call, 'ringing');
  await assert.rejects(
    repo.call('/api/v1/weekly-reviews/2026-W49/meeting', 'POST', { choice: 'call' }),
    (err) => err.status === 409 && err.code === 'weekly-review.call_on'
  );

  // Settings round-trip
  const gotSettings = parseWeeklyReviewSettings(await repo.call('/api/v1/weekly-review/settings', 'GET'));
  assert.equal(gotSettings.call, 'ring');
  const savedSettings = parseWeeklyReviewSettings(await repo.call('/api/v1/weekly-review/settings', 'PUT', {
    enabled: false, weekday: 3, time: '09:15', sources: gotSettings.sources, call: 'notify'
  }));
  assert.equal(savedSettings.enabled, false);
  assert.equal(savedSettings.weekday, 3);
  assert.equal(savedSettings.call, 'notify');

  // Voice extension voices endpoint
  const voicesRaw = await repo.call('/api/v1/extensions/voice/voices', 'GET');
  assert.ok(parseVoiceVoicesList(voicesRaw).voices.length >= 4);
});

// ---------------------------------------------------------------------------
// 6. ArkUI Guardrails, SDK Compliance, Persistence & 4-Locale Resource Parity
// ---------------------------------------------------------------------------

test('Wave 28B obeys HarmonyOS SDK rules, ArkUI guardrails, multi-locale unlock, and 4-locale parity', () => {
  const voipSrc = readEts('platform/NativeVoipCall.ets');
  assert.match(voipSrc, /import \{ voipCall \} from '@kit\.CallServiceKit'/);
  assert.match(voipSrc, /import \{ avSession \} from '@kit\.AVSessionKit'/);
  assert.match(voipSrc, /'voice_call'/);
  assert.match(voipSrc, /canIUse\('SystemCapability\.Telephony\.VoipCallManager'\)/);
  assert.match(voipSrc, /canIUse\('SystemCapability\.Multimedia\.AVSession\.Core'\)/);
  assert.doesNotMatch(voipSrc, /VoIPKit|VoIPExtensionAbility/);

  // No hardcoded zh-only regex lock anywhere in dictation/talk capsule
  for (const rel of ['components/ComposerTalkCapsule.ets', 'components/PhoneDictationControl.ets', 'platform/NativeDictation.ets']) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /\/\^zh\(\?:-hans\|-cn\|-sg\|\$\)\/i/, `${rel} must not hard-lock dictation to zh`);
  }

  // ComposerFieldHoldCatcher wired in ComposerTalkCapsule & ConversationVoiceHost (hosted by Conversation)
  assert.match(readEts('components/ComposerTalkCapsule.ets'), /export class ComposerFieldHoldCatcher/);
  const convSrc = readEts('components/Conversation.ets');
  const voiceHostSrc = readEts('components/ConversationVoiceHost.ets');
  assert.match(convSrc, /ConversationVoiceHost\(/);
  assert.match(voiceHostSrc, /ComposerFieldHoldCatcher/);
  assert.match(voiceHostSrc, /VoiceBar\(/);
  assert.match(voiceHostSrc, /id\('chat\.voice\.start'\)/);

  // DevicePage never unconditionally kills voice on hide/disappear/page switch
  const devicePageSrc = readEts('components/DevicePage.ets');
  assert.doesNotMatch(devicePageSrc, /this\.device\.hide\(\)/);

  // The shell mounts the call overlays and passes the same weekly review state to the sheet host.
  const indexSrc = readEts('pages/Index.ets');
  const overlayHostSrc = readEts('components/ShellOverlayHost.ets');
  assert.match(indexSrc, /ShellOverlayHost\(/);
  assert.match(overlayHostSrc, /CallReturnPill\(/);
  assert.match(overlayHostSrc, /UrgentCallScreen\(\)/);
  assert.match(indexSrc, /this\.sheets\.openWeeklyReviewSheet\(reviewId, callId, false\)/);
  assert.match(indexSrc, /ShellTransientSheets\(\{\s*sheets: this\.sheets/);
  const sheets = readEts('components/ShellTransientSheets.ets');
  assert.match(sheets, /openWeeklyReviewSheet\([^]*?this\.weeklyReviewTargetId = reviewId;\s*this\.weeklyReviewCallId = callId;\s*this\.weeklyReviewAutoWalk = autoWalk;\s*this\.weeklyReviewSheetShown = true/);
  assert.match(sheets, /\.bindSheet\(\$\$this\.sheets\.weeklyReviewSheetShown, this\.weeklyReviewSheetContent\(\)/);
  assert.match(sheets, /WeeklyReviewCallSheet\(\{\s*model: this\.model,\s*initialReviewId: this\.sheets\.weeklyReviewTargetId,\s*initialCallId: this\.sheets\.weeklyReviewCallId,\s*autoWalk: this\.sheets\.weeklyReviewAutoWalk/);

  // Zero hardcoded hex colors, zero chained .bindSheet, zero .bindMenu({ builder }), zero `any`/`unknown`
  const newComponentFiles = [
    'components/VoiceBar.ets',
    'components/CallReturnPill.ets',
    'components/UrgentCallScreen.ets',
    'components/WeeklyReviewCallSheet.ets'
  ];
  for (const rel of newComponentFiles) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /#[0-9a-fA-F]{3,8}\b/, `hardcoded hex color in ${rel}`);
    assert.doesNotMatch(src, /\.bindMenu\(\s*\{[\s\S]{0,60}builder\s*:/, `.bindMenu({ builder }) forbidden in ${rel}`);
    assert.doesNotMatch(src, /\.bindSheet\([\s\S]{0,260}\)\s*\.bindSheet\(/, `chained .bindSheet forbidden in ${rel}`);
  }

  const newTypedFiles = [
    'core/VoiceBarLogic.ts',
    'core/UrgentCallSession.ts',
    'core/WeeklyReview.ts',
    'platform/NativeVoipCall.ets',
    'models/UrgentCallCenter.ets',
    'models/WeeklyReviewModel.ets',
    ...newComponentFiles
  ];
  for (const rel of newTypedFiles) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /:\s*(any|unknown)\b/, `any/unknown type forbidden in ${rel}`);
  }

  // 4-locale resource parity + zero collision with existing resource files
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  for (const loc of locales) {
    const p = new URL(`../entry/src/main/resources/${loc}/element/voicebar_urgent_review_calls.json`, import.meta.url);
    const parsed = JSON.parse(readFileSync(p, 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length > 100, `${loc} should have all Wave 28B strings`);
    const names = parsed.string.map((s) => s.name);
    assert.equal(new Set(names).size, names.length, `duplicate keys inside ${loc}`);
    for (const s of parsed.string) {
      assert.ok(typeof s.value === 'string' && s.value.trim().length > 0, `empty value for ${s.name} in ${loc}`);
    }
    keySets.set(loc, new Set(names));
  }
  const baseKeys = [...keySets.get('base')].sort();
  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keySets.get(loc)].sort(), baseKeys, `${loc} keys must exactly match base`);
  }

  const baseDirUrl = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  for (const f of readdirSync(baseDirUrl)) {
    if (!f.endsWith('.json') || f === 'voicebar_urgent_review_calls.json') continue;
    const other = JSON.parse(readFileSync(new URL(f, baseDirUrl), 'utf8'));
    for (const s of other.string || []) {
      assert.equal(keySets.get('base').has(s.name), false, `key collision with ${f}: ${s.name}`);
    }
  }
});

// ---------------------------------------------------------------------------
// 7. Code-Review Blocking Regression Suite (Findings #1-#6)
// ---------------------------------------------------------------------------

test('Regression #1-#6: confirm gate survives TTS read-back, live_calls end targets only local voice call, NativeVoipCall mute toggles both ways, and defaults match server', async () => {
  // #1: WeeklyReview.ts declares zero schema-reserved names & uses server defaults (minutes=30, weekday=5, time=17:00)
  const wrSrc = readEts('core/WeeklyReview.ts');
  const wrSchema = JSON.parse(readFileSync(new URL('../../schema/wire/weekly-review.schema.json', import.meta.url), 'utf8'));
  for (const defName of Object.keys(wrSchema.$defs || {})) {
    const declRe = new RegExp(`\\b(interface|type|class|enum)\\s+${defName}\\b`);
    assert.doesNotMatch(wrSrc, declRe, `WeeklyReview.ts must not re-declare schema type ${defName}`);
  }
  const defaultSettings = parseWeeklyReviewSettings({});
  assert.equal(defaultSettings.weekday, 5);
  assert.equal(defaultSettings.time, '17:00');
  const defaultMeetingRev = parseWeeklyReview({
    id: '2026-W50', state: 'ready', from: '2026-12-01T00:00:00Z', to: '2026-12-08T00:00:00Z',
    version: 1, title: 'W50', updated_at: '2026-12-08T00:00:00Z',
    meeting: { state: 'offered' }
  });
  assert.equal(defaultMeetingRev?.meeting?.minutes, 30);

  // #2: Spoken "confirm" after beginSpeaking (TTS read-back) MUST resolve pending decision!
  const sm = new UrgentCallStateMachine();
  sm.startRinging(parseUrgentCallInfo({
    id: 'call_rb', title: 'Confirm gate test', body: '', why: 'rule', happening: '',
    machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix_rb', state: 'ringing',
    attempt: 1, created_at: '2026-12-04T09:00:00Z'
  }));
  sm.attachCard({ id: 'ix_rb', kind: 'permission', answerableHere: true, question: '', options: [], summary: 'Run deploy' });
  sm.answer(1000);
  sm.beginSpeaking('Intro line');
  assert.equal(sm.phase, 'speaking');
  sm.finishSpeaking();
  assert.equal(sm.phase, 'listening');

  const offered = sm.offerDecision({ kind: 'allow', value: '' });
  assert.equal(offered.kind, 'confirm_needed');
  assert.equal(sm.phase, 'confirming');
  // Simulate speakPersonaLine() reading back "You chose: Allow. Say confirm to go ahead."
  sm.beginSpeaking('You chose: Allow. Say confirm to go ahead.');
  assert.equal(sm.phase, 'confirming', 'beginSpeaking must preserve confirming phase while pending');
  const confirmed = sm.handleOwnerTurn('confirm');
  assert.equal(confirmed.kind, 'resolved');
  assert.equal(confirmed.resolvedCardId, 'ix_rb');
  assert.deepEqual(confirmed.resolution, { allow: true });

  // #5: live_calls end ONLY terminates local voice call when its own here:true voice call ID matches
  const liveCalls = parseLiveCallsList({
    calls: [
      { id: 'remote-mac-call', kind: 'voice', device: { id: 'd-mac', name: 'Mac', kind: 'web' }, machine_id: 'm1', session_id: 's1', started_at: '2026-12-04T09:00:00Z', ending: false, here: false },
      { id: 'local-review-call', kind: 'review', device: { id: 'd-phone', name: 'Phone', kind: 'phone' }, machine_id: 'm1', session_id: 's2', started_at: '2026-12-04T09:01:00Z', ending: false, here: true },
      { id: 'local-voice-call', kind: 'voice', device: { id: 'd-phone', name: 'Phone', kind: 'phone' }, machine_id: 'm1', session_id: 's3', started_at: '2026-12-04T09:02:00Z', ending: false, here: true }
    ]
  });
  assert.equal(shouldEndLocalVoiceCall(['remote-mac-call'], liveCalls), false);
  assert.equal(shouldEndLocalVoiceCall(['local-review-call'], liveCalls), false);
  assert.equal(shouldEndLocalVoiceCall(['local-voice-call'], liveCalls), true);

  // #6: NativeVoipCallBridge toggleCallMute flips both ways & reportCallStateChange preserves mute until disconnected
  const avStates = [];
  const avListeners = {};
  globalThis.canIUse = (cap) => cap === 'SystemCapability.Multimedia.AVSession.Core';
  globalThis.__w28bCreateAvSession = () => ({
    on(evt, cb) { avListeners[evt] = cb; },
    async setCallMetadata() {},
    async setAVCallState(st) { avStates.push(st); },
    async activate() {},
    async deactivate() {},
    async destroy() {}
  });
  const bridge = new NativeVoipCallBridge();
  const muteEvents = [];
  bridge.setCallbacks({
    onAnswer() {}, onReject() {}, onHangUp() {},
    onMuteChanged(id, muted) { muteEvents.push([id, muted]); },
    onSpeakerChanged() {}
  });
  await bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'voice-call-1');
  assert.equal(bridge.isMuted(), false);
  // First toggleCallMute -> muted = true
  avListeners.toggleCallMute();
  assert.equal(bridge.isMuted(), true);
  // Holding preserves muted = true (must NOT reset to false!)
  await bridge.reportCallStateChange('voice-call-1', 'holding');
  assert.equal(avStates.at(-1).muted, true);
  // Second toggleCallMute -> muted = false (proving no stale closure!)
  avListeners.toggleCallMute();
  assert.equal(bridge.isMuted(), false);
  assert.deepEqual(muteEvents, [['voice-call-1', true], ['voice-call-1', false]]);
  await bridge.reportCallStateChange('voice-call-1', 'disconnected');
  assert.equal(bridge.isMuted(), false);
  assert.equal(bridge.activeSessionCallId(), '');
  delete globalThis.canIUse;

  // EntryAbility cleans up urgent calls and VoIP session onDestroy
  const entryAbilitySrc = readEts('entryability/EntryAbility.ets');
  assert.match(entryAbilitySrc, /urgentCallCenter\.hangUp\(\)/);
  assert.match(entryAbilitySrc, /nativeVoipCall\.cleanup\(\)/);
});

test('UrgentCallStateMachine clears stale card/pending across startRinging, attachCard changes, and end', () => {
  const callInfo = (id) => parseUrgentCallInfo({
    id, title: 'Urgent ' + id, body: '', why: 'rule', happening: '',
    machine_id: 'm1', conversation_id: 'c1', interaction_id: 'ix_' + id,
    state: 'ringing', attempt: 1, created_at: '2026-12-21T10:00:00Z'
  });

  // 1. startRinging must clear stale card from a previous call
  const sm = new UrgentCallStateMachine();
  sm.startRinging(callInfo('c1'));
  sm.attachCard({
    id: 'ix_old', kind: 'permission', answerableHere: true,
    question: '', options: [], summary: 'Old action'
  });
  sm.startRinging(callInfo('c2'));
  assert.equal(sm.card, undefined, 'startRinging must not carry over previous call card');

  // 2. Replacing or clearing the attached card while confirming must drop stale pending decision
  sm.answer(1000);
  const cardA = {
    id: 'ix_a', kind: 'permission', answerableHere: true,
    question: '', options: [], summary: 'Action A'
  };
  const cardB = {
    id: 'ix_b', kind: 'permission', answerableHere: true,
    question: '', options: [], summary: 'Action B'
  };
  sm.attachCard(cardA);
  const offered = sm.offerDecision({ kind: 'allow', value: '' }, true);
  assert.equal(offered.kind, 'confirm_needed');
  assert.equal(sm.phase, 'confirming');
  assert.equal(sm.pending?.cardId, 'ix_a');

  // Re-attaching an identical card copy preserves in-flight confirmation
  sm.attachCard({ ...cardA });
  assert.equal(sm.phase, 'confirming');
  assert.equal(sm.pending?.cardId, 'ix_a');

  // Replacing card A with card B invalidates pending and exits confirming
  sm.attachCard(cardB);
  assert.equal(sm.pending, undefined, 'replacing attached card must clear pending decision');
  assert.equal(sm.phase, 'listening', 'replacing attached card must exit confirming phase');
  const staleConfirm = sm.handleReadBack('', true);
  assert.equal(staleConfirm.kind, 'noop', 'confirming after card replacement must not resolve old card');
  assert.equal(sm.card?.id, 'ix_b', 'new card must remain attached after stale confirm noop');

  // Clearing card while confirming also drops pending and exits confirming
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  sm.attachCard(undefined);
  assert.equal(sm.pending, undefined);
  assert.equal(sm.phase, 'listening');

  // 3. end() clears card, and post-end offerDecision / handleReadBack must not resurrect ended phase
  sm.attachCard(cardB);
  assert.equal(sm.offerDecision({ kind: 'allow', value: '' }, true).kind, 'confirm_needed');
  sm.end(5000);
  assert.equal(sm.phase, 'ended');
  assert.equal(sm.card, undefined, 'end() must clear attached card');
  assert.equal(sm.pending, undefined);

  const postEndOffer = sm.offerDecision({ kind: 'allow', value: '' }, true);
  assert.equal(postEndOffer.kind, 'noop');
  assert.equal(sm.phase, 'ended', 'offerDecision after end() must keep phase ended');

  const postEndConfirm = sm.handleReadBack('', true);
  assert.equal(postEndConfirm.kind, 'noop');
  assert.equal(sm.phase, 'ended', 'handleReadBack confirm after end() must keep phase ended');

  const postEndCancel = sm.handleReadBack('', false);
  assert.equal(postEndCancel.kind, 'noop');
  assert.equal(sm.phase, 'ended', 'handleReadBack cancel after end() must keep phase ended');
});

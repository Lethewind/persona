import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const recordedTransportCalls = [];
const recordedToasts = [];

const stubs = new Map([
  ['cmr-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.userMessage = userMessage;
        this.requestId = requestId;
        this.todoId = todoId;
        this.todoTitle = todoTitle;
        this.todoUrl = todoUrl;
        this.rawBody = rawBody;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request(path, method, payload, op, maxBytes, timeout, extraHeaders) {
        globalThis.__cmrCalls.push({ path, method, payload, op, maxBytes, timeout, extraHeaders });
        if (globalThis.__cmrNextError) {
          const err = globalThis.__cmrNextError;
          globalThis.__cmrNextError = null;
          throw err;
        }
        return globalThis.__cmrNextResponse;
      }
      async requestBytes() { return new ArrayBuffer(0); }
      send() {}
      close() {}
    }
  `],
  ['cmr-stub:local-store', 'export class LocalStore {}'],
  ['cmr-stub:client', 'export class ClientModel {}'],
  ['cmr-stub:strings', 'export function tr(key) { return "tr:" + key; } export function trError(key) { return "trErr:" + key; }'],
  ['cmr-stub:haptics', 'export const Haptics = { tap() {}, selection() {}, success() {}, warning() {}, error() {}, impactMedium() {} };'],
  ['cmr-stub:toast', `
    export const toastCenter = {
      info(msg) { globalThis.__cmrToasts.push({ kind: 'info', msg }); },
      success(msg) { globalThis.__cmrToasts.push({ kind: 'success', msg }); },
      error(msg) { globalThis.__cmrToasts.push({ kind: 'error', msg }); }
    };
  `],
  ['cmr-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return { begin: async () => ({ id: "op-1" }), finish: async () => {} }; } }'],
  ['cmr-stub:arkts', 'export const util = { generateRandomUUID: () => "uuid-1", TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

globalThis.__cmrCalls = recordedTransportCalls;
globalThis.__cmrToasts = recordedToasts;
globalThis.__cmrNextResponse = '{}';
globalThis.__cmrNextError = null;

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'cmr-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'cmr-stub:local-store', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'cmr-stub:haptics', shortCircuit: true };
    if (specifier === '../design/Strings') return { url: 'cmr-stub:strings', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'cmr-stub:toast', shortCircuit: true };
    if (specifier === './ClientModel') return { url: 'cmr-stub:client', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'cmr-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'cmr-stub:arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsCandidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsCandidate)) {
        return { url: tsCandidate.href, shortCircuit: true };
      }
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  AUTO_REVIEW_KNOWN_OUTCOMES,
  CROSS_MODEL_MANAGER_HEADER,
  SECOND_OPINION_FEATURE,
  SECOND_OPINION_TIMEOUT_MS,
  SESSION_REVIEW_FEATURE,
  SESSION_REVIEW_TOOL_NAME,
  autoReviewOutcomeLabelKey,
  autoReviewOutcomeTone,
  buildSecondOpinionRequestBody,
  buildSessionReviewRequestBody,
  canonicalAskedAt,
  canonicalDecisionJSON,
  canonicalJsonString,
  canonicalPlanJSON,
  classifySecondOpinionError,
  classifySessionReviewStartError,
  decisionContentHash,
  decisionInputFromRawAsk,
  draftTasksFromRawPlanTasks,
  effectiveAutoReviewOutcome,
  extractHubErrorMessage,
  formatReviewerLabel,
  goTrimSpace,
  isAdvisoryReviewKind,
  isAutoReviewRunning,
  isGoSpaceCode,
  isKnownAutoReviewOutcome,
  isSecondOpinionStale,
  isSessionReviewSourceBusy,
  normalizePlanDraftTasks,
  parseAutoReviewSummary,
  parseSecondOpinionOutcome,
  parseSecondOpinionResult,
  parseSecondOpinionStatus,
  parseSessionReviewStart,
  parseSessionReviewState,
  parseSupervisionAutoReviewRunning,
  planContentHash,
  projectAutoReviewView,
  projectSessionReviewCard,
  resolveSecondOpinionContentHash,
  secondOpinionFindingTone,
  secondOpinionInitialUncoveredExpanded,
  secondOpinionManagerHeaders,
  secondOpinionOutcomeTone,
  secondOpinionReviewPath,
  secondOpinionStatusPath,
  secondOpinionTargetKey,
  sessionActionsExtraRowHeights,
  sessionReviewPath,
  sessionReviewTargetKey,
  sha256Hex,
  showSessionReviewerPicker,
  splitSessionReviewOptions,
  supportsSecondOpinion,
  supportsSessionReview
} = await import('../entry/src/main/ets/core/CrossModelReview.ts');

const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig, HttpFailure, HubTransport } = await import('cmr-stub:transport');
const { Decision } = await import('../entry/src/main/ets/models/Wire.ets');
const {
  interactionBlockingCount,
  interactionIsSessionReview,
  interactionReviewContentHash,
  interactionReviewCount,
  interactionReviewKind,
  interactionReviewReport,
  interactionReviewerLabel,
  interactionReviewerLauncher,
  interactionReviewerModel,
  interactionReviewerSessionId,
  interactionSessionReviewUid,
  interactionSummary
} = await import('../entry/src/main/ets/models/InteractionDecision.ets');
const { TodoWorkspaceItem } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { PlanEditTask } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { SessionReviewMenuState } = await import('../entry/src/main/ets/models/SessionReviewMenuState.ets');

// ---------------------------------------------------------------------------
// 1. Go-Verified Golden SHA-256 Canonical Hashes
//    Pinned byte-for-byte against Go Hub `server/internal/assistant/secondopinionadapt/hash.go`
//    and Apple PR 4-B `CrossModelReviewWireTests.swift`.
// ---------------------------------------------------------------------------

test('SHA-256 primitive matches NIST FIPS 180-4 test vector', () => {
  assert.equal(
    sha256Hex('abc'),
    'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'
  );
  assert.equal(
    sha256Hex(''),
    'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'
  );
});

test('planContentHash matches Go Hub golden vectors (HTML unescaped, default permission, empty tasks, U+2028/U+2029, Unicode & control escapes)', () => {
  // Golden vector PLAN_1 (Go hash.go + Apple PR 4-B CrossModelReviewWireTests.swift)
  const plan1Tasks = [
    {
      title: '  Deploy <v2> & verify /api/v1  ',
      prompt: 'Run rollout\nwith checks',
      machine: 'm1',
      cwd: '/repo/app',
      launcher: 'claude',
      model: 'opus',
      effort: 'high',
      permission: 'default',
      readonly: false
    }
  ];
  const plan1Json = canonicalPlanJSON('plan-1', plan1Tasks);
  assert.equal(
    plan1Json,
    '{"kind":"plan","plan_id":"plan-1","tasks":[{"title":"Deploy <v2> & verify /api/v1","prompt":"Run rollout\\nwith checks","machine":"m1","cwd":"/repo/app","launcher":"claude","model":"opus","effort":"high","permission":"","readonly":false}]}'
  );
  assert.equal(plan1Json.includes('<v2> & verify /api/v1'), true, 'must not HTML-escape <, >, &, /');
  assert.equal(plan1Json.includes('"permission":""'), true, 'permission "default" must canonicalize to ""');
  assert.equal(
    planContentHash('plan-1', plan1Tasks),
    'sha256:c9b6519563c9c6b91e33b5f17034809aa53f7e93568a686e9fdd83ead39d6fd0'
  );
  assert.equal(
    planContentHash('plan-1', [{ ...plan1Tasks[0], permission: '' }]),
    'sha256:c9b6519563c9c6b91e33b5f17034809aa53f7e93568a686e9fdd83ead39d6fd0'
  );
  assert.notEqual(
    planContentHash('plan-1', [{ ...plan1Tasks[0], effort: 'medium' }]),
    'sha256:c9b6519563c9c6b91e33b5f17034809aa53f7e93568a686e9fdd83ead39d6fd0'
  );

  // Golden vector PLAN_EMPTY
  assert.equal(
    canonicalPlanJSON('plan-empty', []),
    '{"kind":"plan","plan_id":"plan-empty","tasks":[]}'
  );
  assert.equal(
    planContentHash('plan-empty', []),
    'sha256:cecbf492f6ed80be7be30bc5d683dfdb4c956c5871a65f86fd39ee7202ea2995'
  );

  // Golden vector PLAN_SEP: U+2028 / U+2029 must be escaped per Go encoding/json/encode.go:1047-1059
  const planSepTasks = [
    {
      title: 'Line\u2028Break & Para\u2029End <v2>',
      prompt: 'First\u2028Second\u2029Third',
      machine: 'm1',
      cwd: '/repo/app',
      launcher: 'claude',
      model: 'opus',
      effort: 'high',
      permission: 'default',
      readonly: false
    }
  ];
  const planSepJson = canonicalPlanJSON('plan-sep', planSepTasks);
  assert.equal(planSepJson.includes('\\u2028'), true, 'U+2028 must be escaped as \\u2028');
  assert.equal(planSepJson.includes('\\u2029'), true, 'U+2029 must be escaped as \\u2029');
  assert.equal(planSepJson.includes('\u2028'), false);
  assert.equal(planSepJson.includes('\u2029'), false);
  assert.equal(
    planContentHash('plan-sep', planSepTasks),
    'sha256:671d716181f5dfb05c2f7036717cf25ad2c7c338c6a64c86acf8102a43d7b79b'
  );

  // Golden vector PLAN_UNI: CJK, surrogate-pair emoji, \b, \f, HTML chars, U+2028 (Go encoding/json verified)
  const planUniTasks = [
    {
      title: '发布 🚀 \b\f <ok>',
      prompt: '日本語テスト\u2028line2',
      machine: 'm1',
      cwd: '/tmp',
      launcher: 'codex',
      model: 'gpt-5',
      effort: 'low',
      permission: 'bypassPermissions',
      readonly: true
    }
  ];
  assert.equal(
    planContentHash('plan-uni', planUniTasks),
    'sha256:2fdd8263a9bfbe9fda3c3626840f0d60a0b985314baee4295aaf30f30c647523'
  );
  // Go encoding/json emits \b and \f for 0x08 and 0x0C, and \u00xx for other controls < 0x20
  assert.equal(canonicalJsonString('\b\f\x01\u2028\u2029<>&/'), '"\\b\\f\\u0001\\u2028\\u2029<>&/"');
});

test('goTrimSpace matches Go unicode.IsSpace (trims U+0085, preserves U+FEFF) and matches Go golden hashes', () => {
  // Exact 25 Go unicode.IsSpace code points
  const goSpaces = [
    0x0009, 0x000a, 0x000b, 0x000c, 0x000d, 0x0020, 0x0085, 0x00a0, 0x1680,
    0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008,
    0x2009, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000
  ];
  assert.equal(goSpaces.length, 25);
  for (const cp of goSpaces) {
    assert.equal(isGoSpaceCode(cp), true, `0x${cp.toString(16)} must be Go space`);
  }
  assert.equal(isGoSpaceCode(0xfeff), false, 'U+FEFF (BOM) is NOT Go unicode.IsSpace');
  assert.equal(goTrimSpace('\u0085\uFEFFhello\uFEFF\u0085'), '\uFEFFhello\uFEFF');

  // Golden vector PLAN_SPACE verified directly against Go 1.26 strings.TrimSpace + json.NewEncoder
  const planSpaceTasks = [
    {
      title: '\u0085\uFEFFKeep BOM\uFEFF\u0085',
      prompt: '\u0085Trim NEL\u0085',
      machine: '\u00A0m1\u3000',
      cwd: '\uFEFF/repo\uFEFF',
      launcher: '\u0085claude\u0085',
      model: '',
      effort: '',
      permission: '\u0085default\u0085',
      readonly: false
    }
  ];
  assert.equal(
    planContentHash('plan-space', planSpaceTasks),
    'sha256:6415ef43a5234164cfcaaac2d8ecc9647eb1e6d7f80679af3c2071673f22d2c9'
  );

  // Golden vector DEC_SPACE verified directly against Go 1.26 strings.TrimSpace + json.NewEncoder
  const decSpace = {
    todo_id: 'todo-space',
    asked_at: '\u00852026-12-06T12:00:00.999Z\u0085',
    title: '\u0085\uFEFFTitle BOM\uFEFF\u0085',
    question: '\u0085Confirm?\u0085',
    headline: '\uFEFFHead\u0085',
    detail: '\u2000Detail\u205F',
    recommend: '',
    why_owner: '',
    cost_of_waiting: '',
    options: [{ label: '\u0085\uFEFFOpt\u0085', leads_to: '\u0085Result\uFEFF' }]
  };
  assert.equal(canonicalAskedAt(decSpace.asked_at), '2026-12-06T12:00:00Z');
  assert.equal(
    decisionContentHash(decSpace),
    'sha256:00b3337c35129b385baf876c263bd1dc5791055ed334b020c64ff805020178d7'
  );
});

test('decisionContentHash matches Go Hub golden vectors (asked_at truncation, zero-time, U+2028/U+2029)', () => {
  // Golden vector DEC_1 (Go hash.go + Apple PR 4-B CrossModelReviewWireTests.swift)
  const dec1 = {
    todo_id: 'todo-1',
    asked_at: '2026-12-06T20:00:00.987654321+08:00',
    title: '  Switch <DB> & migrate /prod  ',
    question: 'Approve swap?',
    headline: 'DB driver swap',
    detail: 'Moves pool to pgx/v5',
    recommend: 'Approve <now>',
    why_owner: 'irreversible',
    cost_of_waiting: 'Blocks release',
    options: [
      { label: ' Approve <now> ', leads_to: 'Swap & deploy /prod' },
      { label: 'Hold', leads_to: 'Wait' }
    ]
  };
  assert.equal(canonicalAskedAt(dec1.asked_at), '2026-12-06T12:00:00Z');
  assert.equal(
    decisionContentHash(dec1),
    'sha256:bc43e9e3196ee30ba99ac79c474e27584c04dae6d286b52ef59427b189acbb1f'
  );

  // Golden vector DEC_ZERO (Go time.Time{} zero value -> "")
  const decZero = {
    todo_id: 'todo-zero',
    asked_at: '0001-01-01T00:00:00Z',
    title: 'Zero time',
    question: 'Q?',
    headline: '',
    detail: '',
    recommend: '',
    why_owner: '',
    cost_of_waiting: '',
    options: []
  };
  assert.equal(canonicalAskedAt('0001-01-01T00:00:00Z'), '');
  assert.equal(canonicalAskedAt('0001-01-01T00:00:00+08:00'), '');
  assert.equal(canonicalAskedAt('not-a-timestamp'), 'not-a-timestamp');
  assert.equal(canonicalAskedAt('1969-12-31T23:59:59.9Z'), '1969-12-31T23:59:59Z');
  assert.equal(
    decisionContentHash(decZero),
    'sha256:c479fad3d0cf3742626e37d47e48a2d5e5ae762896780aec18e99da85f59c5f8'
  );

  // Golden vector DEC_SEP (U+2028 & U+2029)
  const decSep = {
    todo_id: 'todo-sep',
    asked_at: '2026-12-06T12:00:00.500Z',
    title: 'Ship\u2028Now & Verify\u2029Later',
    question: 'Proceed\u2028with\u2029cutover?',
    headline: 'Head\u2028line',
    detail: 'Para\u2029detail',
    recommend: '',
    why_owner: '',
    cost_of_waiting: '',
    options: [{ label: 'Opt\u2028A', leads_to: 'Outcome\u2029A' }]
  };
  const decSepJson = canonicalDecisionJSON(decSep);
  assert.equal(decSepJson.includes('\\u2028'), true);
  assert.equal(decSepJson.includes('\\u2029'), true);
  assert.equal(
    decisionContentHash(decSep),
    'sha256:36974d5c37470c83944e86fa15ae847ff8370e8b1be12ffbe7f9f4471ff445b5'
  );
});

test('normalizePlanDraftTasks & decisionInputFromRawAsk 4-arg fallbackAskedAt preserve all canonical fields', () => {
  const rawTasks = [
    {
      title: ' Build ',
      prompt: ' Run ',
      machine: ' m1 ',
      cwd: ' /app ',
      launcher: ' claude ',
      model: ' opus ',
      effort: ' high ',
      permission: 'default',
      readonly: true
    }
  ];
  const drafts = draftTasksFromRawPlanTasks(rawTasks);
  const normalized = normalizePlanDraftTasks(drafts);
  assert.deepEqual(normalized, [{
    title: 'Build',
    prompt: 'Run',
    machine: 'm1',
    cwd: '/app',
    launcher: 'claude',
    model: 'opus',
    effort: 'high',
    permission: '',
    readonly: true
  }]);

  const askWithTimestamp = {
    asked_at: '2026-04-17T03:34:56Z',
    question: 'Q?',
    headline: 'H',
    detail: 'D',
    recommend: 'Opt A',
    why_owner: 'Owner',
    cost_of_waiting: 'Cost',
    options: [{ label: 'Opt A', leads_to: 'Outcome A' }]
  };
  const decWithPrimary = decisionInputFromRawAsk('t1', 'Title', askWithTimestamp, '2026-01-01T00:00:00Z');
  assert.equal(decWithPrimary.todo_id, 't1');
  assert.equal(decWithPrimary.asked_at, '2026-04-17T03:34:56Z', 'ask.asked_at must take priority over fallbackAskedAt');
  assert.equal(decWithPrimary.options.length, 1);
  assert.equal(decWithPrimary.options[0].leads_to, 'Outcome A');

  // P0-1 regression: 4-arg fallbackAskedAt fills in asked_at when omitted in ask
  const decWithFallback = decisionInputFromRawAsk('t2', 'Title', { question: 'Q?' }, '2026-12-06T12:00:00Z');
  assert.equal(decWithFallback.asked_at, '2026-12-06T12:00:00Z');
});

// ---------------------------------------------------------------------------
// 2. Session Review DTOs, Picker, Busy Detection, Card Projection & Errors
// ---------------------------------------------------------------------------

test('Session review routes, feature flags, multi-manager header rules, DTO decoding & error classification', () => {
  assert.equal(SESSION_REVIEW_FEATURE, 'session_review');
  assert.equal(SECOND_OPINION_FEATURE, 'module.second-opinion');
  assert.equal(SESSION_REVIEW_TOOL_NAME, 'persona_session_review');
  assert.equal(SECOND_OPINION_TIMEOUT_MS, 120000);
  assert.equal(sessionReviewPath('mac/1', 'sess 2'), '/api/v1/sessions/mac%2F1/sess%202/review');
  assert.equal(secondOpinionStatusPath(), '/api/v1/modules/second-opinion/status');
  assert.equal(secondOpinionReviewPath(), '/api/v1/modules/second-opinion/review');
  assert.equal(supportsSessionReview(['session_review']), true);
  assert.equal(supportsSessionReview([]), false);
  assert.equal(supportsSecondOpinion(['module.second-opinion']), true);
  assert.equal(supportsSecondOpinion(['session_review']), false);

  // P0-2 regression: empty/unspecified manager MUST return undefined (never strip active profile's managerId)
  assert.equal(secondOpinionManagerHeaders(''), undefined);
  assert.equal(secondOpinionManagerHeaders(undefined, 'mgr-default'), undefined);
  assert.equal(secondOpinionManagerHeaders('   ', 'mgr-default'), undefined);
  // Explicit defaultManager suppresses active profile override with empty header
  assert.deepEqual(secondOpinionManagerHeaders('mgr-default', 'mgr-default'), { [CROSS_MODEL_MANAGER_HEADER]: '' });
  // Explicit non-default manager sends its explicit ID
  assert.deepEqual(secondOpinionManagerHeaders('mgr-other', 'mgr-default'), { [CROSS_MODEL_MANAGER_HEADER]: 'mgr-other' });

  // P1-5 regression: secondOpinionTargetKey isolates across Hub scopes and managers
  assert.notEqual(
    secondOpinionTargetKey('plan', 'plan-1', '', '', 'mgr-a', 'hub-1'),
    secondOpinionTargetKey('plan', 'plan-1', '', '', 'mgr-b', 'hub-1')
  );
  assert.notEqual(
    secondOpinionTargetKey('decision', '', 'todo-1', '2026-12-06T00:00:00Z', 'mgr-a', 'hub-1'),
    secondOpinionTargetKey('decision', '', 'todo-1', '2026-12-06T00:00:00Z', 'mgr-a', 'hub-2')
  );

  // Tolerant state decode (N+1 unknown fields ignored, default_launcher & reviewers decoded)
  const state = parseSessionReviewState({
    running: false,
    has_changes: true,
    reviewers: [
      { launcher: 'claude', label: 'Claude Code', future_field: 123 },
      { launcher: 'codex', label: 'Codex' },
      { launcher: '' }
    ],
    default_launcher: 'claude',
    future_top_level: 'ok'
  });
  assert.equal(state.running, false);
  assert.equal(state.has_changes, true);
  assert.equal(state.default_launcher, 'claude');
  assert.equal(state.reviewers.length, 2);
  assert.equal(showSessionReviewerPicker(state), true);

  // Sole reviewer matching default hides picker; sole reviewer differing from default shows picker
  assert.equal(showSessionReviewerPicker({
    running: false,
    has_changes: true,
    reviewers: [{ launcher: 'claude', label: 'Claude' }],
    default_launcher: 'claude'
  }), false);
  assert.equal(showSessionReviewerPicker({
    running: false,
    has_changes: true,
    reviewers: [{ launcher: 'codex', label: 'Codex' }],
    default_launcher: 'claude'
  }), true);

  // Start response decode + request body filtering
  assert.deepEqual(
    buildSessionReviewRequestBody({ launcher: ' codex ', model: 'gpt-5', effort: 'high' }),
    { launcher: 'codex', model: 'gpt-5', effort: 'high' }
  );
  const started = parseSessionReviewStart({ running: true, reviewer_session_id: 'rev-1', started_at: '2026-12-06T12:00:00Z' });
  assert.equal(started.running, true);
  assert.equal(started.reviewer_session_id, 'rev-1');

  // P1-3 regression: 409 read_only_unsupported preserves server localized user_message/error instead of machine code
  const err409 = classifySessionReviewStartError(
    409,
    'conflict',
    '',
    '{"code":"read_only_unsupported","user_message":"Codex CLI does not support read-only mode on this machine"}'
  );
  assert.equal(err409.kind, 'read_only_unsupported');
  assert.equal(err409.code, 'read_only_unsupported');
  assert.equal(err409.message, 'Codex CLI does not support read-only mode on this machine');
  assert.equal(extractHubErrorMessage('{"error":"Session closed"}', ''), 'Session closed');
  assert.equal(extractHubErrorMessage('{"error":"fallback"}', 'Localized server reason'), 'Localized server reason');
  assert.equal(extractHubErrorMessage('not json', ''), '');
  assert.equal(classifySessionReviewStartError(409, 'review_running', '', '').kind, 'review_running');
  assert.equal(classifySessionReviewStartError(409, 'no_change', '', '').kind, 'no_change');
  assert.equal(classifySessionReviewStartError(409, 'session_busy', '', '').kind, 'session_busy');
});

test('isSessionReviewSourceBusy treats idle session with only pending review card as non-busy', () => {
  assert.equal(isSessionReviewSourceBusy({
    starting: false,
    sessionStarting: false,
    sessionStatusIsStarting: false,
    isWorking: false,
    isNeedsYou: true,
    totalInteractionsCount: 1,
    pendingReviewInteractionsCount: 1,
    sessionPendingInteractions: 1
  }), false);

  assert.equal(isSessionReviewSourceBusy({
    starting: false,
    sessionStarting: false,
    sessionStatusIsStarting: false,
    isWorking: false,
    isNeedsYou: true,
    totalInteractionsCount: 2,
    pendingReviewInteractionsCount: 1,
    sessionPendingInteractions: 2
  }), true);

  assert.equal(isSessionReviewSourceBusy({
    starting: true,
    sessionStarting: false,
    sessionStatusIsStarting: false,
    isWorking: false,
    isNeedsYou: false,
    totalInteractionsCount: 0,
    pendingReviewInteractionsCount: 0,
    sessionPendingInteractions: 0
  }), true);
});

test('projectSessionReviewCard prefers summary, formats reviewer label, and splits 2-option actions', () => {
  assert.equal(formatReviewerLabel('codex', 'gpt-5'), 'codex (gpt-5)');
  assert.equal(formatReviewerLabel('codex', 'codex'), 'codex');
  assert.equal(formatReviewerLabel('', 'gpt-5'), 'gpt-5');
  assert.equal(isAdvisoryReviewKind('plan'), true);
  assert.equal(isAdvisoryReviewKind('decision'), true);
  assert.equal(isAdvisoryReviewKind('code'), false);

  const viewWithSummary = projectSessionReviewCard({
    summary: '2 findings (1 blocking) · codex (gpt-5)',
    reviewKind: 'plan',
    reviewCount: 2,
    blockingCount: 1,
    reviewerLauncher: 'codex',
    reviewerModel: 'gpt-5',
    kindLabel: 'Plan second opinion',
    question: 'Apply suggested plan revisions?\nDetails below',
    fallbackTitle: 'Independent review',
    fallbackKicker: 'Independent review'
  });
  assert.equal(viewWithSummary.kicker, 'Plan second opinion · 2 findings (1 blocking) · codex (gpt-5)');
  assert.equal(viewWithSummary.title, 'Apply suggested plan revisions?');
  assert.equal(viewWithSummary.advisoryOnly, true);
  assert.equal(viewWithSummary.hasBlocking, true);

  const viewFallback = projectSessionReviewCard({
    summary: '',
    reviewKind: 'code',
    reviewCount: 3,
    blockingCount: 0,
    reviewerLauncher: 'claude',
    reviewerModel: 'opus',
    findingsText: '3 findings',
    blockingText: '',
    question: '',
    header: 'Code review',
    fallbackTitle: 'Independent review',
    fallbackKicker: 'Independent review'
  });
  assert.equal(viewFallback.kicker, '3 findings · claude (opus)');
  assert.equal(viewFallback.advisoryOnly, false);
  assert.equal(viewFallback.hasBlocking, false);

  assert.deepEqual(splitSessionReviewOptions(['answer', 'defer']), { sendIndex: 0, dismissIndex: 1 });
  assert.deepEqual(splitSessionReviewOptions(['defer', '']), { sendIndex: 1, dismissIndex: 0 });
  assert.equal(splitSessionReviewOptions(['only_one']), undefined);
  assert.notEqual(sessionReviewTargetKey('s1', 'm1', 'a'), sessionReviewTargetKey('s1', 'm1', 'b'));
});

// ---------------------------------------------------------------------------
// 3. AutoReview 10-Value Closed Outcome Mapping & N+1 Tolerance
// ---------------------------------------------------------------------------

test('AutoReview supports all 10 closed outcomes, unknown future outcomes, and wire-only running flag', () => {
  assert.equal(AUTO_REVIEW_KNOWN_OUTCOMES.length, 10);
  const expectedTones = {
    clean: 'positive',
    blocking: 'danger',
    rework_cap_reached: 'danger',
    timed_out: 'caution',
    budget_exceeded: 'caution',
    permission_blocked: 'caution',
    unavailable: 'caution',
    skipped: 'neutral',
    failed: 'caution',
    cancelled: 'neutral'
  };
  for (const outcome of AUTO_REVIEW_KNOWN_OUTCOMES) {
    assert.equal(isKnownAutoReviewOutcome(outcome), true);
    assert.ok(autoReviewOutcomeLabelKey(outcome).startsWith('auto_review_outcome_'));
    assert.equal(autoReviewOutcomeTone(outcome), expectedTones[outcome]);
  }

  // N+1 unknown outcome preserved losslessly
  const futureSummary = parseAutoReviewSummary({
    id: 'ar-99',
    state: 'done',
    outcome: 'deferred_by_policy',
    count: 2,
    blocking: 1,
    findings: '### Finding\nDetails',
    launcher: 'codex',
    model: 'gpt-5',
    effort: 'high',
    rework_round: 2,
    turns: 5,
    tool_calls: 12,
    dedup_joined: true,
    future_unknown_field: { nested: true }
  });
  assert.ok(futureSummary);
  assert.equal(futureSummary.outcome, 'deferred_by_policy');
  assert.equal(futureSummary.rework_round, 2);
  assert.equal(futureSummary.turns, 5);
  assert.equal(futureSummary.tool_calls, 12);
  assert.equal(futureSummary.dedup_joined, true);
  assert.equal(isKnownAutoReviewOutcome('deferred_by_policy'), false);
  assert.equal(autoReviewOutcomeLabelKey('deferred_by_policy'), '');
  assert.equal(autoReviewOutcomeTone('deferred_by_policy'), 'neutral');

  const projected = projectAutoReviewView(futureSummary, false);
  assert.ok(projected);
  assert.equal(projected.outcome, 'deferred_by_policy');
  assert.equal(projected.outcomeLabelKey, '');
  assert.equal(projected.reviewerLabel, 'codex (gpt-5)');
  assert.equal(projected.dedupJoined, true);
  assert.equal(projected.showFindingsCount, true);

  // Legacy state fallback + wire-only running flag
  assert.equal(effectiveAutoReviewOutcome({ id: 'ar-1', state: 'clean' }), 'clean');
  assert.equal(parseSupervisionAutoReviewRunning({ state: 'working', auto_review_running: true }), true);
  assert.equal(isAutoReviewRunning(undefined, true), true);
  const runningView = projectAutoReviewView(undefined, true);
  assert.ok(runningView);
  assert.equal(runningView.running, true);
  assert.equal(runningView.outcomeLabelKey, 'auto_review_running');
  assert.equal(runningView.tone, 'neutral');
});

// ---------------------------------------------------------------------------
// 4. PR 3 Second Opinion Anti-Rubber-Stamp & Structured Errors
// ---------------------------------------------------------------------------

test('Second Opinion enforces closed 2-value outcome, anti-rubber-stamp defaults, staleness, and localized error preservation', () => {
  assert.equal(parseSecondOpinionOutcome('blocking_found'), 'blocking_found');
  assert.equal(parseSecondOpinionOutcome('no_blocking_found'), 'no_blocking_found');
  assert.equal(parseSecondOpinionOutcome('approve'), undefined);
  assert.equal(parseSecondOpinionOutcome('pass'), undefined);

  // Rejects forbidden rubber-stamp outcomes
  assert.equal(parseSecondOpinionResult({ opinion_id: 'op-1', kind: 'plan', outcome: 'approve' }), undefined);
  assert.equal(parseSecondOpinionResult({ opinion_id: 'op-2', kind: 'plan', outcome: 'pass' }), undefined);

  // Anti-rubber-stamp visual semantics
  assert.equal(secondOpinionOutcomeTone('blocking_found'), 'danger');
  assert.equal(secondOpinionOutcomeTone('no_blocking_found'), 'neutral');
  assert.equal(secondOpinionInitialUncoveredExpanded('no_blocking_found'), true);
  assert.equal(secondOpinionInitialUncoveredExpanded('blocking_found'), false);
  assert.equal(secondOpinionFindingTone('blocking'), 'danger');
  assert.equal(secondOpinionFindingTone('concern'), 'caution');
  assert.equal(secondOpinionFindingTone('note'), 'neutral');

  const parsed = parseSecondOpinionResult({
    opinion_id: 'op-42',
    kind: 'plan',
    plan_id: 'plan-1',
    outcome: 'no_blocking_found',
    summary: 'No blocking issues in scoped diff.',
    findings: [
      {
        severity: 'concern',
        title: 'Missing rollback step',
        detail: 'Document rollback trigger.',
        evidence_ref: 'deploy.yaml:12',
        what_would_change_decision: 'Add automated rollback gate.'
      }
    ],
    uncovered_scope: ['Runtime migration under production load'],
    content_hash: 'sha256:aaaa',
    report_markdown: '# Report',
    provider: 'openai',
    model: 'gpt-5',
    cached: true,
    advisory_only: true,
    context_files: [{ path: 'deploy.yaml', sha256: 'deadbeef', bytes_read: 512, truncated: false }],
    quota: { direction_id: 'dir-1', used: 3, limit: 10, resets_at: '2026-04-18T00:00:00Z' }
  });
  assert.ok(parsed);
  assert.equal(parsed.outcome, 'no_blocking_found');
  assert.equal(parsed.advisory_only, true);
  assert.equal(parsed.cached, true);
  assert.equal(parsed.quota.used, 3);
  assert.equal(parsed.quota.limit, 10);
  assert.equal(isSecondOpinionStale(parsed, 'sha256:aaaa'), false);
  assert.equal(isSecondOpinionStale(parsed, 'sha256:bbbb'), true);
  assert.equal(isSecondOpinionStale(parsed, ''), false);

  // P1-A: resolveSecondOpinionContentHash never fabricates a decision hash when currentHash is empty and decisionAsk is empty
  const emptyDecisionHash = resolveSecondOpinionContentHash(
    'decision',
    '',
    '',
    [],
    'todo-1',
    'Review title',
    {},
    ''
  );
  assert.equal(emptyDecisionHash, '');
  assert.equal(isSecondOpinionStale(parsed, emptyDecisionHash), false);

  // When decisionAsk is non-empty, resolveSecondOpinionContentHash forwards askedAt as fallbackAskedAt
  const fallbackHash = resolveSecondOpinionContentHash(
    'decision',
    '',
    '',
    [],
    'todo-1',
    'Deploy gate',
    { question: 'Proceed?', options: [{ label: 'Yes', leads_to: 'Ship' }] },
    '2026-12-06T20:00:00.999+08:00'
  );
  assert.equal(
    fallbackHash,
    decisionContentHash({
      todo_id: 'todo-1',
      asked_at: '2026-12-06T12:00:00Z',
      title: 'Deploy gate',
      question: 'Proceed?',
      headline: '',
      detail: '',
      recommend: '',
      why_owner: '',
      cost_of_waiting: '',
      options: [{ label: 'Yes', leads_to: 'Ship' }]
    })
  );
  assert.equal(
    resolveSecondOpinionContentHash('decision', 'sha256:explicit', '', [], 'todo-1', 'T', {}, ''),
    'sha256:explicit'
  );
  assert.equal(
    resolveSecondOpinionContentHash('plan', '', 'plan-empty', [], '', '', {}, ''),
    planContentHash('plan-empty', [])
  );

  // P2-B: sessionActionsExtraRowHeights covers ineligible, single row, subtitle row, and picker + reviewers
  assert.deepEqual(sessionActionsExtraRowHeights(false, false, false, 0, 48, 44), []);
  assert.deepEqual(sessionActionsExtraRowHeights(true, false, false, 0, 48, 44), [48]);
  assert.deepEqual(sessionActionsExtraRowHeights(true, true, false, 0, 48, 44), [70]);
  assert.deepEqual(sessionActionsExtraRowHeights(true, false, true, 2, 48, 44), [48, 48, 44, 44]);

  const reqBody = buildSecondOpinionRequestBody({
    kind: 'plan',
    plan_id: 'plan-1',
    draft_tasks: [{ title: 'T1', prompt: 'P1', machine: 'm1', cwd: '/w', permission: 'default', readonly: false }],
    force_refresh: true
  });
  assert.equal(reqBody['kind'], 'plan');
  assert.equal(reqBody['plan_id'], 'plan-1');
  assert.equal(reqBody['force_refresh'], true);
  assert.equal(reqBody['draft_tasks'][0]['permission'], '');

  // Status decoding
  const status = parseSecondOpinionStatus({
    configured: true,
    provider: 'anthropic',
    model: 'claude-opus',
    daily_limit: 15,
    provider_repo_allowlist_count: 2
  });
  assert.equal(status.configured, true);
  assert.equal(status.daily_limit, 15);

  // Error classification (both top-level and nested quota fields + P1-3 user_message priority)
  assert.equal(classifySecondOpinionError(412, 'not_configured', '', '').kind, 'not_configured');
  const quotaErrFlat = classifySecondOpinionError(429, 'quota_exceeded', '', '{"code":"quota_exceeded","used":10,"limit":10}');
  assert.equal(quotaErrFlat.kind, 'quota_exceeded');
  assert.equal(quotaErrFlat.used, 10);
  assert.equal(quotaErrFlat.limit, 10);
  const quotaErrNested = classifySecondOpinionError(429, 'quota_exceeded', '', '{"code":"quota_exceeded","quota":{"used":7,"limit":12}}');
  assert.equal(quotaErrNested.used, 7);
  assert.equal(quotaErrNested.limit, 12);
  const invalidWithServerMsg = classifySecondOpinionError(400, 'invalid_request', '', '{"code":"invalid_request","user_message":"Plan has no tasks"}');
  assert.equal(invalidWithServerMsg.kind, 'invalid_request');
  assert.equal(invalidWithServerMsg.message, 'Plan has no tasks');
  const serverWithUserMsg = classifySecondOpinionError(500, 'http_error', 'Upstream reviewer overloaded', '{"error":"raw"}');
  assert.equal(serverWithUserMsg.kind, 'server');
  assert.equal(serverWithUserMsg.message, 'Upstream reviewer overloaded');
  assert.equal(classifySecondOpinionError(404, 'not_found', '', '').kind, 'target_not_found');
  assert.equal(classifySecondOpinionError(503, 'reviewer_unavailable', '', '').kind, 'reviewer_unavailable');
  assert.equal(classifySecondOpinionError(504, 'timeout', '', '').kind, 'timeout');
  assert.equal(classifySecondOpinionError(0, 'network_error', '', '').kind, 'network');
});

// ---------------------------------------------------------------------------
// 5. SessionReviewMenuState Concurrency Race, Eligibility, 401 & Busy Scope Regressions
// ---------------------------------------------------------------------------

test('SessionReviewMenuState guards concurrent GET vs POST race, undefined-state launch, 401 escalation, role/archive gating, and heartbeat dedup', async () => {
  recordedToasts.length = 0;

  let getCount = 0;
  let resolveSlowGet = null;
  let startAdmitPassed = false;
  let startBehavior = async () => ({ running: true, reviewer_session_id: 'rev-1', started_at: '2026-12-06T12:00:00Z' });
  const reportedErrors = [];

  function makeModel(overrides = {}) {
    const selectedData = overrides.selectedData || {};
    const selected = {
      kind: overrides.kind ?? 'session',
      machine: overrides.machine ?? 'm1',
      session: overrides.session ?? 's1',
      id: overrides.id ?? 's1',
      state: overrides.state ?? 'idle',
      data: () => selectedData
    };
    return {
      features: overrides.features ?? ['session_review'],
      connected: overrides.connected ?? true,
      demo: overrides.demo ?? false,
      viewerRole: overrides.viewerRole ?? 'full',
      selected,
      pendingDecisions: overrides.pendingDecisions ?? [],
      decision: overrides.decision ?? undefined,
      scope: () => overrides.scope ?? 'hub-1',
      connectionGeneration: () => overrides.generation ?? 1,
      owns: (g, s) => g === (overrides.generation ?? 1) && s === (overrides.scope ?? 'hub-1'),
      reportError: (err) => { reportedErrors.push(err); },
      repo: () => ({
        getSessionReviewState: async (_m, _s, admit) => {
          getCount++;
          if (overrides.getImpl) return overrides.getImpl(admit);
          return new Promise((resolve) => { resolveSlowGet = resolve; });
        },
        startSessionReview: async (_m, _s, _req, admit) => {
          startAdmitPassed = typeof admit === 'function' && admit() === true;
          return startBehavior();
        }
      })
    };
  }

  // 1. P1-2 & P1-B: Role & archived/deleted/assistant eligibility gating (both real wire `assistant: true` and legacy `is_assistant`)
  const ctrl = new SessionReviewMenuState();
  assert.equal(ctrl.eligible(makeModel({ viewerRole: 'read_only' })), false);
  assert.equal(ctrl.eligible(makeModel({ viewerRole: 'answer_only' })), false);
  assert.equal(ctrl.eligible(makeModel({ selectedData: { archived: true } })), false);
  assert.equal(ctrl.eligible(makeModel({ selectedData: { deleted_at: '2026-12-06T00:00:00Z' } })), false);
  assert.equal(ctrl.eligible(makeModel({ selectedData: { assistant: true } })), false);
  assert.equal(ctrl.eligible(makeModel({ selectedData: { is_assistant: true } })), false);
  assert.equal(ctrl.eligible(makeModel()), true);

  // 2. P0-3: Late GET /review (running: false) MUST NEVER overwrite newly launched POST /review (running: true),
  //    even when initial `this.state` was undefined!
  const model = makeModel();
  const pendingGet = ctrl.refresh(model);
  assert.equal(ctrl.loading, true);
  assert.equal(ctrl.state, undefined);

  // Start review while GET is still in flight and state === undefined
  await ctrl.startReview(model, 'codex');
  assert.equal(startAdmitPassed, true, 'startReview must forward admit guard to HubRepository');
  assert.equal(ctrl.state?.running, true, 'startReview must write running: true even when state was undefined');
  assert.equal(ctrl.state?.started_at, '2026-12-06T12:00:00Z');
  assert.equal(ctrl.loading, false);

  // Now the older GET /review resolves with stale `running: false`
  resolveSlowGet({ running: false, has_changes: true, reviewers: [{ launcher: 'codex', label: 'Codex' }], default_launcher: 'codex' });
  await pendingGet;
  assert.equal(ctrl.state?.running, true, 'stale GET response must NOT clobber running: true');

  // 3. P0-3: onContext heartbeat deduplication while menu stays open
  const ctrl2 = new SessionReviewMenuState();
  getCount = 0;
  const instantModel = makeModel({
    getImpl: async () => ({ running: false, has_changes: true, reviewers: [], default_launcher: 'claude' })
  });
  ctrl2.onContext(instantModel, true);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(getCount, 1);
  // Repeated heartbeats while menu remains open must NOT trigger additional GET /review calls
  ctrl2.onContext(instantModel, true);
  ctrl2.onContext(instantModel, true);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(getCount, 1, 'repeated menuOpen=true heartbeats must not spam GET /review');
  // Close and reopen triggers a fresh fetch
  ctrl2.onContext(instantModel, false);
  ctrl2.onContext(instantModel, true);
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(getCount, 2);

  // 4. P1-3 & P0-3: 409 read_only_unsupported & no_change show localized server message and update undefined state
  const ctrl3 = new SessionReviewMenuState();
  recordedToasts.length = 0;
  startBehavior = async () => {
    throw new HttpFailure(409, 'read_only_unsupported', false, false, '', '', '', '', '', '{"code":"read_only_unsupported","user_message":"Server localized read-only error"}');
  };
  await ctrl3.startReview(instantModel, 'codex');
  assert.equal(recordedToasts.at(-1).msg, 'Server localized read-only error');

  startBehavior = async () => {
    throw new HttpFailure(409, 'no_change', false, false, '', '', '', '', '', '{"code":"no_change","user_message":"No diff since base"}');
  };
  await ctrl3.startReview(instantModel);
  assert.equal(ctrl3.state?.has_changes, false);
  assert.equal(recordedToasts.at(-1).msg, 'No diff since base');

  // 5. P1-4: HTTP 401 in refresh and startReview invokes model.reportError(err)
  reportedErrors.length = 0;
  const authFailModel = makeModel({
    getImpl: async () => { throw new HttpFailure(401, 'unauthorized', false, false, '', '', '', '', '', '{"error":"Session expired"}'); }
  });
  const ctrl4 = new SessionReviewMenuState();
  await ctrl4.refresh(authFailModel);
  assert.equal(reportedErrors.length, 1);
  assert.equal(reportedErrors[0].status, 401);
  assert.equal(ctrl4.loadError, 'Session expired');

  reportedErrors.length = 0;
  startBehavior = async () => { throw new HttpFailure(401, 'unauthorized', false, false, '', '', '', '', '', '{"error":"Re-pair required"}'); };
  await ctrl4.startReview(authFailModel);
  assert.equal(reportedErrors.length, 1);
  assert.equal(reportedErrors[0].status, 401);

  // 6. P2-2: isBusy ignores pendingDecisions belonging to a different (machine, session)
  const foreignDecision = new Decision();
  foreignDecision.id = 'ix-other';
  foreignDecision.kind = 'permission';
  foreignDecision.machine = 'm2';
  foreignDecision.session = 's-other';
  foreignDecision.raw = JSON.stringify({ id: 'ix-other', machine_id: 'm2', session_id: 's-other', tool_name: 'Bash' });
  const ctrl5 = new SessionReviewMenuState();
  assert.equal(ctrl5.isBusy(makeModel({ pendingDecisions: [foreignDecision] })), false);

  // 7. P2-A: direct refresh(model) skips redundant GET /review while POST /review is still in flight
  const ctrl6 = new SessionReviewMenuState();
  getCount = 0;
  let resolveInFlightStart = null;
  startBehavior = () => new Promise((resolve) => { resolveInFlightStart = resolve; });
  const pendingStart = ctrl6.startReview(instantModel, 'codex');
  assert.equal(ctrl6.isStartingFor(ctrl6.targetKey), true);
  await ctrl6.refresh(instantModel);
  assert.equal(getCount, 0, 'refresh must skip GET /review while startReview is in flight for the same target');
  assert.equal(ctrl6.loading, false);
  resolveInFlightStart({ running: true, reviewer_session_id: 'rev-in-flight', started_at: '2026-12-06T12:30:00Z' });
  await pendingStart;
  assert.equal(ctrl6.state?.running, true);
  assert.equal(ctrl6.state?.started_at, '2026-12-06T12:30:00Z');
});

// ---------------------------------------------------------------------------
// 6. Model Layer: HubRepository, InteractionDecision, TodoWorkspace, AssistantFeed
// ---------------------------------------------------------------------------

test('HubRepository routes session review & second opinion with 120s timeout, 409 read_only_unsupported, and exact multi-manager header parity', async () => {
  const config = new EndpointConfig('https://hub.example', 'hub-1', 'tok', '', 'mgr-active');
  const transport = new HubTransport(config);
  const repo = new HubRepository(config, undefined, () => {}, 'mgr-default', transport);
  recordedTransportCalls.length = 0;

  // 1. GET session review state
  globalThis.__cmrNextResponse = JSON.stringify({ running: false, has_changes: true, reviewers: [], default_launcher: 'claude' });
  const revState = await repo.getSessionReviewState('m/1', 's 2');
  assert.equal(revState['has_changes'], true);
  assert.equal(recordedTransportCalls.at(-1).path, '/api/v1/sessions/m%2F1/s%202/review');
  assert.equal(recordedTransportCalls.at(-1).method, 'GET');

  // 2. POST start session review (filters unknown keys, uses 120s timeout)
  globalThis.__cmrNextResponse = JSON.stringify({ running: true, reviewer_session_id: 'rev-9' });
  await repo.startSessionReview('m1', 's1', { launcher: 'codex', model: 'gpt-5', unknown_key: 'drop' });
  const startCall = recordedTransportCalls.at(-1);
  assert.equal(startCall.path, '/api/v1/sessions/m1/s1/review');
  assert.equal(startCall.method, 'POST');
  assert.equal(startCall.timeout, 120000);
  assert.deepEqual(JSON.parse(startCall.payload), { launcher: 'codex', model: 'gpt-5' });

  // 3. POST start session review 409 read_only_unsupported normalization
  globalThis.__cmrNextError = new HttpFailure(
    409,
    'conflict',
    false,
    false,
    '',
    'req-1',
    '',
    '',
    '',
    JSON.stringify({ code: 'read_only_unsupported', error: 'reviewer cannot run read-only' })
  );
  await assert.rejects(
    () => repo.startSessionReview('m1', 's1', { launcher: 'codex' }),
    (err) => err instanceof HttpFailure && err.status === 409 && err.code === 'read_only_unsupported'
  );

  // 4. P0-2 regression: GET second opinion status header parity with secondOpinionManagerHeaders
  //    - empty/unspecified manager -> undefined (DO NOT strip active profile's managerId!)
  //    - explicit defaultOwner -> { 'X-Persona-Manager': '' }
  //    - explicit other manager -> { 'X-Persona-Manager': 'mgr-team-b' }
  globalThis.__cmrNextResponse = JSON.stringify({ configured: true, daily_limit: 10 });
  await repo.getSecondOpinionStatus('');
  assert.equal(recordedTransportCalls.at(-1).path, '/api/v1/modules/second-opinion/status');
  assert.deepEqual(recordedTransportCalls.at(-1).extraHeaders, secondOpinionManagerHeaders('', 'mgr-default'));
  assert.equal(recordedTransportCalls.at(-1).extraHeaders, undefined);

  await repo.getSecondOpinionStatus('mgr-default');
  assert.deepEqual(recordedTransportCalls.at(-1).extraHeaders, secondOpinionManagerHeaders('mgr-default', 'mgr-default'));
  assert.equal(recordedTransportCalls.at(-1).extraHeaders['X-Persona-Manager'], '');

  await repo.getSecondOpinionStatus('mgr-team-b');
  assert.deepEqual(recordedTransportCalls.at(-1).extraHeaders, secondOpinionManagerHeaders('mgr-team-b', 'mgr-default'));
  assert.equal(recordedTransportCalls.at(-1).extraHeaders['X-Persona-Manager'], 'mgr-team-b');

  // 5. POST second opinion review: 120s timeout + exact multi-manager header routing
  globalThis.__cmrNextResponse = JSON.stringify({ opinion_id: 'op-1', kind: 'plan', outcome: 'no_blocking_found' });
  await repo.requestSecondOpinion({ kind: 'plan', plan_id: 'p1' }, '');
  const soUnsetCall = recordedTransportCalls.at(-1);
  assert.equal(soUnsetCall.path, '/api/v1/modules/second-opinion/review');
  assert.equal(soUnsetCall.method, 'POST');
  assert.equal(soUnsetCall.timeout, 120000);
  assert.equal(soUnsetCall.extraHeaders, undefined);

  await repo.requestSecondOpinion({ kind: 'plan', plan_id: 'p1' }, 'mgr-default');
  assert.equal(recordedTransportCalls.at(-1).extraHeaders['X-Persona-Manager'], '');

  await repo.requestSecondOpinion({ kind: 'decision', todo_id: 't1' }, 'mgr-team-b');
  assert.equal(recordedTransportCalls.at(-1).extraHeaders['X-Persona-Manager'], 'mgr-team-b');
});

test('InteractionDecision helpers decode persona_session_review cards cleanly', () => {
  const decision = new Decision();
  decision.id = 'ix-review-1';
  decision.kind = 'question';
  decision.prompt = 'Send findings to agent?';
  decision.status = 'open';
  decision.machine = 'm1';
  decision.session = 's1';
  decision.raw = JSON.stringify({
    id: 'ix-review-1',
    tool_name: 'persona_session_review',
    summary: '2 findings (1 blocking) · codex (gpt-5)',
    review_kind: 'plan',
    review_report: '## Findings\n- Fix guard',
    review_count: 2,
    blocking_count: 1,
    reviewer_session_id: 'rev-sess-7',
    reviewer_launcher: 'codex',
    reviewer_model: 'gpt-5',
    review_content_hash: 'sha256:abcd',
    questions: [{
      question: 'Send findings to agent?',
      options: [
        { label: 'Send to agent', action: 'answer' },
        { label: 'Dismiss', action: 'defer' }
      ]
    }]
  });

  assert.equal(interactionIsSessionReview(decision), true);
  assert.equal(interactionSummary(decision), '2 findings (1 blocking) · codex (gpt-5)');
  assert.equal(interactionReviewKind(decision), 'plan');
  assert.equal(interactionReviewReport(decision), '## Findings\n- Fix guard');
  assert.equal(interactionReviewCount(decision), 2);
  assert.equal(interactionBlockingCount(decision), 1);
  assert.equal(interactionReviewerSessionId(decision), 'rev-sess-7');
  assert.equal(interactionReviewerLauncher(decision), 'codex');
  assert.equal(interactionReviewerModel(decision), 'gpt-5');
  assert.equal(interactionReviewerLabel(decision), 'codex (gpt-5)');
  assert.equal(interactionReviewContentHash(decision), 'sha256:abcd');
  assert.ok(interactionSessionReviewUid(decision).includes('ix-review-1'));

  const regularQuestion = new Decision();
  regularQuestion.id = 'ix-q-2';
  regularQuestion.kind = 'question';
  regularQuestion.prompt = 'Which branch?';
  regularQuestion.status = 'open';
  regularQuestion.raw = JSON.stringify({ id: 'ix-q-2', tool_name: 'ask_user' });
  assert.equal(interactionIsSessionReview(regularQuestion), false);
});

test('TodoWorkspaceItem decodes supervision.auto_review_running & auto_review without mutating closed supervision.state', () => {
  const item = new TodoWorkspaceItem({
    id: 'todo-9',
    manager: 'mgr-1',
    title: 'Harden auth middleware',
    ask: {
      verdict: 'needs_user',
      question: 'Allow fallback token?',
      headline: 'Token fallback choice',
      detail: 'Legacy clients send header X.',
      why_owner: 'Security tradeoff',
      cost_of_waiting: 'Blocks partner rollout',
      asked_at: '2026-04-17T03:00:00Z',
      options: [{ label: 'Allow', leads_to: 'Keeps legacy working' }]
    },
    supervision: {
      state: 'working',
      auto_review_running: true,
      auto_review: {
        id: 'ar-77',
        state: 'done',
        outcome: 'blocking',
        count: 3,
        blocking: 1,
        findings: 'Missing CSRF check',
        launcher: 'codex',
        model: 'gpt-5',
        rework_round: 1,
        turns: 4,
        tool_calls: 9,
        dedup_joined: true
      }
    }
  });

  assert.equal(item.supervision['state'], 'working', 'closed supervision.state must stay unchanged');
  assert.equal(item.autoReviewRunning, true);
  assert.equal(item.isAutoReviewRunning(), true);
  assert.equal(item.hasAutoReview(), true);
  assert.equal(item.autoReview?.outcome, 'blocking');
  assert.equal(item.autoReview?.rework_round, 1);
  assert.equal(item.autoReview?.dedup_joined, true);
  assert.equal(item.hasOpenOwnerDecision(), true);
  assert.equal(item.askHeadline(), 'Token fallback choice');
  assert.equal(item.askWhyOwner(), 'Security tradeoff');
  assert.equal(item.askCostOfWaiting(), 'Blocks partner rollout');
  assert.equal(item.askOptions().length, 1);

  // PlanEditTask retains launcher/model/effort for exact 9-field canonical hashing
  const editTask = new PlanEditTask({
    title: 'Deploy',
    prompt: 'Run',
    machine: 'm1',
    cwd: '/app',
    launcher: 'claude',
    model: 'opus',
    effort: 'high',
    permission: 'bypassPermissions',
    readonly: false
  });
  assert.equal(editTask.launcher, 'claude');
  assert.equal(editTask.model, 'opus');
  assert.equal(editTask.effort, 'high');
});

// ---------------------------------------------------------------------------
// 7. 4-Locale Resource Parity, Placeholders & Collision Gate
// ---------------------------------------------------------------------------

test('cross_model_review.json has 100% key and placeholder parity across base, en_US, zh_CN, ja_JP with zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = new Map();
  const extractPlaceholders = (text) => Array.from(new Set((text.match(/\{[a-zA-Z0-9_]+\}/g) || []))).sort();

  for (const locale of locales) {
    const fileUrl = new URL(`../entry/src/main/resources/${locale}/element/cross_model_review.json`, import.meta.url);
    const parsed = JSON.parse(readFileSync(fileUrl, 'utf8'));
    assert.ok(Array.isArray(parsed.string), `${locale} cross_model_review.json must have string array`);
    const entryMap = new Map();
    for (const item of parsed.string) {
      assert.equal(typeof item.name, 'string');
      assert.equal(typeof item.value, 'string');
      assert.ok(item.name.trim().length > 0, `${locale} has empty key name`);
      assert.ok(item.value.trim().length > 0, `${locale}.${item.name} has empty value`);
      assert.equal(entryMap.has(item.name), false, `${locale} duplicate key ${item.name}`);
      entryMap.set(item.name, item.value);
    }
    maps.set(locale, entryMap);
  }

  const baseMap = maps.get('base');
  const baseKeys = Array.from(baseMap.keys()).sort();
  assert.ok(baseKeys.length >= 60, 'expected full cross-model review string catalog');

  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const localeMap = maps.get(locale);
    assert.deepEqual(Array.from(localeMap.keys()).sort(), baseKeys, `${locale} key set must match base`);
    for (const key of baseKeys) {
      assert.deepEqual(
        extractPlaceholders(localeMap.get(key)),
        extractPlaceholders(baseMap.get(key)),
        `placeholder mismatch for ${locale}.${key}`
      );
    }
  }

  // Zero collisions with any other base/element/*.json file
  const elementDir = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  for (const fileName of readdirSync(elementDir)) {
    if (!fileName.endsWith('.json') || fileName === 'cross_model_review.json') continue;
    const raw = JSON.parse(readFileSync(new URL(fileName, elementDir), 'utf8'));
    if (!Array.isArray(raw.string)) continue;
    for (const entry of raw.string) {
      assert.equal(baseMap.has(entry.name), false, `key collision with ${fileName}: ${entry.name}`);
    }
  }

  // All 10 AutoReview outcome keys exist
  for (const outcome of AUTO_REVIEW_KNOWN_OUTCOMES) {
    const key = autoReviewOutcomeLabelKey(outcome);
    assert.equal(baseMap.has(key), true, `missing resource key ${key}`);
  }
});

// ---------------------------------------------------------------------------
// 8. Static ArkTS Wiring, Anti-Rubber-Stamp, Design System, Role & Lifecycle Checks
// ---------------------------------------------------------------------------

test('UI components satisfy ArkTS strict typing, anti-rubber-stamp, role gating, 401 escalation, and hygiene invariants', () => {
  const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

  const coreSrc = readEts('core/CrossModelReview.ts');
  const panelSrc = readEts('components/SecondOpinionPanel.ets');
  const menuSrc = readEts('components/SessionReviewMenu.ets');
  const menuStateSrc = readEts('models/SessionReviewMenuState.ets');
  const interactionFormSrc = readEts('components/InteractionDecisionForm.ets');
  const todoFormSrc = readEts('components/PhoneTodoDetailForm.ets');
  const approvalSrc = readEts('components/AssistantApprovalCard.ets');
  const planSrc = readEts('components/AssistantPlanCard.ets');
  const assistantCardsSrc = readEts('components/AssistantCards.ets') + '\n' + approvalSrc + '\n' + planSrc +
    '\n' + readEts('components/AssistantTrayPanel.ets') + '\n' + readEts('components/AssistantTaskBoard.ets');
  const todoPageSrc = readEts('components/TodoWorkspacePage.ets');
  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  const conversationSrc = readEts('components/Conversation.ets');
  const indexSrc = readEts('pages/Index.ets');

  // 1. Zero hardcoded hex color literals in new UI/state files
  for (const [name, src] of [
    ['CrossModelReview.ts', coreSrc],
    ['SecondOpinionPanel.ets', panelSrc],
    ['SessionReviewMenu.ets', menuSrc],
    ['SessionReviewMenuState.ets', menuStateSrc]
  ]) {
    assert.equal(/['"]#[0-9a-fA-F]{3,8}['"]/.test(src), false, `${name} must contain zero hardcoded hex color literals`);
  }

  // 2. Anti-rubber-stamp, role gate, 401 escalation, Hub scope isolation, and footer separator in SecondOpinionPanel.ets
  assert.equal(/Colors\.positive/.test(panelSrc), false, 'SecondOpinionPanel must NEVER use Colors.positive/positiveWash');
  assert.equal(panelSrc.includes('supportsSecondOpinion'), true);
  assert.equal(panelSrc.includes('secondOpinionInitialUncoveredExpanded'), true);
  assert.equal(panelSrc.includes('second_opinion_advisory_only'), true);
  assert.equal(panelSrc.includes('second_opinion_stale_badge'), true);
  assert.equal(panelSrc.includes('reqSeq'), true);
  assert.equal(panelSrc.includes('aboutToDisappear'), true);
  assert.equal(panelSrc.includes('.enabled(!this.loading)'), true);
  assert.equal(panelSrc.includes('@Param readOnly: boolean = false'), true);
  assert.equal(panelSrc.includes('viewerRole'), true);
  assert.equal(panelSrc.includes('owner.reportError(err)'), true);
  assert.equal(panelSrc.includes('this.model.scope()'), true);
  assert.equal(panelSrc.includes("'model.profile', 'decisionAsk'"), true);
  assert.equal(panelSrc.includes('footerMetaText'), true);
  assert.equal(panelSrc.includes('resolveSecondOpinionContentHash'), true);

  // 3. Session review menu, chooser keyboard-up support, zero dead ChatActionsMenuView, and race guards
  assert.equal(menuStateSrc.includes('supportsSessionReview'), true);
  assert.equal(menuStateSrc.includes('showSessionReviewerPicker'), true);
  assert.equal(menuStateSrc.includes('isSessionReviewSourceBusy'), true);
  assert.equal(menuStateSrc.includes('session_review_read_only_unsupported'), true);
  assert.equal(menuStateSrc.includes('reqSeq'), true);
  assert.equal(menuStateSrc.includes('startingKeys'), true);
  assert.equal(menuStateSrc.includes('toastCenter'), true);
  assert.equal(menuStateSrc.includes('model.reportError(err)'), true);
  assert.equal(menuStateSrc.includes("Wire.bool(selectedData, 'assistant')"), true);
  assert.equal(menuStateSrc.includes('if (!key || this.isStartingFor(key)) return;'), true);
  assert.equal(menuSrc.includes('ChatActionsMenuView'), false, 'unused dead ChatActionsMenuView must stay removed');
  assert.equal(menuSrc.includes('SessionActionsChooserList'), true);
  assert.equal(menuSrc.includes('sessionActionsChooserHeights'), true);
  assert.equal(menuSrc.includes('.constraintSize({ maxHeight: this.maxHeightVp })'), true);
  assert.equal(menuSrc.includes('session_review_this_work'), true);
  assert.equal(menuSrc.includes('session_review_with'), true);
  assert.equal(menuSrc.includes('session_review_default_tag'), true);
  assert.equal(conversationSrc.includes('SessionActionsMenu'), true);
  assert.equal(conversationSrc.includes('SessionActionsChooserList'), true);
  assert.equal(conversationSrc.includes('sessionActionsChooserHeights'), true);
  assert.equal(conversationSrc.includes('sessionReviewMenu'), true);
  assert.equal(indexSrc.includes('TitleSessionActionsMenu'), true);
  assert.equal(menuSrc.includes('SessionReviewerSubmenu'), true);
  assert.equal(indexSrc.includes('sessionReviewMenu'), true);
  assert.ok(conversationSrc.split('\n').length < 7050, 'Conversation.ets must stay below 7050 lines');
  assert.ok(indexSrc.split('\n').length < 7450, 'Index.ets must stay below 7450 lines');

  // 4. InteractionDecisionForm SessionReviewCard wiring + uid-scoped expand + zero duplicate kicker + zero green approve badge
  assert.equal(interactionFormSrc.includes('projectSessionReviewCard'), true);
  assert.equal(interactionFormSrc.includes('splitSessionReviewOptions'), true);
  assert.equal(interactionFormSrc.includes('reviewReportExpandedUid'), true);
  assert.equal(interactionFormSrc.includes('sessionReviewBody'), true);
  assert.equal(interactionFormSrc.includes('sessionReviewActions'), true);
  assert.equal(interactionFormSrc.includes("if (this.isSessionReviewCard()) return tr('session_review_title');"), true);
  const reviewBodyMatch = interactionFormSrc.match(/@Builder sessionReviewBody\(\)[\s\S]*?@Builder sessionReviewActions\(\)[\s\S]*?private usesBeautifulQuestionStepper/);
  assert.ok(reviewBodyMatch, 'expected sessionReviewBody and sessionReviewActions builders');
  assert.equal(/Colors\.positive/.test(reviewBodyMatch[0]), false, 'SessionReviewCard must NEVER use Colors.positive');

  // 5. PhoneTodoDetailForm AutoReview collapsible section
  assert.equal(todoFormSrc.includes('projectAutoReviewView'), true);
  assert.equal(todoFormSrc.includes('autoReviewSection'), true);
  assert.equal(todoFormSrc.includes('autoReviewExpandedKey'), true);
  assert.equal(todoFormSrc.includes('MarkdownText'), true);

  // 6. SecondOpinionPanel mounted in the review card (with reviewHasTodoAsk + readOnly), TodoWorkspacePage (readOnly), CoreTasksView (canWrite + non-terminal + typed TasksKernelAskOption)
  assert.equal(approvalSrc.includes('SecondOpinionPanel'), true);
  assert.equal(planSrc.includes('planEditDraftTasks'), true);
  assert.equal(planSrc.includes('sendDraftTasks: true'), true);
  assert.equal(approvalSrc.includes('reviewHasTodoAsk'), true);
  assert.equal(approvalSrc.includes('return Object.keys(ask).length > 0 ? ask : Wire.payload([], []);'), true);
  assert.equal(approvalSrc.includes('readOnly: !this.active || !this.model.canApprove()'), true);
  assert.equal(todoPageSrc.includes('SecondOpinionPanel'), true);
  assert.equal(todoPageSrc.includes('ownerDecisionSection'), true);
  assert.equal(todoPageSrc.includes('readOnly: !this.workspace.detailEditable()'), true);
  assert.equal(coreTasksSrc.includes('SecondOpinionPanel'), true);
  assert.equal(coreTasksSrc.includes('(opt: TasksKernelAskOption)'), true);
  assert.equal(coreTasksSrc.includes('!isTerminalCoreTaskPhase(d.task.phase) && supportsSecondOpinion'), true);
  assert.equal(/JSON\.stringify/.test(coreTasksSrc), false, 'CoreTasksView must keep zero JSON.stringify invariant');

  // 7. All referenced tr('session_review_*'|'auto_review_*'|'second_opinion_*') keys exist in cross_model_review.json
  const baseCatalog = JSON.parse(
    readFileSync(new URL('../entry/src/main/resources/base/element/cross_model_review.json', import.meta.url), 'utf8')
  );
  const keySet = new Set(baseCatalog.string.map((entry) => entry.name));
  const combinedUi = [panelSrc, menuSrc, menuStateSrc, interactionFormSrc, todoFormSrc, assistantCardsSrc, todoPageSrc, coreTasksSrc, conversationSrc, indexSrc].join('\n');
  const referencedKeys = combinedUi.match(/['"]((?:session_review|auto_review|second_opinion)_[a-z0-9_]+)['"]/g) || [];
  assert.ok(referencedKeys.length > 20);
  for (const quoted of referencedKeys) {
    const key = quoted.slice(1, -1);
    assert.equal(keySet.has(key), true, `missing localization key referenced in UI: ${key}`);
  }

  // 8. English-only comments in newly authored TS/ETS files
  for (const [name, src] of [
    ['CrossModelReview.ts', coreSrc],
    ['SecondOpinionPanel.ets', panelSrc],
    ['SessionReviewMenu.ets', menuSrc],
    ['SessionReviewMenuState.ets', menuStateSrc]
  ]) {
    const comments = src.match(/\/\/[^\n]*|\/\*[\s\S]*?\*\//g) || [];
    for (const c of comments) {
      assert.equal(/[\u4E00-\u9FFF\u3040-\u30FF]/.test(c), false, `${name} must keep English-only comments: ${c}`);
    }
  }
});

import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const capturedRequests = [];

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'w27b-stub:kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../design/Strings') return { url: 'w27b-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w27b-stub:haptics', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'w27b-stub:transport', shortCircuit: true };
      if (specifier === './MutationStore') return { url: 'w27b-stub:mutation-store', shortCircuit: true };
      if (['../platform/LocalStore', '../platform/CredentialVault', '../platform/ConfidentialVault', '../platform/LocalAiBridge', '../platform/NativePushKit', '../platform/Pairing',
        '../platform/NativeNotifications', '../platform/NativeLiveView', '../platform/DictationPreference',
        '../platform/NativePreview', '../platform/NativeFormSync', './ToastCenter', './SshTunnel',
        './KnowledgeRecording', './DeviceLook', './ConversationTopicsStore', './ChatAttachments',
        './SessionWorkspace', './TranscriptModel', '../core/ContinuationState',
        '../formability/PersonaFormAbility'].includes(specifier)) {
        return { url: 'w27b-stub:mock:' + specifier, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w27b-stub:kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: v => new URL(v) } };
          export const util = {
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() },
            generateRandomUUID: () => crypto.randomUUID()
          };
        `
      };
    }
    if (url.startsWith('w27b-stub:kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export const common = {};
          export const i18n = { getSystemLanguage: () => 'en-US', System: { setAppPreferredLanguage() {} } };
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 }) };
          export const preferences = { getPreferencesSync: () => ({ getSync: (_k, d) => d, putSync() {}, flush() {} }) };
          export const relationalStore = { SecurityLevel: { S2: 2, S3: 3 } };
          export const deviceInfo = { marketName: 'StudioPhone' };
        `
      };
    }
    if (url === 'w27b-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export function tr(k) { return k; } export function trError(k) { return k; } export function loadStrings() {} export const Strings = { refresh() {} };' };
    }
    if (url === 'w27b-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap(){}, selection(){}, impactMedium(){}, success(){}, error(){} };' };
    }
    if (url === 'w27b-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig {
            constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '', alternateUrls = []) {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId, alternateUrls });
            }
          }
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed');
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(path, method = 'GET', body = '', _opId = '', _messageRequestBytes = undefined, _timeout = undefined, extraHeaders = undefined) {
              const parsedBody = typeof body === 'string' && body ? JSON.parse(body) : body;
              const out = await globalThis.__w27bTransportHandler({ path, method, body: parsedBody, rawBody: body, extraHeaders });
              return typeof out === 'string' ? out : JSON.stringify(out ?? {});
            }
            async requestBytes() { return new Uint8Array(0); }
            send() {}
            close() {}
          }
        `
      };
    }
    if (url === 'w27b-stub:mutation-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class MutationRecord {
            constructor(path = '', method = 'GET', body = '', operationId = '') { Object.assign(this, { path, method, body, operationId, status: 'pending' }); }
            known() { return true; }
            pending() { return false; }
          }
          export class MutationStore {
            static shared() { return new MutationStore(); }
            record() { return undefined; }
            blocked() { return []; }
            all() { return []; }
            async begin(path, method, body) { return new MutationRecord(path, method, body, 'op-' + Math.random()); }
            async finish() {}
            async purgeAll() {}
          }
        `
      };
    }
    if (url.startsWith('w27b-stub:mock:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            data = new Map();
            accepts() { return true; }
            revision() { return 0; }
            async open() {}
            async close() {}
            async get(k) { return this.data.get(k) || ''; }
            async put(k, v) { this.data.set(k, v); }
            async remove(k) { this.data.delete(k); }
            allowHub() {}
            async purgeHub() {}
          }
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export class SshTunnel { initialize(){} stop(){} async bind(){} async acquire(){return undefined;} async forget(){} }
          export class KnowledgeRecording { static async forgetProfile(){} }
          export const deviceLook = { current: { accentId: 'blue' }, async forgetHub(){} };
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export const dictationPreference = { choice: 'auto', last: '', load(){}, remember(){} };
          export const conversationTopicsStore = { topicFor() { return ''; }, applyTopic() {}, forgetHub(){}, invalidate(){}, reconnect(){} };
          export const nativeNotifications = { async initialize(){}, async clear(){}, clearAll(){}, update(){}, receive(){}, features(){ return []; } };
          export const nativeLiveView = { async initialize(){}, async receiveFleetEvent(){}, async syncFromModel(){}, async stopNow(){}, setForeground(){}, sync(){}, clear(){} };
          export function clearImagePreviews() {}
          export function reportFormEvent() {}
          export const toastCenter = { error(){}, success(){}, info(){} };
          export class ChatAttachments { static allowHub(){} static async forgetHub(){} }
          export class SessionWorkspace {}
          export class TranscriptModel { async open(){} async latest(){} async older(){} close(){} }
          export function decodeContinuationState() { return undefined; }
          export const WIDGET_PREFS_NAME = 'persona_widget_store';
          export const WIDGET_SNAPSHOT_KEY = 'snapshot';
          export const WIDGET_FORM_IDS_KEY = 'form_ids';
          export const WIDGET_FORM_DIMS_KEY = 'form_dims';
          export class WidgetSnapshot { needsYouCount = 0; workingCount = 0; unreadCount = 0; topTitle = ''; todayTokens = 0; openTodos = 0; updatedAt = 0; demoMode = false; }
          export async function publishWidgetSnapshotToPreferences() {}
          export async function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export function rememberSelectedWidgetScope() {}
          export function buildWidgetSnapshotFromModel() { return new WidgetSnapshot(); }
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();

const SecretCards = await import('../entry/src/main/ets/core/SecretCards.ts');
const PermissionDiff = await import('../entry/src/main/ets/core/PermissionDiff.ts');
const DelegateDecisions = await import('../entry/src/main/ets/core/DelegateDecisions.ts');
const WorkPresentation = await import('../entry/src/main/ets/core/WorkPresentation.ts');
const { decodeInteractionDecision, interactionResolution, interactionIsSecretHandoff, interactionIsSecretRun, interactionRequiresCardInput, interactionOwnerApprovalPhrase } =
  await import('../entry/src/main/ets/models/InteractionDecision.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig, HttpFailure } = await import('w27b-stub:transport');
const { AgentDecisionCard } = await import('../entry/src/main/ets/models/AgentDecisionQueue.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { InteractionHistoryModel } = await import('../entry/src/main/ets/models/InteractionHistory.ets');
const { ManagementModel, ManagementRow } = await import('../entry/src/main/ets/models/ManagementModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);

test('SecretCards pure TS parsing, X-Persona-Features gating, tool result redaction & op:// extension refs', () => {
  // Secret Handoff parsing
  const fillSite = SecretCards.parseSecretHandoffRequest({
    site: 'github.com',
    machine_name: 'Workstation',
    variables: [{ name: 'TOKEN', provider: 'onepassword', provider_name: '1Password', title: 'GH' }]
  });
  assert.equal(fillSite.isFill, true);
  assert.equal(fillSite.isAppFill, false);
  assert.equal(fillSite.variables[0].item, '1Password › GH');

  const launcherHandoff = SecretCards.parseSecretHandoffRequest({
    launcher: 'deploy',
    launcher_kind: 'invalid_kind',
    store_operation: 'create',
    variables: [{ name: 'NPM_TOKEN' }]
  });
  assert.equal(launcherHandoff.launcherKind, undefined);
  assert.equal(launcherHandoff.isStore, true);
  assert.equal(SecretCards.secretHandoffCanApproveFromCard(false, 1), false);
  assert.equal(SecretCards.secretHandoffCanApproveFromCard(true, 0), false);
  assert.equal(SecretCards.secretHandoffCanApproveFromCard(true, 1), true);

  // Per-request X-Persona-Features gate
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_handoff', {}, true, true), 'secret_handoff');
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_handoff', {}, true, false), undefined);
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_handoff', {}, false, true), undefined);
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_run', { delivery: 'env', commands: ['id'] }, true, true), 'secret_run_env');
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_run', { delivery: 'env' }, true, true), 'secret_run_env');
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_run', { delivery: 'stdin', commands: ['id'] }, true, true), undefined);
  assert.equal(SecretCards.secretResolveFeaturesHeader('permission', 'secret_run', { delivery: 'env', commands: ['id'] }, true, false), undefined);

  // SecretRun validation & AGY tool output parsing
  assert.equal(SecretCards.isValidSecretRunResolution({ allow: false }, false), true);
  assert.equal(SecretCards.isValidSecretRunResolution({ allow: true, values: { password: 'pw' } }, false), false);
  assert.equal(SecretCards.isValidSecretRunResolution({ allow: true, values: { password: '  ' } }, true), false);
  assert.equal(SecretCards.isValidSecretRunResolution({ allow: true, values: { password: 'pw' } }, true), true);

  const rawAgy = 'Created At: 2026-12-03T10:00:00Z\nCompleted At: 2026-12-03T10:00:05Z\nOutput:\n' + JSON.stringify({
    status: 'failed',
    machine: 'MacBook',
    message: 'Non-zero exit',
    results: [
      { command: 'step1', exit_code: 1, timed_out: false, output: 'bad', truncated: true, output_withheld: true }
    ]
  });
  const parsedRes = SecretCards.parseSecretRunResult(rawAgy);
  assert.ok(parsedRes);
  assert.equal(parsedRes.status, 'failed');
  const rows = SecretCards.secretRunResultRows(parsedRes, ['step1', 'step2']);
  assert.equal(rows.length, 2);
  assert.equal(rows[0].withheld, true);
  assert.equal(rows[0].output, '');
  assert.equal(rows[0].truncated, false);
  assert.equal(rows[1].outcome, 'not_run');
  assert.equal(SecretCards.parseSecretRunResult('not json output'), undefined);

  // WorkPresentation verb
  assert.equal(WorkPresentation.toolBaseName('mcp__persona__secret_run'), 'secret_run');

  // Extension secret_references & PUT body exclusivity
  assert.equal(SecretCards.hasExtensionSecretReferencesFeature(['extension_secret_references'], []), true);
  assert.equal(SecretCards.hasExtensionSecretReferencesFeature([], ['secret_references']), true);
  assert.deepEqual(SecretCards.buildExtensionSecretPutBody('reference', ' op://Vault/Item/field '), { reference: 'op://Vault/Item/field' });
  assert.deepEqual(SecretCards.buildExtensionSecretPutBody('value', 'secret-val'), { value: 'secret-val' });
  assert.throws(() => SecretCards.buildExtensionSecretPutBody('reference', '   '), /invalid_secret/);
});

test('PermissionDiff handles Edit diff, Edit old/new, MultiEdit edits[], Write, and ignores other-MCP Edit', () => {
  assert.equal(PermissionDiff.permissionDiffToolBaseName('mcp__persona__Edit'), 'Edit');
  assert.equal(PermissionDiff.permissionDiffToolBaseName('mcp__files__Edit'), 'mcp__files__Edit');

  const otherMcp = PermissionDiff.extractPermissionDiff('permission', 'mcp__files__Edit', { file_path: 'a.ts', old_string: 'a', new_string: 'b' });
  assert.equal(otherMcp, undefined);

  const editStrings = PermissionDiff.extractPermissionDiff('permission', 'Edit', {
    file_path: 'src/app.ts',
    old_string: 'line1\nline2\n',
    new_string: 'line1\nline2_updated\nline3\n'
  });
  assert.ok(editStrings);
  assert.equal(editStrings.path, 'src/app.ts');
  assert.deepEqual(PermissionDiff.permissionDiffTotals(editStrings), { adds: 2, dels: 1 });

  const editUnified = PermissionDiff.extractPermissionDiff('permission', 'Edit', {
    file_path: 'src/diff.ts',
    diff: '@@ -1,2 +1,2 @@\n-old\n+new\n'
  });
  assert.ok(editUnified);
  assert.equal(editUnified.changes[0].kind, 'unified');
  assert.deepEqual(PermissionDiff.permissionDiffTotals(editUnified), { adds: 1, dels: 1 });

  const emptyUnified = PermissionDiff.extractPermissionDiff('permission', 'Edit', { file_path: 'x.ts', diff: '   \n  ' });
  assert.equal(emptyUnified, undefined);

  const multi = PermissionDiff.extractPermissionDiff('permission', 'MultiEdit', {
    file_path: 'src/multi.ts',
    edits: [
      { old_string: 'a', new_string: 'b' },
      { old_string: 'c', new_string: 'd\ne' }
    ]
  });
  assert.ok(multi);
  assert.equal(multi.changes.length, 2);
  assert.deepEqual(PermissionDiff.permissionDiffTotals(multi), { adds: 3, dels: 2 });

  const writeDiff = PermissionDiff.extractPermissionDiff('permission', 'Write', {
    file_path: 'src/new.ts',
    content: 'a\nb\n'
  });
  assert.ok(writeDiff);
  assert.deepEqual(PermissionDiff.permissionDiffTotals(writeDiff), { adds: 2, dels: 0 });
});

test('PermissionDiff buildUnifiedDiffContent tracks empty context lines, git metadata headers, and CR line endings', () => {
  // Blank context line ("") inside hunk 1 must still decrement hunk line counters
  // so the next file's --- / +++ headers stay classified as file headers instead of remove/add.
  const multiFileWithBlankContext = [
    '--- a/first.ts',
    '+++ b/first.ts',
    '@@ -1,3 +1,3 @@',
    ' line1',
    '',
    '-old',
    '+new',
    '--- a/second.ts',
    '+++ b/second.ts',
    '@@ -1,1 +1,1 @@',
    '-foo',
    '+bar'
  ].join('\n');
  const parsedMulti = PermissionDiff.buildUnifiedDiffContent(multiFileWithBlankContext);
  assert.equal(parsedMulti.adds, 2);
  assert.equal(parsedMulti.dels, 2);
  assert.deepEqual(
    parsedMulti.lines.filter((l) => l.kind === 'file').map((l) => l.text),
    ['--- a/first.ts', '+++ b/first.ts', '--- a/second.ts', '+++ b/second.ts']
  );

  // "\ No newline at end of file" must NOT consume hunk lines; literal "--- " / "+++ " inside a hunk stay remove/add.
  const withNoNewlineAndDashes = [
    '@@ -1,2 +1,2 @@',
    '-first',
    '\\ No newline at end of file',
    '--- second',
    '+first',
    '+++ second'
  ].join('\n');
  const parsedInsideHunk = PermissionDiff.buildUnifiedDiffContent(withNoNewlineAndDashes);
  assert.equal(parsedInsideHunk.dels, 2);
  assert.equal(parsedInsideHunk.adds, 2);
  assert.equal(parsedInsideHunk.lines.filter((l) => l.kind === 'file').length, 0);

  // Git extended file-metadata headers outside hunks must be kind 'file', not 'context'.
  const gitMetadataDiff = [
    'diff --git a/old.ts b/new.ts',
    'similarity index 95%',
    'rename from old.ts',
    'rename to new.ts',
    'old mode 100644',
    'new mode 100755',
    'index 1111111..2222222 100755',
    '--- a/old.ts',
    '+++ b/new.ts',
    '@@ -1,1 +1,1 @@',
    '-a',
    '+b',
    'diff --git a/img.png b/img.png',
    'new file mode 100644',
    'index 0000000..3333333',
    'Binary files /dev/null and b/img.png differ'
  ].join('\n');
  const parsedGit = PermissionDiff.buildUnifiedDiffContent(gitMetadataDiff);
  assert.equal(parsedGit.adds, 1);
  assert.equal(parsedGit.dels, 1);
  assert.equal(parsedGit.lines.filter((l) => l.kind === 'context').length, 0);
  assert.ok(parsedGit.lines.some((l) => l.kind === 'file' && l.text === 'index 1111111..2222222 100755'));
  assert.ok(parsedGit.lines.some((l) => l.kind === 'file' && l.text === 'rename to new.ts'));
  assert.ok(parsedGit.lines.some((l) => l.kind === 'file' && l.text === 'Binary files /dev/null and b/img.png differ'));

  // Standalone CR line endings are split properly.
  const crUnified = PermissionDiff.buildUnifiedDiffContent('@@ -1,1 +1,1 @@\r-old\r+new\r');
  assert.equal(crUnified.adds, 1);
  assert.equal(crUnified.dels, 1);
  const crEdit = PermissionDiff.buildEditDiffContent('one\rtwo\r', 'one\rthree\r');
  assert.equal(crEdit.adds, 1);
  assert.equal(crEdit.dels, 1);
});

test('DelegateDecisions & ownerApprovalPhrase & Deny-and-Explain contract helpers', () => {
  assert.equal(DelegateDecisions.isDelegatingInteraction({ kind: 'question', delegating: true }), true);
  assert.equal(DelegateDecisions.isDelegatingInteraction({ kind: 'permission', delegating: true }), false);

  const display = DelegateDecisions.delegateContextDisplay({
    kind: 'question',
    questions: [
      { question: 'Q1', multi_select: false, options: [{ label: 'OptA' }, { label: 'OptB' }] },
      { question: 'Q2', multi_select: true, options: [{ label: 'X' }, { label: 'Y' }] }
    ],
    delegate: {
      what: 'Pick setup',
      why_now: 'Blocking build',
      recommend: 'OptA；X, Y',
      cost: 'Slower CI',
      reason: 'Matches staging',
      deadline: '2026-12-04T12:00:00Z'
    }
  });
  assert.deepEqual(display.picks, [['OptA'], ['X', 'Y']]);
  assert.equal(display.lines.some((l) => l.field === 'recommend'), false, 'recommend line hidden when matched onto options');
  assert.deepEqual(display.lines.map((l) => l.field), ['what', 'why_now', 'cost', 'reason', 'deadline']);

  assert.equal(DelegateDecisions.reanswerErrorKey(403, ''), 'delegate_error_answer_only');
  assert.equal(DelegateDecisions.reanswerErrorKey(409, ''), 'delegate_error_not_delegated');
  assert.equal(DelegateDecisions.reanswerErrorKey(400, ''), 'delegate_error_no_answer');
  assert.equal(DelegateDecisions.reanswerErrorKey(502, '', 'Gateway down'), 'Gateway down');
  assert.equal(DelegateDecisions.reanswerErrorKey(503, 'assistant_offline'), 'delegate_error_assistant_offline');
  assert.equal(DelegateDecisions.reanswerErrorKey(404, 'http_error'), 'delegate_error_unsupported');
  assert.equal(DelegateDecisions.reanswerErrorKey(404, 'no_rule'), 'delegate_error_failed');

  assert.equal(DelegateDecisions.extractOwnerApprovalPhrase({
    kind: 'permission',
    owner_proposal: false,
    owner_approval_phrases: ['go ahead']
  }), '', 'must ignore owner_approval_phrases when owner_proposal is not true');
  assert.equal(DelegateDecisions.extractOwnerApprovalPhrase({
    kind: 'permission',
    owner_proposal: true,
    owner_approval_phrases: ['  ', 'go ahead']
  }), 'go ahead');
  assert.deepEqual(DelegateDecisions.buildOwnerApprovalReplyBody('ix-1', '2026-12-03T10:00:00Z', 'go ahead', 'ev-1'), {
    text: 'go ahead',
    client_msg_id: 'ev-1',
    approval_reply_to: 'ix-1',
    approval_reply_created_at: '2026-12-03T10:00:00Z'
  });
  assert.equal(DelegateDecisions.extractOwnerApprovalPhrase({
    kind: 'permission',
    owner_proposal: true,
    approval_batch_id: 'batch-1',
    owner_approval_phrases: ['go ahead']
  }), '', 'batched permission requests must not show exact owner phrase quick reply');
  assert.deepEqual(DelegateDecisions.buildDenyAndExplainResolution('Use ripgrep instead'), { allow: false, message: 'Use ripgrep instead' });
  assert.deepEqual(DelegateDecisions.buildDenyAndExplainResolution('   '), { allow: false });
});

test('HubRepository.resolve enforces card-only secret gates and attaches X-Persona-Features headers', async () => {
  capturedRequests.length = 0;
  globalThis.__w27bTransportHandler = async (req) => {
    capturedRequests.push(req);
    return { status: 'resolved' };
  };
  const repo = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', 'tok', '', 'm1'));
  const handoff = decodeInteractionDecision({
    interaction: {
      id: 'sh-1',
      kind: 'permission',
      tool_name: 'secret_handoff',
      always_label: 'claude in My Mac',
      tool_input: { variables: [{ name: 'API_KEY', provider: 'onepassword', provider_name: '1Password' }] }
    }
  });
  assert.equal(interactionIsSecretHandoff(handoff), true);
  assert.equal(interactionRequiresCardInput(handoff), true);
  await assert.rejects(repo.resolve(handoff, 'allow', {}, 'op-bad', undefined, false), /secret_handoff_elsewhere/);
  assert.equal(capturedRequests.length, 0, 'non-card secret_handoff approval must not hit network');

  await repo.resolve(handoff, 'allow_always', {}, 'op-ok', undefined, true);
  assert.equal(capturedRequests.length, 1);
  assert.equal(capturedRequests[0].extraHeaders?.['X-Persona-Features'], 'secret_handoff');
  assert.deepEqual(capturedRequests[0].body, { allow: true, always: true });

  await repo.resolve(handoff, 'deny', {}, 'op-deny', undefined, false);
  assert.equal(capturedRequests[1].extraHeaders, undefined);
  assert.deepEqual(capturedRequests[1].body, { allow: false });

  const runEnv = decodeInteractionDecision({
    interaction: {
      id: 'sr-1',
      kind: 'permission',
      tool_name: 'secret_run',
      fields: [{ key: 'password', label: 'Password', secret: true }],
      tool_input: { commands: ['id'], delivery: 'env', machine_name: 'My Mac' }
    }
  });
  assert.equal(interactionIsSecretRun(runEnv), true);
  await assert.rejects(repo.resolve(runEnv, 'allow', { password: 'pw' }, 'op-sr-bad', undefined, false), /secret_run_env_elsewhere/);
  await repo.resolve(runEnv, 'allow', { password: 'pw' }, 'op-sr-ok', undefined, true);
  assert.equal(capturedRequests[2].extraHeaders?.['X-Persona-Features'], 'secret_run_env');
  assert.deepEqual(capturedRequests[2].body, { allow: true, values: { password: 'pw' } });

  // AgentDecisionCard disables quick options on secret cards
  const ownerStub = { scope: () => 'hub-1' };
  const shCard = new AgentDecisionCard(ownerStub, 'm1', 'mach', 's1', {
    interaction: { id: 'sh-1', kind: 'permission', tool_name: 'secret_handoff', tool_input: { variables: [{ name: 'API_KEY' }] } }
  });
  const srCard = new AgentDecisionCard(ownerStub, 'm1', 'mach', 's1', {
    interaction: { id: 'sr-1', kind: 'permission', tool_name: 'secret_run', fields: [{ key: 'password', secret: true }], tool_input: { commands: ['id'] } }
  });
  assert.deepEqual(shCard.quickOptions(), []);
  assert.deepEqual(srCard.quickOptions(), []);

  // Permission denial sends explanation in { allow: false, message } for both 'message' and 'feedback' inputs
  const editPerm = decodeInteractionDecision({
    interaction: { id: 'p-deny', kind: 'permission', tool_name: 'Bash', tool_input: { command: 'rm -rf /tmp/x' } }
  });
  assert.deepEqual(interactionResolution(editPerm, 'deny', { message: 'Use mv instead' }), { allow: false, message: 'Use mv instead' });
  assert.deepEqual(interactionResolution(editPerm, 'deny', { feedback: 'Use mv instead' }), { allow: false, message: 'Use mv instead' });
  await repo.resolve(editPerm, 'deny', { message: 'Use mv instead' }, 'op-deny-msg', undefined, true);
  assert.deepEqual(capturedRequests[capturedRequests.length - 1].body, { allow: false, message: 'Use mv instead' });
});

test('ClientModel handles owner_reply, WS delegated events, reanswer, and preserves secret 403 error codes', async () => {
  const model = createClient();
  const sent = [];
  globalThis.__w27bTransportHandler = async (req) => {
    sent.push(req);
    if (req.path.endsWith('/messages')) {
      return { accepted: true, state: 'done', approval_reply: true, interaction_id: 'ix-perm-1' };
    }
    if (req.path.includes('/reanswer')) {
      return { ok: true, id: 'ix-del-1', answers: { Q1: 'SQLite' } };
    }
    return { status: 'resolved' };
  };
  const repo = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', 'tok', '', 'work'));
  model.profile = new HubProfile('hub-1', 'Hub 1', 'https://hub.example');
  model.profile.manager = 'work';
  model.repository = repo;
  model.connected = true;
  model.selected = new ResourceRow('s1', 'Agent', 'session');
  model.selected.machine = 'm1';
  model.selected.session = 's1';
  model.sessions = [model.selected];

  const perm = decodeInteractionDecision({
    interaction: {
      id: 'ix-perm-1',
      kind: 'permission',
      tool_name: 'Edit',
      created_at: '2026-12-03T08:00:00Z',
      owner_proposal: true,
      owner_approval_phrases: ['ship it']
    }
  });
  assert.equal(interactionOwnerApprovalPhrase(perm), 'ship it');
  model.decision = perm;
  await model.answer('owner_reply', {}, perm, undefined, true);
  const posts = sent.filter((r) => r.method === 'POST');
  assert.equal(posts.length, 1);
  assert.equal(posts[0].path, '/api/v1/sessions/m1/s1/messages');
  assert.equal(posts[0].body.text, 'ship it');
  assert.equal(posts[0].body.approval_reply_to, 'ix-perm-1');
  assert.equal(perm.status, 'resolved');

  // WS delegated interaction_resolved -> interaction_reanswered
  model.event(JSON.stringify({
    type: 'interaction_resolved',
    interaction: {
      id: 'ix-del-1',
      kind: 'question',
      machine_id: 'm1',
      session_id: 's1',
      manager: 'work',
      questions: [{ question: 'Q1', options: [{ label: 'PG' }, { label: 'SQLite' }] }]
    },
    resolution: { answered_by: 'assistant', reason: 'Fast default', answers: { Q1: 'PG' } },
    reanswerable: true
  }));
  assert.equal(model.delegatedForSelected().length, 1);
  assert.equal(model.delegatedForSelected()[0].answers.Q1, 'PG');

  const err = await model.reanswerDelegated(model.delegatedForSelected()[0], { Q1: 'SQLite' });
  assert.equal(err, '');
  assert.equal(model.reansweredFor(model.delegatedForSelected()[0].id)?.Q1, 'SQLite');
  const reanswerCall = sent.find((r) => r.path.includes('/reanswer'));
  assert.ok(reanswerCall);
  assert.equal(reanswerCall.path, '/api/v1/interactions/ix-del-1/reanswer?manager=work');
  assert.equal(reanswerCall.extraHeaders?.['X-Persona-Manager'], 'work');

  model.event(JSON.stringify({ type: 'interaction_reanswered', id: 'ix-del-1', resolution: { answers: { Q1: 'PG' } } }));
  assert.equal(model.reansweredFor(model.delegatedForSelected()[0].id)?.Q1, 'PG');

  // secret_handoff_elsewhere error code preserved without clearing error into generic failed
  globalThis.__w27bTransportHandler = async () => {
    throw new HttpFailure(403, 'secret_handoff_elsewhere');
  };
  const sh = decodeInteractionDecision({
    interaction: {
      id: 'sh-err',
      kind: 'permission',
      machine_id: 'm1',
      session_id: 's1',
      tool_name: 'secret_handoff',
      tool_input: { variables: [{ name: 'TOK' }] }
    }
  });
  sh.machine = 'm1';
  sh.session = 's1';
  model.pendingDecisions = [sh];
  model.pendingDecisionTarget = model.target();
  model.decision = sh;
  await model.answer('allow', {}, sh, undefined, true);
  assert.equal(model.error, 'secret_handoff_elsewhere');
  assert.equal(sh.status, 'open');
  assert.equal(model.reconnectPaused, false, '403 secret refusal must not pause WS reconnect');

  // Docked sendOwnerApprovalPhrase works even when selected is an Assistant conversation
  model.selected = new ResourceRow('conv-main', 'Assistant', 'conversation');
  const dockedPerm = decodeInteractionDecision({
    interaction: {
      id: 'ix-dock-perm',
      kind: 'permission',
      machine_id: 'm2',
      session_id: 's2',
      tool_name: 'Edit',
      created_at: '2026-12-03T09:00:00Z',
      owner_proposal: true,
      owner_approval_phrases: ['proceed']
    }
  });
  dockedPerm.machine = 'm2';
  dockedPerm.session = 's2';
  globalThis.__w27bTransportHandler = async (req) => {
    sent.push(req);
    return { accepted: true, state: 'done', approval_reply: true, interaction_id: 'ix-dock-perm' };
  };
  assert.equal(await model.sendOwnerApprovalPhrase(dockedPerm), true);
  const dockedPost = sent[sent.length - 1];
  assert.equal(dockedPost.path, '/api/v1/sessions/m2/s2/messages');
  assert.equal(dockedPost.body.text, 'proceed');
  assert.equal(model.error, '', 'successful owner reply clears prior error');
});

test('ManagementModel supports op:// secret references (exclusive PUT) and handoff rule deletion', async () => {
  const model = createClient();
  const calls = [];
  globalThis.__w27bTransportHandler = async (req) => {
    calls.push(req);
    if (req.path === '/api/v1/extensions') return { extensions: [{ id: 'github', name: 'GitHub', status: 'running' }] };
    if (req.path === '/api/v1/extensions/github/-/') {
      return {
        id: 'github',
        name: 'GitHub',
        status: 'running',
        features: ['secret_references'],
        secrets: [{
          name: 'token',
          title: 'Token',
          set: true,
          reference: { provider: 'onepassword', provider_name: '1Password', reference: 'op://Eng/GH/token', title: 'GH Token' }
        }],
        secret_users: [{ kind: 'extension', extension: 'github', extension_name: 'GitHub', secret: 'token', reference: 'op://Eng/GH/token' }],
        handoff_rules: [{ id: 'r1', reference: 'op://Eng/GH/token', launcher: 'claude', machine: 'My Mac' }]
      };
    }
    if (req.path.endsWith('/handoff-rules/missing') && req.method === 'DELETE') {
      throw new HttpFailure(404, 'no_rule');
    }
    return { ok: true };
  };
  model.profile = new HubProfile('hub-1', 'Hub 1', 'https://hub.example', '', 'tok', '', 'personal');
  model.repository = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', 'tok', '', 'personal'));
  model.connected = true;
  const mgmt = new ManagementModel();
  await mgmt.load('extensions', model);
  assert.equal(await mgmt.openExtension(model, new ManagementRow('github')), true);
  assert.equal(mgmt.supportsExtensionSecretReferences(model), true);
  assert.equal(mgmt.extensionSecretFields[0].useReference, true);
  assert.equal(mgmt.extensionSecretFields[0].value, 'op://Eng/GH/token');
  assert.equal(mgmt.extensionSecretUsers.length, 1);
  assert.equal(mgmt.extensionHandoffRules.length, 1);

  // Reference save sends ONLY { reference }
  mgmt.changeInput(mgmt.extensionSecretFields, 'token', 'op://Eng/GH/token2');
  assert.equal(await mgmt.saveExtensionSecret(model, mgmt.extensionSecretFields[0]), true);
  const putRef = calls.find((c) => c.method === 'PUT' && c.path.includes('/secrets/token'));
  assert.deepEqual(putRef.body, { reference: 'op://Eng/GH/token2' });

  // Toggling off clears value and sends ONLY { value }
  mgmt.setSecretUseReference('token', false);
  assert.equal(mgmt.extensionSecretFields[0].value, '');
  mgmt.changeInput(mgmt.extensionSecretFields, 'token', 'raw-token-value');
  assert.equal(await mgmt.saveExtensionSecret(model, mgmt.extensionSecretFields[0]), true);
  const putVal = calls.filter((c) => c.method === 'PUT' && c.path.includes('/secrets/token'))[1];
  assert.deepEqual(putVal.body, { value: 'raw-token-value' });

  // Handoff rule deletion + 404 no_rule handling + read_only guard
  assert.equal(await mgmt.removeExtensionHandoffRule(model, 'r1'), true);
  assert.equal(await mgmt.removeExtensionHandoffRule(model, 'missing'), false);
  assert.equal(mgmt.error, 'no_rule');
  const beforeReadOnlyCount = calls.length;
  mgmt.extensionDetail = { ...mgmt.extensionDetail, read_only: true };
  assert.equal(await mgmt.removeExtensionHandoffRule(model, 'r1'), false);
  assert.equal(calls.length, beforeReadOnlyCount, 'read_only extension must not dispatch DELETE handoff-rule');
});

test('InteractionHistoryModel parses delegation metadata & DemoRepository serves offline Wave 27B fixtures', async () => {
  const repo = new DemoRepository();
  assert.ok(repo.features.includes('extension_secret_references'));

  // Open list still leads with demo-plan-review
  const openResp = await repo.call('/api/v1/interactions');
  assert.equal(openResp.interactions[0].id, 'demo-plan-review');

  // History exposes delegated entry + reanswer
  const histModel = new InteractionHistoryModel();
  const model = createClient();
  model.useDemo();
  model.selected = new ResourceRow('demo-agent-delegated', 'Delegated', 'session');
  model.selected.machine = 'demo-mac';
  model.selected.session = 'demo-agent-delegated';
  await histModel.open(model, true, true);
  assert.equal(histModel.rows.length, 1);
  assert.equal(histModel.rows[0].answeredBy, 'assistant');
  assert.equal(histModel.rows[0].reanswerable, true);
  assert.equal(histModel.rows[0].answers['Which database driver should we keep?'], 'PostgreSQL');

  // Secret handoff & secret run feature gating in DemoRepository
  await assert.rejects(
    repo.call('/api/v1/interactions/demo-secret-handoff-1/resolve', 'POST', { allow: true }),
    { status: 403, code: 'secret_handoff_elsewhere' }
  );
  await repo.call('/api/v1/interactions/demo-secret-handoff-1/resolve', 'POST', { allow: true }, '', undefined, false, undefined, false, undefined, {
    'X-Persona-Features': 'secret_handoff'
  });

  await assert.rejects(
    repo.call('/api/v1/interactions/demo-secret-run-env-1/resolve', 'POST', { allow: true, values: { password: 'pw' } }),
    { status: 403, code: 'secret_run_env_elsewhere' }
  );
  await repo.call('/api/v1/interactions/demo-secret-run-env-1/resolve', 'POST', { allow: true, values: { password: 'pw' } }, '', undefined, false, undefined, false, undefined, {
    'X-Persona-Features': 'secret_run_env'
  });
  const historyAfter = await repo.call('/api/v1/interactions/history?machine_id=demo-mac&session_id=demo-agent-secrets');
  const srHist = historyAfter.interactions.find((i) => i.id === 'demo-secret-run-env-1');
  assert.equal(srHist.resolution.values, undefined, 'demo history must redact secret run password');

  // Reanswer + extension secrets + handoff rule 404
  const reanswered = await repo.call('/api/v1/interactions/demo-delegated-q-1/reanswer', 'POST', {
    answers: { 'Which database driver should we keep?': 'SQLite' }
  });
  assert.equal(reanswered.reanswered, true);
  await assert.rejects(repo.call('/api/v1/extensions/github/-/secrets/token', 'PUT', { value: 'v', reference: 'op://x/y/z' }), { status: 400, code: 'invalid_secret' });
  await repo.call('/api/v1/extensions/github/-/secrets/token', 'PUT', { reference: 'op://Eng/GH/token2' });
  const extAfter = await repo.call('/api/v1/extensions/github/-/');
  assert.equal(extAfter.secrets[0].reference.reference, 'op://Eng/GH/token2');
  await repo.call('/api/v1/extensions/onepassword/-/handoff-rules/rule-demo-1', 'DELETE');
  await assert.rejects(repo.call('/api/v1/extensions/onepassword/-/handoff-rules/rule-demo-1', 'DELETE'), { status: 404, code: 'no_rule' });

  // Raw screen fixture uses 'screen' field (not 'screen_text') & resolves via keys + owner_reply
  const openRaw = (await repo.call('/api/v1/interactions')).interactions.find((i) => i.id === 'demo-screen-raw-1');
  assert.ok(openRaw?.interaction?.screen, 'demo-screen-raw-1 must expose raw screen field');
  await repo.call('/api/v1/interactions/demo-screen-raw-1/resolve', 'POST', { keys: ['enter'], text: 'secret-pass' });
  const screenHist = (await repo.call('/api/v1/interactions/history?machine_id=demo-mac&session_id=demo-agent-screen')).interactions[0];
  assert.equal(screenHist.resolution.text, undefined, 'secret raw screen text must be redacted in demo history');

  const ownerReply = await repo.call('/api/v1/sessions/demo-mac/demo-agent-diff/messages', 'POST', {
    text: 'go ahead',
    client_msg_id: 'ev-demo-1',
    approval_reply_to: 'demo-perm-diff-edit-1'
  });
  assert.equal(ownerReply.approval_reply, true);
  assert.equal(ownerReply.interaction_id, 'demo-perm-diff-edit-1');
});

test('Harmony UI guardrails, zero hex literals, and 4-locale secrets_diff_delegate.json parity', () => {
  const newUiFiles = [
    'components/SecretCardsForm.ets',
    'components/PermissionDiffView.ets',
    'components/DelegateViews.ets'
  ];
  for (const rel of newUiFiles) {
    const src = readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
    assert.doesNotMatch(src, /#[0-9a-fA-F]{3,8}/, `${rel} must not contain hardcoded hex colors`);
    assert.doesNotMatch(src, /\.bindSheet\(/, `${rel} must not chain bindSheet`);
  }
  const histSrc = readFileSync(new URL('../entry/src/main/ets/components/InteractionHistoryPage.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(histSrc, /\}\)\s*\.bindSheet\(/, 'InteractionHistoryPage must not chain .bindSheet on one node');
  assert.match(histSrc, /Column\(\)\.width\(0\)\.height\(0\)\s*\.bindSheet\(\$\$this\.reanswerOpen/);

  const convSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  assert.match(convSrc, /Column\(\)\.width\(0\)\.height\(0\)\s*\.bindSheet\(\$\$this\.reanswerOpen/);

  const formSrc = readFileSync(new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url), 'utf8');
  for (const needle of ['SecretHandoffForm', 'SecretRunForm', 'PermissionDiffView', 'DelegateNotes', 'AssistantPickTag', 'owner_reply_once', 'deny_explain_btn', 'interaction.screen.keybar', 'screen_view_terminal', 'submitOwnerReply', 'answerOwnerReply']) {
    assert.ok(formSrc.includes(needle), `InteractionDecisionForm.ets missing ${needle}`);
  }
  const secretFormSrc = readFileSync(new URL('../entry/src/main/ets/components/SecretCardsForm.ets', import.meta.url), 'utf8');
  assert.ok(secretFormSrc.includes('this.handoff.appId'));
  assert.ok(secretFormSrc.includes('if (!this.handoff.isFill)'));
  assert.ok(secretFormSrc.includes("tr('secret_handoff_always_allow')"));
  assert.ok(secretFormSrc.includes('resolveMachineName'));
  const wrapMatches = [...secretFormSrc.matchAll(/Flex\(\{[^}]*FlexWrap\.Wrap[^}]*\}\)\s*\{/g)];
  for (const match of wrapMatches) {
    let depth = 1;
    let cursor = (match.index || 0) + match[0].length;
    while (cursor < secretFormSrc.length && depth > 0) {
      if (secretFormSrc[cursor] === '{') depth += 1;
      else if (secretFormSrc[cursor] === '}') depth -= 1;
      cursor += 1;
    }
    const blockBody = secretFormSrc.slice((match.index || 0) + match[0].length, cursor);
    assert.doesNotMatch(blockBody, /\.layoutWeight\(/, 'FlexWrap.Wrap block must not use layoutWeight');
  }
  const diffViewSrc = readFileSync(new URL('../entry/src/main/ets/components/PermissionDiffView.ets', import.meta.url), 'utf8');
  assert.ok(diffViewSrc.includes("@Monitor('requestKey')"));
  const delViewSrc = readFileSync(new URL('../entry/src/main/ets/components/DelegateViews.ets', import.meta.url), 'utf8');
  assert.ok(delViewSrc.includes('onDismiss'));
  assert.ok(delViewSrc.includes('originalAttributionText'));
  assert.ok(histSrc.includes('entryKey(entry)'));
  assert.doesNotMatch(histSrc, /ForEach\([\s\S]*JSON\.stringify/);

  const baseDir = new URL('../entry/src/main/resources/base/element/', import.meta.url);
  const existingKeys = new Set();
  for (const file of readdirSync(baseDir)) {
    if (!file.endsWith('.json') || file === 'secrets_diff_delegate.json' || file === 'color.json' || file === 'float.json') continue;
    const data = JSON.parse(readFileSync(new URL(file, baseDir), 'utf8'));
    for (const item of data.string || []) existingKeys.add(item.name);
  }
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keyLists = locales.map((loc) => {
    const json = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${loc}/element/secrets_diff_delegate.json`, import.meta.url), 'utf8'));
    assert.ok(Array.isArray(json.string) && json.string.length > 0);
    for (const item of json.string) {
      assert.ok(typeof item.name === 'string' && item.name.length > 0);
      assert.ok(typeof item.value === 'string' && item.value.length > 0, `${loc} missing value for ${item.name}`);
      if (loc === 'base') {
        assert.equal(existingKeys.has(item.name), false, `key ${item.name} collides with existing resource file`);
      }
    }
    return json.string.map((i) => i.name).sort();
  });
  for (let i = 1; i < keyLists.length; i++) {
    assert.deepEqual(keyLists[i], keyLists[0], `${locales[i]} locale keys mismatch base`);
  }
});

test('live delegated cards and history keep the same previews and send only changed answers', async () => {
  const model = createClient();
  const sent = [];
  globalThis.__w27bTransportHandler = async req => {
    sent.push(req);
    return { ok: true };
  };
  model.repository = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', '', '', 'work'));
  model.profile = new HubProfile('hub-1', 'Example', 'https://hub.example');
  model.profile.manager = 'work';
  model.connected = true;
  model.selected = new ResourceRow('s1', 'Agent', 'session');
  model.selected.machine = 'm1';
  model.selected.session = 's1';
  model.sessions = [model.selected];
  model.queueRefresh = () => {};
  const key = '  Layout? ';
  const mockup = '  Monday\n    09:30  Read\n\n    11:00  Write';
  const interaction = { id: 'layout', kind: 'question', machine_id: 'm1', session_id: 's1', manager: 'work',
    questions: [{ question: key, multi_select: true, options: [
      { label: 'List', description: 'In order', preview: mockup },
      { label: 'Board', preview: '  **literal**' }, { label: 'Other', preview: ' \t\n' },
      { label: 'Legacy' }, { label: 'Invalid', preview: { text: 'invalid' } }
    ] }, { question: 'Color?', options: [{ label: 'Blue', preview: 'Blue' }] }] };
  const frame = { type: 'interaction_resolved', status: 'resolved', interaction,
    resolution: { answered_by: 'assistant', answers: { [key]: 'List', 'Color?': 'Blue' } } };
  model.event(JSON.stringify(frame));
  const [live] = model.delegatedForSelected();
  assert.equal(live.questions[0].options[0].preview, mockup);
  assert.deepEqual(live.questions[0].options.map(o => o.preview), [mockup, '  **literal**', undefined, undefined, undefined]);
  assert.equal(live.questions[0].question, key);
  assert.equal(live.questions[0].options[0].description, 'In order');
  const [history] = DelegateDecisions.parseDelegatedHistory([frame]);
  assert.deepEqual(history.questions, live.questions);
  const state = DelegateDecisions.initialReanswerState(live);
  assert.deepEqual(state.picked, [['List'], ['Blue']]);
  assert.deepEqual(DelegateDecisions.changedReanswerForState(live, undefined, state.picked, state.custom), {});
  assert.equal(sent.length, 0);
  state.picked[0].push('Board');
  const edits = DelegateDecisions.changedReanswerForState(live, undefined, state.picked, state.custom);
  assert.deepEqual(edits, { [key]: 'List, Board' });
  assert.equal(await model.reanswerDelegated(live, edits), '');
  assert.equal(sent.length, 1);
  assert.equal(sent[0].path, '/api/v1/interactions/layout/reanswer?manager=work');
  assert.deepEqual(sent[0].body, { answers: { [key]: 'List, Board' } });
  assert.equal(model.reansweredFor(live.id)[key], 'List, Board');
  model.selected.session = 'other';
  assert.equal(model.delegatedForSelected().length, 0);
});

test('a resolution with only an id retains the pending option preview and ignores duplicate deliveries', () => {
  const model = createClient();
  model.profile = new HubProfile('hub-1', 'Example', 'https://hub.example');
  model.profile.manager = 'work';
  model.selected = new ResourceRow('s1', 'Agent', 'session');
  model.selected.machine = 'm1';
  model.selected.session = 's1';
  model.connected = true;
  model.queueRefresh = () => {};
  const pending = { id: 'layout', kind: 'question', machine_id: 'm1', session_id: 's1',
    questions: [{ question: 'Layout?', options: [{ label: 'List', preview: '  item' }] }] };
  model.pendingDecisions = [decodeInteractionDecision(pending)];
  const frame = { type: 'interaction_resolved', id: pending.id, resolution: {
    answered_by: 'assistant', answers: { 'Layout?': 'List' }
  } };
  model.event(JSON.stringify(frame));
  model.event(JSON.stringify(frame));
  const rows = model.delegatedForSelected();
  assert.equal(rows.length, 1);
  assert.equal(rows[0].questions[0].options[0].preview, '  item');
});

test('an already resolved delegation keeps the original illustration and the assistant’s actual answer', async () => {
  const model = createClient();
  const sent = [];
  globalThis.__w27bTransportHandler = async req => {
    sent.push(req);
    return { already: true, resolution: { answered_by: 'assistant', answers: { 'Layout?': 'List' } } };
  };
  model.repository = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', '', '', 'work'));
  model.profile = new HubProfile('hub-1', 'Example', 'https://hub.example');
  model.profile.manager = 'work';
  model.connected = true;
  model.selected = new ResourceRow('s1', 'Agent', 'session');
  model.selected.machine = 'm1';
  model.selected.session = 's1';
  model.loadChat = async () => {};
  const decision = decodeInteractionDecision({ interaction: {
    id: 'layout', kind: 'question', machine_id: 'm1', session_id: 's1', manager: 'work',
    questions: [{ question: 'Layout?', options: [{ label: 'List', preview: '  one' }, { label: 'Board' }] }]
  } });
  model.decision = decision;
  await model.answer('answer', { 'Layout?': 'Board' }, decision, undefined, true);
  assert.deepEqual(sent.map(row => row.body), [{ answers: { 'Layout?': 'Board' } }]);
  const [live] = model.delegatedForSelected();
  assert.equal(live.questions[0].options[0].preview, '  one');
  assert.equal(live.answers['Layout?'], 'List');
  assert.deepEqual(DelegateDecisions.initialReanswerState(live).picked, [['List']]);
});

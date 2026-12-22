import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'sender-perm:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport')) {
      return { url: 'sender-perm:transport', shortCircuit: true };
    }
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore')) {
      return { url: 'sender-perm:local', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'sender-perm:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const util = { generateRandomUUID: () => 'op-synthetic-1' };`
      };
    }
    if (url === 'sender-perm:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', rawBody = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
              this.rawBody = rawBody;
            }
          }
          export class EndpointConfig {
            constructor(baseUrl = 'https://hub.example.test', hubId = 'hub-1', token = '', pin = '', managerId = 'work') {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId });
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(path, method = 'GET', body = '', op = '') {
              const out = await globalThis.__senderPermRequest({ path, method, body: body ? JSON.parse(body) : {}, op });
              return JSON.stringify(out ?? {});
            }
            close() {}
          }
        `
      };
    }
    if (url === 'sender-perm:local') {
      return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    }
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  draftSha256,
  normalizeDraftLineEndings,
  sha256Hex
} = await import('../entry/src/main/ets/core/DraftSha256.ts');

const {
  parseSenderOptions,
  resolveOutboundSenderState,
  permissionOffersAlways,
  permissionAnsweredEcho,
  isPermissionTextEdited,
  outboundSenderErrorKey
} = await import('../entry/src/main/ets/core/OutboundSenders.ts');

const {
  decodeInteractionDecision,
  interactionSenderOptions,
  interactionHasSenderOptions,
  interactionDefaultSender,
  interactionHasEditableText,
  interactionEditableText,
  interactionVoiceLintReport,
  interactionHasVoiceLintHardBlocks,
  interactionDraftSha256,
  interactionOccurrenceKey,
  interactionSenderState,
  interactionPermissionOffersAlways,
  interactionCanUseOwnerApprovalPhrase,
  interactionPermissionAnsweredEcho,
  interactionRequiresCardInput,
  interactionSessionAllowance,
  interactionResolution,
  interactionHistoryResolution
} = await import('../entry/src/main/ets/models/InteractionDecision.ets');

const { AgentDecisionCard, AgentDecisionQueue } = await import('../entry/src/main/ets/models/AgentDecisionQueue.ets');
const { InteractionHistoryModel } = await import('../entry/src/main/ets/models/InteractionHistory.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig, HttpFailure } = await import('sender-perm:transport');
const { Decision, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { buildApprovalPayload } = await import('../entry/src/main/ets/core/XiaoYiActions.ts');
const { parseAgentCardPayload } = await import('../entry/src/main/ets/core/AgentCardPayload.ts');

function makePermissionDecision(extra = {}) {
  return decodeInteractionDecision({
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    always_honored: true,
    ...extra
  });
}

const BOT_ENABLED = {
  key: 'bot:release',
  label: 'Release Bot',
  detail: 'Workspace app',
  connector: 'larkcli',
  identity: 'bot',
  chat_scope: 'group',
  available: true,
  hint: 'Recommended for group notifications'
};

const USER_ENABLED_WITH_HINT = {
  key: 'user:personal',
  label: 'Personal Account',
  detail: 'Signed in',
  connector: 'lark',
  identity: 'user',
  chat_scope: 'owner_dm',
  available: true,
  hint: 'Bot cannot post in direct chats'
};

const BOT_DISABLED = {
  key: 'bot:release',
  label: 'Release Bot',
  connector: 'larkcli',
  identity: 'bot',
  chat_scope: 'group',
  available: false,
  unavailable_reason: 'Bot is not a member of this group'
};

test('parses sender_options supporting both disabled:true and available:false plus hint and unavailable_reason', () => {
  const parsed = parseSenderOptions([
    BOT_ENABLED,
    BOT_DISABLED,
    { key: 'user:alt', label: 'Alt User', identity: 'user', disabled: true, unavailable_reason: 'Session expired' }
  ]);
  assert.equal(parsed.length, 3);
  assert.equal(parsed[0].disabled, false);
  assert.equal(parsed[0].available, true);
  assert.equal(parsed[0].hint, 'Recommended for group notifications');
  assert.equal(parsed[1].disabled, true);
  assert.equal(parsed[1].available, false);
  assert.equal(parsed[1].unavailableReason, 'Bot is not a member of this group');
  assert.equal(parsed[2].disabled, true);
  assert.equal(parsed[2].unavailableReason, 'Session expired');
});

test('strict Non-Auto-Promotion: missing, unknown, or disabled default_sender never promotes to user or enables Allow', () => {
  const options = parseSenderOptions([BOT_DISABLED, USER_ENABLED_WITH_HINT]);

  // Disabled default stays selected to surface unavailableReason, canSend remains false (no silent promotion to user).
  const disabledDefault = resolveOutboundSenderState(options, 'bot:release', '');
  assert.equal(disabledDefault.selectedKey, 'bot:release');
  assert.equal(disabledDefault.isSelectedDisabled, true);
  assert.equal(disabledDefault.effectiveKey, '');
  assert.equal(disabledDefault.canSend, false);
  assert.equal(disabledDefault.isPersonalIdentity, false);
  assert.equal(disabledDefault.unavailableReason, 'Bot is not a member of this group');

  // Missing default leaves nothing selected, canSend remains false.
  const emptyDefault = resolveOutboundSenderState(options, '', '');
  assert.equal(emptyDefault.selectedKey, '');
  assert.equal(emptyDefault.effectiveKey, '');
  assert.equal(emptyDefault.needsExplicitPick, true);
  assert.equal(emptyDefault.canSend, false);

  // Unknown default never falls back to user.
  const unknownDefault = resolveOutboundSenderState(options, 'bot:nonexistent', '');
  assert.equal(unknownDefault.selectedKey, '');
  assert.equal(unknownDefault.canSend, false);

  // Explicitly attempting to pick the disabled option is ignored.
  const pickedDisabled = resolveOutboundSenderState(options, '', 'bot:release');
  assert.equal(pickedDisabled.effectiveKey, '');
  assert.equal(pickedDisabled.canSend, false);

  // Decision resolution throws invalid_sender_selection until an available option is explicitly chosen.
  const req = makePermissionDecision({ sender_options: [BOT_DISABLED, USER_ENABLED_WITH_HINT], default_sender: 'bot:release' });
  assert.throws(() => interactionResolution(req, 'allow', {}), /invalid_sender_selection/);
  assert.throws(() => interactionResolution(req, 'allow', { selected_sender: 'bot:release' }), /invalid_sender_selection/);

  const explicitRes = interactionResolution(req, 'allow', { selected_sender: 'user:personal' });
  assert.deepEqual(explicitRes, { allow: true, selected_sender: 'user:personal' });
});

test('independent rendering: personal-send warning and SenderOption.hint never mask each other', () => {
  const options = parseSenderOptions([BOT_ENABLED, USER_ENABLED_WITH_HINT]);
  const state = resolveOutboundSenderState(options, 'bot:release', 'user:personal');
  assert.equal(state.canSend, true);
  assert.equal(state.isPersonalIdentity, true);
  assert.equal(state.hintText, 'Bot cannot post in direct chats');

  // Verify OutboundSenderPicker renders personal warning and hint in two separate independent `if` blocks.
  const pickerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/OutboundSenderPicker.ets', import.meta.url),
    'utf8'
  );
  assert.match(pickerSrc, /if\s*\(this\.state\.isPersonalIdentity\)/);
  assert.match(pickerSrc, /if\s*\(this\.state\.hintText\)/);
  assert.doesNotMatch(pickerSrc, /isPersonalIdentity\s*\?\s*.*hintText|hintText\s*\?\?\s*.*personal_warning/);
  assert.match(pickerSrc, /option\.unavailableReason/);
});

test('always is hidden and quick-allow is disabled whenever sender_options or editable_text is present', async () => {
  const withSenders = makePermissionDecision({ sender_options: [BOT_ENABLED], default_sender: 'bot:release' });
  const withEditable = makePermissionDecision({ editable_text: 'Original message' });
  const ordinary = makePermissionDecision({});

  assert.equal(interactionSessionAllowance(ordinary), true);
  assert.equal(interactionSessionAllowance(withSenders), false);
  assert.equal(interactionSessionAllowance(withEditable), false);
  assert.equal(interactionPermissionOffersAlways(withSenders, undefined, ''), false);
  assert.equal(interactionPermissionOffersAlways(withEditable, undefined, ''), false);
  assert.equal(permissionOffersAlways(true, false, false, false, true), false);
  assert.equal(permissionOffersAlways(false, true, false, false, true), false);
  assert.equal(interactionRequiresCardInput(ordinary), false);
  assert.equal(interactionRequiresCardInput(withSenders), true);
  assert.equal(interactionRequiresCardInput(withEditable), true);

  assert.throws(() => interactionResolution(withSenders, 'allow_session', { selected_sender: 'bot:release' }), /unsupported/);
  assert.throws(() => interactionResolution(withEditable, 'allow_session', {}), /unsupported/);

  // AgentDecisionCard suppresses quick-allow buttons on list/summary/hover cards.
  const stubOwner = { scope: () => 'hub-1:work' };
  const rawBase = {
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    always_honored: true
  };
  const senderCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', { ...rawBase, sender_options: [BOT_ENABLED], default_sender: 'bot:release' });
  const editableCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', { ...rawBase, editable_text: 'Original message' });
  const ordinaryCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', rawBase);
  assert.deepEqual(ordinaryCard.quickOptions(), ['allow', 'deny']);
  assert.deepEqual(senderCard.quickOptions(), []);
  assert.deepEqual(editableCard.quickOptions(), []);

  // Headless XiaoYi & AgentUI card payloads refuse quick-approve and require opening the screen.
  const xiaoYiBase = {
    id: 'p1', machineId: 'm1', sessionId: 's1', kind: 'permission', status: 'open',
    summary: 'Send', toolName: 'messenger_send', createdAt: '2026-12-01T10:00:00Z',
    delegating: false, muted: false, quiet: false, planThen: '', hasRequiredFields: false
  };
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasSenderOptions: true }).kind, 'needs_screen');
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasSenderOptions: true }).reason, 'outbound_review_required');
  assert.equal(buildApprovalPayload({ ...xiaoYiBase, hasEditableText: true }).kind, 'needs_screen');
  assert.equal(buildApprovalPayload(xiaoYiBase).kind, 'resolve');
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasSenderOptions: true }).canApproveInline,
    false
  );
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasEditableText: true }).canApproveInline,
    false
  );
  assert.equal(
    parseAgentCardPayload({ variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true }).canApproveInline,
    true
  );

  // HubRepository blocks !fromCard allow on sender_options / editable_text cards with 403 outbound_card_only.
  const calls = [];
  globalThis.__senderPermRequest = async (req) => {
    calls.push(req);
    return { ok: true, resolution: { allow: true, selected_sender: 'bot:release' } };
  };
  const repo = new HubRepository(new EndpointConfig(), undefined);
  await assert.rejects(
    () => repo.resolve(withSenders, 'allow', { selected_sender: 'bot:release' }, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  await assert.rejects(
    () => repo.resolve(withEditable, 'allow', {}, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  assert.equal(calls.length, 0);

  // Card-originated allow succeeds and submits selected_sender.
  const resolved = await repo.resolve(withSenders, 'allow', { selected_sender: 'bot:release' }, '', undefined, true);
  assert.equal(resolved.ok, true);
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0].body, { allow: true, selected_sender: 'bot:release' });
});

test('editable_text validation, unchanged omission, deny stripping, and owner-phrase gating', () => {
  const req = makePermissionDecision({
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Draft report ready',
    owner_proposal: true,
    owner_approval_phrases: ['approve send']
  });

  assert.equal(interactionHasSenderOptions(req), true);
  assert.equal(interactionSenderOptions(req).length, 2);
  assert.equal(interactionDefaultSender(req), 'bot:release');
  assert.equal(interactionHasEditableText(req), true);
  assert.equal(interactionEditableText(req), 'Draft report ready');

  // Unchanged editable text omits edited_text.
  assert.deepEqual(
    interactionResolution(req, 'allow', { selected_sender: 'bot:release', edited_text: 'Draft report ready' }),
    { allow: true, selected_sender: 'bot:release' }
  );

  // Modified text submits edited_text.
  assert.deepEqual(
    interactionResolution(req, 'allow', { selected_sender: 'user:personal', edited_text: 'Updated report ready' }),
    { allow: true, selected_sender: 'user:personal', edited_text: 'Updated report ready' }
  );

  // Whitespace-only edited text blocks Allow.
  assert.throws(
    () => interactionResolution(req, 'allow', { selected_sender: 'bot:release', edited_text: '   \n\t ' }),
    /required/
  );

  // Deny strips BOTH selected_sender and edited_text even if edited text is blank and all senders unavailable.
  const blockedReq = makePermissionDecision({
    sender_options: [BOT_DISABLED],
    default_sender: 'bot:release',
    editable_text: 'Original'
  });
  const denied = interactionResolution(blockedReq, 'deny', {
    selected_sender: 'bot:release',
    edited_text: '   ',
    message: 'Do not post'
  });
  assert.deepEqual(denied, { allow: false, message: 'Do not post' });
  assert.equal('selected_sender' in denied, false);
  assert.equal('edited_text' in denied, false);

  // Owner approval phrase is valid only on default sender + unedited text.
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'bot:release', 'Draft report ready'), true);
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'user:personal', 'Draft report ready'), false);
  assert.equal(interactionCanUseOwnerApprovalPhrase(req, 'bot:release', 'Edited text'), false);
});

test('occurrence-level UI state key isolates sender choice and edits per card instance', () => {
  const a = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const otherSession = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's2', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const sameIdNewTime = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:05:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const changedAvail = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_DISABLED], default_sender: 'bot:release', editable_text: 'Hello' });
  const changedEditable = makePermissionDecision({ id: 'p-1', machine_id: 'm1', session_id: 's1', created_at: '2026-12-01T10:00:00Z', sender_options: [BOT_ENABLED], default_sender: 'bot:release', editable_text: 'Hello v2' });

  const keyA = interactionOccurrenceKey(a);
  assert.notEqual(keyA, interactionOccurrenceKey(otherSession));
  assert.notEqual(keyA, interactionOccurrenceKey(sameIdNewTime));
  assert.notEqual(keyA, interactionOccurrenceKey(changedAvail));
  assert.notEqual(keyA, interactionOccurrenceKey(changedEditable));
});

test('answered echo displays sender label, edited state, always-allowed, or deny reason and honors already:true', async () => {
  const req = makePermissionDecision({
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Initial'
  });

  const allowedEdited = permissionAnsweredEcho(
    interactionSenderOptions(req),
    'bot:release',
    { allow: true, selected_sender: 'user:personal', edited_text: 'Revised' }
  );
  assert.deepEqual(allowedEdited, {
    outcomeKey: 'decision_allowed_edited',
    senderLabel: 'Personal Account',
    denyReason: '',
    edited: true,
    always: false
  });

  const alwaysEcho = permissionAnsweredEcho([], '', { allow: true, always: true });
  assert.equal(alwaysEcho.outcomeKey, 'decision_always_allowed');
  assert.equal(alwaysEcho.always, true);

  const deniedEcho = permissionAnsweredEcho(interactionSenderOptions(req), 'bot:release', {
    allow: false,
    message: 'Wrong channel'
  });
  assert.equal(deniedEcho.outcomeKey, 'decision_denied_reason');
  assert.equal(deniedEcho.denyReason, 'Wrong channel');
  assert.equal(deniedEcho.senderLabel, '');

  // Authoritative `already: true` resolution captured on AgentDecisionQueue overrides local submission.
  const rawCardData = {
    id: 'perm-1',
    kind: 'permission',
    status: 'open',
    manager: 'work',
    machine_id: 'm1',
    session_id: 's1',
    tool_name: 'messenger_send',
    summary: 'Send update to team group',
    created_at: '2026-12-01T10:00:00Z',
    sender_options: [BOT_ENABLED, USER_ENABLED_WITH_HINT],
    default_sender: 'bot:release',
    editable_text: 'Initial'
  };
  const queue = new AgentDecisionQueue();
  const agentRow = new ResourceRow('s1', 'Agent', 'session');
  agentRow.machine = 'm1'; agentRow.session = 's1'; agentRow.manager = 'work'; agentRow.group = 'g1';
  const fakeRepo = {
    async decisions() { return [rawCardData]; },
    async resolve() {
      return {
        already: true,
        resolution: { allow: true, selected_sender: 'user:personal', edited_text: 'Resolved elsewhere' }
      };
    }
  };
  const fakeOwner = {
    connected: true,
    profile: { id: 'g1', manager: 'work' },
    connectionGeneration: () => 1,
    scope: () => 'hub-1:work',
    owns: () => true,
    sessions: [agentRow],
    directoryOwners: () => [fakeOwner],
    directoryOwnerFor: () => fakeOwner,
    canApprove: () => true,
    canApproveSession: () => true,
    operationBlocked: () => false,
    viewFor: async () => fakeOwner,
    repo: () => fakeRepo,
    refresh: async () => {}
  };
  await queue.reload(fakeOwner);
  assert.equal(queue.cards.length, 1);
  const card = queue.cards[0];
  await queue.answerForm(fakeOwner, agentRow, card, 'allow', { selected_sender: 'bot:release' }, 'op-1', () => true, true);
  assert.equal(card.request.status, 'resolved');
  const echo = interactionPermissionAnsweredEcho(card.request);
  assert.equal(echo?.outcomeKey, 'decision_allowed_edited');
  assert.equal(echo?.senderLabel, 'Personal Account');

  // History redaction keeps allow/always/selected_sender/edited_text/message while stripping secrets.
  const safeHist = interactionHistoryResolution(card.request);
  assert.deepEqual(safeHist, { allow: true, selected_sender: 'user:personal', edited_text: 'Resolved elsewhere' });

  const histModel = new InteractionHistoryModel();
  assert.ok(histModel);
  assert.equal(outboundSenderErrorKey(400, 'invalid_sender_selection'), 'outbound_error_invalid_sender');
  assert.equal(outboundSenderErrorKey(400, 'invalid_edited_text'), 'outbound_error_edited_text');
  assert.equal(outboundSenderErrorKey(400, '', '{"error":"selected_sender unavailable"}'), 'outbound_error_invalid_sender');
});

test('Pass 1 P0/P1/P2 regressions: ArkTS ForEach slice/key, V2 occurrence monitors & feedback cleanup, resolved footer & owner-phrase forwarding', () => {
  // P0-1: OutboundSenderPicker passes mutable slice() to ForEach and includes full identity fields in keyGenerator + loadFailed retry.
  const pickerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/OutboundSenderPicker.ets', import.meta.url),
    'utf8'
  );
  assert.match(pickerSrc, /ForEach\(\s*this\.state\.options\.slice\(\)/);
  assert.match(pickerSrc, /option\.label/);
  assert.match(pickerSrc, /option\.detail/);
  assert.match(pickerSrc, /option\.chatScope/);
  assert.match(pickerSrc, /this\.optionSelected\(option\)\s*\?\s*'1'\s*:\s*'0'/);
  assert.match(pickerSrc, /this\.state\.loadFailed\s*&&\s*this\.canRetry/);
  assert.match(pickerSrc, /\.constraintSize\(\{\s*minHeight:\s*Tokens\.controlBar\s*\}\)/);

  const outboundCoreSrc = readFileSync(
    new URL('../entry/src/main/ets/core/OutboundSenders.ts', import.meta.url),
    'utf8'
  );
  assert.match(outboundCoreSrc, /return Promise\.reject\(error\);/);

  // P0-2: Wire.ets Decision traces id/machine/session/revision/raw, and InteractionDecisionForm monitors request + isolates editable_text getters & TextArea.onChange.
  const wireSrc = readFileSync(
    new URL('../entry/src/main/ets/models/Wire.ets', import.meta.url),
    'utf8'
  );
  const decisionClassBlock = wireSrc.slice(wireSrc.indexOf('export class Decision'), wireSrc.indexOf('export class DecisionField'));
  assert.match(decisionClassBlock, /@Trace\s+id:/);
  assert.match(decisionClassBlock, /@Trace\s+machine:/);
  assert.match(decisionClassBlock, /@Trace\s+session:/);
  assert.match(decisionClassBlock, /@Trace\s+revision:/);
  assert.match(decisionClassBlock, /@Trace\s+raw:/);

  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
  assert.match(formSrc, /@Monitor\('request',\s*'request\.id',\s*'request\.raw',\s*'request\.machine',\s*'request\.session'\)/);
  assert.match(formSrc, /@Monitor\('request',\s*'request\.id',\s*'request\.raw'\)\s+resetSkipReason/);
  assert.match(formSrc, /private currentEditedTextDraft\(\): string/);
  assert.match(formSrc, /private isEditingOutboundText\(\): boolean/);
  assert.match(formSrc, /TextArea\(\{\s*text:\s*this\.currentEditedTextDraft\(\)/);
  assert.match(formSrc, /Text\(this\.currentEditedTextDraft\(\)\)/);
  assert.match(formSrc, /if\s*\(this\.activeOccurrenceKey\s*!==\s*interactionOccurrenceKey\(this\.request\)\)\s*\{\s*this\.ensureOccurrenceScoped\(\);\s*return;\s*\}/);

  // P1-1: Cancel & switching away from Deny clear feedback, and permissionHasDenyReason / ordinary Deny ignore hidden feedback.
  assert.match(formSrc, /this\.denyExplaining\s*=\s*false;\s*this\.selected\s*=\s*'';\s*this\.setText\('feedback',\s*''\);/);
  assert.match(formSrc, /private selectActionChoice\(value:\s*string\): void/);
  assert.match(formSrc, /if\s*\(action==='deny'\s*&&\s*!this\.denyExplaining\s*&&\s*this\.textValues\s*&&\s*this\.textValues\['feedback'\]\)\s*this\.setText\('feedback',\s*''\);/);
  assert.match(formSrc, /return\s*\(this\.denyExplaining\s*\|\|\s*this\.selected\s*===\s*'deny'\)\s*&&\s*\(this\.textValues\['feedback'\]\s*\|\|\s*''\)\.trim\(\)\.length\s*>\s*0;/);

  // P2-1: InteractionDecision.ets drops unused `export type` re-export.
  const decisionModelSrc = readFileSync(
    new URL('../entry/src/main/ets/models/InteractionDecision.ets', import.meta.url),
    'utf8'
  );
  assert.doesNotMatch(decisionModelSrc, /export type\s*\{[^}]*OutboundSenderState/);

  // P2-4: ClientInteractionController.ets forwards selectedSender, editedText, denyReason, ackHardBlocks into interactionCanUseOwnerApprovalPhrase.
  const clientSrc = readFileSync(
    new URL('../entry/src/main/ets/models/ClientInteractionController.ets', import.meta.url),
    'utf8'
  );
  assert.match(clientSrc, /interactionCanUseOwnerApprovalPhrase\(decision,\s*selectedSender,\s*editedText,\s*denyReason,\s*ackHardBlocks\)/);

  // P2-5: InteractionDecisionForm.ets responseFooter() guards all 3 branches with status !== 'resolved'.
  const footerStart = formSrc.indexOf('@Builder responseFooter()');
  const footerBlock = formSrc.slice(footerStart, formSrc.indexOf('@Builder formBody()'));
  assert.equal((footerBlock.match(/this\.request\.status\s*!==\s*'resolved'/g) || []).length, 3);
});

test('DraftSha256 matches all cross-platform FIPS 180-4 vectors, LF normalization, and surrogate/U+FFFD UTF-8 parity', () => {
  assert.equal(draftSha256(''), 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(draftSha256('abc'), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');

  const cjkWant = '61f8655a9b219b9ce122c6c7cd59ad09feac38240699cfec8d0c9b1e81a748ab';
  assert.equal(normalizeDraftLineEndings('第一行\r\n第二行'), '第一行\n第二行');
  assert.equal(normalizeDraftLineEndings('第一行\r第二行'), '第一行\n第二行');
  assert.equal(draftSha256('第一行\r\n第二行'), cjkWant);
  assert.equal(draftSha256('第一行\r第二行'), cjkWant);
  assert.equal(draftSha256('第一行\n第二行'), cjkWant);

  assert.equal(draftSha256('Ship 🚀🎉 now'), 'a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d');

  // Block-boundary lengths and lone surrogates match Node TextEncoder (U+FFFD) + crypto SHA-256.
  for (const sample of ['a'.repeat(55), 'b'.repeat(56), 'c'.repeat(64), 'd'.repeat(130), 'hi\ud800there', 'hi\udc00there', 'trail\ud800']) {
    const expected = createHash('sha256').update(new TextEncoder().encode(sample)).digest('hex');
    assert.equal(sha256Hex(sample), expected, `sha256Hex mismatch for length ${sample.length}`);
  }
});

test('outbound voice gate: lenient report parsing, interactionResolution full matrix, CRLF revert, 409 error routing, and guards', async () => {
  const HARD_BLOCK_REPORT = {
    lang: 'en',
    hard_blocks: [
      {
        code: 'POLARITY_FLIP',
        msg: 'Polarity reversed compared to source',
        source_clause: 'Rollout is not ready yet',
        out_clause: 'Rollout is ready now'
      }
    ],
    soft_hints: [{ code: 'EN_MSG_FILLER', msg: 'Trim filler' }],
    auto_fixes: ['cjk_latin_space', 'trailing_period']
  };
  const draft = 'Line one\r\nLine two';
  const expectedSha = draftSha256(draft);

  const lintReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: expectedSha,
    lint_report: HARD_BLOCK_REPORT,
    owner_proposal: true,
    owner_approval_phrases: ['send it']
  });

  // Lenient parsing retains report, hard blocks, and draft_sha256; future unknown codes fail closed.
  const parsed = interactionVoiceLintReport(lintReq);
  assert.ok(parsed);
  assert.equal(parsed.hard_blocks?.length, 1);
  assert.equal(parsed.soft_hints?.length, 1);
  assert.deepEqual(parsed.auto_fixes, ['cjk_latin_space', 'trailing_period']);
  assert.equal(interactionHasVoiceLintHardBlocks(lintReq), true);
  assert.equal(interactionDraftSha256(lintReq), expectedSha);

  const futureReq = makePermissionDecision({
    lint_report: {
      lang: 'fr',
      hard_blocks: [{ code: 'FUTURE_GUARD', msg: 'Future safety rule' }]
    }
  });
  assert.equal(interactionHasVoiceLintHardBlocks(futureReq), true);
  assert.equal(interactionVoiceLintReport(futureReq)?.hard_blocks?.[0]?.msg, 'Future safety rule');

  const emptyLintReq = makePermissionDecision({ lint_report: { lang: 'en', hard_blocks: [] } });
  assert.equal(interactionVoiceLintReport(emptyLintReq), undefined);
  assert.equal(interactionHasVoiceLintHardBlocks(emptyLintReq), false);

  const malformedLintReq = makePermissionDecision({ lint_report: 'not-an-object' });
  assert.equal(interactionVoiceLintReport(malformedLintReq), undefined);

  // Occurrence key changes when draft_sha256 or hard_blocks change.
  const otherShaReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: draftSha256('different'),
    lint_report: HARD_BLOCK_REPORT
  });
  const otherBlockReq = makePermissionDecision({
    editable_text: draft,
    draft_sha256: expectedSha,
    lint_report: {
      lang: 'en',
      hard_blocks: [{ code: 'NEW_NUMBER', msg: 'Unexpected number' }]
    }
  });
  assert.notEqual(interactionOccurrenceKey(lintReq), interactionOccurrenceKey(otherShaReq));
  assert.notEqual(interactionOccurrenceKey(lintReq), interactionOccurrenceKey(otherBlockReq));

  // Unedited Allow with hard_blocks requires explicit ack_hard_blocks.
  assert.throws(() => interactionResolution(lintReq, 'allow', {}), /voice_lint_ack_required/);

  // CRLF-normalized revert counts as unchanged: re-locks Allow and rejects edit_reason.
  assert.equal(isPermissionTextEdited(true, 'Line one\r\nLine two', 'Line one\nLine two'), false);
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: 'Line one\nLine two' }),
    /voice_lint_ack_required/
  );
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: 'Line one\nLine two', ack_hard_blocks: true, edit_reason: 'tone' }),
    /invalid_edit_reason/
  );

  // Unedited Allow with ack_hard_blocks succeeds and carries canonical approved_text_sha256.
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha }
  );

  // Unedited Allow with edit_reason is rejected.
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { ack_hard_blocks: true, edit_reason: 'fact_error' }),
    /invalid_edit_reason/
  );

  // Edited Allow unlocks without ack_hard_blocks, hashes edited text, and accepts valid edit_reason.
  const edited = 'Rollout is not ready yet.';
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { edited_text: edited, edit_reason: 'fact_error' }),
    { allow: true, edited_text: edited, edit_reason: 'fact_error', approved_text_sha256: draftSha256(edited) }
  );
  // Edited Allow with explicit ack_hard_blocks carries ack_hard_blocks: true (post-relint override).
  assert.deepEqual(
    interactionResolution(lintReq, 'allow', { edited_text: edited, ack_hard_blocks: true }),
    { allow: true, edited_text: edited, ack_hard_blocks: true, approved_text_sha256: draftSha256(edited) }
  );
  // Edited Allow with unknown edit_reason fails.
  assert.throws(
    () => interactionResolution(lintReq, 'allow', { edited_text: edited, edit_reason: 'not_a_reason' }),
    /invalid_edit_reason/
  );

  // Soft-hints-only card omits ack_hard_blocks even if passed, and still encodes approved_text_sha256.
  const softOnlyReq = makePermissionDecision({
    editable_text: 'Short note',
    draft_sha256: draftSha256('Short note'),
    lint_report: { lang: 'en', soft_hints: [{ code: 'EMOJI', msg: 'Avoid emoji' }] }
  });
  assert.deepEqual(
    interactionResolution(softOnlyReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, approved_text_sha256: draftSha256('Short note') }
  );

  // Card with draft_sha256 but no editable_text falls back to draft_sha256; card with neither editable_text nor draft_sha256 omits approved_text_sha256.
  const hashOnlyReq = makePermissionDecision({
    draft_sha256: expectedSha,
    lint_report: HARD_BLOCK_REPORT
  });
  assert.deepEqual(
    interactionResolution(hashOnlyReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha }
  );
  assert.deepEqual(
    interactionResolution(futureReq, 'allow', { ack_hard_blocks: true }),
    { allow: true, ack_hard_blocks: true }
  );

  // Deny strips ack_hard_blocks, approved_text_sha256, selected_sender, edited_text, and keeps valid edit_reason.
  const denied = interactionResolution(lintReq, 'deny', {
    selected_sender: 'bot:release',
    edited_text: 'ignored',
    ack_hard_blocks: true,
    message: 'Needs rewrite',
    edit_reason: 'overstepped'
  });
  assert.deepEqual(denied, { allow: false, message: 'Needs rewrite', edit_reason: 'overstepped' });
  assert.equal('ack_hard_blocks' in denied, false);
  assert.equal('approved_text_sha256' in denied, false);
  assert.throws(() => interactionResolution(lintReq, 'deny', { edit_reason: 'bogus' }), /invalid_edit_reason/);

  // Dismiss never includes edit_reason, ack_hard_blocks, or approved_text_sha256.
  assert.deepEqual(
    interactionResolution(lintReq, 'dismiss', { ack_hard_blocks: true, edit_reason: 'tone' }),
    { dismiss: true }
  );

  // Always is hidden & rejected whenever hard_blocks exist (even without sender_options or editable_text).
  assert.equal(interactionSessionAllowance(futureReq), false);
  assert.equal(interactionPermissionOffersAlways(futureReq, undefined, ''), false);
  assert.equal(permissionOffersAlways(false, false, false, false, true, true), false);
  assert.throws(() => interactionResolution(futureReq, 'allow_session', {}), /unsupported/);

  // Ordinary Always rejects edit_reason and never emits voice-gate fields.
  const plainSessionReq = makePermissionDecision({ session_id: 's1' });
  assert.throws(() => interactionResolution(plainSessionReq, 'allow_session', { edit_reason: 'tone' }), /invalid_edit_reason/);
  assert.deepEqual(interactionResolution(plainSessionReq, 'allow_session', {}), { allow: true, always: true });

  // Owner approval phrase requires ackHardBlocks when hard_blocks exist.
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', draft, '', false), false);
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', draft, '', true), true);
  assert.equal(interactionCanUseOwnerApprovalPhrase(lintReq, '', edited, '', true), false);

  // HTTP 409 approved_text_mismatch, 400 voice-gate errors, and local Error messages route BEFORE status === 400.
  assert.equal(outboundSenderErrorKey(409, 'approved_text_mismatch'), 'approved_text_mismatch');
  assert.equal(outboundSenderErrorKey(400, 'voice_lint_ack_required'), 'voice_lint_ack_required');
  assert.equal(outboundSenderErrorKey(400, 'invalid_edit_reason'), 'invalid_edit_reason');
  assert.equal(outboundSenderErrorKey(0, '', '', 'voice_lint_ack_required'), 'voice_lint_ack_required');
  assert.equal(outboundSenderErrorKey(0, '', '', 'invalid_edit_reason'), 'invalid_edit_reason');
  assert.equal(outboundSenderErrorKey(0, '', '', 'approved_text_mismatch'), 'approved_text_mismatch');
  const connectionSrc = readFileSync(
    new URL('../entry/src/main/ets/models/ClientConnectionController.ets', import.meta.url),
    'utf8'
  );
  assert.match(connectionSrc, /outboundSenderErrorKey\(0,\s*'',\s*'',\s*error\.message\)/);

  // AgentDecisionCard.quickOptions returns [] on hard-block-only cards.
  assert.equal(interactionRequiresCardInput(futureReq), true);
  const stubOwner = { scope: () => 'hub-1:work' };
  const hardBlockCard = new AgentDecisionCard(stubOwner, 'work', 'm1', 's1', {
    id: 'perm-hb',
    kind: 'permission',
    status: 'open',
    tool_name: 'messenger_send',
    summary: 'Send update',
    created_at: '2026-12-01T10:00:00Z',
    lint_report: HARD_BLOCK_REPORT
  });
  assert.deepEqual(hardBlockCard.quickOptions(), []);

  // HubRepository blocks !fromCard allow on hard-block-only cards with 403 outbound_card_only, allows Deny and fromCard=true.
  const calls = [];
  globalThis.__senderPermRequest = async (req) => {
    calls.push(req);
    return { ok: true };
  };
  const repo = new HubRepository(new EndpointConfig(), undefined);
  await assert.rejects(
    () => repo.resolve(hashOnlyReq, 'allow', { ack_hard_blocks: true }, '', undefined, false),
    (err) => err instanceof HttpFailure && err.status === 403 && err.code === 'outbound_card_only'
  );
  assert.equal(calls.length, 0);
  await repo.resolve(hashOnlyReq, 'deny', { edit_reason: 'other' }, '', undefined, false);
  assert.deepEqual(calls[0].body, { allow: false, edit_reason: 'other' });
  await repo.resolve(hashOnlyReq, 'allow', { ack_hard_blocks: true }, '', undefined, true);
  assert.deepEqual(calls[1].body, { allow: true, ack_hard_blocks: true, approved_text_sha256: expectedSha });

  // XiaoYi safety guards block inline approval on hasVoiceLintHardBlocks or lint_report.hard_blocks.
  const xiaoYiBase = {
    id: 'p1', machineId: 'm1', sessionId: 's1', kind: 'permission', status: 'open',
    summary: 'Send', toolName: 'messenger_send', createdAt: '2026-12-01T10:00:00Z',
    delegating: false, muted: false, quiet: false, planThen: '', hasRequiredFields: false
  };
  assert.deepEqual(
    buildApprovalPayload({ ...xiaoYiBase, hasVoiceLintHardBlocks: true }),
    { kind: 'needs_screen', reason: 'outbound_review_required' }
  );
  const blockedByFlag = parseAgentCardPayload({
    variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, hasVoiceLintHardBlocks: true
  });
  assert.equal(blockedByFlag.canApproveInline, false);
  assert.equal(blockedByFlag.safetyReason, 'requires_review');
  const blockedByReport = parseAgentCardPayload({
    variant: 'approval', decisionId: 'p1', decisionKind: 'permission', canApproveInline: true, lint_report: HARD_BLOCK_REPORT
  });
  assert.equal(blockedByReport.canApproveInline, false);
  assert.equal(blockedByReport.safetyReason, 'requires_review');

  // HeadlessHubService parses lint_report.hard_blocks into hasVoiceLintHardBlocks.
  const headlessSrc = readFileSync(
    new URL('../entry/src/main/ets/xiaoyi/HeadlessHubService.ets', import.meta.url),
    'utf8'
  );
  assert.match(headlessSrc, /Wire\.object\(data,\s*'lint_report'\)/);
  assert.match(headlessSrc, /Wire\.rows\(lintReport,\s*'hard_blocks'\)\.length\s*>\s*0/);

  // VoiceLintBanner & InteractionDecisionForm UI wiring + deny_send edit_reason forwarding.
  const bannerSrc = readFileSync(
    new URL('../entry/src/main/ets/components/VoiceLintBanner.ets', import.meta.url),
    'utf8'
  );
  assert.match(bannerSrc, /@ComponentV2/);
  assert.match(bannerSrc, /Colors\.dangerWash/);
  assert.match(bannerSrc, /Colors\.danger/);
  assert.match(bannerSrc, /Tokens\.touch/);
  assert.match(bannerSrc, /ForEach\(\s*this\.hardBlocks\(\)\.slice\(\)/);
  assert.match(bannerSrc, /ForEach\(\s*this\.softHints\(\)\.slice\(\)/);
  assert.match(bannerSrc, /ForEach\(\s*this\.autoFixes\(\)\.slice\(\)/);
  assert.match(bannerSrc, /Disclosure\(/);
  assert.match(bannerSrc, /voice_lint_auto_fix_cjk_latin_space/);
  assert.match(bannerSrc, /voice_lint_auto_fix_trailing_period/);

  const formSrc = readFileSync(
    new URL('../entry/src/main/ets/components/InteractionDecisionForm.ets', import.meta.url),
    'utf8'
  );
  assert.match(formSrc, /VoiceLintBanner\(/);
  assert.match(formSrc, /@Local\s+private\s+ackHardBlocks:\s*boolean\s*=\s*false;/);
  assert.match(formSrc, /@Local\s+private\s+editReason:\s*string\s*=\s*'';/);
  assert.match(formSrc, /if\s*\(action\s*!==\s*'deny'\s*&&\s*!this\.shouldShowEditReasonChips\(\)\)\s*this\.editReason\s*=\s*'';/);
  assert.match(formSrc, /const\s+editReason\s*=\s*this\.currentEditReason\(\);[\s\S]*if\s*\(editReason\)\s*payload\['edit_reason'\]\s*=\s*editReason;[\s\S]*this\.submitFromCard\('deny',\s*payload\)/);

  // All 4 locale JSONs share identical key sets and accurate non-inverted cjk_latin_space labels.
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = new Map();
  for (const loc of locales) {
    const parsedJson = JSON.parse(readFileSync(
      new URL(`../entry/src/main/resources/${loc}/element/outbound_senders_items.json`, import.meta.url),
      'utf8'
    ));
    maps.set(loc, new Map(parsedJson.string.map((e) => [e.name, e.value])));
  }
  const baseKeys = [...maps.get('base').keys()].sort();
  for (const loc of locales) {
    assert.deepEqual([...maps.get(loc).keys()].sort(), baseKeys, `${loc} keys must match base`);
  }
  assert.match(maps.get('base').get('voice_lint_auto_fix_cjk_latin_space'), /Removed extra spacing/);
  assert.match(maps.get('zh_CN').get('voice_lint_auto_fix_cjk_latin_space'), /已去掉中英文与数字间的多余空格/);
  assert.match(maps.get('ja_JP').get('voice_lint_auto_fix_cjk_latin_space'), /文字と英数字の間のスペースを取り除きました/);
});

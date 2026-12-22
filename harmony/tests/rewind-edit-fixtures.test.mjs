import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'persona-rewind-edit:transport') return { url: specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === './ClientModel') return { url: 'persona-rewind-edit:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'persona-rewind-edit:repository', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'persona-rewind-edit:transport', shortCircuit: true };
      if (specifier === '@kit.ArkTS') return { url: 'persona-rewind-edit:arkts', shortCircuit: true };
      if (specifier === '../core/SessionRevision')
        return { url: new URL('../core/SessionRevision.ts', context.parentURL).href, shortCircuit: true };
      if (specifier === '../core/RewindEdit')
        return { url: new URL('../core/RewindEdit.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.'))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-rewind-edit:client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'persona-rewind-edit:repository') return {
      format: 'module', source: 'export class HubRepository {}\nexport const segment = encodeURIComponent;', shortCircuit: true
    };
    if (url === 'persona-rewind-edit:transport') return {
      format: 'module', source: `export class HttpFailure extends Error {
        constructor(status, code, resultUnknown = false, resultPending = false) {
          super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
        }
      }`, shortCircuit: true
    };
    if (url === 'persona-rewind-edit:arkts') return {
      format: 'module', source: `let seq = 0; export const util = { generateRandomUUID() { seq++; return 'uuid-' + seq; } };`, shortCircuit: true
    };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { parseTailBranches } = await import('../entry/src/main/ets/core/RewindEdit.ts');
const { HttpFailure } = await import('persona-rewind-edit:transport');

function loadEligibilityFixture() {
  const base = JSON.parse(
    readFileSync(new URL('../../spec/fixtures/rewind-edit/eligibility.json', import.meta.url), 'utf8')
  );
  const overlay = JSON.parse(
    readFileSync(new URL('../../spec/fixtures/rewind-edit/assistant-offline/eligibility.json', import.meta.url), 'utf8')
  );
  const byName = new Map(overlay.cases.map((c) => [c.name, c]));
  const cases = base.cases.map((c) => byName.get(c.name) ?? c);
  for (const c of overlay.cases) {
    if (!base.cases.some((b) => b.name === c.name)) cases.push(c);
  }
  return { version: base.version, cases };
}

const eligibilityFixture = loadEligibilityFixture();
const branchViewFixture = JSON.parse(
  readFileSync(new URL('../../spec/fixtures/rewind-edit/branch_view.json', import.meta.url), 'utf8')
);

function createHarness(options = {}) {
  const calls = [];
  const settleDelays = [];
  const sessionRow = options.sessionRow || ResourceRow.from({
    id: 'conv-1',
    session_id: 'conv-1',
    machine_id: 'm1',
    manager: 'personal',
    title: 'Assistant',
    state: 'idle',
    status: 'idle',
    agent: 'claude',
    assistant: true,
    capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true },
    ...(options.session || {})
  }, options.rowKind || 'session');
  const conversationRow = options.conversation ? ResourceRow.from(options.conversation, 'conversation') : undefined;
  const selected = options.selected || (options.rowKind === 'conversation' && conversationRow ? conversationRow : sessionRow);

  const repository = {
    async call(path, method = 'GET', body = {}, op = '', admit) {
      const entry = { path, method, body: structuredClone(body), op };
      calls.push(entry);
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      if (options.handle) {
        const result = await options.handle(entry);
        if (result !== undefined) return structuredClone(result);
      }
      if (path.endsWith('/rewind')) {
        return {
          prompt: body.prompt,
          restore: body.restore,
          input_cleared: true,
          code_restored: false,
          branch_id: 'br_new_1',
          branch_group_id: 'bg_new_1',
          history: 'hist-after-rewind'
        };
      }
      if (path.endsWith('/messages')) {
        return { state: 'done', id: 'new-msg#0' };
      }
      return {};
    },
    async branch(row, branchId, admit) {
      const path = `/api/v1/assistant/conversations/${encodeURIComponent(row.machine)}/${encodeURIComponent(row.session || row.id)}/branches/${encodeURIComponent(branchId)}?fold_work=1&lazy_images=1`;
      return this.call(path, 'GET', {}, '', admit);
    }
  };

  const model = {
    selected,
    profile: { manager: selected.manager || 'personal' },
    connected: options.connected !== undefined ? options.connected : true,
    demo: options.demo === true,
    draft: options.draft || '',
    draftRevision: options.draftRevision || 'draft-v1',
    decision: options.decision,
    viewerRole: options.viewerRole || 'full',
    scope: () => 'hub:personal',
    target: (targetRow = model.selected) => JSON.stringify(['hub:personal', targetRow.kind, targetRow.machine, targetRow.id]),
    connectionGeneration: () => 7,
    owns: (generation, scope) => generation === 7 && scope === 'hub:personal',
    repo: () => repository,
    operationBlocked: () => false,
    hasLocalSendInFlight: () => options.localSending === true,
    revisionSessionRow: () => sessionRow,
    revisionConversationRow: () => conversationRow
  };

  const revision = new SessionRevision();
  revision.setSettleDelayForTests(async (ms) => { settleDelays.push(ms); });
  revision.open(
    model,
    selected,
    options.items || [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original prompt' }],
    true,
    options.history ?? 'hist-1',
    options.tailBranches || []
  );
  return { revision, model, repository, calls, settleDelays, sessionRow, conversationRow };
}

function buildItemsFromEligibilityCase(rawItem) {
  const baseEntry = rawItem.id.includes('#') ? rawItem.id.slice(0, rawItem.id.lastIndexOf('#')) : rawItem.id;
  const baseFields = {
    id: rawItem.id,
    seq: 1,
    role: rawItem.role,
    kind: rawItem.kind,
    text: rawItem.text ?? '',
    queued: rawItem.queued === true ? true : undefined,
    wake: rawItem.wake === true ? true : undefined,
    from: rawItem.from || undefined,
    injected: rawItem.injected === true ? true : undefined,
    source_kind: rawItem.source_kind || undefined,
    before_compact: rawItem.before_compact === true ? true : undefined,
    retired_segment: rawItem.retired_segment === true ? true : undefined
  };
  const items = [baseFields];
  if (rawItem.has_images === true && !rawItem.image_only) {
    items.push({ id: `${baseEntry}#1`, seq: 1, role: 'user', kind: 'image', text: '' });
  }
  return items;
}

for (const scenario of eligibilityFixture.cases) {
  test(`SessionRevision model matches eligibility fixture ${scenario.name}`, () => {
    const rawSession = scenario.input.session;
    const rawItem = scenario.input.item;
    const sessionData = {
      id: rawSession.session_id,
      session_id: rawSession.session_id,
      machine_id: 'm1',
      manager: 'personal',
      assistant: rawSession.assistant === true,
      assistant_kind: rawSession.assistant_kind || '',
      agent: rawSession.agent || '',
      source_kind: rawSession.source_kind || '',
      is_subagent: rawSession.is_subagent === true,
      guest: rawSession.guest === true,
      archived: rawSession.archived === true,
      read_only: rawSession.read_only === true,
      state: rawSession.state || 'idle',
      status: rawSession.state || 'idle',
      starting: rawSession.starting === true,
      pending_interactions: rawSession.pending_interactions || 0,
      has_queued_messages: rawSession.has_queued_messages === true,
      has_pending_input: rawSession.has_pending_input === true,
      switching: rawSession.switching === true
    };
    if (rawSession.capabilities !== null && rawSession.capabilities !== undefined) {
      sessionData.capabilities = rawSession.capabilities;
    }
    const { revision } = createHarness({
      rowKind: rawSession.assistant ? 'conversation' : 'session',
      sessionRow: ResourceRow.from(sessionData, 'session'),
      conversation: rawSession.assistant ? sessionData : undefined,
      viewerRole: scenario.input.viewer_role,
      localSending: rawSession.local_sending === true,
      items: buildItemsFromEligibilityCase(rawItem)
    });
    const actual = revision.eligibility(rawItem.id);
    assert.deepStrictEqual(
      {
        show_edit_action: actual.showEditAction,
        action_label: actual.actionLabel,
        can_edit_in_place: actual.canEditInPlace,
        can_rewind: actual.canRewind,
        can_rewind_code: actual.canRewindCode,
        block_reason: actual.blockReason,
        confirm_notice: actual.confirmNotice
      },
      scenario.expected
    );
  });
}

for (const scenario of branchViewFixture.cases) {
  test(`SessionRevision model matches branch_view fixture ${scenario.name}`, async () => {
    const payloads = scenario.input.branch_payloads || {};
    const { revision, calls } = createHarness({
      items: scenario.input.active_items || [],
      tailBranches: parseTailBranches(scenario.input.tail_branches || []),
      handle(call) {
        for (const [branchId, payload] of Object.entries(payloads)) {
          if (call.path.includes(`/branches/${encodeURIComponent(branchId)}?`)) {
            return payload;
          }
        }
        return undefined;
      }
    });

    if (scenario.input.selected_branch) {
      const ok = await revision.selectBranch(
        scenario.input.selected_branch.group_id,
        scenario.input.selected_branch.branch_id
      );
      assert.equal(ok, true);
      assert.equal(calls.length, 1);
      assert.match(calls[0].path, /\/api\/v1\/assistant\/conversations\/m1\/conv-1\/branches\/.+\?fold_work=1&lazy_images=1$/);
    }

    const view = revision.branchView(scenario.input.active_feed || []);
    assert.deepStrictEqual(
      {
        viewing_history: view.viewing_history,
        composer_read_only: view.composer_read_only,
        banner: view.banner,
        visible_item_ids: view.visible_item_ids,
        visible_feed_ids: view.visible_feed_ids,
        switchers: view.switchers,
        tail_disclosure: view.tail_disclosure
      },
      scenario.expected
    );

    if (scenario.input.selected_branch) {
      // Second selection of the same branch hits the local cache with zero extra requests.
      const cached = await revision.selectBranch(
        scenario.input.selected_branch.group_id,
        scenario.input.selected_branch.branch_id
      );
      assert.equal(cached, true);
      assert.equal(calls.length, 1);

      // Returning to current branch is synchronous and performs zero requests.
      revision.returnToCurrentBranch();
      assert.equal(revision.viewingHistory(), false);
      assert.equal(calls.length, 1);
    }
  });
}

test('assistant conversations merge live session capabilities with conversation metadata and degrade safely on old hubs', () => {
  for (const kind of ['main', 'leader', 'ordinary', 'health']) {
    const liveSession = ResourceRow.from({
      id: `asst-${kind}`,
      session_id: `asst-${kind}`,
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      assistant_kind: kind,
      agent: 'claude',
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true }
    }, 'session');
    const convRow = {
      id: `asst-${kind}`,
      session_id: `asst-${kind}`,
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      assistant_kind: kind,
      state: 'idle'
    };
    const { revision } = createHarness({
      rowKind: 'conversation',
      sessionRow: liveSession,
      conversation: convRow,
      items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Plan sprint' }]
    });
    assert.equal(revision.editActionLabel('turn-1#0'), 'edit');
    assert.equal(revision.canRewind('turn-1#0'), true);
    assert.equal(revision.canRewindCode('turn-1#0'), false);
    assert.equal(revision.canEditInPlace('turn-1#0'), true);
    assert.equal(revision.confirmNotice('turn-1#0'), 'assistant_baseline');
  }

  // Archived flag on the conversation row hides edit/rewind even if the session row omits archived.
  const archivedHarness = createHarness({
    rowKind: 'conversation',
    sessionRow: ResourceRow.from({
      id: 'asst-arch',
      session_id: 'asst-arch',
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      state: 'idle',
      capabilities: { read: true, send: true, rewind: true, edit_in_place: true }
    }, 'session'),
    conversation: { id: 'asst-arch', session_id: 'asst-arch', machine_id: 'm1', archived: true },
    items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Archived message' }]
  });
  assert.equal(archivedHarness.revision.editActionLabel('turn-1#0'), 'none');
  assert.equal(archivedHarness.revision.canRewind('turn-1#0'), false);

  // Old hub without capabilities.rewind degrades cleanly to edit_as_new.
  const oldHub = createHarness({
    rowKind: 'conversation',
    sessionRow: ResourceRow.from({
      id: 'asst-old',
      session_id: 'asst-old',
      machine_id: 'm1',
      manager: 'personal',
      assistant: true,
      state: 'idle',
      capabilities: { read: true, send: true }
    }, 'session'),
    conversation: { id: 'asst-old', session_id: 'asst-old', machine_id: 'm1' },
    items: [{ id: 'turn-1#0', seq: 1, role: 'user', kind: 'text', text: 'Old hub message' }]
  });
  assert.equal(oldHub.revision.editActionLabel('turn-1#0'), 'edit_as_new');
  assert.equal(oldHub.revision.canRewind('turn-1#0'), false);
  assert.equal(oldHub.revision.canEditInPlace('turn-1#0'), false);
});

test('in-place edit keeps bottom draft untouched, cancels with zero requests, and completes rewind then send for non-UUID items', async () => {
  const rawWithPrefix = '<persona-context kind="quote">ctx</persona-context>\n\nOriginal request';
  const items = [
    { id: 'codex-u1#0', seq: 1, role: 'user', kind: 'text', text: rawWithPrefix },
    { id: 'codex-u1#1', seq: 1, role: 'user', kind: 'image', text: '' },
    { id: 'codex-a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'First answer' },
    { id: 'codex-u2#0', seq: 3, role: 'user', kind: 'text', text: 'Follow-up' },
    { id: 'codex-w1#0', seq: 4, role: 'user', kind: 'text', text: 'Background wake', wake: true }
  ];
  const { revision, model, calls, settleDelays } = createHarness({
    session: { agent: 'codex', assistant: true, capabilities: { read: true, send: true, rewind: true, rewind_code: false, edit_in_place: true } },
    draft: 'keep bottom composer draft',
    history: 'hist-v1',
    items
  });

  // Open editor and cancel -> 0 network requests, bottom draft untouched.
  assert.equal(revision.beginEdit('codex-u1#0', 'Original request'), true);
  assert.equal(model.draft, 'keep bottom composer draft');
  assert.equal(revision.editTurnsAfter, 1);
  assert.equal(revision.editHiddenBackgroundTurns, 1);
  assert.equal(revision.canSubmitEdit(), false);
  revision.updateEditText('   ');
  assert.equal(revision.canSubmitEdit(), false);
  revision.cancelEdit();
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.length, 0);

  // Re-open editor, modify text, and submit -> phase 1 rewind then phase 2 send (no settle wait on Codex).
  assert.equal(revision.beginEdit('codex-u1#0', 'Original request'), true);
  revision.updateEditText('Edited request');
  assert.equal(revision.canSubmitEdit(), true);
  const ok = await revision.submitEdit();
  assert.equal(ok, true);
  assert.equal(revision.editState, 'idle');
  assert.equal(model.draft, 'keep bottom composer draft');
  assert.deepEqual(settleDelays, []);
  assert.equal(calls.length, 2);

  assert.equal(calls[0].method, 'POST');
  assert.equal(calls[0].path, '/api/v1/sessions/m1/conv-1/rewind');
  assert.deepEqual(calls[0].body, {
    prompt: rawWithPrefix,
    occurrence: 1,
    prompts_after: 1,
    restore: 'conversation',
    target_item_id: 'codex-u1#0',
    reason: 'edit',
    expected_history: 'hist-v1'
  });

  assert.equal(calls[1].method, 'POST');
  assert.equal(calls[1].path, '/api/v1/sessions/m1/conv-1/messages');
  assert.equal(calls[1].body.text, '<persona-context kind="quote">ctx</persona-context>\n\nEdited request');
  assert.equal(calls[1].body.edit_group_id, 'bg_new_1');
  assert.equal(calls[1].body.reuse_images_from_item_id, 'codex-u1#0');
  assert.equal(calls[1].body.clear_draft, undefined);
  assert.ok(typeof calls[1].body.client_msg_id === 'string' && calls[1].body.client_msg_id.length > 0);
});

test('terminal Claude in-place edit waits 1500ms settle delay and sends clear_draft', async () => {
  const { revision, calls, settleDelays } = createHarness({
    rowKind: 'session',
    session: {
      id: 'claude-term-1',
      session_id: 'claude-term-1',
      assistant: false,
      agent: 'claude',
      source_kind: '',
      capabilities: { read: true, send: true, rewind: true, rewind_code: true, edit_in_place: true }
    },
    items: [{ id: '11111111-1111-4111-8111-111111111111#0', seq: 1, role: 'user', kind: 'text', text: 'Old command' }]
  });

  assert.equal(revision.beginEdit('11111111-1111-4111-8111-111111111111#0'), true);
  revision.updateEditText('New command');
  assert.equal(await revision.submitEdit(), true);
  assert.deepEqual(settleDelays, [1500]);
  assert.equal(calls.length, 2);
  assert.equal(calls[0].body.restore, 'conversation');
  assert.equal(calls[0].body.reason, 'edit');
  assert.equal(calls[1].body.clear_draft, 'Old command');
});

test('rewind failure preserves edited draft in inline editor and never sends a replacement message', async () => {
  for (const [status, code, expectedKey, expectBranchChanged] of [
    [409, 'rewind_busy', 'session_revision_working', false],
    [409, 'rewind_before_compact', 'session_revision_before_compact', false],
    [409, 'rewind_retired_segment', 'session_revision_retired_segment', false],
    [409, 'rewind_mismatch', 'session_revision_mismatch', true],
    [404, 'not_found', 'session_revision_hub_outdated', false]
  ]) {
    const { revision, calls } = createHarness({
      items: [{ id: '12#0', seq: 1, role: 'user', kind: 'text', text: 'Before edit' }],
      handle(call) {
        if (call.path.endsWith('/rewind')) throw new HttpFailure(status, code);
        return undefined;
      }
    });
    assert.equal(revision.beginEdit('12#0'), true);
    revision.updateEditText('Carefully edited draft text');
    assert.equal(await revision.submitEdit(), false);
    assert.equal(revision.editState, 'editing');
    assert.equal(revision.editText, 'Carefully edited draft text');
    assert.equal(revision.editError, expectedKey);
    assert.equal(revision.editBranchChanged, expectBranchChanged);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].path.endsWith('/rewind'), true);
  }
});

test('send failure after rewind latches editRewound and retryEditSend never retries rewind', async () => {
  let sendAttempts = 0;
  const { revision, calls } = createHarness({
    items: [{ id: 'turn-7#0', seq: 1, role: 'user', kind: 'text', text: 'First text' }],
    handle(call) {
      if (call.path.endsWith('/messages')) {
        sendAttempts++;
        if (sendAttempts === 1) throw new HttpFailure(503, 'offline');
        return { state: 'done' };
      }
      return undefined;
    }
  });

  assert.equal(revision.beginEdit('turn-7#0'), true);
  revision.updateEditText('Updated text');
  assert.equal(await revision.submitEdit(), false);
  assert.equal(revision.editState, 'send_failed');
  assert.equal(revision.editText, 'Updated text');
  assert.equal(revision.beginEdit('turn-7#0'), false);
  assert.equal(calls.length, 2);
  const firstClientMsgId = calls[1].body.client_msg_id;
  const firstEditGroupId = calls[1].body.edit_group_id;

  // Retry sends ONLY /messages with the exact same client_msg_id and edit_group_id.
  assert.equal(await revision.retryEditSend(), true);
  assert.equal(revision.editState, 'idle');
  assert.equal(calls.length, 3);
  assert.equal(calls.filter((c) => c.path.endsWith('/rewind')).length, 1);
  assert.equal(calls[2].path.endsWith('/messages'), true);
  assert.equal(calls[2].body.client_msg_id, firstClientMsgId);
  assert.equal(calls[2].body.edit_group_id, firstEditGroupId);
  assert.equal(calls[2].body.text, 'Updated text');
});

test('transcript change during inline edit blocks submit until acknowledged and keeps edited text', async () => {
  const { revision, calls } = createHarness({
    history: 'hist-a',
    items: [
      { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original' },
      { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply 1' }
    ]
  });

  assert.equal(revision.beginEdit('u1#0'), true);
  revision.updateEditText('Edited while another device writes');
  revision.updateItems([
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Original' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Reply 1' },
    { id: 'u2#0', seq: 3, role: 'user', kind: 'text', text: 'Another device message' }
  ], 'hist-b');

  assert.equal(revision.editBranchChanged, true);
  assert.equal(revision.editText, 'Edited while another device writes');
  assert.equal(revision.canSubmitEdit(), false);
  assert.equal(await revision.submitEdit(), false);
  assert.equal(calls.length, 0);

  assert.equal(revision.acknowledgeEditBranchChange(), true);
  assert.equal(revision.editBranchChanged, false);
  assert.equal(revision.editTurnsAfter, 1);
  assert.equal(await revision.submitEdit(), true);
  assert.equal(calls[0].body.expected_history, 'hist-b');
});

test('branch stepping navigates 2/2 -> 1/2 -> active, handles old-hub 404 gracefully, and opens tail branches', async () => {
  const activeItems = [
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Hi' },
    { id: 'a1#0', seq: 2, role: 'assistant', kind: 'text', text: 'Hello' },
    {
      id: 'u2_v2#0',
      seq: 5,
      role: 'user',
      kind: 'text',
      text: 'New version',
      branch_group: {
        group_id: 'bg_step',
        anchor_item_id: 'a1#0',
        current_index: 2,
        total: 2,
        versions: [
          { branch_id: 'br_old', version_index: 1, kind: 'edit', preview: 'Old version', item_count: 2 },
          { version_index: 2, current: true, item_id: 'u2_v2#0', preview: 'New version' }
        ]
      }
    }
  ];
  const { revision, calls } = createHarness({
    items: activeItems,
    handle(call) {
      if (call.path.includes('/branches/br_old?')) {
        return {
          branch_id: 'br_old',
          group_id: 'bg_step',
          anchor_item_id: 'a1#0',
          replaced_item_id: 'u2_v1#0',
          version_index: 1,
          kind: 'edit',
          read_only: true,
          partial: false,
          item_count: 2,
          items: [
            { id: 'u2_v1#0', seq: 3, role: 'user', kind: 'text', text: 'Old version' },
            { id: 'a2_v1#0', seq: 4, role: 'assistant', kind: 'text', text: 'Old answer' }
          ],
          feed: []
        };
      }
      return undefined;
    }
  });

  assert.equal(await revision.stepBranch('bg_step', -1), true);
  assert.equal(revision.viewingHistory(), true);
  assert.deepEqual(revision.branchView().visible_item_ids, ['u1#0', 'a1#0', 'u2_v1#0', 'a2_v1#0']);
  assert.equal(calls.length, 1);

  assert.equal(await revision.stepBranch('bg_step', 1), true);
  assert.equal(revision.viewingHistory(), false);
  assert.deepEqual(revision.branchView().visible_item_ids, ['u1#0', 'a1#0', 'u2_v2#0']);
  assert.equal(calls.length, 1);

  // Old hub returning 404 for /branches/{id} sets branch_unavailable and stays on active branch.
  const oldHub = createHarness({
    items: activeItems,
    handle(call) {
      if (call.path.includes('/branches/')) throw new HttpFailure(404, 'not_found');
      return undefined;
    }
  });
  assert.equal(await oldHub.revision.selectBranch('bg_step', 'br_old'), false);
  assert.equal(oldHub.revision.viewingHistory(), false);
  assert.equal(oldHub.revision.branchError, 'branch_unavailable');
});

test('HarmonyOS UI wiring and trilingual resources cover Track A in-place edit and read-only history branches', () => {
  const conversationSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const liftSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneMessageLift.ets', import.meta.url), 'utf8');

  assert.match(conversationSrc, /edit_as_new/);
  assert.match(conversationSrc, /rewind_to_here/);
  assert.match(conversationSrc, /chat\.inline_edit\.input/);
  assert.match(conversationSrc, /chat\.inline_edit\.send/);
  assert.match(conversationSrc, /chat\.inline_edit\.cancel/);
  assert.match(conversationSrc, /chat\.branch\.banner/);
  assert.match(conversationSrc, /chat\.branch\.return/);
  const listSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationTranscriptList.ets', import.meta.url), 'utf8');
  assert.match(listSrc, /chat\.branch\.tail_disclosure/);
  assert.match(conversationSrc, /edit_retry_send/);
  const messagesSrc = readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8');
  assert.match(conversationSrc, /this\.messages\.retryInPlaceEditSend\(/);
  assert.match(messagesSrc, /retryEditSend/);
  // Conversation-only rewind has no side-effect preview capability or modal.
  const rewindEditSrc = readFileSync(new URL('../entry/src/main/ets/core/RewindEdit.ts', import.meta.url), 'utf8');
  const sessionRevisionSrc = readFileSync(new URL('../entry/src/main/ets/models/SessionRevision.ets', import.meta.url), 'utf8');
  const domainSrc = readFileSync(new URL('../entry/src/main/ets/core/Domain.ts', import.meta.url), 'utf8');
  for (const src of [conversationSrc, messagesSrc, listSrc, rewindEditSrc, sessionRevisionSrc, domainSrc]) {
    assert.doesNotMatch(src, /rewind_impact|rewindImpact|assistant_impact_preview/);
  }

  assert.match(liftSrc, /editLabelKey/);
  assert.match(liftSrc, /onEdit/);
  assert.doesNotMatch(liftSrc, /['"]#[0-9a-fA-F]{6,8}['"]/);

  const requiredKeys = [
    'edit_as_new', 'rewind_to_here', 'rewind_assistant_consequence', 'edit_message_placeholder',
    'edit_notice_agent_single', 'edit_notice_agent_turns', 'edit_notice_assistant_single',
    'edit_notice_assistant_turns', 'edit_notice_hidden_turns', 'edit_updating', 'edit_retry_send',
    'edit_branch_changed_notice', 'edit_review_again', 'branch_viewing_banner', 'branch_return_current',
    'branch_return_current_short', 'branch_composer_readonly', 'branch_rewound_tail',
    'branch_version_a11y', 'branch_prev_version', 'branch_next_version', 'branch_partial_notice',
    'branch_unavailable', 'session_revision_before_compact', 'session_revision_retired_segment',
    'session_revision_switching', 'session_revision_queued', 'session_revision_images_unsupported',
    'rewind_block_archived', 'rewind_block_guest'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url), 'utf8'));
    const byName = new Map(json.string.map((entry) => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      const value = byName.get(key);
      assert.ok(typeof value === 'string' && value.trim().length > 0, `Missing or empty key ${key} in ${locale}`);
    }
  }
});

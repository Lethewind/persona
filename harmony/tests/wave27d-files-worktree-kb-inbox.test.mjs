import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const stubs = new Map([
  ['w27d-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false, method = '', host = '', path = '', hint = '', message = '', rawBody = '') {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.rawBody = rawBody;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w27d-stub:local-store', 'export class LocalStore {}'],
  ['w27d-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['w27d-stub:arkts', 'export const util = { generateRandomUUID: () => crypto.randomUUID(), TextDecoder: { create: () => ({ decodeToString: () => "" }) } };'],
  ['w27d-stub:device-info', 'export default { osFullName: "HarmonyOS", sdkApiVersion: 15, marketName: "Test", brand: "Huawei" };'],
  ['w27d-stub:bundle', 'export default { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 100 }) };'],
  ['w27d-stub:ability', 'export const Want = {}; export const wantAgent = {}; export class common {}'],
  ['w27d-stub:notif', 'export default {};'],
  ['w27d-stub:arkdata', 'export const preferences = {};'],
  ['w27d-stub:pasteboard', 'export const pasteboard = {};'],
  ['w27d-stub:hilog', 'export const hilog = { info() {}, warn() {}, error() {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w27d-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w27d-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w27d-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w27d-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w27d-stub:device-info', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w27d-stub:ability', shortCircuit: true };
    if (specifier === '@kit.NotificationKit') return { url: 'w27d-stub:notif', shortCircuit: true };
    if (specifier === '@kit.ArkData') return { url: 'w27d-stub:arkdata', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w27d-stub:hilog', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      const targetUrl = existsSync(tsUrl) ? tsUrl : new URL(specifier + '.ets', context.parentURL);
      return { url: targetUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const fileEdit = await import('../entry/src/main/ets/core/RemoteFileEdit.ts');
const worktree = await import('../entry/src/main/ets/core/AgentWorktree.ts');
const terminals = await import('../entry/src/main/ets/core/FleetTerminals.ts');
const kb = await import('../entry/src/main/ets/core/KBCorrections.ts');
const inbox = await import('../entry/src/main/ets/core/InboxActions.ts');
const mailFeishu = await import('../entry/src/main/ets/core/MailFeishuSettings.ts');
const spaces = await import('../entry/src/main/ets/core/SpacesWorkspace.ts');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { WorktreeActions } = await import('../entry/src/main/ets/models/WorktreeActions.ets');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

test('RemoteFileEdit: CAS, quick write, BOM/CRLF preservation, zip payloads, and DemoRepository round-trips', async () => {
  assert.equal(fileEdit.FILE_WRITE_FEATURE, 'file_write');
  assert.equal(fileEdit.FILE_ZIP_FEATURE, 'file_zip');

  const meta = fileEdit.normalizeEditText('\uFEFFline1\r\nline2\r\n');
  assert.equal(meta.bom, true);
  assert.equal(meta.crlf, true);
  assert.equal(meta.body, 'line1\nline2\n');
  assert.equal(fileEdit.restoreEditText('line1\nupdated\n', meta), '\uFEFFline1\r\nupdated\r\n');

  assert.equal(fileEdit.checkFileEditEligibility(undefined, 10, false, 0).status, 'not_text');
  assert.equal(fileEdit.checkFileEditEligibility('ok', fileEdit.FILE_EDIT_MAX_BYTES + 1, false, 0).status, 'too_large');
  assert.equal(fileEdit.checkFileEditEligibility('ok', 100, true, 0).status, 'partial');
  assert.equal(fileEdit.checkFileEditEligibility('ok', 100, false, 0).editable, true);

  assert.equal(fileEdit.copyFileName('notes.md', 2), 'notes 2.md');
  assert.equal(fileEdit.defaultZipFileName(['/demo/ReleaseDesk/README.md']), 'README.zip');
  assert.equal(fileEdit.defaultZipFileName(['a.md', 'b.md']), 'Archive.zip');

  const sha = fileEdit.sha256HexUtf8('hello');
  assert.equal(sha, '2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824');
  assert.equal(fileEdit.utf8ByteLength('abc'), 3);
  assert.equal(fileEdit.utf8ByteLength('中文'), 6);
  assert.equal(fileEdit.utf8ByteLength('🚀'), 4);
  assert.deepEqual(fileEdit.resolveMachineFilePath('/demo/ReleaseDesk/README.md', '/demo/ReleaseDesk'), { path: '/demo/ReleaseDesk/README.md', root: '' });
  assert.deepEqual(fileEdit.resolveMachineFilePath('src/release.ts', '/demo/ReleaseDesk'), { path: '/demo/ReleaseDesk/src/release.ts', root: '' });
  assert.deepEqual(fileEdit.splitMkdirTarget('docs', '/demo/ReleaseDesk'), { dir: '/demo/ReleaseDesk', name: 'docs' });
  assert.deepEqual(fileEdit.splitMkdirTarget('/demo/ReleaseDesk/sub/dir', '/demo/ReleaseDesk'), { dir: '/demo/ReleaseDesk/sub', name: 'dir' });

  const repo = new DemoRepository();
  const read1 = await repo.call('/api/v1/machines/demo-mac/file?path=' + encodeURIComponent('/demo/ReleaseDesk/README.md'));
  assert.ok(read1.revision);
  assert.equal(read1.mtime, undefined, 'GET /file must not invent mtime');
  assert.equal(read1.sha256, undefined, 'GET /file must not invent sha256');

  const preview1 = fileEdit.parseMachineFilePreviewResponse(
    await repo.call(fileEdit.machineFilePreviewPath('demo-mac', '/demo/ReleaseDesk/README.md'))
  );
  assert.ok(preview1.mtime);
  assert.equal(preview1.sha256, fileEdit.sha256HexUtf8(preview1.text));
  assert.equal(preview1.editable, true);

  // POST /files/mkdir requires { dir, name } and rejects { path }
  await assert.rejects(
    repo.call(fileEdit.fileMkdirPath('demo-mac'), 'POST', { path: '/demo/ReleaseDesk/bad', cwd: '/demo/ReleaseDesk' }),
    (err) => err.status === 400
  );
  const mkRes = await repo.call(
    fileEdit.fileMkdirPath('demo-mac'),
    'POST',
    fileEdit.buildFileMkdirPayload('/demo/ReleaseDesk', 'new-folder', '/demo/ReleaseDesk')
  );
  assert.equal(mkRes.path, '/demo/ReleaseDesk/new-folder');

  const wRes = await repo.call(
    fileEdit.quickWritePath('demo-mac'),
    'POST',
    fileEdit.buildQuickWritePayload({ path: '/demo/ReleaseDesk/README.md', cwd: '/demo/ReleaseDesk', text: '# Updated\n', revision: read1.revision })
  );
  assert.ok(wRes.revision !== read1.revision);

  await assert.rejects(
    repo.call(
      fileEdit.quickWritePath('demo-mac'),
      'POST',
      fileEdit.buildQuickWritePayload({ path: '/demo/ReleaseDesk/README.md', cwd: '/demo/ReleaseDesk', text: '# Stale', revision: read1.revision })
    ),
    (err) => err.status === 409 && err.code === 'file_changed'
  );

  // Sensitive file 412 (exact server code machine_file_sensitive_confirm) + preview CAS + confirmation retry
  const envPreview = fileEdit.parseMachineFilePreviewResponse(
    await repo.call(fileEdit.machineFilePreviewPath('demo-mac', '/demo/ReleaseDesk/.env'))
  );
  assert.ok(envPreview.mtime && envPreview.sha256);

  await assert.rejects(
    repo.call(
      fileEdit.machineFileContentPath('demo-mac'),
      'PUT',
      fileEdit.buildMachineFileContentPayload({
        path: '/demo/ReleaseDesk/.env',
        text: 'SECRET=1',
        expected_mtime: '',
        expected_sha256: ''
      })
    ),
    (err) => err.status === 400
  );

  await assert.rejects(
    repo.call(
      fileEdit.machineFileContentPath('demo-mac'),
      'PUT',
      fileEdit.buildMachineFileContentPayload({
        path: '/demo/ReleaseDesk/.env',
        text: 'SECRET=1',
        expected_mtime: envPreview.mtime,
        expected_sha256: envPreview.sha256
      })
    ),
    (err) => err.status === 412 && err.code === 'machine_file_sensitive_confirm'
  );

  const casOk = await repo.call(
    fileEdit.machineFileContentPath('demo-mac'),
    'PUT',
    fileEdit.buildMachineFileContentPayload({
      path: '/demo/ReleaseDesk/.env',
      text: 'SECRET=1',
      expected_mtime: envPreview.mtime,
      expected_sha256: envPreview.sha256,
      confirm_sensitive: true
    })
  );
  assert.equal(casOk.path, '/demo/ReleaseDesk/.env');
  assert.equal(casOk.sha256, fileEdit.sha256HexUtf8('SECRET=1'));

  // Stale CAS mtime/sha256 must return 409 file_changed
  await assert.rejects(
    repo.call(
      fileEdit.machineFileContentPath('demo-mac'),
      'PUT',
      fileEdit.buildMachineFileContentPayload({
        path: '/demo/ReleaseDesk/.env',
        text: 'SECRET=2',
        expected_mtime: envPreview.mtime,
        expected_sha256: envPreview.sha256,
        confirm_sensitive: true
      })
    ),
    (err) => err.status === 409 && err.code === 'file_changed'
  );

  // Zip + Operation status
  const zipReply = await repo.call(
    fileEdit.fileZipPath('demo-mac'),
    'POST',
    fileEdit.buildFileZipPayload({ paths: ['/demo/ReleaseDesk/README.md'], dir: '/demo/ReleaseDesk', name: 'bundle.zip', operation_id: 'op-zip-1' })
  );
  const parsedZip = fileEdit.parseFileZipResponse(zipReply);
  assert.equal(parsedZip.name, 'bundle.zip');
  const opStatus = fileEdit.parseFileOperationStatus(
    await repo.call(fileEdit.fileOperationStatusPath('demo-mac', 'op-zip-1'))
  );
  assert.equal(opStatus.state, 'done');
  assert.equal(opStatus.files_done, 1);
  assert.equal(fileEdit.fileOperationProgressRatio(opStatus), 1);
});

test('AgentWorktree: branch slugging, loss gating, in_use retry polling, and DemoRepository lifecycle', async () => {
  assert.equal(worktree.agentWorktreeBranch('Fix the crash in CI!'), 'persona/fix-the-crash-in-ci');
  const longBranch = worktree.agentWorktreeBranch('a'.repeat(80));
  assert.equal(longBranch.length, 'persona/'.length + 40);
  assert.equal(worktree.agentWorktreeNameHint('中文任务', '/home/user/persona'), 'persona');

  const dirtyStatus = worktree.parseWorktreeStatus({
    worktree: true, ours: true, path: '/tmp/wt', branch: 'persona/x', main_branch: 'main', dirty: 2, unmerged: 1
  });
  assert.equal(worktree.isWorktreeCleanupReady(dirtyStatus, { remove: true, deleteBranch: false, confirmed: false }), false);
  assert.equal(worktree.isWorktreeCleanupReady(dirtyStatus, { remove: true, deleteBranch: false, confirmed: true }), true);

  let tries = 0;
  const fakeOwner = {
    connected: true, connectionGeneration: () => 1, scope: () => 'test', owns: () => true,
    repo() {
      return {
        async call() {
          tries++;
          if (tries < 3) {
            const e = new Error('worktree_in_use');
            e.code = 'worktree_in_use';
            throw e;
          }
          return { removed: true, branch_deleted: true };
        }
      };
    }
  };
  const removed = await WorktreeActions.removeAgentWorktree(fakeOwner, 'm1', '/tmp/wt', '', true, false, 5, 0);
  assert.equal(tries, 3);
  assert.equal(removed.removed, true);
  assert.equal(removed.branch_deleted, true);

  const repo = new DemoRepository();
  const added = worktree.parseWorktreeAdded(
    await repo.call(worktree.worktreeAddPath('demo-mac'), 'POST', worktree.buildWorktreeAddBody('/demo/ReleaseDesk', 'smoke test'))
  );
  assert.equal(added.branch, 'persona/smoke-test');
  const status = worktree.parseWorktreeStatus(
    await repo.call(worktree.worktreeStatusPath('demo-mac'), 'POST', worktree.buildWorktreeStatusBody(added.path))
  );
  assert.equal(status.ours, true);
  const del = worktree.parseWorktreeRemoved(
    await repo.call(worktree.worktreeRemovePath('demo-mac'), 'POST', worktree.buildWorktreeRemoveBody(added.path, true, false))
  );
  assert.equal(del.removed, true);
  assert.equal(del.branch_deleted, true);
});

test('FleetTerminals: pane directory parsing, finished dry-run preview/confirm, and DemoRepository panes', async () => {
  const repo = new DemoRepository();
  const initial = terminals.parsePanesResponse(await repo.call(terminals.machinePanesPath('demo-mac')));
  assert.ok(initial.hosts.length >= 1);
  assert.equal(terminals.hasFinishedTerminals(initial), true);

  const rows = terminals.listTerminalRows(initial);
  assert.equal(rows.some((r) => r.kind === 'agent'), true);
  assert.equal(rows.some((r) => r.kind === 'finished'), true);

  // Preview close_finished keeps the finished pane
  const preview = terminals.parseCloseFinishedResponse(
    await repo.call(terminals.machinePaneCloseFinishedPath('demo-mac'), 'POST', terminals.buildCloseFinishedPreviewBody())
  );
  assert.equal(preview.preview, true);
  assert.ok(preview.closed.length >= 1);

  const stillThere = terminals.parsePanesResponse(await repo.call(terminals.machinePanesPath('demo-mac')));
  assert.equal(terminals.hasFinishedTerminals(stillThere), true);

  // Confirm close_finished removes it
  const confirm = terminals.parseCloseFinishedResponse(
    await repo.call(
      terminals.machinePaneCloseFinishedPath('demo-mac'),
      'POST',
      terminals.buildCloseFinishedConfirmBody(preview.closed.map((c) => c.pane))
    )
  );
  assert.equal(confirm.preview, false);
  const afterClose = terminals.parsePanesResponse(await repo.call(terminals.machinePanesPath('demo-mac')));
  assert.equal(terminals.hasFinishedTerminals(afterClose), false);

  // POST /tabs/rename uses { tab_id, label, kind }, collapses whitespace, and caps at 80 runes
  assert.equal(terminals.cleanTabName('  Main   \t  Shell \n '), 'Main Shell');
  assert.equal(terminals.canSaveTabName('🚀'.repeat(80), 'Old'), true);
  assert.equal(terminals.canSaveTabName('🚀'.repeat(81), 'Old'), false);
  const renameBody = terminals.buildTabRenameBody({ machineId: 'demo-mac', host: 'herdr', tabId: 'tab-1', currentName: 'Main Shell' }, '  Build   Logs  ');
  assert.deepEqual(renameBody, { tab_id: 'tab-1', label: 'Build Logs', kind: 'herdr' });
  await assert.rejects(
    repo.call(terminals.machineTabRenamePath('demo-mac'), 'POST', { tab_id: 'tab-1', name: 'Wrong Field' }),
    (err) => err.status === 400
  );
  await repo.call(terminals.machineTabRenamePath('demo-mac'), 'POST', renameBody);
  const afterRename = terminals.parsePanesResponse(await repo.call(terminals.machinePanesPath('demo-mac')));
  assert.equal(afterRename.hosts[0].tabs[0].label, 'Build Logs');
});

test('KBCorrections & Soft-Delete Trash: Confirmed Facts on all kinds, recordings-only expected_pinned CAS, and /kb-trash', async () => {
  for (const kind of ['projects', 'people', 'chats', 'docs', 'events', 'recordings']) {
    assert.equal(kb.kbDetailSupportsFacts(kind), true);
  }
  assert.equal(kb.kbTrashListPath(), '/api/v1/kb-trash');
  assert.equal(kb.kbTrashRestorePath('tr_1'), '/api/v1/kb-trash/tr_1/restore');

  const repo = new DemoRepository();
  // Non-recordings kind ('people'): supports_expected_pinned omitted, plain pinned update succeeds, expected_pinned rejects 400
  const peopleList = await repo.call('/api/v1/kb/people');
  assert.ok(peopleList.items.length >= 1);
  const personId = peopleList.items[0].id;
  const personDetail = await repo.call(kb.kbEntryPath('people', personId));
  assert.equal(personDetail.supports_expected_pinned, undefined);
  await repo.call(kb.kbEntryPath('people', personId), 'PUT', kb.buildKBCorrectionWireBody({ pinned: 'Lead engineer' }));
  await assert.rejects(
    repo.call(kb.kbEntryPath('people', personId), 'PUT', kb.buildKBCorrectionWireBody({ pinned: 'Stale', expected_pinned: '' })),
    (err) => err.status === 400
  );

  // Recordings kind: supports_expected_pinned === true, CAS expected_pinned succeeds and stale returns 409
  const recList = await repo.call('/api/v1/kb/recordings');
  assert.ok(recList.items.length >= 1);
  const recId = recList.items[0].id;
  const recDetail = await repo.call(kb.kbEntryPath('recordings', recId));
  assert.equal(recDetail.supports_expected_pinned, true);
  await repo.call(kb.kbEntryPath('recordings', recId), 'PUT', kb.buildKBCorrectionWireBody({ pinned: 'Confirmed minutes', expected_pinned: '' }));
  await assert.rejects(
    repo.call(kb.kbEntryPath('recordings', recId), 'PUT', kb.buildKBCorrectionWireBody({ pinned: 'Stale', expected_pinned: '' })),
    (err) => err.status === 409 && err.code === 'phone_facts_changed'
  );

  // Project soft-delete & /kb-trash restore
  const projList = await repo.call('/api/v1/kb/projects');
  assert.ok(projList.items.length >= 1);
  const projId = projList.items[0].id;
  const trashed = kb.parseKBTrashEntry(await repo.call(kb.kbDeleteProjectPath(projId), 'DELETE'));
  assert.ok(trashed);
  assert.equal(trashed.slug, projId);

  const trashItems = kb.parseKBTrashList(await repo.call(kb.kbTrashListPath()));
  assert.equal(trashItems.some((t) => t.id === trashed.id), true);

  const restored = kb.parseKBTrashEntry(await repo.call(kb.kbTrashRestorePath(trashed.id), 'POST'));
  assert.equal(restored.slug, projId);
});

test('InboxActions: triage states, merge/undo, singular todo, bulk/done, parent tree, policies, mutes, and draft', async () => {
  const banner = inbox.computeInboxTriageBanner(
    inbox.parseInboxTriageStatus({
      triage: {
        state: 'unconfigured',
        reason: '',
        waiting: 3,
        sources: [{ source: 'mail', name: 'Mail', state: 'unconfigured', reason: '', waiting: 3, read_error: 'imap_down', read_reason: 'Timeout' }]
      }
    }),
    true
  );
  assert.equal(banner.configurable, true);
  assert.equal(banner.count, 3);
  assert.equal(banner.reasonKey, 'inbox_triage_reason_unconfigured');

  assert.equal(inbox.INBOX_MAX_PARENT_DEPTH, 8);
  assert.equal(inbox.normalizeInboxBulkTier('working'), null);
  assert.equal(inbox.normalizeInboxBulkTier('done'), null);
  assert.equal(inbox.normalizeInboxBulkTier('action'), 'action');
  assert.equal(inbox.normalizeInboxBulkTier('untriaged'), 'untriaged');

  const repo = new DemoRepository();
  const listed = await repo.call('/api/v1/inbox');
  assert.ok(listed.as_of);
  assert.ok(listed.triage);
  assert.ok(listed.items.length >= 2);

  // Merge & Undo
  const targets = listed.items.slice(0, 2).map((it) => ({ id: it.id, version: it.version }));
  const merged = inbox.parseInboxMergeReply(await repo.call(inbox.inboxMergePath(), 'POST', inbox.buildInboxMergeBody(targets)));
  assert.ok(merged.undoId);
  await repo.call(inbox.inboxMergeUndoPath(), 'POST', inbox.buildInboxMergeUndoBody(merged.undoId));

  // Singular /api/v1/inbox/todo + undo
  assert.equal(inbox.inboxTodoPath(), '/api/v1/inbox/todo');
  const todoRes = inbox.parseInboxTodoReply(
    await repo.call(inbox.inboxTodoPath(), 'POST', inbox.buildInboxTodoBody([targets[0]], 'today'))
  );
  assert.equal(todoRes.todos.length, 1);
  await repo.call(inbox.inboxTodoUndoPath(), 'POST', inbox.buildInboxTodoUndoBody(todoRes.undoItems));

  // Bulk (targets + filtered as_of validation) & /done
  await assert.rejects(
    repo.call(inbox.inboxBulkPath(), 'POST', inbox.buildInboxBulkBody('done', undefined, undefined, { tier: 'action' })),
    (err) => err.status === 400
  );
  await assert.rejects(
    repo.call(inbox.inboxBulkPath(), 'POST', inbox.buildInboxBulkBody('done', undefined, undefined, { tier: 'working' }, listed.as_of)),
    (err) => err.status === 400
  );
  const filteredBulk = inbox.parseInboxBulkReply(
    await repo.call(inbox.inboxBulkPath(), 'POST', inbox.buildInboxBulkBody('done', undefined, undefined, { sources: 'all', tier: 'action' }, listed.as_of))
  );
  assert.ok(filteredBulk.ids.length >= 1);
  await repo.call(inbox.inboxBulkPath(), 'POST', inbox.buildInboxBulkBody('reopen', undefined, filteredBulk.ids));

  const bulkRes = inbox.parseInboxBulkReply(
    await repo.call(inbox.inboxBulkPath(), 'POST', inbox.buildInboxBulkBody('done', [targets[0]]))
  );
  assert.equal(bulkRes.ids.length, 1);
  await repo.call(inbox.inboxDoneBatchPath(), 'POST', inbox.buildInboxDoneBatchBody(false, [targets[0]]));

  // Policies & Mutes
  const pol = await repo.call(inbox.inboxPoliciesPath(), 'POST', inbox.buildCreateInboxPolicyBody(targets[0].id, 'sender', 'fyi', 'first'));
  const polId = pol.policy.id;
  await repo.call(inbox.inboxPolicyPath(polId), 'PATCH', inbox.buildUpdateInboxPolicyBody('noise', 'never'));
  await repo.call(inbox.inboxPolicyPath(polId), 'DELETE');

  const mute = await repo.call(inbox.inboxMutesPath(), 'POST', inbox.buildCreateInboxMuteBody(targets[0].id, 'sender'));
  await repo.call(inbox.inboxMutePath(mute.mute.id), 'DELETE');

  // Draft reply returns { text } (matching Go server) + DocChanges reply serialization
  const draft = await repo.call(inbox.inboxDraftPath(targets[0].id), 'POST', { instruction: 'be concise' });
  assert.ok(draft.text);
  const detailAfterDraft = await repo.call('/api/v1/inbox/' + encodeURIComponent(targets[0].id));
  const parsedChanges = inbox.parseAgentDocChanges(detailAfterDraft.item);
  assert.equal(parsedChanges.length, 1);
  assert.deepEqual(inbox.buildReplyDocChangesPayload(parsedChanges), [{ ref: 'demo-doc-release', field: 'status', value: 'approved' }]);
});

test('ConversationCategories, ExtensionTrust, Mail OAuth, Feishu GroupAccess, Sync & DocReader DemoRepository parity', async () => {
  const repo = new DemoRepository();
  const mainList = await repo.call('/api/v1/assistant');
  const convId = mainList.main;

  // Categories GET + PUT only (POST rejected, unknown category rejected, floor removal 409)
  const cats0 = spaces.parseConversationCategories(await repo.call(spaces.conversationCategoriesPath(convId)));
  assert.ok(cats0.categories.includes('finance'));
  await assert.rejects(
    repo.call(spaces.conversationCategoriesPath(convId), 'POST', spaces.buildConversationCategoriesPayload([], ['finance'])),
    (err) => err.status === 405
  );
  await assert.rejects(
    repo.call(spaces.conversationCategoriesPath(convId), 'PUT', spaces.buildConversationCategoriesPayload(['notes'], [])),
    (err) => err.status === 400
  );
  await assert.rejects(
    repo.call(spaces.conversationCategoriesPath(convId), 'PUT', spaces.buildConversationCategoriesPayload([], ['health'])),
    (err) => err.status === 409
  );
  const cats1 = spaces.parseConversationCategories(
    await repo.call(spaces.conversationCategoriesPath(convId), 'PUT', spaces.buildConversationCategoriesPayload([], ['finance']))
  );
  assert.equal(cats1.categories.includes('finance'), false);
  assert.equal(cats1.removed.includes('finance'), true);

  // ExtensionTrust GET + PUT + 409 + PATCH (valid server infoCategories only)
  const trustList = spaces.parseExtensionTrustList(await repo.call(spaces.extensionTrustListPath()));
  assert.equal(trustList.supports_grant_patch, true);
  const extTrust0 = await repo.call(spaces.extensionTrustPath('demo-ext-notes'));
  await assert.rejects(
    repo.call(
      spaces.extensionTrustPath('demo-ext-notes'),
      'PUT',
      { trust: 'third_party', categories: ['health', 'notes'], expected_revision: extTrust0.revision }
    ),
    (err) => err.status === 400
  );
  const put1 = spaces.parseExtensionTrust(
    await repo.call(
      spaces.extensionTrustPath('demo-ext-notes'),
      'PUT',
      spaces.buildExtensionTrustPutPayload('third_party', ['health', 'emotion'], extTrust0.revision)
    )
  );
  assert.equal(put1.trust, 'third_party');
  await assert.rejects(
    repo.call(
      spaces.extensionTrustPath('demo-ext-notes'),
      'PUT',
      spaces.buildExtensionTrustPutPayload('owner', ['health'], extTrust0.revision)
    ),
    (err) => err.status === 409 && err.code === 'extension_trust_moved'
  );
  const patched = spaces.parseExtensionTrust(
    await repo.call(spaces.extensionTrustPath('demo-ext-notes'), 'PATCH', spaces.buildExtensionTrustPatchPayload('finance', 'grant'))
  );
  assert.equal(patched.categories.includes('finance'), true);

  // Mail OAuth + Feishu Group Access, Sync (per-binding run) & Doc Reader
  const accounts = mailFeishu.parseMailAccounts(await repo.call(mailFeishu.mailAccountsPath()));
  assert.ok(accounts.length >= 1);
  const oauthStart = mailFeishu.parseMailOAuthStart(await repo.call(mailFeishu.mailGoogleOAuthStartPath(), 'POST', {}));
  assert.ok(oauthStart.auth_url.startsWith('https://'));

  const fg0 = mailFeishu.parseFeishuGroupAccess(await repo.call(mailFeishu.feishuGroupAccessPath()));
  const fg1 = mailFeishu.parseFeishuGroupAccess(
    await repo.call(mailFeishu.feishuGroupAccessPath(), 'PUT', mailFeishu.buildFeishuGroupAccessPutBody(fg0.revision, { ...fg0.policy, mode: 'owner_only' }))
  );
  assert.equal(fg1.policy.mode, 'owner_only');

  const syncView0 = mailFeishu.parseFeishuSyncView(await repo.call(mailFeishu.feishuSyncPath()));
  assert.equal(syncView0.available, true);
  assert.equal(syncView0.schedule_hour, 9);
  assert.equal(mailFeishu.formatFeishuSyncScheduleHour(syncView0.schedule_hour), '09:00');
  assert.ok(syncView0.bindings.length >= 1);
  await assert.rejects(
    repo.call('/api/v1/bots/feishu/sync/run', 'POST', {}),
    (err) => err.status === 404
  );
  const syncView1 = mailFeishu.parseFeishuSyncView(
    await repo.call(mailFeishu.feishuSyncBindingRunPath(syncView0.bindings[0].key), 'POST', {})
  );
  assert.equal(syncView1.bindings[0].key, syncView0.bindings[0].key);

  const docRes = await repo.call(mailFeishu.feishuDocReadPath('https://feishu.cn/docx/abc123', 'markdown'));
  assert.ok(docRes.markdown);
  await assert.rejects(
    repo.call(mailFeishu.feishuDocReadPath('https://feishu.cn/docx/forbidden_doc', 'markdown')),
    (err) => err.status === 422 && err.code === 'DOCUMENT_EXPORT_FORBIDDEN'
  );
});

test('NativeNotifications hello features, zero chained .bindSheet(), UI wiring, and 4-locale parity', () => {
  const nativeNotifSrc = readEts('platform/NativeNotifications.ets');
  for (const feat of ['file_write', 'file_zip', 'terminal_panes']) {
    assert.ok(nativeNotifSrc.includes(`'${feat}'`), `NativeNotifications missing feature ${feat}`);
  }

  // Zero chained .bindSheet() calls on the same node in all Wave 27D UI files
  const guardedBindSheetFiles = [
    'components/FileEditSheet.ets',
    'components/TerminalsSheet.ets',
    'components/KBCorrectionsViews.ets',
    'components/InboxActionsViews.ets',
    'components/SessionTools.ets',
    'components/AgentListPage.ets',
    'components/KnowledgeWorkspacePage.ets',
    'components/InboxWorkspacePage.ets',
    'components/Conversation.ets',
    'components/SettingsPage.ets'
  ];
  // Zero chained .bindSheet() calls on the same node in all Wave 27D UI files
  const hasChainedBindSheet = (src) => {
    let idx = 0;
    while ((idx = src.indexOf('.bindSheet(', idx)) !== -1) {
      let depth = 1;
      let i = idx + '.bindSheet('.length;
      let quote = '';
      let esc = false;
      for (; i < src.length && depth > 0; i++) {
        const ch = src[i];
        if (quote) {
          if (esc) esc = false;
          else if (ch === '\\') esc = true;
          else if (ch === quote) quote = '';
        } else if (ch === '"' || ch === "'" || ch === '`') {
          quote = ch;
        } else if (ch === '(') {
          depth++;
        } else if (ch === ')') {
          depth--;
        }
      }
      const rest = src.slice(i).trimStart();
      if (rest.startsWith('.bindSheet(')) return true;
      idx = i;
    }
    return false;
  };
  for (const rel of guardedBindSheetFiles) {
    const src = readEts(rel);
    assert.equal(hasChainedBindSheet(src), false, `${rel} chains .bindSheet() on the same node`);
  }

  // 4-locale completeness for files_worktree_kb_inbox.json + required keys
  const baseJson = JSON.parse(readFileSync(new URL('base/element/files_worktree_kb_inbox.json', resRoot), 'utf8'));
  const baseKeys = baseJson.string.map((s) => s.name).sort();
  assert.ok(baseKeys.length >= 120);
  for (const requiredKey of ['email', 'password', 'agent_session', 'machine_file_sensitive_confirm', 'kb_project_restore_conflict']) {
    assert.ok(baseKeys.includes(requiredKey), `missing required i18n key ${requiredKey}`);
  }
  assert.equal(baseKeys.includes('sensitive_file_confirmation'), false);

  for (const locale of ['en_US', 'zh_CN', 'ja_JP']) {
    const locJson = JSON.parse(readFileSync(new URL(`${locale}/element/files_worktree_kb_inbox.json`, resRoot), 'utf8'));
    const locKeys = locJson.string.map((s) => s.name).sort();
    assert.deepEqual(locKeys, baseKeys, `${locale} files_worktree_kb_inbox.json key mismatch`);
    for (const entry of locJson.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.length > 0, `${locale} empty string for ${entry.name}`);
    }
  }
});

test('RemoteFileEdit preserves root and Windows drive-root paths, avoids CRLF double-CR, and encodes lone surrogates as U+FFFD in SHA-256', async () => {
  const { createHash } = await import('node:crypto');

  assert.deepEqual(fileEdit.resolveMachineFilePath('etc/hosts', '/'), { path: '/etc/hosts', root: '' });
  assert.deepEqual(fileEdit.resolveMachineFilePath('src\\app.ts', 'C:\\'), { path: 'C:\\src\\app.ts', root: '' });
  assert.deepEqual(fileEdit.splitMkdirTarget('sub/leaf', '/'), { dir: '/sub', name: 'leaf' });
  assert.deepEqual(fileEdit.splitMkdirTarget('///newdir', '/work'), { dir: '/', name: 'newdir' });
  assert.deepEqual(fileEdit.splitMkdirTarget('C:\\newdir', 'D:\\work'), { dir: 'C:\\', name: 'newdir' });
  assert.deepEqual(fileEdit.splitMkdirTarget('C:/newdir', 'D:/work'), { dir: 'C:/', name: 'newdir' });

  const meta = fileEdit.normalizeEditText('line1\r\nline2\r\n');
  assert.equal(fileEdit.restoreEditText('pasted\r\nline\nnext', meta), 'pasted\r\nline\r\nnext');

  const withLoneSurrogates = 'head\uD800mid\uDC00tail';
  const expectedSha = createHash('sha256').update(new TextEncoder().encode(withLoneSurrogates)).digest('hex');
  assert.equal(fileEdit.sha256HexUtf8(withLoneSurrogates), expectedSha);
  assert.equal(fileEdit.utf8ByteLength(withLoneSurrogates), new TextEncoder().encode(withLoneSurrogates).length);
});

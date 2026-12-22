import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const stubs = new Map([
  ['so-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed'); this.status = status; this.code = code;
        this.resultUnknown = resultUnknown; this.resultPending = resultPending;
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
  ['so-stub:local-store', 'export class LocalStore {}'],
  ['so-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['so-stub:arkts', 'export const util = { generateRandomUUID: () => crypto.randomUUID(), TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'so-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'so-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'so-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'so-stub:arkts', shortCircuit: true };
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

const spaces = await import('../entry/src/main/ets/core/SpacesWorkspace.ts');
const directions = await import('../entry/src/main/ets/core/Directions.ts');
const push = await import('../entry/src/main/ets/core/PushIntercepts.ts');
const storage = await import('../entry/src/main/ets/core/StorageUsageMap.ts');
const { buildQuickCommandGroups } = await import('../entry/src/main/ets/core/QuickCommandPalette.ts');
const { hasCompetingShellModalOverlay } = await import('../entry/src/main/ets/core/ShellRouteState.ts');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');

const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

test('SpacesWorkspace: slug suggestion, sidebar filtering, SPACE.md managed-block preservation, and error mapping', () => {
  assert.equal(spaces.validSpaceSlug('release-ops'), true);
  assert.equal(spaces.validSpaceSlug('health'), false);
  assert.equal(spaces.validSpaceSlug('main'), false);
  assert.equal(spaces.formSpaceSlug('new'), false);
  assert.equal(spaces.suggestSpaceSlug('Café & Travel', []), 'cafe-travel');
  assert.equal(spaces.suggestSpaceSlug('中文空间', []), 'space');
  assert.equal(spaces.suggestSpaceSlug('Family', ['family']), 'family-2');

  const md = '# Release Ops\n\nNotes for the team.\n\n<!-- persona:managed:state:begin -->\nAll green.\n<!-- persona:managed:state:end -->\n';
  const parts = spaces.splitSpaceMarkdown(md);
  assert.equal(parts.length, 3);
  assert.equal(parts[1].kind, 'managed');
  assert.equal(parts[1].name, 'state');

  const shape = spaces.editableSpaceParts(parts);
  assert.deepEqual(shape.editable, [0]);
  const updated = spaces.assembleSpaceMarkdown(shape.parts, { 0: '# Release Ops\n\nUpdated notes.' });
  assert.equal(spaces.sameManagedBlocks(md, updated), true);
  assert.ok(updated.includes('\n\n<!-- persona:managed:state:begin -->'));
  assert.equal(spaces.sameManagedBlocks(md, '# Release Ops\n\nTampered!'), false);

  assert.equal(spaces.spaceMarkdownBody(md, 'Release Ops'), 'Notes for the team.');
  assert.equal(spaces.classifySpaceMdError(409), 'stale');
  assert.equal(spaces.classifySpaceMdError(400), 'managed');
  assert.equal(spaces.classifySpaceMdError(404), 'missing');
  assert.equal(spaces.classifySpaceMdError(503), 'offline');
});

test('SpacesWorkspace: DemoRepository supports tracks, SPACE.md editing, creation, archiving, and space conversations', async () => {
  const repo = new DemoRepository();
  const initial = spaces.parseTracksResponse(await repo.call(spaces.tracksPath()));
  assert.equal(initial.supported, true);
  const sidebar = spaces.sidebarSpaces(initial.tracks);
  assert.deepEqual(sidebar.map((t) => t.slug), ['release-ops']);

  const convs = spaces.parseSpaceConversationsResponse(
    await repo.call(spaces.spaceConversationsPath('release-ops')),
    'release-ops'
  );
  assert.equal(convs.conversations.length, 1);
  assert.equal(convs.conversations[0].id, 'demo-space-release-ops');

  const md = spaces.parseSpaceMdResponse(await repo.call(spaces.spaceMdPath('release-ops')));
  assert.ok(md.state.includes('42/42'));

  await assert.rejects(
    repo.call(spaces.spaceMdPath('release-ops'), 'PUT', spaces.buildSaveSpaceMdPayload('# Only human', md.digest)),
    (err) => err.status === 400
  );
  await assert.rejects(
    repo.call(spaces.spaceMdPath('release-ops'), 'PUT', spaces.buildSaveSpaceMdPayload(md.content, 'stale-digest')),
    (err) => err.status === 409
  );

  const editedContent = md.content.replace('Keep release checklists', 'Track v2.4 release checklists');
  const savedMd = spaces.parseSpaceMdResponse(
    await repo.call(spaces.spaceMdPath('release-ops'), 'PUT', spaces.buildSaveSpaceMdPayload(editedContent, md.digest))
  );
  assert.ok(savedMd.content.includes('Track v2.4 release checklists'));
  assert.notEqual(savedMd.digest, md.digest);

  const created = spaces.parseTrack(
    await repo.call(
      spaces.tracksPath(),
      'POST',
      spaces.buildCreateTrackPayload('family-hub', 'space', 'Family Hub', 'home', 'Shared plans', ['relationships'])
    )
  );
  assert.ok(created);
  assert.equal(created.slug, 'family-hub');

  const archived = spaces.parseTrack(
    await repo.call(spaces.trackPath('family-hub'), 'PUT', spaces.buildArchiveTrackPayload(created.revision, true))
  );
  assert.equal(archived.archived, true);
});

test('Directions: tree parsing, counts, filed session standing/sorting, and DemoRepository endpoints', async () => {
  const repo = new DemoRepository();
  const tree = directions.parseDirectionTreeResponse(await repo.call(directions.directionTreePath()));
  assert.equal(tree.directions.length, 1);
  assert.equal(tree.directions[0].name, 'Release Readiness');
  assert.equal(directions.directionActiveCount(tree.directions[0]), 3);
  assert.equal(directions.directionDoneCount(tree.directions[0]), 1);

  const detail = directions.parseDirectionDetailResponse(await repo.call(directions.directionDetailPath('demo-dir-release')));
  assert.equal(detail.id, 'demo-dir-release');
  assert.equal(detail.sessions.length, 2);
  assert.equal(detail.sessions[0].state, 'needs_you');

  const standingOffline = directions.resolveFiledSessionStanding({
    machine_id: 'm1', session_id: 's1', title: 'S', source: 'owner', at: '', state: 'computer_offline'
  });
  assert.equal(standingOffline.kind, 'computer_offline');
  assert.equal(directions.isDirectionsRouteMissing(404, 'direction_not_found'), false);
  assert.equal(directions.isDirectionsRouteMissing(404, ''), true);

  await assert.rejects(
    repo.call(directions.directionDetailPath('missing-id')),
    (err) => err.status === 404 && err.code === 'direction_not_found'
  );
});

test('PushIntercepts & OwnerApproval: grouping, destinations, phrase validation, and DemoRepository verification', async () => {
  const repo = new DemoRepository();
  assert.equal(push.parseLnModeResponse(await repo.call(push.pushLnModePath())), true);
  const intercepts = push.parsePushInterceptsResponse(await repo.call(push.pushInterceptsPath()));
  const grouped = push.groupPushIntercepts(intercepts, Date.now());
  assert.equal(grouped.p1.length, 1);
  assert.equal(grouped.p2.length, 1);
  assert.equal(grouped.total, 2);
  const dest = push.resolvePushInterceptDestination(grouped.p1[0].record, ['demo-todo-release']);
  assert.equal(dest?.kind, 'todo');

  const toggled = push.parseLnModeResponse(
    await repo.call(push.pushLnModePath(), 'PUT', push.buildLnModePayload(false))
  );
  assert.equal(toggled, false);

  // OwnerApproval validation rules matching Go server owner_action_settings_test.go
  assert.equal(push.validateApprovalPhrases([]).valid, true);
  assert.equal(push.validateApprovalPhrases(['发', 'Agree']).valid, true);
  assert.equal(push.validateApprovalPhrases([' 发']).valid, false);
  assert.equal(push.validateApprovalPhrases(['发', '发']).errorKey, 'owner_approval_error_duplicate');
  assert.equal(push.validateApprovalPhrases(['1', '2', '3', '4', '5', '6', '7', '8', '9']).errorKey, 'owner_approval_error_too_many');
  assert.equal(push.validateApprovalPhrases(['']).errorKey, 'owner_approval_error_length');
  assert.equal(push.validateApprovalPhrases(['a'.repeat(33)]).errorKey, 'owner_approval_error_length');

  const initialAssistant = push.parseOwnerApprovalConfig(await repo.call(push.assistantSettingsPath()));
  assert.equal(initialAssistant.supported, true);
  assert.equal(initialAssistant.owner_reply_approval, false);
  assert.deepEqual(initialAssistant.owner_reply_approval_phrases, ['发', '同意']);

  const savedSwitch = push.parseOwnerApprovalConfig(
    await repo.call(push.assistantSettingsPath(), 'PUT', push.buildOwnerApprovalSwitchPayload('reply', true))
  );
  assert.equal(push.verifyOwnerApprovalSwitchResponse(savedSwitch, initialAssistant.manager, 'reply', true), true);

  const savedEmpty = push.parseOwnerApprovalConfig(
    await repo.call(push.assistantSettingsPath(), 'PUT', push.buildOwnerApprovalPhrasesPayload([]))
  );
  assert.equal(push.verifyOwnerApprovalPhrasesResponse(savedEmpty, initialAssistant.manager, []), true);

  await assert.rejects(
    repo.call(push.assistantSettingsPath(), 'PUT', push.buildOwnerApprovalPhrasesPayload(['1', '2', '3', '4', '5', '6', '7', '8', '9'])),
    (err) => err.status === 400
  );
});

test('StorageUsageMap: path builder, byte formatting, error mapping, breadcrumbs, and DemoRepository tree', async () => {
  assert.equal(
    storage.storageUsagePath('demo-mac', '/demo/home/Projects', true, 1500),
    '/api/v1/machines/demo-mac/storage/usage?path=%2Fdemo%2Fhome%2FProjects&wait_ms=1500&rescan=1'
  );
  assert.equal(storage.formatStorageBytes(512), '512 B');
  assert.equal(storage.formatStorageBytes(420 * 1024 * 1024), '420 MB');
  assert.equal(storage.formatStorageBytes(36 * 1024 * 1024 * 1024), '36.0 GB');

  assert.equal(storage.classifyStorageUsageError(409, 'node_outdated').kind, 'node_outdated');
  assert.equal(storage.classifyStorageUsageError(503, 'machine_offline').kind, 'machine_offline');
  assert.equal(storage.classifyStorageUsageError(403, 'read_only').kind, 'read_only');
  assert.equal(storage.classifyStorageUsageError(404).kind, 'unsupported');

  const crumbs = storage.buildStorageBreadcrumbs('My Mac', '/demo/home/Library/Caches', '/demo/home');
  assert.deepEqual(crumbs.map((c) => c.label), ['My Mac', '~', 'Library', 'Caches']);

  const repo = new DemoRepository();
  const rootReport = storage.parseStorageUsageReport(await repo.call(storage.storageUsagePath('demo-mac', '', false, 1500)));
  assert.ok(rootReport);
  assert.equal(rootReport.state, 'ready');
  const bars = storage.buildStorageChildBars(rootReport.node, 'My Mac');
  assert.ok(bars.length >= 4);
  assert.ok(bars[0].node.bytes >= bars[1].node.bytes);

  const subReport = storage.parseStorageUsageReport(await repo.call(storage.storageUsagePath('demo-mac', '/demo/home/Projects', true, 1500)));
  assert.ok(subReport);
  assert.equal(subReport.cached, false);
  assert.equal(subReport.node.children.length, 3);
});

test('Wave 10 wiring: QuickCommandPalette, SettingsDirectory, MachineDirectory, and Index wire all 5 features', () => {
  const groups = buildQuickCommandGroups('', [], {
    showSpaces: true,
    showDirections: true,
    showPushIntercepts: true,
    showOwnerApproval: true,
    showStorageMap: true
  });
  const actionIds = groups.find((g) => g.category === 'actions').entries.map((e) => e.id);
  for (const id of [
    'action:open_spaces',
    'action:open_directions',
    'action:open_push_intercepts',
    'action:open_owner_approval',
    'action:open_storage_map'
  ]) {
    assert.ok(actionIds.includes(id), `missing quick command ${id}`);
  }

  const machineDir = readEts('components/MachineDirectory.ets');
  assert.match(machineDir, /@Event onStorageMap:/);
  assert.match(machineDir, /machines\.storage_map/);

  const settingsDir = readEts('components/SettingsDirectory.ets');
  assert.match(settingsDir, /push_intercepts/);
  assert.match(settingsDir, /owner_approval/);

  const indexSrc = readEts('pages/Index.ets');
  const sheets = readEts('components/ShellTransientSheets.ets');
  assert.match(indexSrc, /ShellTransientSheets\(\{\s*sheets: this\.sheets,\s*model: this\.model/);
  for (const [flag, component] of [
    ['spaces', 'SpacesSheet'], ['directions', 'DirectionsSheet'], ['pushIntercepts', 'PushInterceptsSheet'],
    ['ownerApproval', 'OwnerApprovalSheet'], ['storageUsage', 'StorageUsageSheet']
  ]) {
    assert.ok(sheets.includes(`.bindSheet($$this.sheets.${flag}SheetShown, this.${flag}SheetContent()`), component);
    const builder = sheets.split(`@Builder ${flag}SheetContent() {`)[1]?.split('\n  }')[0];
    assert.ok(builder?.includes(`${component}({`), `missing ${component} in its sheet builder`);
  }
});

test('Wave 10 review fixes: modal guard, multi-hub storage routing, dirty phrase preservation, busy-flag seqs, and editorSerial ForEach key', () => {
  const indexSrc = readEts('pages/Index.ets');
  const modalGuard = indexSrc.slice(
    indexSrc.indexOf('private hasCompetingModalOverlay()'),
    indexSrc.indexOf('private openQuickPalette()')
  );
  assert.match(modalGuard, /return hasCompetingShellModalOverlay\(this\.shellOverlayFlags\(\)\)/);
  for (const flag of [
    'spacesSheetShown',
    'directionsSheetShown',
    'pushInterceptsSheetShown',
    'ownerApprovalSheetShown',
    'storageUsageSheetShown'
  ]) {
    assert.ok(modalGuard.includes(`${flag}: this.sheets.${flag}`), `hasCompetingModalOverlay missing ${flag}`);
    assert.equal(hasCompetingShellModalOverlay({ [flag]: true }), true, `${flag} must block competing modals`);
  }
  assert.match(indexSrc, /this\.sheets\.storageUsageRow = row;\s*this\.sheets\.storageUsageSheetShown = true/);
  assert.match(readEts('components/ShellTransientSheets.ets'), /StorageUsageSheet\(\{\s*model: this\.model,\s*initialMachine: this\.sheets\.storageUsageRow/);

  // Multi-hub machine identity & owner resolution
  const hubAMac = { id: 'mac-1', group: 'hub-a', manager: 'mgr-a', title: 'Hub A Mac' };
  const hubBMac = { id: 'mac-1', group: 'hub-b', manager: 'mgr-b', title: 'Hub B Mac' };
  const hubCBox = { id: 'linux-2', group: 'hub-c', manager: 'mgr-c', title: 'Hub C Linux' };
  const uniqueIdx = storage.uniqueStorageMachineIndices([hubAMac, hubAMac, hubBMac, hubCBox]);
  assert.deepEqual(uniqueIdx, [0, 2, 3]);
  const targetIdx = storage.resolveStorageTargetIndex([hubAMac, hubBMac, hubCBox], hubBMac, '', 'mac-1');
  assert.equal(targetIdx, 1);
  assert.equal(storage.storageMachineKey(hubBMac) !== storage.storageMachineKey(hubAMac), true);

  const storageSheet = readEts('components/StorageUsageSheet.ets');
  assert.match(storageSheet, /@Param initialMachine:\s*ResourceRow \| undefined = undefined;/);
  assert.match(storageSheet, /this\.model\.directoryOwnerFor\(row\)/);
  assert.doesNotMatch(storageSheet, /r\.group === profile\.id/);

  // OwnerApproval dirty phrase preservation & saveSeq reset
  assert.equal(push.isApprovalPhrasesDirty('  发 \n  同意 ', ['发', '同意']), false);
  assert.equal(push.isApprovalPhrasesDirty('发\nAgree', ['发', '同意']), true);
  assert.equal(push.reconcileApprovalPhraseDraft('unsaved\nphrase', true, ['发', '同意']), 'unsaved\nphrase');
  assert.equal(push.reconcileApprovalPhraseDraft('', false, ['发', '同意']), '发\n同意');

  const approvalSheet = readEts('components/OwnerApprovalSheet.ets');
  assert.match(approvalSheet, /phrasesDirty/);
  assert.match(approvalSheet, /saveSeq/);
  assert.match(approvalSheet, /owner\.approval\.reset/);

  // SpacesSheet busy-flag seq guards & editorSerial ForEach key
  const spacesSheet = readEts('components/SpacesSheet.ets');
  assert.match(spacesSheet, /editorSaveSeq/);
  assert.match(spacesSheet, /archiveSeq/);
  assert.match(spacesSheet, /createSeq/);
  assert.match(spacesSheet, /editorSerial/);
  assert.match(spacesSheet, /\(this\.editorMd\?\.digest \|\| ''\) \+ ':' \+ String\(this\.editorSerial\) \+ ':' \+ String\(idx\)/);

  // PushInterceptsSheet toggleSeq reset
  const pushSheet = readEts('components/PushInterceptsSheet.ets');
  assert.match(pushSheet, /toggleSeq/);
});

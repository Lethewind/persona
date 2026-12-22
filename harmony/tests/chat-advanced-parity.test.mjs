import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'chat-adv:transport') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:local') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:mutation') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:arkts') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:strings') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:client') return { url: specifier, shortCircuit: true };
    if (specifier === 'chat-adv:repo') return { url: specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/MentionMenuModel.ets')) {
      if (specifier === '../design/Strings') return { url: 'chat-adv:strings', shortCircuit: true };
      if (specifier === './ClientModel') return { url: 'chat-adv:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'chat-adv:repo', shortCircuit: true };
      if (specifier === '../core/MentionMenu') {
        return { url: new URL('../core/MentionMenu.ts', context.parentURL).href, shortCircuit: true };
      }
      if (specifier === './Wire') {
        return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
      }
    }
    if (context.parentURL?.endsWith('/SessionRevision.ets')) {
      if (specifier === './ClientModel') return { url: 'chat-adv:client', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'chat-adv:repo', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'chat-adv:transport', shortCircuit: true };
      if (specifier === '@kit.ArkTS') return { url: 'chat-adv:arkts', shortCircuit: true };
      if (specifier === '../core/SessionRevision') {
        return { url: new URL('../core/SessionRevision.ts', context.parentURL).href, shortCircuit: true };
      }
      if (specifier === '../core/RewindEdit') {
        return { url: new URL('../core/RewindEdit.ts', context.parentURL).href, shortCircuit: true };
      }
      if (specifier === './Wire') {
        return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
      }
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets')) {
      if (specifier === '../platform/HubTransport') return { url: 'chat-adv:transport', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'chat-adv:local', shortCircuit: true };
      if (specifier === './MutationStore') return { url: 'chat-adv:mutation', shortCircuit: true };
      if (specifier === './HubRepository') return { url: 'chat-adv:repo', shortCircuit: true };
      if (specifier.startsWith('.')) {
        const base = new URL(specifier, context.parentURL);
        return {
          url: base.href.endsWith('.ets') || base.href.endsWith('.ts')
            ? base.href
            : base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'),
          shortCircuit: true,
        };
      }
    }
    if (context.parentURL?.endsWith('/Compatibility.ets')) {
      if (specifier === './Wire') return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/SessionRevision.ts') && specifier.startsWith('.')) {
      return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'chat-adv:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl='', hubId='', token='', pin='', managerId='') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error {
            constructor(status=0, code='err', resultUnknown=false, resultPending=false) {
              super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending;
            }
          }
          export class HubTransport { constructor(config) { this.config = config; } close() {} }
        `,
      };
    }
    if (url === 'chat-adv:local') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'chat-adv:mutation') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore {}' };
    if (url === 'chat-adv:arkts') {
      let seq = 0;
      return {
        format: 'module',
        shortCircuit: true,
        source: `let seq = 0; export const util = { generateRandomUUID() { seq++; return 'uuid-' + seq; } };`,
      };
    }
    if (url === 'chat-adv:strings') return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k;' };
    if (url === 'chat-adv:client') return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    if (url === 'chat-adv:repo') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const segment = encodeURIComponent;
          export class HubRepository {
            constructor(config, _local, _cb, _mgr, transport) { this.config = config; this.transport = transport; }
          }
        `,
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
    }
    return next(url, context);
  },
});

const {
  detectMentionToken,
  replaceMentionToken,
  insertMentionTrigger,
  extractUsedFilePaths,
  resolveMentionBrowseTarget,
  mentionNameMatches,
  rankMentionByPrefix,
  buildMentionRows,
  resolveMentionEmptyState,
  buildWorkspaceMentionContext,
  buildSessionMentionContext,
  isDuplicateMentionContext,
} = await import('../entry/src/main/ets/core/MentionMenu.ts');

const {
  CONTEXT_WARN_USED,
  CONTEXT_DANGER_USED,
  computeContextUsage,
} = await import('../entry/src/main/ets/core/ContextUsage.ts');

const { withSourceContext } = await import('../entry/src/main/ets/models/Compatibility.ets');
const { MentionMenuModel } = await import('../entry/src/main/ets/models/MentionMenuModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { SessionRevision } = await import('../entry/src/main/ets/models/SessionRevision.ets');
const { ConversationRevisionLease } = await import('../entry/src/main/ets/core/ConversationRevisionLease.ts');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('chat-adv:transport');

const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);

test('MentionMenu core handles UTF-16/CJK detection, replacement, trigger insertion, dotfile filter, and ranking', () => {
  assert.deepEqual(detectMentionToken('@src/rel', 8), { start: 0, end: 8, query: 'src/rel' });
  assert.deepEqual(detectMentionToken('看下@release.ts', 13), { start: 2, end: 13, query: 'release.ts' });
  assert.deepEqual(detectMentionToken('こんにちは@app', 9), { start: 5, end: 9, query: 'app' });
  assert.equal(detectMentionToken('user@example.com', 16), null);

  // Surrogate-pair emoji safety: caret inside surrogate pair clamps cleanly before emoji
  const emojiDraft = '😀 @src';
  assert.deepEqual(detectMentionToken(emojiDraft, emojiDraft.length), { start: 3, end: 7, query: 'src' });
  assert.equal(detectMentionToken('😀@src', 6), null);

  const tok = detectMentionToken('check @re now', 9);
  assert.deepEqual(tok, { start: 6, end: 9, query: 're' });
  assert.deepEqual(replaceMentionToken('check @re now', tok, '@README.md '), { text: 'check @README.md now', caret: 17 });
  assert.deepEqual(replaceMentionToken('check @re now', tok, '@src/'), { text: 'check @src/ now', caret: 11 });

  assert.deepEqual(insertMentionTrigger('', 0), { text: '@', caret: 1 });
  assert.deepEqual(insertMentionTrigger('hello', 5), { text: 'hello @', caret: 7 });
  assert.deepEqual(insertMentionTrigger('看下', 2), { text: '看下@', caret: 3 });
  assert.deepEqual(insertMentionTrigger('hello @ab', 9), { text: 'hello @ab', caret: 9 });

  assert.deepEqual(resolveMentionBrowseTarget('src/re', '/repo'), { dir: '/repo/src', typed: 'src/', filter: 're' });
  assert.deepEqual(resolveMentionBrowseTarget('/etc/hos', '/repo'), { dir: '/etc', typed: '/etc/', filter: 'hos' });
  assert.deepEqual(resolveMentionBrowseTarget('~/.ssh/', '/repo'), { dir: '~/.ssh', typed: '~/.ssh/', filter: '' });
  assert.equal(resolveMentionBrowseTarget('plain', '/repo'), null);

  assert.equal(mentionNameMatches('.env', ''), false);
  assert.equal(mentionNameMatches('.env', '.e'), true);
  assert.equal(mentionNameMatches('release.ts', 'rel'), true);

  assert.deepEqual(
    rankMentionByPrefix(['my-app', 'app.ts', 'apple'], (x) => x, 'app'),
    ['app.ts', 'apple', 'my-app'],
  );

  const used = extractUsedFilePaths([
    { kind: 'tool_use', tool_input: { file_path: '/repo/a.ts' } },
    { kind: 'tool_use', input: { file_path: '/repo/b.ts' } },
    { kind: 'tool_use', tool_input: { notebook_path: '/repo/a.ts' } },
    { kind: 'tool_use', input: { notebook_path: '/repo/c.ipynb' } },
  ]);
  assert.deepEqual(used, ['/repo/c.ipynb', '/repo/a.ts', '/repo/b.ts']);
});

test('MentionMenu 3-group ordering shows Workspaces only for assistant chats and builds/dedupes context payloads', () => {
  const baseInput = {
    query: 're',
    cwd: '/demo/ReleaseDesk',
    selfKey: 'm1/s-self',
    usedPaths: ['/demo/ReleaseDesk/README.md'],
    dirEntries: [
      { name: 'src', dir: true },
      { name: '.git', dir: true },
      { name: 'release.ts', dir: false },
    ],
    workspaces: [
      { id: 'ws1', title: 'ReleaseDesk', machineId: 'm1', cwd: '/demo/ReleaseDesk', branch: 'main', available: true },
    ],
    sessions: [
      { machineId: 'm1', sessionId: 's-self', title: 'Review self', cwd: '/demo/ReleaseDesk', agent: 'claude', agentLabel: '', sourceKind: '', lastText: '', updatedAt: '2026-11-27T09:00:00Z', assistant: false },
      { machineId: 'm1', sessionId: 's-other', title: 'Review checks', cwd: '/demo/ReleaseDesk', agent: 'claude', agentLabel: '', sourceKind: '', lastText: 'Ready', updatedAt: '2026-11-27T09:05:00Z', assistant: false },
      { machineId: 'm1', sessionId: 's-asst', title: 'Release Assistant', cwd: '/demo/ReleaseDesk', agent: 'codex', agentLabel: '', sourceKind: '', lastText: '', updatedAt: '2026-11-27T09:06:00Z', assistant: true },
    ],
    machineName: () => 'My Mac',
    labels: {
      usedInSession: 'Used in this session',
      sessionFolder: 'Session folder',
      folder: 'Folder',
      asContextPill: 'As context',
      untitled: 'Untitled',
    },
  };

  const assistantRows = buildMentionRows({ ...baseInput, isAssistant: true });
  assert.deepEqual(assistantRows.map((r) => r.group), ['files', 'files', 'workspaces', 'sessions']);
  assert.equal(assistantRows[2].badge, 'As context');
  assert.equal(assistantRows[3].id, 'session:m1/s-other');

  const agentRows = buildMentionRows({ ...baseInput, isAssistant: false });
  assert.deepEqual(agentRows.map((r) => r.group), ['files', 'files', 'sessions']);

  const roles = [
    { handle: 'audit', displayName: 'Audit', description: 'Review changes', modelSummary: 'Deep model' },
    { handle: 'reviewer', displayName: 'Reviewer', description: '', modelSummary: 'Quick model' },
  ];
  const roleRows = buildMentionRows({ ...baseInput, isAssistant: true, query: 'review', roles });
  assert.deepEqual(roleRows.slice(0, 2).map(({ title, detail, insert }) => ({ title, detail, insert })), [
    { title: '@reviewer', detail: 'Quick model', insert: '@reviewer ' },
    { title: '@audit', detail: 'Review changes', insert: '@audit ' },
  ]);
  assert.ok(buildMentionRows({ ...baseInput, isAssistant: true, query: './', roles }).every((row) => row.kind === 'file'));

  assert.equal(resolveMentionEmptyState(0, true, false), 'reading');
  assert.equal(resolveMentionEmptyState(0, false, true), 'no_match_in_folder');
  assert.equal(resolveMentionEmptyState(0, false, false), 'no_match');
  assert.equal(resolveMentionEmptyState(1, false, false), '');

  const ctxLabels = {
    workspaceTitle: 'Workspace: {title}',
    workspaceMachine: 'Computer: {machine}',
    quoteCwd: 'Folder: {cwd}',
    workspaceBranch: 'Branch: {branch}',
    quoteSession: 'Another session: {title} ({agent})',
    quoteLast: 'Last said: {text}',
    untitled: 'Untitled',
  };
  const wsCtx = buildWorkspaceMentionContext(baseInput.workspaces[0], 'My Mac', ctxLabels);
  assert.equal(wsCtx.kind, 'workspace');
  assert.equal(wsCtx.machine, 'm1');
  assert.equal(wsCtx.cwd, '/demo/ReleaseDesk');
  assert.equal(wsCtx.branch, 'main');
  assert.equal(isDuplicateMentionContext([wsCtx], wsCtx), true);

  const sessCtx = buildSessionMentionContext(baseInput.sessions[1], ctxLabels);
  assert.equal(sessCtx.kind, 'context');
  assert.equal(sessCtx.url, 'persona://session/m1/s-other');
  assert.equal(isDuplicateMentionContext([sessCtx], sessCtx), true);
  assert.equal(isDuplicateMentionContext([sessCtx], wsCtx), false);
});

test('MentionMenu preserves $-replacement tokens, encodes session URLs, and keeps root workspace distinct from empty cwd', () => {
  const ctxLabels = {
    workspaceTitle: 'Workspace: {title}',
    workspaceMachine: 'Computer: {machine}',
    quoteCwd: 'Folder: {cwd}',
    workspaceBranch: 'Branch: {branch}',
    quoteSession: 'Another session: {title} ({agent})',
    quoteLast: 'Last said: {text}',
    untitled: 'Untitled',
  };

  const wsCtx = buildWorkspaceMentionContext(
    {
      id: 'ws-dollar',
      title: 'Price $$100 $& Demo',
      machineId: 'm1',
      cwd: '/repo/$&/dir',
      branch: "feat/$'quote",
      available: true,
    },
    'Mac $`1',
    ctxLabels,
  );
  assert.equal(
    wsCtx.text,
    [
      'Workspace: Price $$100 $& Demo',
      'Computer: Mac $`1',
      'Folder: /repo/$&/dir',
      "Branch: feat/$'quote",
    ].join('\n'),
  );

  const sessCtx = buildSessionMentionContext(
    {
      machineId: 'one desk',
      sessionId: 'trip/a?b#c',
      title: 'Fix {agent} $& parser',
      cwd: '/repo/$$cwd',
      agent: 'custom',
      agentLabel: 'Agent $$',
      sourceKind: '',
      lastText: "Cost is $$50 ($& / $')",
      updatedAt: '2026-12-21T00:00:00Z',
      assistant: false,
    },
    ctxLabels,
  );
  assert.equal(sessCtx.url, 'persona://session/one%20desk/trip%2Fa%3Fb%23c');
  assert.equal(
    sessCtx.text,
    [
      'Another session: Fix {agent} $& parser (Agent $$)',
      'Folder: /repo/$$cwd',
      "Last said: Cost is $$50 ($& / $')",
    ].join('\n'),
  );

  const rootWs = buildWorkspaceMentionContext(
    { id: 'ws-root', title: 'Root', machineId: 'm1', cwd: '/', branch: '', available: true },
    'My Mac',
    ctxLabels,
  );
  const emptyCwdWs = buildWorkspaceMentionContext(
    { id: 'ws-empty', title: 'Unbound', machineId: 'm1', cwd: '', branch: '', available: true },
    'My Mac',
    ctxLabels,
  );
  assert.equal(isDuplicateMentionContext([rootWs], emptyCwdWs), false);
  assert.equal(isDuplicateMentionContext([emptyCwdWs], rootWs), false);
  assert.equal(isDuplicateMentionContext([rootWs], { ...rootWs, cwd: '///' }), true);
});

test('MentionMenuModel enforces 120ms debounce, 32-entry folder LRU cache, hub workspaces cache, and epoch fence', async () => {
  const calls = [];
  let resolveSlow;
  const slowMode = { active: false };
  const repo = {
    async call(path, method, _body, _op, admit) {
      calls.push({ path, method });
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated');
      if (path === '/api/v1/workspaces') {
        return { workspaces: [{ id: 'w1', title: 'ReleaseDesk', machine_id: 'm1', cwd: '/demo/ReleaseDesk', branch: 'main', available: true }] };
      }
      if (slowMode.active) {
        return new Promise((resolve) => { resolveSlow = resolve; });
      }
      return { entries: [{ name: 'README.md', dir: false }, { name: 'src', dir: true }] };
    },
  };
  let gen = 1;
  const selected = ResourceRow.from({
    id: 'conv-1', session_id: 'conv-1', machine_id: 'm1', title: 'Main', cwd: '/demo/ReleaseDesk', assistant: true,
  }, 'conversation');
  const model = {
    selected,
    connected: true,
    sessions: [],
    directorySessions: [],
    scope: () => 'hub:1',
    connectionGeneration: () => gen,
    target: () => 'target-1',
    owns: (g, s) => g === gen && s === 'hub:1',
    isChat: () => true,
    chatCollaborationRolesEnabled: () => false,
    repo: () => repo,
    machineName: () => 'My Mac',
    transcriptItems: () => [{ id: 't1#0', kind: 'tool_use', tool_input: { file_path: '/demo/ReleaseDesk/CHANGELOG.md' } }],
    async addMentionContext() { return true; },
  };

  const menu = new MentionMenuModel();
  menu.onDraftChange(model, '@', 1);
  menu.onDraftChange(model, '@c', 2);
  // 120ms debounce collapses rapid typing into one /fs fetch plus one /workspaces fetch
  await new Promise((r) => setTimeout(r, 170));
  const fsCalls = calls.filter((c) => c.path.includes('/fs?'));
  const wsCalls = calls.filter((c) => c.path === '/api/v1/workspaces');
  assert.equal(fsCalls.length, 1);
  assert.equal(wsCalls.length, 1);
  assert.ok(menu.rows.some((r) => r.id === 'used:/demo/ReleaseDesk/CHANGELOG.md'));

  // Snapshot usedPaths on open does not mutate while menu stays open
  model.transcriptItems = () => [{ id: 't2#0', kind: 'tool_use', tool_input: { file_path: '/demo/ReleaseDesk/NEW.md' } }];
  menu.onDraftChange(model, '@n', 2);
  assert.equal(menu.rows.some((r) => r.id === 'used:/demo/ReleaseDesk/NEW.md'), false);

  // Reopening on same hub reuses hub-scoped workspaces cache & folder cache
  menu.close();
  menu.onDraftChange(model, '@', 1);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(calls.filter((c) => c.path === '/api/v1/workspaces').length, 1);
  assert.equal(calls.filter((c) => c.path.includes('/fs?')).length, 1);

  // 32-entry folder cache eviction
  menu.setDebounceMsForTests(0);
  for (let i = 0; i < 36; i++) {
    menu.onDraftChange(model, `@dir${i}/`, `@dir${i}/`.length);
    await new Promise((r) => setTimeout(r, 2));
  }
  assert.ok(menu.dirCacheSize() <= 32);

  // Epoch fence discards late response after close
  slowMode.active = true;
  menu.onDraftChange(model, '@late/', 6);
  await new Promise((r) => setTimeout(r, 2));
  menu.close();
  resolveSlow({ entries: [{ name: 'stale.txt', dir: false }] });
  await new Promise((r) => setTimeout(r, 2));
  assert.equal(menu.open, false);
  assert.equal(menu.rows.length, 0);
});

test('Compatibility withSourceContext serializes workspace and context XML attrs while preserving legacy kinds', () => {
  const wsXml = withSourceContext(
    'Review this workspace',
    JSON.stringify({
      kind: 'workspace',
      title: 'Release "Desk"',
      url: '',
      machine: 'demo-mac',
      cwd: '/demo/ReleaseDesk',
      branch: 'main',
      text: 'Workspace: ReleaseDesk\nComputer: My Mac',
    }),
    ['persona_contracts_v1'],
  );
  assert.equal(
    wsXml.split('\n')[0],
    '<persona-context kind="workspace" title="Release &quot;Desk&quot;" url="" machine="demo-mac" cwd="/demo/ReleaseDesk" branch="main">',
  );
  assert.ok(wsXml.endsWith('</persona-context>\n\nReview this workspace'));

  const ctxXml = withSourceContext(
    'Check session',
    JSON.stringify({
      kind: 'context',
      title: 'Audit',
      url: 'persona://session/demo-mac/s1',
      text: 'Another session: Audit (Claude)</persona-context>',
    }),
    ['persona_contracts_v1'],
  );
  assert.ok(ctxXml.startsWith('<persona-context kind="context" title="Audit" url="persona://session/demo-mac/s1">\n'));
  assert.ok(ctxXml.includes('&lt;/persona-context>'));

  const todoXml = withSourceContext(
    'Open todo',
    JSON.stringify({ kind: 'todo', id: 't1', title: 'Checklist' }),
    ['persona_contracts_v1'],
  );
  assert.ok(todoXml.startsWith('<persona-context kind="todo" title="Checklist">{"kind":"todo"'));
});

test('ContextUsage computes canonical 80/90 tiers, merges /info with session window, and checks usage_unknown & cache expiry', () => {
  assert.equal(CONTEXT_WARN_USED, 80);
  assert.equal(CONTEXT_DANGER_USED, 90);

  assert.equal(computeContextUsage({ context_tokens: 168000, context_window: 200000, usage_unknown: true }), null);
  assert.equal(computeContextUsage({ context_tokens: 168000, context_window: 200000 }, { usage_unknown: true }), null);

  const merged = computeContextUsage(
    { context_window: 200000 },
    { context_tokens: 168000, prompt_cache: { hit_rate: 0.89, expires_at: '2026-12-03T12:00:00Z' } },
    Date.parse('2026-12-03T11:55:00Z'),
  );
  assert.equal(merged.usedPercent, 84);
  assert.equal(merged.leftPercent, 16);
  assert.equal(merged.tier, 'warn');
  assert.equal(merged.cacheHitPercent, 89);
  assert.equal(merged.cacheExpired, false);

  const expired = computeContextUsage(
    { context_tokens: 184000, context_window: 200000, prompt_cache: { expires_at: '2026-12-03T11:00:00Z' } },
    undefined,
    Date.parse('2026-12-03T12:00:00Z'),
  );
  assert.equal(expired.usedPercent, 92);
  assert.equal(expired.tier, 'danger');
  assert.equal(expired.cacheExpired, true);
});

test('DemoRepository serves #0 item ids, 84% changelog context, seeded branch_group/tail_branches, and Wave 24C routes', async () => {
  const repo = new DemoRepository();
  const roster = repo.roster();
  assert.equal(roster.sessions.length, 3);

  const changelog = roster.sessions.find((s) => s.id === 'demo-agent-changelog');
  assert.equal(changelog.data().context_tokens, 168000);
  assert.equal(changelog.data().context_window, 200000);

  const reviewRow = roster.sessions.find((s) => s.id === 'demo-agent-review');
  const reviewItems = repo.historyItems(reviewRow);
  assert.ok(reviewItems.every((it) => it.id.endsWith('#0')));
  assert.equal(reviewItems[2].branch_group.current_index, 2);
  assert.equal(reviewItems[2].branch_group.total, 2);

  const recentRow = roster.conversations.find((c) => c.id === 'demo-recent-review');
  const recentMeta = repo.transcriptMeta(recentRow);
  assert.equal(recentMeta.tailBranches.length, 1);
  assert.equal(recentMeta.tailBranches[0].branch_id, 'demo-tail-recent-1');

  const workspaces = await repo.call('/api/v1/workspaces', 'GET');
  assert.ok(workspaces.workspaces.length >= 2);

  const info = await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/info', 'GET');
  assert.equal(info.context_tokens, 168000);
  assert.equal(info.context_window, 200000);

  const branch = await repo.call('/api/v1/assistant/conversations/demo-mac/demo-agent-review/branches/demo-br-review-1?fold_work=1&lazy_images=1', 'GET');
  assert.equal(branch.items.length, 2);

  const fullItem = await repo.call('/api/v1/sessions/demo-mac/demo-agent-review/items/' + encodeURIComponent(reviewItems[0].id) + '/full', 'GET');
  assert.equal(fullItem.id, reviewItems[0].id);

  // Rewind + edit_group_id flow on demo-recent-review
  const recentItems = repo.historyItems(recentRow);
  const rw = await repo.call('/api/v1/sessions/demo-mac/demo-recent-review/rewind', 'POST', {
    target_item_id: recentItems[0].id,
    prompt: recentItems[0].text,
    restore: 'conversation',
    reason: 'edit',
  });
  assert.ok(rw.branch_id && rw.branch_group_id && rw.history);
  await repo.call('/api/v1/sessions/demo-mac/demo-recent-review/messages', 'POST', {
    text: 'Edited review prompt',
    client_msg_id: 'edit-op-1',
    edit_group_id: rw.branch_group_id,
  });
  const afterEdit = repo.historyItems(recentRow);
  assert.equal(afterEdit[0].text, 'Edited review prompt');
  assert.equal(afterEdit[0].branch_group.total, 2);
});

test('SessionRevision supports Demo mode, retrySelectedBranch, openArchivedItem, branchGroupFor, and ConversationRevisionLease demo ownership', async () => {
  let failOnce = true;
  const repo = {
    async call(path) {
      if (path.includes('/branches/br-1') && failOnce) {
        failOnce = false;
        throw new HttpFailure(503, 'network_error');
      }
      return {
        branch_id: 'br-1',
        group_id: 'bg-1',
        anchor_item_id: 'a0#0',
        replaced_item_id: 'u1#0',
        version_index: 1,
        read_only: true,
        partial: false,
        item_count: 1,
        items: [{ id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Archived v1' }],
        feed: [],
      };
    },
  };
  const selected = ResourceRow.from({
    id: 'demo-s1', session_id: 'demo-s1', machine_id: 'demo-mac', manager: 'demo', title: 'Demo',
    state: 'idle', status: 'idle', agent: 'claude', capabilities: { read: true, send: true, rewind: true, edit_in_place: true },
  }, 'session');
  const model = {
    selected,
    profile: { manager: 'demo' },
    connected: true,
    demo: true,
    draft: '',
    draftRevision: 'r1',
    scope: () => 'demo:scope',
    target: () => 'target:demo-s1',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'demo:scope',
    repo: () => repo,
    operationBlocked: () => false,
  };
  const items = [
    { id: 'a0#0', seq: 1, role: 'assistant', kind: 'text', text: 'Intro' },
    {
      id: 'u2#0',
      seq: 2,
      role: 'user',
      kind: 'text',
      text: 'Current v2',
      branch_group: {
        group_id: 'bg-1',
        anchor_item_id: 'a0#0',
        current_index: 2,
        total: 2,
        versions: [
          { branch_id: 'br-1', version_index: 1, kind: 'edit', preview: 'Archived v1' },
          { version_index: 2, current: true, item_id: 'u2#0', preview: 'Current v2' },
        ],
      },
    },
  ];
  const rev = new SessionRevision();
  rev.open(model, selected, items, true, 'h1', []);
  assert.equal(rev.isCurrent(), true);
  assert.equal(rev.branchGroupFor('u2#0')?.total, 2);

  const lease = new ConversationRevisionLease(model, 1, 'demo:scope', 'target:demo-s1', 1, 'u2#0', rev.fingerprint('u2#0'), 'target:demo-s1');
  assert.equal(lease.owns(model, true, true, true, 1, 'demo:scope', 'target:demo-s1', 1, 'u2#0', 'target:demo-s1', true), true);

  assert.equal(await rev.selectBranch('bg-1', 'br-1'), false);
  assert.ok(rev.branchError);
  assert.equal(await rev.retrySelectedBranch(), true);
  assert.equal(rev.viewingHistory(), true);
  assert.equal(rev.branchGroupFor('u1#0')?.group_id, 'bg-1');
  assert.equal(rev.branchGroupFor('u1#0')?.total, 2);

  rev.returnToCurrentBranch();
  assert.equal(await rev.openArchivedItem('bg-1', 'br-1', 1, 2), true);
  assert.equal(rev.archivedNoticeCurrent, 1);
  assert.equal(rev.archivedNoticeTotal, 2);
  assert.equal(rev.branchGroupFor('u1#0')?.group_id, 'bg-1');
});

test('ClientModel addMentionContext dedupes, enforces 16-ref/64KB guards, removes refs, and Demo loadChat publishes transcriptMeta', async () => {
  const clientSrc = readFileSync(new URL('models/ClientModel.ets', etsRoot), 'utf8');
  const extractMethod = (name) => {
    const marker = clientSrc.includes('  private async ' + name + '(')
      ? '  private async ' + name + '('
      : clientSrc.includes('  async ' + name + '(')
        ? '  async ' + name + '('
        : clientSrc.includes('  private ' + name + '(')
          ? '  private ' + name + '('
          : '  ' + name + '(';
    const start = clientSrc.indexOf(marker);
    assert.ok(start >= 0, `missing ${name} in ClientModel.ets`);
    const body = clientSrc.indexOf('{', start);
    let depth = 1, quote = '', escape = false, i = body + 1;
    for (; i < clientSrc.length && depth; i++) {
      const c = clientSrc[i];
      if (quote) {
        if (escape) escape = false;
        else if (c === '\\') escape = true;
        else if (c === quote) quote = '';
      } else if (c === '"' || c === "'" || c === '`') {
        quote = c;
      } else if (c === '{') {
        depth++;
      } else if (c === '}') {
        depth--;
      }
    }
    assert.equal(depth, 0, `unbalanced ${name}`);
    return clientSrc.slice(start, i);
  };

  const { Wire } = await import('../entry/src/main/ets/models/Wire.ets');
  const { utf8Bytes } = await import('../entry/src/main/ets/core/TranscriptCache.ts');
  let uuid = 0;
  const util = { generateRandomUUID: () => 'rev-' + (++uuid) };
  const Harness = new Function(
    'Wire',
    'utf8Bytes',
    'util',
    'isDuplicateMentionContext',
    'return ' +
      stripTypeScriptTypes(
        'class ClientMentionHarness {\n' +
          [
            'draftContexts',
            'serializeDraftContexts',
            'hasSameMentionContext',
            'addMentionContext',
            'draftMentionContexts',
            'removeMentionContext',
          ]
            .map(extractMethod)
            .join('\n') +
          '\n}',
      ),
  )(Wire, utf8Bytes, util, isDuplicateMentionContext);

  let persisted = 0;
  const model = new Harness();
  Object.assign(model, {
    sourceContext: '',
    draftRevision: 'init',
    draftLoading: false,
    error: '',
    owns: () => true,
    scope: () => 'hub:1',
    target: () => 'target:1',
    canCompose: () => true,
    async persistDraft() { persisted++; },
  });

  const wsPayload = {
    kind: 'workspace',
    title: 'ReleaseDesk',
    url: '',
    machine: 'demo-mac',
    cwd: '/demo/ReleaseDesk',
    branch: 'main',
    text: 'Workspace: ReleaseDesk',
  };
  assert.equal(await model.addMentionContext(wsPayload), true);
  assert.equal(model.draftMentionContexts().length, 1);
  assert.equal(persisted, 1);

  // Dedupe returns true without double-persisting
  assert.equal(await model.addMentionContext({ ...wsPayload, cwd: '/demo/ReleaseDesk/' }), true);
  assert.equal(model.draftMentionContexts().length, 1);
  assert.equal(persisted, 1);

  // 16-ref guard
  for (let i = 0; i < 15; i++) {
    assert.equal(
      await model.addMentionContext({
        kind: 'context',
        title: `Session ${i}`,
        url: `persona://session/m1/s-${i}`,
        text: 'summary',
      }),
      true,
    );
  }
  assert.equal(model.draftMentionContexts().length, 16);
  assert.equal(
    await model.addMentionContext({
      kind: 'context',
      title: 'Session 17',
      url: 'persona://session/m1/s-17',
      text: 'summary',
    }),
    false,
  );
  assert.equal(model.draftMentionContexts().length, 16);

  // Remove single mention context ref
  const firstRef = model.draftMentionContexts()[0];
  model.removeMentionContext(firstRef);
  assert.equal(model.draftMentionContexts().length, 15);

  // 64KB UTF-8 guard
  model.sourceContext = '';
  assert.equal(
    await model.addMentionContext({
      kind: 'context',
      title: 'Huge',
      url: 'persona://session/m1/huge',
      text: '字'.repeat(23000),
    }),
    false,
  );

  // Verify Demo loadChat calls demoRepository.transcriptMeta(row) and passes history + tailBranches
  assert.match(clientSrc, /const meta = this\.demoRepository\.transcriptMeta\(row\);/);
  assert.match(clientSrc, /meta\.history,\s*meta\.tailBranches/);
});

test('UI files contain zero hardcoded hex literals and preserve all required Wave 24C selectors & wiring', () => {
  const files = [
    'components/MentionMenuOverlay.ets',
    'components/ContextUsageGauge.ets',
    'components/InPlaceEditBubble.ets',
    'components/BranchHistoryViews.ets',
    'components/PhoneSessionHeading.ets',
    'components/Conversation.ets',
    'components/ConversationMessageRow.ets',
    'components/ConversationStreamOverlay.ets',
    'models/ConversationMessages.ets',
  ];
  for (const rel of files) {
    const src = readFileSync(new URL(rel, etsRoot), 'utf8');
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} must have zero hex literals`);
  }

  const mentionOverlay = readFileSync(new URL('components/MentionMenuOverlay.ets', etsRoot), 'utf8');
  assert.match(mentionOverlay, /id\('mention\.menu'\)/);
  assert.match(mentionOverlay, /maxHeight:\s*264/);
  assert.match(mentionOverlay, /Tokens\.controlTouch/);

  const gauge = readFileSync(new URL('components/ContextUsageGauge.ets', etsRoot), 'utf8');
  assert.match(gauge, /export struct ContextUsagePill/);
  assert.match(gauge, /export struct ContextUsageDetailRow/);
  assert.match(gauge, /id\('chat\.context\.usage'\)/);
  assert.match(gauge, /id\('session\.info\.context'\)/);

  const editBubble = readFileSync(new URL('components/InPlaceEditBubble.ets', etsRoot), 'utf8');
  assert.match(editBubble, /Symbols\.edit/);
  assert.match(editBubble, /edit_message_placeholder/);
  assert.match(editBubble, /edit_images_kept/);
  assert.match(editBubble, /id\('chat\.inline_edit\.bubble'\)/);

  const branchViews = readFileSync(new URL('components/BranchHistoryViews.ets', etsRoot), 'utf8');
  assert.match(branchViews, /id\('chat\.branch\.retry'\)/);
  assert.match(branchViews, /export struct BranchHistorySheet/);

  const heading = readFileSync(new URL('components/PhoneSessionHeading.ets', etsRoot), 'utf8');
  assert.match(heading, /ContextUsageDetailRow\(/);

  const conv = readFileSync(new URL('components/Conversation.ets', etsRoot), 'utf8');
  assert.match(conv, /MentionMenuOverlay\(/);
  assert.match(conv, /ContextUsagePill\(/);
  assert.match(conv, /InPlaceEditBubble\(/);
  assert.match(conv, /HistoryBranchBanner\(/);
  const transcript = readFileSync(new URL('components/ConversationTranscriptList.ets', etsRoot), 'utf8');
  assert.doesNotMatch(conv + transcript, /this\.tailDisclosure!\.count/, 'RewoundTailRow must not force-unwrap nullable tailDisclosure during @ComponentV2 VSync teardown');
  assert.match(transcript, /count:\s*this\.tailDisclosure\?\.count\s*\?\?\s*0/);
  assert.doesNotMatch(conv + transcript, /this\.sessionIssue!\.label/, 'AgentEventLine identity must not force-unwrap nullable sessionIssue');
  assert.doesNotMatch(conv + transcript, /event:\s*this\.sessionIssue!/, 'AgentEventLine event param must provide fallback instead of force-unwrapping nullable sessionIssue');
  const overlay = readFileSync(new URL('components/ConversationStreamOverlay.ets', etsRoot), 'utf8');
  const messages = readFileSync(new URL('models/ConversationMessages.ets', etsRoot), 'utf8');
  assert.doesNotMatch(conv + overlay + messages, /this\.(?:messages\.)?sessionDiagnostics!\.(?:compactLabel|tier)/, 'Diagnostics pill must safely optional-chain nullable sessionDiagnostics');
  const convControllers = readFileSync(new URL('components/ConversationControllers.ets', etsRoot), 'utf8');
  assert.match(conv, /runConversationConfirmRewind\(/);
  assert.match(convControllers, /fontColor:\s*restore\s*===\s*'code_and_conversation'\s*\?\s*Colors\.danger\s*:\s*undefined/);
  assert.match(overlay, /id\('chat\.diagnostics\.context'\)/);
  assert.doesNotMatch(conv + overlay + messages, /tr\('untitled'\)/);

  const mentionModelSrc = readFileSync(new URL('models/MentionMenuModel.ets', etsRoot), 'utf8');
  assert.doesNotMatch(mentionModelSrc, /tr\('untitled'\)/);
  assert.match(mentionModelSrc, /tr\('agent_untitled'\)/);
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const strJson = JSON.parse(readFileSync(new URL(`${loc}/element/string.json`, resRoot), 'utf8'));
    assert.ok(strJson.string.some((e) => e.name === 'agent_untitled' && e.value.trim().length > 0), `${loc} missing agent_untitled`);
  }
});

test('chat_advanced.json across base, en_US, zh_CN, ja_JP has exact 27 keys, matching placeholders, and zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const placeholders = (val) => [...val.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort();

  const existingBase = new Set();
  for (const file of readdirSync(new URL('base/element/', resRoot))) {
    if (!file.endsWith('.json') || file === 'chat_advanced.json') continue;
    const parsed = JSON.parse(readFileSync(new URL(`base/element/${file}`, resRoot), 'utf8'));
    if (Array.isArray(parsed.string)) {
      for (const entry of parsed.string) existingBase.add(entry.name);
    }
  }

  let baseMap;
  for (const loc of locales) {
    const parsed = JSON.parse(readFileSync(new URL(`${loc}/element/chat_advanced.json`, resRoot), 'utf8'));
    assert.ok(Array.isArray(parsed.string));
    assert.equal(parsed.string.length, 27, `${loc} must have 27 keys`);
    const map = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${loc}:${entry.name} empty`);
      assert.equal(map.has(entry.name), false, `${loc} duplicate ${entry.name}`);
      assert.equal(existingBase.has(entry.name), false, `${loc}:${entry.name} collides with existing element json`);
      map.set(entry.name, entry.value);
    }
    if (!baseMap) {
      baseMap = map;
    } else {
      assert.deepEqual([...map.keys()].sort(), [...baseMap.keys()].sort(), `${loc} keys mismatch base`);
      for (const [key, val] of map.entries()) {
        assert.deepEqual(placeholders(val), placeholders(baseMap.get(key)), `${loc}:${key} placeholders mismatch`);
      }
    }
  }
});

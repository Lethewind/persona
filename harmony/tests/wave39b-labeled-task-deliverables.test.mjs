import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

import {
  CARD_DELIVERABLE_KINDS,
  cardDeliverableBadgeText,
  cardDeliverableItemKey,
  cardDeliverableKindMetadata,
  extractBriefRowDeliverables,
  extractDecisionRecordDeliverables,
  extractDelegateDeliverables,
  extractTaskAskDeliverables,
  extractTodoDetailDeliverables,
  formatCardDeliverableAccessibility,
  normalizeCardDeliverableLinks,
  parseCardDeliverableKind,
  sanitizeCardDeliverableUrl
} from '../entry/src/main/ets/core/CardLinks.ts';
import { parseTodoDecisionsResponse } from '../entry/src/main/ets/core/TodoDecisions.ts';
import { parseCoreTaskDetailResponse } from '../entry/src/main/ets/core/TasksKernel.ts';
import { buildVerifyDrawerContent } from '../entry/src/main/ets/core/VerifyDrawer.ts';

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);
const repoRoot = new URL('../../', testDir);

function readEts(relPath) {
  return readFileSync(new URL(relPath, etsRoot), 'utf8');
}

function loadLocaleStrings(locale) {
  const raw = readFileSync(new URL(`${locale}/element/wave39_deliverables.json`, resRoot), 'utf8');
  const parsed = JSON.parse(raw);
  const map = new Map();
  for (const item of parsed.string || []) {
    map.set(item.name, item.value);
  }
  return map;
}

test('CardLinks replays schema wire fixtures accurately', async () => {
  const fixtureRaw = readFileSync(new URL('spec/fixtures/card-links/cases.json', repoRoot), 'utf8');
  const fixture = JSON.parse(fixtureRaw);
  assert.ok(Array.isArray(fixture.cases) && fixture.cases.length >= 2);

  const wireSrc = readFileSync(new URL('models/CardLinksWire.ets', etsRoot), 'utf8');
  const strippedWire = stripTypeScriptTypes(wireSrc);
  const wireUrl = `data:text/javascript;base64,${Buffer.from(strippedWire).toString('base64')}`;
  const wireMod = await import(wireUrl);
  assert.deepEqual([...wireMod.TODO_CARD_LINK_KINDS], [...CARD_DELIVERABLE_KINDS]);
  assert.deepEqual(wireMod.parseTodoCardLinkKind('future_trace'), { unknown: 'future_trace' });

  for (const entry of fixture.cases) {
    const sample = entry.expected?.value;
    assert.ok(sample && typeof sample === 'object', `fixture ${entry.name} should define expected.value`);
    const parsed = normalizeCardDeliverableLinks([sample], []);
    assert.equal(parsed.length, 1, `fixture ${entry.name} should preserve safe link`);
    assert.equal(parsed[0].label, sample.label);
    assert.equal(parsed[0].url, sample.url);
    if (sample.kind) {
      assert.equal(parsed[0].knownKind, sample.kind);
      assert.equal(wireMod.parseTodoCardLinkKind(sample.kind), sample.kind);
    }
  }
});

test('CardLinks security: allows valid https, http, and routable persona URIs; blocks unsafe schemes, credentials, bad IPv6, unroutable persona URIs, and bare self-links', () => {
  const safeUrls = [
    'https://github.com/org/repo/pull/12',
    'http://127.0.0.1:18660/s/m1/child-1',
    'https://[2001:db8::1]:8443/dashboard',
    'HTTPS://Example.COM/Dashboard?tab=latency#top',
    'https://hub.example/todos/todo-42?tab=decisions',
    'https://hub.example/todos/todo-42#deliverable',
    'persona://session/m1/sess-9',
    'persona://task/todo-42',
    'persona://kb/docs/doc-1',
    'persona://kb/meetings/meeting-7',
    'persona://file/m1/%2Ftmp%2Freport.md',
    'persona://open?dest=inbox_history&focus=h-1',
    'persona://open?dest=todos',
    'persona://open/notifications/n-1'
  ];
  for (const url of safeUrls) {
    assert.ok(sanitizeCardDeliverableUrl(url, 'todo-42').length > 0, `expected safe URL: ${url}`);
  }

  const unsafeUrls = [
    '',
    '   ',
    'javascript:alert(1)',
    'JAVASCRIPT:alert(document.cookie)',
    'data:text/html,<script>alert(1)</script>',
    'file:///etc/passwd',
    'vbscript:msgbox(1)',
    'ftp://example.com/archive.zip',
    'https://user:secret@example.com/report',
    'https://admin@example.com/admin',
    'https:///missing-host/path',
    'https://[foo]/bar',
    'https://[evil.com]/bar',
    'https://evil.com\\@good.com/path',
    'https://example.com/report\nX-Test:1',
    'https://example.com/report\u0000null',
    'https://example.com/has space',
    'https:/single-slash.example.com',
    '/todos/todo-42',
    '//protocol-relative.example.com',
    'persona://user:pass@session/m1/s1',
    'persona:///leading-slash',
    'persona://unknown/target',
    'persona://session/only-one',
    'persona://session/m1/s1/extra',
    'persona://task/todo-42?tab=1',
    'persona://kb/notes/doc-1',
    'persona://file/report.md',
    'persona://file/m1/relative.md',
    'persona://kb/docs/../secrets',
    'persona://file/m1/%2Ftmp%2F..%2Fpasswd',
    'persona://open?dest=unknown_dest',
    'persona://open/unknown',
    'https://hub.example/todos/todo-42',
    'https://hub.example/todos/todo-42/'
  ];
  for (const bad of unsafeUrls) {
    assert.equal(sanitizeCardDeliverableUrl(bad, 'todo-42'), '', `expected rejected URL: ${bad}`);
  }
});

test('CardLinks legacy fallback, multi-link deduplication, and preserving labeled items', () => {
  // Structured + matching legacy deduplicates without dropping the labeled item
  const askWithDuplicateLegacy = extractTaskAskDeliverables({
    verdict: 'Ready',
    link: 'https://example.com/search',
    links: [
      { label: 'Search change', url: 'https://example.com/search', kind: 'diff' },
      { label: 'Preview build', url: 'https://example.com/preview', kind: 'preview' }
    ]
  }, 'todo-1');
  assert.equal(askWithDuplicateLegacy.length, 2);
  assert.equal(askWithDuplicateLegacy[0].label, 'Search change');
  assert.equal(askWithDuplicateLegacy[0].knownKind, 'diff');
  assert.equal(askWithDuplicateLegacy[1].label, 'Preview build');
  assert.equal(askWithDuplicateLegacy[1].knownKind, 'preview');

  // Replays Go TestCardLinksReuseVisualPolicy
  const reused = normalizeCardDeliverableLinks(
    [
      { label: ' Labeled ', url: 'https://example.com/new' },
      { label: 'Duplicate', url: 'https://example.com/new' },
      { label: 'Bad', url: 'javascript:alert(1)' }
    ],
    ['https://example.com/old']
  );
  assert.equal(reused.length, 2);
  assert.equal(reused[0].label, 'Labeled');
  assert.equal(reused[0].url, 'https://example.com/new');
  assert.equal(reused[1].label, 'example.com');
  assert.equal(reused[1].url, 'https://example.com/old');

  // Unlabeled entry followed by labeled entry with same normalized URL upgrades label/kind instead of losing label
  const upgraded = normalizeCardDeliverableLinks([
    { label: '', url: 'HTTPS://Example.COM/patch' },
    { label: 'API Patch', url: 'https://example.com/patch', kind: 'diff' }
  ]);
  assert.equal(upgraded.length, 1);
  assert.equal(upgraded[0].label, 'API Patch');
  assert.equal(upgraded[0].knownKind, 'diff');

  // Legacy-only ask retains host fallback
  const legacyOnly = extractTaskAskDeliverables({ link: 'https://github.com/org/repo/pull/12' }, 't1');
  assert.equal(legacyOnly.length, 1);
  assert.equal(legacyOnly[0].label, 'github.com');
  assert.equal(legacyOnly[0].url, 'https://github.com/org/repo/pull/12');

  // Empty inputs remain empty
  assert.deepEqual(normalizeCardDeliverableLinks([], []), []);
});

test('Stored brief extraction uses evidence_link / links and ignores todo destination row.link', () => {
  // Replays Apple TodoCardLinksTests.storedBriefLegacyDeliverableUsesEvidenceLinkNotTheTodoDestination
  const briefLegacy = extractBriefRowDeliverables({
    id: 'todo-1',
    title: 'Ship API change',
    link: '/todos/todo-1',
    evidence_link: 'https://example.com/diff'
  });
  assert.equal(briefLegacy.length, 1);
  assert.equal(briefLegacy[0].url, 'https://example.com/diff');
  assert.equal(briefLegacy[0].label, 'example.com');

  const briefAbsoluteTodoDest = extractBriefRowDeliverables({
    id: 'todo-1',
    title: 'Ship API change',
    link: 'https://hub.example/todos/other'
  });
  assert.equal(briefAbsoluteTodoDest.length, 0);

  const briefMultiple = extractBriefRowDeliverables({
    id: 'todo-2',
    link: '/todos/todo-2',
    evidence_link: 'https://example.com/client',
    links: [
      { label: 'Server Diff', url: 'https://example.com/server', kind: 'diff' },
      { label: 'Client Patch', url: 'https://example.com/client', kind: 'preview' },
      { label: 'Session', url: 'persona://session/m1/s1', kind: 'recording' }
    ]
  });
  assert.equal(briefMultiple.length, 3);
  assert.deepEqual(briefMultiple.map((x) => x.label), ['Server Diff', 'Client Patch', 'Session']);
  assert.deepEqual(briefMultiple.map((x) => x.knownKind), ['diff', 'preview', 'recording']);
});

test('Delegated and escalated interaction extraction handles nested delegate and top-level links cleanly', () => {
  const nested = extractDelegateDeliverables({
    id: 'ix-1',
    todo_id: 'todo-9',
    kind: 'question',
    delegate: {
      reason: 'Owner must approve multi-repo changes',
      links: [
        { label: 'Search Report', url: 'https://example.com/report', kind: 'report' },
        { label: 'Metrics', url: 'https://example.com/dash', kind: 'dashboard' },
        { label: 'Unsafe', url: 'javascript:evil()' }
      ],
      url: 'https://example.com/report'
    }
  });
  assert.equal(nested.length, 2);
  assert.equal(nested[0].label, 'Search Report');
  assert.equal(nested[0].knownKind, 'report');
  assert.equal(nested[1].label, 'Metrics');
  assert.equal(nested[1].knownKind, 'dashboard');

  const topLevel = extractDelegateDeliverables({
    links: [{ label: 'Direct Preview', url: 'https://preview.example/1', kind: 'preview' }],
    link: 'https://legacy.example/fallback'
  });
  assert.equal(topLevel.length, 2);
  assert.equal(topLevel[0].label, 'Direct Preview');
  assert.equal(topLevel[1].label, 'legacy.example');
});

test('Unknown kind is preserved as UnknownCardDeliverableKind and all known kinds map to badges & symbols', () => {
  assert.deepEqual([...CARD_DELIVERABLE_KINDS], ['preview', 'recording', 'report', 'dashboard', 'diff']);

  const enStrings = loadLocaleStrings('en_US');
  const tr = (key) => enStrings.get(key) ?? key;

  const unknownKind = parseCardDeliverableKind('timeline_trace');
  assert.deepEqual(unknownKind, { unknown: 'timeline_trace' });
  assert.deepEqual(parseCardDeliverableKind({ unknown: '3d_scene' }), { unknown: '3d_scene' });
  assert.equal(parseCardDeliverableKind('   '), undefined);

  const parsedWithUnknown = normalizeCardDeliverableLinks([
    { label: 'Trace', url: 'https://example.com/trace', kind: 'timeline_trace' },
    { label: 'Clip', url: 'https://example.com/clip', kind: 'recording' }
  ]);
  assert.equal(parsedWithUnknown.length, 2);
  assert.deepEqual(parsedWithUnknown[0].kind, { unknown: 'timeline_trace' });
  assert.equal(parsedWithUnknown[0].unknownKind, 'timeline_trace');
  assert.equal(parsedWithUnknown[0].knownKind, undefined);
  assert.equal(cardDeliverableBadgeText(parsedWithUnknown[0], tr), 'timeline_trace');
  assert.equal(cardDeliverableKindMetadata(parsedWithUnknown[0]).symbolName, 'link');
  assert.equal(formatCardDeliverableAccessibility(parsedWithUnknown[0], tr), 'timeline_trace: Trace, opens destination');

  const expectedSymbols = {
    preview: 'eye',
    recording: 'waveform',
    report: 'doc_plaintext',
    dashboard: 'square_grid_2x2',
    diff: 'arrow_left_arrow_right'
  };
  for (const kind of CARD_DELIVERABLE_KINDS) {
    const [item] = normalizeCardDeliverableLinks([{ label: 'Item', url: `https://example.com/${kind}`, kind }]);
    const meta = cardDeliverableKindMetadata(item);
    assert.equal(meta.isKnown, true);
    assert.equal(meta.symbolName, expectedSymbols[kind]);
    assert.ok(enStrings.has(meta.badgeKey), `missing localization key ${meta.badgeKey}`);
    const a11y = formatCardDeliverableAccessibility(item, tr);
    assert.ok(a11y.includes(tr(meta.badgeKey)) && a11y.includes('Item'));
  }

  assert.equal(cardDeliverableItemKey(parsedWithUnknown[0], 0).includes('https://example.com/trace'), true);
});

test('VerifyDrawer single-pass normalization preserves explicit labels over legacy host fallbacks and strips href self-links', () => {
  const drawerPrecedence = buildVerifyDrawerContent(
    {
      id: 'todo-drawer',
      title: 'Multi-repo review',
      link: '/todos/todo-drawer',
      evidence_link: 'https://example.com/report'
    },
    {
      id: 'todo-drawer',
      title: 'Multi-repo review',
      deliverables: [
        { label: 'Preview Shot', path: '/tmp/shot.png', kind: 'image' },
        { label: 'Repo A Report', href: 'https://example.com/report', kind: 'report' },
        { label: 'Self Link', href: 'https://hub.example/todos/todo-drawer', kind: 'link' },
        { label: 'Bad JS', href: 'javascript:alert(1)', kind: 'link' }
      ]
    }
  );
  assert.equal(drawerPrecedence.deliverables.length, 4);
  assert.equal(drawerPrecedence.deliverableLinks.length, 1);
  assert.equal(drawerPrecedence.deliverableLinks[0].label, 'Repo A Report');
  assert.equal(drawerPrecedence.deliverableLinks[0].url, 'https://example.com/report');
  assert.equal(drawerPrecedence.deliverableLinks[0].knownKind, 'report');
});

test('TodoDecisions, TodoDetail, CoreTasks, and VerifyDrawer integrate deliverable links with legacy & dedup parity', () => {
  const decisions = parseTodoDecisionsResponse({
    decisions: [
      {
        id: 'dec-1',
        todo_id: 'todo-1',
        question: 'Which API schema?',
        choice: 'v2 JSON',
        reason: 'Matches mobile clients',
        source: 'manual',
        created_at: '2026-12-06T08:00:00Z',
        links: [
          { label: 'Schema Diff', url: 'https://example.com/schema-diff', kind: 'diff' },
          { label: 'Bad', url: 'file:///etc/shadow' }
        ],
        url: 'https://example.com/schema-diff'
      },
      {
        id: 'dec-2',
        todo_id: 'todo-1',
        question: 'Fallback check?',
        choice: 'Yes',
        source: 'assistant',
        created_at: '2026-12-06T09:00:00Z',
        evidence_url: 'https://legacy.example/evidence'
      }
    ]
  });
  assert.equal(decisions.length, 2);
  assert.equal(decisions[0].links.length, 1);
  assert.equal(decisions[0].links[0].label, 'Schema Diff');
  assert.equal(decisions[0].links[0].knownKind, 'diff');
  assert.equal(decisions[1].links.length, 1);
  assert.equal(decisions[1].links[0].label, 'legacy.example');

  const detailLinks = extractTodoDetailDeliverables({
    id: 'todo-1',
    pr_url: 'https://example.com/pr/1',
    ask: {
      verdict: 'Ready',
      link: 'https://example.com/pr/1',
      links: [
        { label: 'Primary PR', url: 'https://example.com/pr/1', kind: 'diff' },
        { label: 'Deploy Preview', url: 'https://example.com/preview', kind: 'preview' }
      ]
    },
    delivery: {
      url: 'https://example.com/pr/1',
      links: [{ label: 'Live Telemetry', url: 'https://example.com/metrics', kind: 'dashboard' }]
    }
  });
  assert.equal(detailLinks.length, 3);
  assert.deepEqual(detailLinks.map((d) => d.label), ['Primary PR', 'Deploy Preview', 'Live Telemetry']);

  const kernelDetail = parseCoreTaskDetailResponse({
    task: {
      id: 'kt-1',
      manager: 'mgr-1',
      title: 'Multi-repo task',
      phase: 'needs_you',
      ask: {
        verdict: 'Review deliverables',
        links: [{ label: 'Core Patch', url: 'https://example.com/core', kind: 'diff' }],
        link: 'https://example.com/core'
      }
    },
    decisions: [
      {
        id: 'kd-1',
        todo_id: 'kt-1',
        question: 'Deploy target?',
        choice: 'canary',
        source: 'owner',
        created_at: '2026-12-06T10:00:00Z',
        links: [{ label: 'Canary Dashboard', url: 'https://example.com/canary', kind: 'dashboard' }]
      }
    ],
    links: [
      { id: 'kl-1', kind: 'report', role: 'delivery', label: 'QA Report', url: 'https://example.com/qa', delivery_state: 'ready' }
    ]
  });
  assert.ok(kernelDetail);
  assert.equal(kernelDetail.task.ask?.links?.length, 1);
  assert.equal(kernelDetail.task.ask?.links?.[0].label, 'Core Patch');
  assert.equal(kernelDetail.decisions[0].links?.length, 1);
  assert.equal(kernelDetail.decisions[0].links?.[0].label, 'Canary Dashboard');
  assert.equal(kernelDetail.deliverableLinks?.length, 2);

  const kernelDetailOnlyDeliverables = parseCoreTaskDetailResponse({
    task: {
      id: 'kt-only-deliv',
      manager: 'mac-mini',
      title: 'Deliverables only task',
      phase: 'done',
      ask: {
        links: [{ label: 'Ask Summary', url: 'https://example.com/ask-summary', kind: 'report' }]
      }
    },
    links: [
      { kind: 'diff', label: 'Unidentified Link', url: 'https://example.com/unidentified-diff' }
    ]
  });
  assert.ok(kernelDetailOnlyDeliverables);
  assert.equal(kernelDetailOnlyDeliverables.links.length, 0);
  assert.equal(kernelDetailOnlyDeliverables.gates.length, 0);
  assert.equal(kernelDetailOnlyDeliverables.criteriaCount, 0);
  assert.equal(kernelDetailOnlyDeliverables.roundsCount, 0);
  assert.deepEqual(
    kernelDetailOnlyDeliverables.deliverableLinks?.map((x) => `${x.label}:${x.knownKind}`),
    ['Ask Summary:report', 'Unidentified Link:diff']
  );

  const drawer = buildVerifyDrawerContent(
    {
      id: 'todo-drawer',
      title: 'Multi-repo review',
      link: '/todos/todo-drawer',
      evidence_link: 'https://example.com/a',
      links: [{ label: 'Repo A', url: 'https://example.com/a', kind: 'diff' }]
    },
    {
      id: 'todo-drawer',
      title: 'Multi-repo review',
      deliverables: [
        { label: 'Preview Shot', path: '/tmp/shot.png', kind: 'image' },
        { label: 'Inline Web Link', url: 'https://example.com/web-link', kind: 'link' },
        { label: 'Raw Screenshot', url: 'https://example.com/screen.png', kind: 'image' },
        { label: 'Log File', url: 'https://example.com/build.log', kind: 'file' },
        { label: 'Repo B Report', url: 'https://example.com/b', kind: 'report' },
        { label: 'Future Wire', url: 'https://example.com/future', kind: { unknown: 'telemetry' } }
      ]
    }
  );
  assert.equal(drawer.deliverables.length, 6);
  assert.equal(drawer.deliverableLinks.length, 6);
  assert.deepEqual(
    drawer.deliverableLinks.map((x) => [x.label, x.knownKind || '', x.unknownKind]),
    [
      ['Repo A', 'diff', ''],
      ['Inline Web Link', '', ''],
      ['Raw Screenshot', '', ''],
      ['Log File', '', ''],
      ['Repo B Report', 'report', ''],
      ['Future Wire', '', 'telemetry']
    ]
  );
});

test('4-locale wave39_deliverables.json strings match in keys and have zero collisions', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = locales.map((loc) => loadLocaleStrings(loc));
  const baseKeys = Array.from(maps[0].keys()).sort();
  assert.equal(baseKeys.length, 11);
  assert.equal(maps[0].has('todo_decision_links_label'), false, 'unused key must be removed');

  for (let i = 0; i < locales.length; i++) {
    const keys = Array.from(maps[i].keys()).sort();
    assert.deepEqual(keys, baseKeys, `${locales[i]} wave39_deliverables.json key mismatch`);
    for (const key of keys) {
      const val = maps[i].get(key);
      assert.equal(typeof val === 'string' && val.trim().length > 0, true, `${locales[i]}.${key} must be non-empty`);
    }
  }

  const baseDir = new URL('base/element/', resRoot);
  const seen = new Map();
  for (const fname of readdirSync(baseDir)) {
    if (!fname.endsWith('.json') || fname === 'color.json') continue;
    const obj = JSON.parse(readFileSync(new URL(fname, baseDir), 'utf8'));
    for (const item of obj.string || []) {
      assert.equal(seen.has(item.name), false, `Duplicate base string ${item.name} in ${fname} and ${seen.get(item.name)}`);
      seen.set(item.name, fname);
    }
  }
});

test('UI components wire CardLinksView and DelegateNotes across escalated permission, plan, question, VerifyDrawer, todos, and cross-manager routing', () => {
  const cardLinksViewSrc = readEts('components/CardLinksView.ets');
  assert.match(cardLinksViewSrc, /minWidth:\s*Tokens\.controlBar/);
  assert.match(cardLinksViewSrc, /minHeight:\s*Tokens\.controlBar/);
  assert.match(cardLinksViewSrc, /Flex\(\{/);
  assert.match(cardLinksViewSrc, /wrap:\s*FlexWrap\.Wrap/);
  assert.match(cardLinksViewSrc, /alignContent:\s*FlexAlign\.Center/);
  assert.match(cardLinksViewSrc, /\.accessibilityText\(/);
  assert.match(cardLinksViewSrc, /\bColors\./);
  assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(cardLinksViewSrc), false, 'CardLinksView.ets must not contain hex literals');
  assert.equal(/JSON\.stringify/.test(cardLinksViewSrc), false, 'CardLinksView.ets must not use JSON.stringify');

  const wiredFiles = [
    'components/AssistantBriefCard.ets',
    'components/VerifyDrawerSheet.ets',
    'components/DelegateViews.ets',
    'components/PhoneTodoDetailForm.ets',
    'components/TodoDecisionsSection.ets',
    'components/CoreTasksView.ets'
  ];
  for (const rel of wiredFiles) {
    const src = readEts(rel);
    assert.match(src, /CardLinksView\(/, `${rel} must render CardLinksView`);
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(src), false, `${rel} must not contain hex literals`);
  }

  const interactionFormSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(interactionFormSrc, /else if \(this\.request\.kind === 'plan'\)\s*\{\s*DelegateNotes\(/);
  assert.match(interactionFormSrc, /this\.permissionOutboundSection\(\)\s*DelegateNotes\(/);
  assert.match(interactionFormSrc, /else if \(this\.request\.kind==='plan'\)\s*\{\s*Column\(\{ space: 10 \}\)\s*\{\s*DelegateNotes\(/);
  assert.match(interactionFormSrc, /openDeliverableLink\(address:\s*string\)/);
  assert.match(interactionFormSrc, /openUrl\(\): void \{[\s\S]*?this\.openDeliverableLink\(address\);/);
  assert.match(interactionFormSrc, /MarkdownText\(\{ text: this\.taskPlanSource\(\), chatReply: true, onLink: \(address: string\) => this\.openDeliverableLink\(address\) \}\)/);

  const verifySheetSrc = readEts('components/VerifyDrawerSheet.ets');
  assert.match(verifySheetSrc, /sanitizeCardDeliverableUrl\(deliv\.target,\s*todoId\)/);
  assert.match(verifySheetSrc, /sanitizeCardDeliverableUrl\(deliv\.target,\s*Wire\.text\(this\.row,\s*'id'\)\)/);

  const phoneDetailSrc = readEts('components/PhoneTodoDetailForm.ets');
  assert.match(phoneDetailSrc, /this\.editor\.askVerdict \|\| this\.editor\.askSummary \|\| this\.editor\.askRecommend \? 'todo_conclusion_section_title'/);

  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  assert.match(coreTasksSrc, /\(dec\.links \|\| \[\]\)\.map/);
  assert.match(coreTasksSrc, /this\.hasTaskDeliverables\(d\) \|\| d\.criteriaCount > 0 \|\| d\.roundsCount > 0/);
  assert.match(coreTasksSrc, /d\.links\.length > 0 \|\| \(d\.deliverableLinks\?\.length \?\? 0\) > 0/);
  assert.match(coreTasksSrc, /this\.openTaskLink\(address,\s*d\.task\.manager\)/);

  const todoDecisionsSrc = readEts('components/TodoDecisionsSection.ets');
  assert.match(todoDecisionsSrc, /l\.knownKind \|\| l\.unknownKind/);

  const todoWorkspaceSrc = readEts('models/TodoWorkspace.ets');
  assert.equal(/rawDeliverableLinks/.test(todoWorkspaceSrc), false);

  const phoneBgActivitySrc = readEts('components/PhoneBackgroundActivity.ets');
  assert.match(phoneBgActivitySrc, /@Event onScopedLink\?: \(address: string, manager: string\) => void;/);
  assert.match(phoneBgActivitySrc, /TodoWorkspacePage\(\{[\s\S]*onScopedLink:/);

  const devicePageSrc = readEts('components/DevicePage.ets');
  assert.match(devicePageSrc, /@Event onScopedLink\?: \(address: string, manager: string\) => void;/);
  assert.match(devicePageSrc, /InteractionDecisionForm\(\{[\s\S]*onScopedLink:/);

  const indexSrc = readEts('pages/Index.ets');
  assert.match(readEts('models/ShellRoutes.ets'), /assistantCardResource\(address,\s*this\.model\.profile\.id,\s*manager \|\|/);
  assert.match(readEts('models/ShellRoutes.ets'), /this\.model\.pendingXiaoYiRoute = JSON\.stringify\(xiaoYiRoute\)/);
  assert.match(indexSrc, /onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\)\s*=>\s*this\.openReader\(address,\s*manager\)/);
  assert.match(readEts('components/ShellModalSheetsHost.ets'), /PhoneBackgroundActivity\(\{[\s\S]*onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\): void => this\.routes\.openReader\(address,\s*manager\)/);
  assert.match(indexSrc, /DevicePage\(\{[\s\S]*onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\)\s*=>\s*this\.openReader\(address,\s*manager\)/);
  assert.ok(indexSrc.split('\n').length < 7450, `Index.ets expected < 7450 lines, got ${indexSrc.split('\n').length}`);

  const convSrc = readEts('components/Conversation.ets');
  assert.ok(convSrc.split('\n').length < 7050, `Conversation.ets expected < 7050 lines, got ${convSrc.split('\n').length}`);
  const transcriptSrc = readEts('components/ConversationTranscriptList.ets');
  assert.match(convSrc, /onLink:\s*\(address: string\): void => this\.onLink\(address\),\s*forwardScopedLink:\s*\(address: string, manager: string\): void => this\.forwardScopedLink\(address, manager\)/);
  assert.match(transcriptSrc, /DelegatedCard\(\{[\s\S]*?onLink:\s*\(address:\s*string\): void\s*=>\s*this\.onLink\(address\),\s*onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\): void\s*=>\s*this\.forwardScopedLink\(address,\s*manager\)/);
  assert.match(readEts('components/ConversationDecisionDock.ets'), /AgentPendingCards\([\s\S]*onScopedLink: \(address: string, manager: string\): void => this\.onScopedLink\(address, manager\)/);
  assert.match(convSrc, /ConversationDecisionDock\([\s\S]*onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\): void\s*=>\s*this\.forwardScopedLink\(address,\s*manager\)/);
  assert.match(convSrc, /SideSessionPage\([\s\S]*onLink:\s*\(address:\s*string\)\s*=>\s*this\.onLink\(address\),\s*onScopedLink:\s*\(address:\s*string,\s*manager:\s*string\)\s*=>\s*this\.forwardScopedLink\(address,\s*manager\)/);

  const sideSessionsSrc = readEts('components/SideSessionsViews.ets');
  assert.match(sideSessionsSrc, /AgentPendingCards\([\s\S]*onLink:\s*\(address:\s*string\)\s*=>\s*this\.onLink\(address\)[\s\S]*onScopedLink:/);

  const delegateViewsSrc = readEts('components/DelegateViews.ets');
  assert.match(delegateViewsSrc, /DelegatedCard[\s\S]*openCardDeliverable\(address:\s*string\)/);

  assert.match(readEts('components/AssistantCards.ets'), /AssistantBriefCard\([^\n]*onLink:/);
  assert.match(readEts('components/AssistantDetailPage.ets'), /onScopedLink/);
  assert.match(readEts('components/AgentPendingCards.ets'), /onScopedLink/);
  assert.match(readEts('components/InteractionHistoryPage.ets'), /onScopedLink/);
  assert.match(readEts('components/TodoWorkspacePage.ets'), /PhoneTodoDetailForm\([\s\S]*onLink:/);
  assert.match(readEts('components/TodoWorkspacePage.ets'), /TodoDecisionsSection\([\s\S]*onLink:/);
  assert.match(readEts('components/TodoCalendarDayCard.ets'), /PhoneTodoDetailForm\([\s\S]*onLink:/);

  const coreSrc = readEts('core/CardLinks.ts');
  assert.equal(/\b(interface|type)\s+(TodoCardLink|TodoCardLinkKind|UnknownTodoCardLinkKind)\b/.test(coreSrc), false,
    'CardLinks.ts must not redeclare generated CardLinksWire types');
  assert.equal(existsSync(resolve(etsRoot.pathname, 'components/CardLinksView.ets')), true);
});

test('CardLinks security: blocks %25-assisted double-encoded traversal/separator bypasses and invalid TCP ports while allowing literal %25 names', () => {
  const bypasses = [
    'persona://file/m1/%2Ftmp%2F100%25%2F%252e%252e%2Fetc%2Fpasswd',
    'persona://file/m1/%2Ftmp%2F100%25%255c..%255cpasswd',
    'persona://file/m1/%2Ftmp%2F100%25%2500.md',
    'persona://task/100%25%252f..%252fsecret',
    'persona://kb/docs/100%25%252fhidden',
    'persona://session/m1/100%25%252fother',
    'https://example.com:0/report',
    'https://example.com:65536/report',
    'https://example.com:999999/report',
    'https://[2001:db8::1]:0/dashboard',
    'https://[2001:db8::1]:70000/dashboard'
  ];
  for (const bad of bypasses) {
    assert.equal(sanitizeCardDeliverableUrl(bad, 'todo-42'), '', `expected rejected URL: ${bad}`);
  }

  const validLiteralPercent = [
    'persona://file/m1/%2Ftmp%2Freport%25.md',
    'persona://file/m1/%2Ftmp%2Fsales-10%252026.md',
    'persona://task/rate-10%25',
    'https://example.com:1/ok',
    'https://example.com:65535/ok',
    'https://[2001:db8::1]:65535/ok'
  ];
  for (const ok of validLiteralPercent) {
    assert.equal(sanitizeCardDeliverableUrl(ok, 'todo-42'), ok, `expected allowed URL: ${ok}`);
  }
});

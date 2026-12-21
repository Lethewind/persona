import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import * as background from '../entry/src/main/ets/core/BackgroundActivity.ts';
import * as feed from '../entry/src/main/ets/core/FeedTailProtocol.ts';
import { isMeaningfulTime } from '../entry/src/main/ets/core/TimeRule.ts';
import { phoneWhenText } from '../entry/src/main/ets/core/PhoneDate.ts';
import { waitForRequest } from './support/test-resources.mjs';

registerHooks({ load(url, ctx, next) {
  if (!url.endsWith('.ets')) return next(url, ctx);
  const text = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
  return { source: stripTypeScriptTypes(text, { mode: 'transform' }), format: 'module', shortCircuit: true };
} });
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const strings = new Map();
const elements = new URL('../entry/src/main/resources/en_US/element/', import.meta.url);
for (const file of readdirSync(elements).filter(name => name.endsWith('.json'))) {
  for (const { name, value } of JSON.parse(readFileSync(new URL(file, elements))).string || []) strings.set(name, value);
}

// Keep the page lifecycle, network reads, row projection, disclosure and review text. Only native painting is replaced.
function auditPage(model, row) {
  const text = readFileSync(new URL('../entry/src/main/ets/components/PhoneBackgroundActivity.ets', import.meta.url), 'utf8');
  const plain = text.slice(text.indexOf('const VERDICT_LABELS')).replace(/^  (?:@Builder (\w+)|build)\([^\n]*\) \{[\s\S]*?^  \}$/gm,
    (builder, name) => name && /audit|review|^disclosure$|standaloneServerFold/i.test(name) ? builder : '')
    .replace(/@Monitor\([^\n]*\)/g, '').replace(/@(ComponentV2|Require|Param|Event|Local|Computed|Builder)\b\s*/g, '')
    .replace('export struct PhoneBackgroundActivity', 'class PhoneBackgroundActivity')
    .replace(/\bColumn\(([^\n]*)\) \{/g, 'Column($1, () => {').replace(/^(\s*)\}\.(\w+)/gm, '$1}).$2');
  const labels = [], disclosures = [], buttonClicks = [];
  const style = new Proxy({}, { get: () => () => style });
  // Chainable button stub: record the onClick handler so a retained builder can be exercised.
  const buttonProxy = new Proxy({}, {
    get(_target, prop) {
      if (prop === 'onClick') return handler => { buttonClicks.push(handler); return buttonProxy; };
      return () => buttonProxy;
    },
  });
  const bindings = { ...background, ...feed, conversationFeedPath: feed.buildConversationFeedPath, Wire, ResourceRow, reconcileBoundRows,
    isMeaningfulTime, phoneWhenText, nativeEnvironment: { reduceMotion: true }, Haptics: { tap() {} },
    Motion: { layout() {}, run(_context, _motion, update) { update(); } }, tr: key => strings.get(key) ?? key,
    Tokens: new Proxy({}, { get: () => () => 0 }), Colors: {}, HorizontalAlign: {}, TextAlign: {}, FontWeight: {},
    Column(_options, content) { content(); return style; }, Text(label) { labels.push(label); return style; },
    Button() { return buttonProxy; },
    ForEach(items, paint) { items.forEach(paint); }, Disclosure(props) { disclosures.push(props); }
  };
  const Page = new Function(...Object.keys(bindings), stripTypeScriptTypes(plain, { mode: 'transform' }) + '\nreturn PhoneBackgroundActivity;')(...Object.values(bindings));
  const page = Object.assign(new Page(), { model, row, getUIContext: () => undefined, buttonClicks, disclosures });
  page.card = id => {
    labels.length = disclosures.length = 0;
    const record = page.records.find(r => r.event?.value.id === id);
    assert.ok(record, 'visible feed record ' + id);
    page.auditRecord(record.event.value, record.at);
    return { text: labels.join('\n'), controls: [...disclosures] };
  };
  return page;
}

const manager = 'work/a', conversation = 'main/a';
const at = n => new Date(Date.UTC(2025, 6, 15, 12) + n).toISOString();
const notice = n => ({ id: 'event-' + n, conversation, at: at(n), kind: 'notice', body: { text: 'Notice ' + n } });
const ids = page => page.records.filter(r => r.event).map(r => r.event.value.id);
const roster = raw => ResourceRow.from(raw, 'manager');

function client(read, managers = [roster({ id: manager, feed_tail: true })], transcript = []) {
  const row = ResourceRow.from({ id: conversation, title: 'Main', machine: 'computer', manager }, 'conversation');
  const calls = [], readers = [];
  const repo = { todos: async () => [], async call(path, method = 'GET') {
    assert.equal(method, 'GET', 'an audit disclosure must not write');
    const url = new URL(path, 'https://hub.example');
    assert.equal(url.pathname, '/api/v1/assistant/conversations/' + encodeURIComponent(conversation) + '/feed');
    assert.equal(url.searchParams.get('manager'), manager);
    const query = url.searchParams; calls.push(query);
    return read(query, calls.length);
  } };
  const model = { connected: true, demo: false, language: 'en-US', managers, profile: { id: 'group', manager }, todos: [],
    generation: 2, scope: () => 'group/work', target: r => JSON.stringify([r.kind, r.machine, r.id]),
    mainActivityRow: () => row, connectionGeneration() { return this.generation; },
    owns(generation, scope) { return generation === this.generation && scope === this.scope(); },
    collaborationRolesEnabledFor: () => false,
    mainBackgroundToNotificationsFor: () => false,
    activePendingSignalsFor: () => ({}),
    pendingSignalsRev: 0,
    currentPlanAuthoritySeq: () => 0,
    refreshTodosSnapshot: async () => repo.todos(),
    recordFeedPlans: () => {},
    unseenMainBackgroundCount: () => 0,
    backgroundSeenRev: 0,
    markBackgroundActivitySeen: async () => false,
    repo: () => repo,
    readActivityTranscript(_row, publish) {
      readers.push(publish);
      return { open: async () => publish(transcript, false, true), close() {}, older: async () => {} };
    }
  };
  return { model, row, calls, readers };
}

// Mirror the two Hub timeline lanes over the SAME ordered rows. Cursors are opaque to the page.
function timeline(count, { overlap = false } = {}) {
  const events = Array.from({ length: count }, (_, i) => notice(i + 1)), cursors = new Map();
  function cursor(lane, boundary, limit) {
    const token = Buffer.from(JSON.stringify({ lane, boundary, limit })).toString('base64url');
    cursors.set(token, { lane, boundary, limit }); return token;
  }
  return query => {
    const tail = query.has('tail'), older = query.has('older_cursor');
    const lane = older || tail ? 'older_cursor' : 'cursor';
    const token = query.get(lane), previous = token ? cursors.get(token) : undefined;
    if (token) assert.equal(previous?.lane, lane, 'cursor returned in its original lane');
    if (tail || older) {
      assert.ok(!(tail && older));
      for (const forbidden of ['paginate', 'cursor', 'since', 'pending_cursor']) assert.equal(query.has(forbidden), false);
      const limit = tail ? Number(query.get('tail')) : previous.limit;
      assert.ok(Number.isInteger(limit) && limit > 0 && limit <= 500);
      const end = previous?.boundary ?? count, start = Math.max(0, end - limit);
      const items = events.slice(start, end);
      if (older && overlap) items.push({ ...events[end], body: { text: 'Stale overlap' } });
      return { items, older_cursor: start ? cursor(lane, start, limit) : '',
        ...(tail ? { pending_items: [], pending_cursor: '', watermark: at(count + 1) } : {}) };
    }
    assert.equal(query.get('paginate'), '1');
    const start = previous?.boundary ?? 0, end = Math.min(count, start + 500);
    return { items: events.slice(start, end), next_cursor: end < count ? cursor(lane, end, 500) : '' };
  };
}

test('501 real-order events open at the newest item in one negotiated read, then walk older pages without replacing overlaps', async () => {
  const c = client(timeline(501, { overlap: true }), [roster({ id: manager, capabilities: ['feed_tail'] })]);
  const page = auditPage(c.model, c.row);
  await page.load();
  assert.equal(page.error, ''); assert.equal(ids(page)[0], 'event-501');
  assert.equal(c.calls.length, 1); assert.ok(c.calls[0].has('tail'));
  assert.ok(page.cursor); const key = page.records[0].key;
  for (let i = 0; page.cursor && i < 501; i++) await page.older();
  assert.equal(page.error, ''); assert.equal(page.cursor, '');
  assert.deepEqual(ids(page), Array.from({ length: 501 }, (_, i) => 'event-' + (501 - i)));
  assert.equal(page.records[0].key, key); assert.ok(page.feed.every(event => event.body.text !== 'Stale overlap'));
  assert.ok(c.calls.slice(1).every(query => query.has('older_cursor')));
});

test('an unadvertised owner stays on bounded forward pagination even if another owner supports tail', async () => {
  const managers = [roster({ id: 'other', feed_tail: true }), roster({ id: manager, feed_tail: 'true' })];
  const c = client(timeline(2501), managers), page = auditPage(c.model, c.row);
  await page.load();
  assert.equal(page.error, ''); assert.ok(ids(page).includes('event-501'));
  assert.ok(page.cursor); assert.ok(c.calls.length < 5, 'do not chase a long forward feed on open');
  const before = c.calls.length, token = page.cursor;
  await page.older(); assert.equal(c.calls.length, before + 1);
  assert.equal(c.calls.at(-1).get('cursor'), token);
  assert.ok(c.calls.every(query => query.get('paginate') === '1' && !query.has('tail') && !query.has('older_cursor')));
});

test('a manager rolling back after advertisement cannot turn ordinary plans or a watermark into a tail continuation', async () => {
  const forward = timeline(2501);
  const c = client(query => query.has('tail') ? { items: [], plans: { p: { id: 'p' } }, watermark: at(600) } : forward(query));
  const page = auditPage(c.model, c.row);
  await page.load(); assert.equal(page.error, ''); assert.ok(c.calls[0].has('tail')); assert.ok(page.cursor);
  assert.ok(ids(page).includes('event-501'));
  const next = page.cursor; await page.older();
  assert.equal(c.calls.at(-1).get('cursor'), next);
  assert.ok(c.calls.slice(1).every(query => query.get('paginate') === '1'));
});

test('repeated historical cursors stop and a new load may use the same opaque cursors again', async () => {
  const c = client(query => {
    const boundary = query.get('older_cursor');
    return { items: [notice(boundary === 'B' ? 1 : boundary === 'A' ? 2 : 3)],
      older_cursor: boundary === 'A' ? 'B' : 'A', ...(boundary ? {} : { pending_items: [], watermark: at(5) }) };
  });
  const page = auditPage(c.model, c.row);
  for (let visit = 0; visit < 2; visit++) {
    await page.load(); assert.equal(page.cursor, 'A');
    await page.older(); assert.equal(page.cursor, 'B');
    await page.older(); assert.equal(page.cursor, '');
    const before = c.calls.length; await page.older(); assert.equal(c.calls.length, before);
    assert.deepEqual(ids(page), ['event-3', 'event-2', 'event-1']);
  }
});

test('a refresh retires the previous older read and transcript callback, even with the same manager and conversation', async () => {
  const started = Promise.withResolvers(), response = Promise.withResolvers(); let initial = 0;
  const c = client(query => {
    if (query.has('older_cursor')) { started.resolve(); return response.promise; }
    return { items: [notice(++initial)], older_cursor: 'history-' + initial, pending_items: [], watermark: at(4) };
  });
  const page = auditPage(c.model, c.row); await page.load();
  const earlier = page.older(); await waitForRequest(started.promise, earlier);
  await page.load(); const [retired] = c.readers; retired([], true, true);
  response.resolve({ items: [notice(404)], older_cursor: 'stale-token' }); await earlier;
  assert.deepEqual(ids(page), ['event-2']); assert.equal(page.cursor, 'history-2');
  assert.equal(page.more, false); assert.equal(page.busy, false); assert.equal(page.error, '');
});

test('a delayed first read cannot publish to a retired generation or a replacement model with identical identifiers', async () => {
  for (const replace of [false, true]) {
    const started = Promise.withResolvers(), response = Promise.withResolvers();
    const c = client(() => { started.resolve(); return response.promise; }), page = auditPage(c.model, c.row);
    const loading = page.load(); await waitForRequest(started.promise, loading);
    if (replace) page.model = client(() => assert.fail('unexpected request on replacement')).model;
    else c.model.generation++;
    c.readers[0]([], true, true);
    response.resolve({ items: [notice(1)], older_cursor: 'foreign', pending_items: [] }); await loading;
    assert.deepEqual(ids(page), [], 'late response: ' + (replace ? 'replacement model' : 'retired generation'));
    assert.equal(page.more, false); assert.equal(page.cursor, '');
  }
});

test('a user-routed event belongs to the half-open silent round at the exact wire nanosecond', async () => {
  const stamp = n => '2025-07-15T12:00:00.123' + String(n).padStart(6, '0') + 'Z';
  const transcript = [
    { id: 'silent', seq: 1, kind: 'text', role: 'user', injected: { state: 'supervise', level: 'triage' }, ts: stamp(2) },
    { id: 'finish', seq: 2, kind: 'tool_use', role: 'assistant', tool_name: 'supervision_finish', tool_use_id: 'call', ts: stamp(3) },
    { id: 'receipt', seq: 3, kind: 'tool_result', role: 'user', tool_use_id: 'call', text: '{"visibility":"silent"}', ts: stamp(4) },
    { id: 'owner', seq: 4, kind: 'text', role: 'user', client_msg_id: 'mine', ts: stamp(8) }
  ];
  const routed = (id, nanos, from = 'user') => ({ id, conversation, kind: 'routed', ref: 'task', at: stamp(nanos), body: { from, text: id } });
  const items = [routed('before', 1), routed('at-start', 2), routed('middle', 5), routed('at-end', 8), routed('after', 9), routed('assistant', 10, 'assistant')];
  items[2].at = '2025-07-15T13:00:00.123000005+01:00';
  const c = client(() => ({ items, older_cursor: '', pending_items: [] }), undefined, transcript);
  const page = auditPage(c.model, c.row); await page.load();
  assert.equal(page.error, ''); assert.equal(page.rounds.length, 1);
  assert.deepEqual(ids(page), ['assistant', 'middle', 'at-start']);
});

test('background review outcomes and their read-only disclosures come from each immutable feed receipt without a transcript', async () => {
  const review = (id, verdict, round, note, met, evidence) => ({ id, kind: 'review', conversation, ref: 'same-task', at: at(round),
    body: { by: 'background', title: 'Delivery', verdict, round, note, checks: [{ criterion: 'Restore tested', met, evidence }] } });
  const items = [review('first', 'rework', 1, 'Repeat the restore.', false, 'Archive was incomplete.'),
    review('second', 'accepted', 2, 'Restore verified.', true, 'Archive matched.')];
  const c = client(() => ({ items, older_cursor: '', pending_items: [] })), page = auditPage(c.model, c.row);
  await page.load(); assert.equal(page.error, ''); assert.equal(page.rounds.length, 0);
  const readCount = c.calls.length;
  for (const [id, verdict, round, note, check, evidence] of [
    ['first', /rework|changes requested/i, '1', 'Repeat the restore.', 'Not met', 'Archive was incomplete.'],
    ['second', /accepted/i, '2', 'Restore verified.', 'Met', 'Archive matched.']
  ]) {
    const card = page.card(id);
    assert.match(card.text, verdict); assert.match(card.text, /Delivery/); assert.ok(!card.text.includes(evidence));
    assert.equal(card.controls.length, 1); assert.equal(card.controls[0].open, false);
    card.controls[0].onToggle(); const detail = page.card(id);
    assert.equal(detail.controls[0].open, true);
    for (const field of [round, note, 'Restore tested', check, evidence]) assert.ok(detail.text.includes(field), field);
    assert.ok(!page.card(id === 'first' ? 'second' : 'first').text.includes(evidence));
    detail.controls[0].onToggle(); assert.ok(!page.card(id).text.includes(evidence));
  }
  assert.equal(c.calls.length, readCount, 'opening a historical review makes no request');
});

// --- Phase 4C (#35466 / #28869): heterogeneous unified summary + lazy background fold ---

function phase4cTranscript() {
  return [
    { id: 'u1', seq: 1, ts: at(1), kind: 'text', role: 'user', text: 'run the patrol' },
    { id: 'bg1', seq: 2, ts: at(2), kind: 'text', role: 'user', source: { kind: 'patrol', title: 'Patrol' }, injected: {} },
    { id: 'tu1', seq: 3, ts: at(3), kind: 'tool_use', role: 'assistant', tool_name: 'mcp__persona__schedule_run_quiet', tool_use_id: 'tu1', tool_input: {} },
    { id: 'r1', seq: 4, ts: at(4), kind: 'tool_result', role: 'tool', tool_use_id: 'tu1', is_error: false, text: JSON.stringify({ quiet: true }) },
    { id: 'bf1', seq: 5, ts: at(5), kind: 'fold', role: 'assistant', fold: { id: 'bf1', kind: 'fold', scope: 'background', rounds: 2, categories: [{ kind: 'notice', count: 2 }] } },
    { id: 'u2', seq: 6, ts: at(6), kind: 'text', role: 'user', text: 'thanks' }
  ];
}

test('Phase 4C: the audit sheet projects heterogeneous rounds into one unified summary', async () => {
  const c = client(() => ({ items: [] }), undefined, phase4cTranscript());
  const page = auditPage(c.model, c.row);
  await page.load();
  assert.ok(page.unifiedSummary, 'unified summary is projected from the loaded tail');
  assert.equal(page.unifiedSummary.total, 3, 'patrol round (1) + server background rounds (2)');
  assert.equal(page.unifiedSummary.groupCount, 1);
  assert.deepEqual(page.unifiedSummary.categories.map(x => x.kind), ['patrol', 'notice']);
  assert.equal(page.unifiedSummary.categories.find(x => x.kind === 'patrol').count, 1);
  assert.equal(page.unifiedSummary.categories.find(x => x.kind === 'notice').count, 2);
  assert.match(page.unifiedSummaryLabel(), /3 background activities/);
  assert.equal(strings.get('bg_cat_patrol'), 'Patrol check');
  assert.equal(strings.get('bg_unified_summary'), '{count} background activities');
});

test('Phase 4C: a server background fold clicks through the session-cached lazy loader', async () => {
  const fold = phase4cTranscript().find(i => i.id === 'bf1');
  const c = client(() => ({ items: [] }), undefined, [fold]);
  const page = auditPage(c.model, c.row);
  await page.load();
  let calls = 0;
  page.transcript = {
    expandBackgroundFold: async (id) => { calls++; assert.equal(id, 'bf1'); return { items: [{ id: 'detail1', seq: 7, kind: 'text', role: 'assistant', text: 'expanded detail' }], more: false }; }
  };
  await page.expandBackgroundFold(fold);
  assert.equal(calls, 1);
  assert.equal(page.backgroundExpansionItems('bf1').length, 1);
  assert.equal(page.backgroundExpansionItems('bf1')[0].id, 'detail1');
  // changeFold routes a background fold to the new loader (not the legacy unfold path).
  let unfolded = 0;
  page.transcript = { expandBackgroundFold: async () => ({ items: [], more: false }), unfold: async () => { unfolded++; } };
  page.changeFold(fold);
  await Promise.resolve(); await Promise.resolve();
  assert.equal(unfolded, 0, 'background folds must not use the legacy unfold range path');
  // Ordinary work folds keep the legacy unfold path.
  const work = { id: 'wf1', seq: 9, kind: 'fold', role: 'assistant', fold: { id: 'wf1', kind: 'fold' } };
  page.changeFold(work);
  await Promise.resolve(); await Promise.resolve();
  assert.equal(unfolded, 1);
});

// A server background fold that replaces every loose round between two real owner messages is
// parked in splitBackgroundRounds' timeline and otherwise has no activity row.
function standaloneServerFoldTranscript() {
  return [
    { id: 'u1', seq: 1, ts: at(1), kind: 'text', role: 'user', client_msg_id: 'owner-1', text: 'first question' },
    { id: 'bf-only', seq: 2, ts: at(2), kind: 'fold', role: 'assistant',
      fold: { id: 'bf-only', kind: 'fold', scope: 'background', through_seq: 2, through_id: 'bf-only', rounds: 4,
        categories: [{ kind: 'patrol', count: 4 }] } },
    { id: 'u2', seq: 3, ts: at(3), kind: 'text', role: 'user', client_msg_id: 'owner-2', text: 'second question' }
  ];
}

test('Phase 4C fix: a standalone server fold renders a clickable lazy-expand entry', async () => {
  const transcript = standaloneServerFoldTranscript();
  const c = client(() => ({ items: [] }), undefined, transcript);
  const page = auditPage(c.model, c.row);
  await page.load();
  assert.equal(page.standaloneServerFolds.length, 1, 'the stranded fold is projected as standalone');
  assert.equal(page.standaloneServerFolds[0].id, 'bf-only');
  // Invoke the retained builder: it must paint exactly one governed Disclosure entry for the fold,
  // carrying the stable fold identity used by the in-round expand button.
  page.disclosures.length = 0;
  page.standaloneServerFoldRows();
  assert.equal(page.disclosures.length, 1, 'one clickable lazy-expand entry is rendered');
  const entry = page.disclosures[0];
  assert.equal(entry.viewId, 'activity.fold.bf-only');
  assert.equal(typeof entry.onToggle, 'function');
  let calls = 0;
  page.transcript = {
    expandBackgroundFold: async (id) => {
      calls++; assert.equal(id, 'bf-only');
      return { items: [{ id: 'detail-1', seq: 20, kind: 'text', role: 'assistant', text: 'expanded detail' }], more: false };
    }
  };
  entry.onToggle();
  await Promise.resolve(); await Promise.resolve();
  assert.equal(calls, 1, 'the entry routes through the on-demand background fold loader');
  assert.deepEqual(page.backgroundExpansionItems('bf-only').map(i => i.id), ['detail-1']);
  // The controlled Disclosure reports open once the lazy items are present.
  page.disclosures.length = 0;
  page.standaloneServerFoldRows();
  assert.equal(page.disclosures[0].open, true, 'the entry reflects the loaded expansion state');
});

test('Phase 4C fix: a history-generation replacement clears stale background expansions', async () => {
  const transcript = standaloneServerFoldTranscript();
  const c = client(() => ({ items: [] }), undefined, transcript);
  const page = auditPage(c.model, c.row);
  await page.load();
  page.backgroundExpansions.set('bf-only', [{ id: 'old-detail', seq: 2 }]);
  assert.equal(page.backgroundExpansions.size, 1);
  // The model replaces the transcript file in place and bumps its history epoch.
  page.transcript.historyGeneration = 1;
  c.readers[0](transcript, false, true);
  assert.equal(page.backgroundExpansions.size, 0, 'expansions from the old history are invalidated');
  // A later publish on the same generation keeps the new expansions.
  page.backgroundExpansions.set('bf-only', [{ id: 'new-detail', seq: 2 }]);
  c.readers[0](transcript, false, true);
  assert.equal(page.backgroundExpansions.size, 1);
  // A second replacement clears again even with identical fold ids.
  page.transcript.historyGeneration = 2;
  c.readers[0](transcript, false, true);
  assert.equal(page.backgroundExpansions.size, 0);
});

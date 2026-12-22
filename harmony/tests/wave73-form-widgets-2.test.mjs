import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

const formMock = {
  store: new Map(),
  updated: []
};
globalThis.__wave73FormMock = formMock;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AbilityKit') return { url: 'w73:ability', shortCircuit: true };
    if (specifier === '@kit.FormKit') return { url: 'w73:form', shortCircuit: true };
    if (specifier === '../formability/PersonaFormAbility') return { url: 'w73:formability', shortCircuit: true };
    if (specifier === './WidgetSharedStore') return { url: 'w73:store', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(fileURLToPath(candidate))) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    if (
      context.parentURL?.startsWith('file://') &&
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.(ts|mts|cts|ets|js|mjs|cjs|json)$/.test(specifier)
    ) {
      const candidate = new URL(`${specifier}.ts`, context.parentURL);
      if (existsSync(fileURLToPath(candidate))) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w73:ability') return { format: 'module', shortCircuit: true, source: 'export const common = {};' };
    if (url === 'w73:form') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const m = globalThis.__wave73FormMock;
          export const formBindingData = { createFormBindingData: (o) => ({ data: o }) };
          export const formProvider = { async updateForm(id, b) { m.updated.push({ id, b }); } };
        `
      };
    }
    if (url === 'w73:formability') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const WIDGET_FORM_DIMS_KEY = 'form_dims';
          export const WIDGET_FORM_IDS_KEY = 'form_ids';
          export const WIDGET_PREFS_NAME = 'persona_widget_store';
          export const WIDGET_SNAPSHOT_KEY = 'snapshot';
        `
      };
    }
    if (url === 'w73:store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const m = globalThis.__wave73FormMock;
          export const widgetSharedStore = {
            async get(_c, k) { return m.store.get(k) || ''; },
            async getMany(_c, ks) { const o = {}; for (const k of ks) o[k] = m.store.get(k) || ''; return o; },
            async update(_c, ks, fn) {
              const cur = {}; for (const k of ks) cur[k] = m.store.get(k) || '';
              const res = fn(cur);
              for (const [k, v] of Object.entries(res.writes || {})) m.store.set(k, v);
              return res.result;
            }
          };
        `
      };
    }
    if (url.endsWith('.ets')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw) };
    }
    return next(url, context);
  }
});

const {
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  applyOptimisticTodoToggle,
  buildWidgetCardsSnapshot,
  defaultWidgetCardsSnapshot,
  extractSafeWidgetProvider,
  formatWidgetMeetingCountdown,
  parseWidgetCardsSnapshot,
  reconcileWidgetMeetingAtTime,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject,
  updateWidgetCardsBackgroundMeta
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const { buildWidgetSnapshot, defaultWidgetSnapshot } = await import('../entry/src/main/ets/core/WidgetSnapshot.ts');
const { encodeHomeShortcutRoute, parseHomeLaunchWant } = await import('../entry/src/main/ets/core/HomeShortcuts.ts');
const { buildWidgetCardsSnapshotFromModel, syncWidgetSnapshot } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');

const BASE = new URL('../entry/src/main/', import.meta.url);
const readText = (rel) => readFileSync(new URL(rel, BASE), 'utf8');
const readJson = (rel) => JSON.parse(readText(rel));

test('Wave 73: Swarm pulse projection, uncapped active count, single vs multi-swarm deep-link fencing', () => {
  const now = 1_700_000_000_000;
  const single = buildWidgetCardsSnapshot({
    profileId: 'hub-a',
    managerId: 'mgr-a',
    swarms: [
      { machine: 'mac-studio', session: 's-1', swarmId: 'sw-1', title: 'Release Squad', active: true, workingCount: 2, waitingCount: 1, totalCount: 4, doneThreads: 3, totalThreads: 6 },
      { machine: 'mac-mini', session: 's-2', swarmId: 'sw-2', title: 'Idle Squad', active: false, workingCount: 0, waitingCount: 0, totalCount: 2, doneThreads: 2, totalThreads: 2 }
    ],
    nowMs: now
  });
  assert.equal(single.swarmActiveCount, 1);
  assert.equal(single.swarmWorkingCount, 2);
  assert.equal(single.swarmWaitingCount, 1);
  assert.equal(single.swarmTotalCount, 4);
  assert.equal(single.swarmProgress, 50);
  assert.equal(single.swarmTitle, 'Release Squad');
  assert.equal(single.swarmMachine, 'mac-studio');
  assert.equal(single.swarmSession, 's-1');

  const multi = buildWidgetCardsSnapshot({
    profileId: 'hub-a',
    managerId: 'mgr-a',
    swarms: [
      { machine: 'mac-1', session: 's-1', swarmId: 'sw-1', title: 'Squad 1', active: true, workingCount: 1, waitingCount: 0, totalCount: 2, doneThreads: 1, totalThreads: 4 },
      { machine: 'mac-2', session: 's-2', swarmId: 'sw-2', title: 'Squad 2', active: true, workingCount: 2, waitingCount: 1, totalCount: 3, doneThreads: 2, totalThreads: 4 }
    ],
    nowMs: now
  });
  assert.equal(multi.swarmActiveCount, 2);
  assert.equal(multi.swarmWorkingCount, 3);
  assert.equal(multi.swarmWaitingCount, 1);
  assert.equal(multi.swarmTotalCount, 5);
  assert.equal(multi.swarmProgress, 38);
  assert.equal(multi.swarmMachine, '', 'multi-swarm must clear single session route');
  assert.equal(multi.swarmSession, '', 'multi-swarm must clear single session route');

  // Sensitive Swarm title redacted cleanly (incl. whitespace/punctuation quoted values)
  for (const title of [
    '{"access_token":"secretValue123"}',
    'password=" secretValue123"',
    'token=",secretValue123"',
    "secret='}secretValue123'"
  ]) {
    const redactedSwarm = buildWidgetCardsSnapshot({
      swarms: [
        { machine: 'mac-1', session: 's-1', swarmId: 'sw-sec', title, active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 1 }
      ],
      nowMs: now
    });
    assert.equal(redactedSwarm.swarmTitle, '');
    assert.doesNotMatch(serializeWidgetCardsSnapshot(redactedSwarm), /secretValue123/);
    assert.doesNotMatch(JSON.stringify(toCardFormBindingObject('PersonaWidgetCard', redactedSwarm, '4*4', now)), /secretValue123/);
  }

  // Progress never fabricates 1% or 50%
  const zeroProg = buildWidgetCardsSnapshot({
    swarms: [{ machine: 'm', session: 's', swarmId: 'z', title: 'Zero', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 10 }],
    nowMs: now
  });
  assert.equal(zeroProg.swarmProgress, 0);
  const waitOnly = buildWidgetCardsSnapshot({
    swarms: [{ machine: 'm', session: 's', swarmId: 'w', title: 'Wait', active: true, workingCount: 0, waitingCount: 2, totalCount: 2, doneThreads: 0, totalThreads: 0 }],
    nowMs: now
  });
  assert.equal(waitOnly.swarmProgress, 0);
  const overDone = buildWidgetCardsSnapshot({
    swarms: [{ machine: 'm', session: 's', swarmId: 'o', title: 'Over', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 9, totalThreads: 5 }],
    nowMs: now
  });
  assert.equal(overDone.swarmProgress, 100);
});

test('Wave 73: Next Meeting selection, fail-closed privacy, conflicting duplicate IDs, provider allowlist & countdown', () => {
  const now = 1_700_000_000_000;
  assert.equal(extractSafeWidgetProvider('https://zoom.us/j/12345?pwd=secret'), 'Zoom');
  assert.equal(extractSafeWidgetProvider('https://teams.microsoft.com/l/meetup-join/abc'), 'Teams');
  assert.equal(extractSafeWidgetProvider('https://meet.google.com/abc-defg-hij'), 'Google Meet');
  assert.equal(extractSafeWidgetProvider('https://vc.feishu.cn/j/123'), 'Feishu');
  assert.equal(extractSafeWidgetProvider('Room 301, 123 Main St'), '');

  // Priority: live > starting_soon > upcoming, ignoring all-day & malformed ends
  const liveSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'allday', title: 'Holiday', provider: 'Zoom', startMs: now - 1000, endMs: now + 86_400_000, allDay: true, autoJoinEnabled: false, isPrivate: false },
      { id: 'badend', title: 'Inverted', provider: 'Zoom', startMs: now - 1000, endMs: now - 5000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'soon-1', title: 'Design Sync', provider: 'https://zoom.us/j/999?pwd=hide', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false },
      { id: 'live-1', title: 'Standup', provider: 'https://meet.google.com/xyz', startMs: now - 120_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: true, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(liveSnap.nextMeetingId, 'live-1');
  assert.equal(liveSnap.nextMeetingPhase, 'live');
  assert.equal(liveSnap.nextMeetingTitle, 'Standup');
  assert.equal(liveSnap.nextMeetingProvider, 'Google Meet');
  assert.equal(liveSnap.nextMeetingAutoJoin, true);
  assert.equal(liveSnap.nextMeetingRedacted, false);
  assert.equal(formatWidgetMeetingCountdown('live', now - 120_000, now + 1_800_000, now), 'LIVE');

  // Missing isPrivate fails closed; private entry redacts title & provider
  const privSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-miss', title: 'Confidential Board', provider: 'https://zoom.us/j/1', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false }
    ],
    nowMs: now
  });
  assert.equal(privSnap.nextMeetingPhase, 'starting_soon');
  assert.equal(privSnap.nextMeetingRedacted, true);
  assert.equal(privSnap.nextMeetingTitle, '');
  assert.equal(privSnap.nextMeetingProvider, '');
  assert.doesNotMatch(JSON.stringify(privSnap), /Confidential Board|Zoom/);

  // Sensitive title redacts BOTH title and provider (incl. whitespace/punctuation quoted values)
  for (const title of [
    '{"password":"exampleValue123"}',
    'password=" exampleValue123"',
    'token=",exampleValue123"',
    '{"password":" exampleValue123"}'
  ]) {
    const secSnap = buildWidgetCardsSnapshot({
      meetings: [
        { id: 'm-sec', title, provider: 'Zoom', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
      ],
      nowMs: now
    });
    assert.equal(secSnap.nextMeetingRedacted, true);
    assert.equal(secSnap.nextMeetingTitle, '');
    assert.equal(secSnap.nextMeetingProvider, '');
    assert.doesNotMatch(serializeWidgetCardsSnapshot(secSnap), /exampleValue123|Zoom/);
    assert.doesNotMatch(JSON.stringify(toCardFormBindingObject('TodosInteractiveWidget', secSnap, '2*4', now)), /exampleValue123|Zoom/);
    const legacySec = buildWidgetSnapshot({ topTitle: title, updatedAt: now });
    assert.doesNotMatch(JSON.stringify(legacySec), /exampleValue123/);
  }

  // Conflicting duplicate meeting IDs fail closed regardless of ordering (incl. canonicalized whitespace & rejected IDs)
  const pubEntry = { id: 'm-dup', title: 'DupSecret', provider: 'Zoom', startMs: now + 120_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false };
  const privEntry = { id: ' m-dup ', title: 'DupSecret', provider: 'Zoom', startMs: now + 180_000, endMs: now + 2_400_000, allDay: false, autoJoinEnabled: false, isPrivate: true };
  for (const order of [[pubEntry, privEntry], [privEntry, pubEntry]]) {
    const dup = buildWidgetCardsSnapshot({ meetings: order, nowMs: now });
    assert.equal(dup.nextMeetingRedacted, true);
    assert.equal(dup.nextMeetingTitle, '');
    assert.equal(dup.nextMeetingProvider, '');
  }
  const rejPub = { id: 'token=exampleValue123', title: 'Confidential Deal', provider: 'Zoom', startMs: now + 60_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false };
  const rejPriv = { id: 'token=exampleValue123', title: 'Confidential Deal', provider: 'Zoom', startMs: now + 120_000, endMs: Number.NaN, allDay: false, autoJoinEnabled: false, isPrivate: true };
  for (const order of [[rejPub, rejPriv], [rejPriv, rejPub]]) {
    const rej = buildWidgetCardsSnapshot({ meetings: order, nowMs: now });
    assert.equal(rej.nextMeetingId, '');
    assert.equal(rej.nextMeetingRedacted, true);
    assert.equal(rej.nextMeetingTitle, '');
    assert.equal(rej.nextMeetingProvider, '');
    assert.doesNotMatch(serializeWidgetCardsSnapshot(rej), /Confidential Deal|Zoom/);
    assert.doesNotMatch(JSON.stringify(toCardFormBindingObject('TodosInteractiveWidget', rej, '2*4', now)), /Confidential Deal|Zoom/);
    assert.doesNotMatch(JSON.stringify(toCardFormBindingObject('PersonaWidgetCard', rej, '4*4', now)), /Confidential Deal|Zoom/);
  }

  // Zero/negative source start timestamps must not suppress a valid upcoming meeting
  for (const badStart of [0, -1000]) {
    const startSnap = buildWidgetCardsSnapshot({
      meetings: [
        { id: 'invalid-start', title: 'Malformed Event', provider: 'Zoom', startMs: badStart, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
        { id: 'valid-next', title: 'Design Review', provider: 'Feishu', startMs: now + 300_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
      ],
      nowMs: now
    });
    assert.equal(startSnap.nextMeetingId, 'valid-next');
    assert.equal(startSnap.nextMeetingPhase, 'starting_soon');
    const startBind = toCardFormBindingObject('TodosInteractiveWidget', startSnap, '2*4', now);
    assert.equal(startBind.nextMeetingCountdown, '5m');
    assert.equal(startBind.nextMeetingTitle, 'Design Review');
  }
  const privZeroStart = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-z', title: 'Public Copy', provider: 'Zoom', startMs: now + 300_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
      { id: 'm-z', title: 'Private Copy', provider: 'Zoom', startMs: 0, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: true }
    ],
    nowMs: now
  });
  assert.equal(privZeroStart.nextMeetingRedacted, true);
  assert.equal(privZeroStart.nextMeetingTitle, '');

  // Unknown-end bounded to 1h
  const oldNull = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'old-null', title: 'Stale Null End', provider: 'Zoom', startMs: now - 2 * 3_600_000, endMs: null, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(oldNull.nextMeetingPhase, 'none');

  // Time reconciliation: upcoming -> starting_soon -> live -> none
  const upSnap = buildWidgetCardsSnapshot({
    meetings: [
      { id: 'm-time', title: 'Architecture Sync', provider: 'Zoom', startMs: now + 25 * 60_000, endMs: now + 55 * 60_000, allDay: false, autoJoinEnabled: false, isPrivate: false }
    ],
    nowMs: now
  });
  assert.equal(upSnap.nextMeetingPhase, 'upcoming');
  assert.equal(formatWidgetMeetingCountdown('upcoming', upSnap.nextMeetingStartsAtMs, upSnap.nextMeetingEndsAtMs, now), '25m');
  assert.equal(reconcileWidgetMeetingAtTime(upSnap, now + 12 * 60_000).nextMeetingPhase, 'starting_soon');
  const liveReconciled = reconcileWidgetMeetingAtTime(upSnap, now + 25 * 60_000);
  assert.equal(liveReconciled.nextMeetingPhase, 'live');
  // Bidirectional clock correction: rolling back moves live -> starting_soon / upcoming / none
  assert.equal(reconcileWidgetMeetingAtTime(liveReconciled, now + 12 * 60_000).nextMeetingPhase, 'starting_soon');
  assert.equal(reconcileWidgetMeetingAtTime(liveReconciled, now).nextMeetingPhase, 'upcoming');
  assert.equal(formatWidgetMeetingCountdown('live', liveReconciled.nextMeetingStartsAtMs, liveReconciled.nextMeetingEndsAtMs, now), '25m');
  assert.equal(reconcileWidgetMeetingAtTime(liveReconciled, now - 48 * 3_600_000).nextMeetingPhase, 'none');
  const exp = reconcileWidgetMeetingAtTime(upSnap, now + 55 * 60_000);
  assert.equal(exp.nextMeetingPhase, 'none');
  assert.equal(exp.nextMeetingId, '');
  assert.equal(exp.nextMeetingTitle, '');
  assert.equal(formatWidgetMeetingCountdown('upcoming', upSnap.nextMeetingStartsAtMs, upSnap.nextMeetingEndsAtMs, now + 55 * 60_000), '');
  assert.equal(formatWidgetMeetingCountdown('upcoming', now + 30_000, now + 600_000, now), '<1m');
  assert.equal(formatWidgetMeetingCountdown('upcoming', now + 135 * 60_000, now + 180 * 60_000, now), '2h 15m');
});

test('Wave 73: snapshot round-trip, legacy v1 compat, optimistic toggle & background meta preservation, bindings & legacy fallback', () => {
  const now = 1_700_000_000_000;
  const full = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'mgr-1',
    todos: [{ id: 't-1', title: 'Ship Wave 73', done: false, urgent: true, dueDate: '', dueAt: '', stage: '', state: 'open' }],
    swarms: [{ machine: 'mac', session: 's-1', swarmId: 'sw-1', title: 'Core Swarm', active: true, workingCount: 2, waitingCount: 0, totalCount: 3, doneThreads: 1, totalThreads: 2 }],
    meetings: [{ id: 'm-1', title: 'Launch Review', provider: 'Feishu', startMs: now + 600_000, endMs: now + 3_600_000, allDay: false, autoJoinEnabled: true, isPrivate: false }],
    todayTokens: 12_500,
    nowMs: now
  });

  // Round-trip serialization
  const parsed = parseWidgetCardsSnapshot(serializeWidgetCardsSnapshot(full));
  assert.equal(parsed.swarmActiveCount, 1);
  assert.equal(parsed.swarmTitle, 'Core Swarm');
  assert.equal(parsed.nextMeetingId, 'm-1');
  assert.equal(parsed.nextMeetingPhase, 'starting_soon');
  assert.equal(parsed.nextMeetingProvider, 'Feishu');

  // Legacy v1 JSON without Swarm/Meeting fields parses safely
  const legacyV1 = parseWidgetCardsSnapshot(JSON.stringify({ version: 1, needsYouCount: 2, workingCount: 1, openTodos: 3 }));
  assert.equal(legacyV1.swarmActiveCount, 0);
  assert.equal(legacyV1.nextMeetingPhase, 'none');
  assert.equal(legacyV1.needsYouCount, 2);

  // Persisted snapshots fail closed on missing/malformed redaction flag, sensitive titles/providers, or invalid times
  const missingFlag = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-1', nextMeetingPhase: 'live', nextMeetingTitle: 'Board Review',
    nextMeetingProvider: 'Zoom', nextMeetingStartsAtMs: now, nextMeetingEndsAtMs: now + 1_800_000
  }));
  assert.equal(missingFlag.nextMeetingRedacted, true);
  assert.equal(missingFlag.nextMeetingTitle, '');
  assert.equal(missingFlag.nextMeetingProvider, '');
  const strFalse = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-1', nextMeetingPhase: 'live', nextMeetingTitle: 'Board Review',
    nextMeetingProvider: 'Zoom', nextMeetingRedacted: 'false', nextMeetingStartsAtMs: now, nextMeetingEndsAtMs: now + 1_800_000
  }));
  assert.equal(strFalse.nextMeetingRedacted, true);
  assert.equal(strFalse.nextMeetingTitle, '');
  assert.equal(strFalse.nextMeetingProvider, '');
  const sensitivePersisted = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, swarmTitle: '{"password":"persistedSecret1"}',
    nextMeetingId: 'm-sec', nextMeetingPhase: 'live', nextMeetingTitle: '{"password":"persistedSecret2"}',
    nextMeetingProvider: 'Zoom', nextMeetingRedacted: false, nextMeetingStartsAtMs: now, nextMeetingEndsAtMs: now + 1_800_000
  }));
  assert.equal(sensitivePersisted.swarmTitle, '');
  assert.equal(sensitivePersisted.nextMeetingRedacted, true);
  assert.equal(sensitivePersisted.nextMeetingTitle, '');
  assert.equal(sensitivePersisted.nextMeetingProvider, '');
  assert.doesNotMatch(JSON.stringify(toOverviewWidgetBindingObject(defaultWidgetSnapshot(), sensitivePersisted, '4*4', now)), /persistedSecret1|persistedSecret2|Zoom/);
  const sensitiveProvider = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-p', nextMeetingPhase: 'live', nextMeetingTitle: 'Public Sync',
    nextMeetingProvider: 'https://zoom.us/j/1?password=persistedSecret3', nextMeetingRedacted: false,
    nextMeetingStartsAtMs: now, nextMeetingEndsAtMs: now + 1_800_000
  }));
  assert.equal(sensitiveProvider.nextMeetingRedacted, true);
  assert.equal(sensitiveProvider.nextMeetingTitle, '');
  assert.equal(sensitiveProvider.nextMeetingProvider, '');
  const missingEnd = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-noend', nextMeetingPhase: 'live', nextMeetingTitle: 'Sync',
    nextMeetingRedacted: false, nextMeetingStartsAtMs: now
  }));
  assert.equal(missingEnd.nextMeetingEndsAtMs, now + 3_600_000);
  assert.equal(reconcileWidgetMeetingAtTime(missingEnd, now + 3_600_001).nextMeetingPhase, 'none');
  const zeroEnd = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-zero', nextMeetingPhase: 'live', nextMeetingTitle: 'Sync',
    nextMeetingRedacted: false, nextMeetingStartsAtMs: now, nextMeetingEndsAtMs: 0
  }));
  assert.equal(updateWidgetCardsBackgroundMeta(zeroEnd, 0, 0, now + 3_600_001).nextMeetingPhase, 'none');
  const invertedEnd = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-inv', nextMeetingPhase: 'live', nextMeetingTitle: 'Sync',
    nextMeetingRedacted: false, nextMeetingStartsAtMs: now + 1000, nextMeetingEndsAtMs: now
  }));
  assert.equal(invertedEnd.nextMeetingPhase, 'none');
  const missingStart = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-nostart', nextMeetingPhase: 'live', nextMeetingTitle: 'Sync',
    nextMeetingRedacted: false
  }));
  assert.equal(missingStart.nextMeetingPhase, 'none');
  const residualNone = parseWidgetCardsSnapshot(JSON.stringify({
    version: 1, nextMeetingId: 'm-old', nextMeetingPhase: 'none', nextMeetingTitle: 'Leak',
    nextMeetingProvider: 'Zoom', nextMeetingRedacted: false
  }));
  assert.equal(residualNone.nextMeetingId, '');
  assert.equal(residualNone.nextMeetingTitle, '');
  assert.equal(residualNone.nextMeetingProvider, '');

  // Optimistic todo toggle preserves Swarm & Meeting fields
  const toggled = applyOptimisticTodoToggle(full, [], 't-1', now + 1000);
  assert.equal(toggled.changed, true);
  assert.equal(toggled.snapshot.swarmTitle, 'Core Swarm');
  assert.equal(toggled.snapshot.nextMeetingId, 'm-1');

  // Background meta update preserves Swarm & Meeting fields and reconciles expired meetings
  const bgActive = updateWidgetCardsBackgroundMeta(full, 1, 2, now + 300_000);
  assert.equal(bgActive.reconcilePendingCount, 2);
  assert.equal(bgActive.swarmTitle, 'Core Swarm');
  assert.equal(bgActive.nextMeetingId, 'm-1');
  const bgExp = updateWidgetCardsBackgroundMeta(full, 0, 0, now + 3_600_000);
  assert.equal(bgExp.nextMeetingPhase, 'none');
  assert.equal(bgExp.swarmTitle, 'Core Swarm');

  // Form bindings across all 5 forms
  const overview = toCardFormBindingObject('PersonaWidgetCard', full, '4*4', now);
  assert.equal(overview.dimension, '4*4');
  assert.equal(overview.swarmWorkingCount, 2);
  assert.equal(overview.nextMeetingCountdown, '10m');
  assert.equal(overview.nextMeetingAutoJoin, true);

  const todosB = toCardFormBindingObject('TodosInteractiveWidget', full, '2*4', now);
  assert.equal(todosB.nextMeetingId, 'm-1');
  assert.equal(todosB.nextMeetingCountdown, '10m');

  const agentsB = toCardFormBindingObject('AgentsPulseWidget', full, '2*2', now);
  assert.equal(agentsB.dimension, '2*2');
  assert.equal(agentsB.swarmActiveCount, 1);
  assert.equal(agentsB.swarmMachine, 'mac');

  const quickB = toCardFormBindingObject('QuickRecordWidget', full, '2*2', now);
  assert.equal(quickB.swarmActiveCount, 1);
  assert.equal(quickB.nextMeetingPhase, 'starting_soon');

  // toOverviewWidgetBindingObject falls back to legacy ONLY when cards.updatedAt === 0 && legacy.updatedAt > 0
  const legacyOnly = buildWidgetSnapshot({ needsYouCount: 7, workingCount: 3, unreadCount: 2, topTitle: 'Legacy Alert', todayTokens: '5K', openTodos: 4, updatedAt: now, demoMode: false });
  const mergedFallback = toOverviewWidgetBindingObject(legacyOnly, defaultWidgetCardsSnapshot(), '2*4', now);
  assert.equal(mergedFallback.needsYouCount, 7);
  assert.equal(mergedFallback.topTitle, 'Legacy Alert');

  const mergedCardsWin = toOverviewWidgetBindingObject(legacyOnly, full, '4*4', now);
  assert.equal(mergedCardsWin.needsYouCount, 0);
  assert.equal(mergedCardsWin.swarmTitle, 'Core Swarm');
});

test('Wave 73: HomeShortcuts meetings routing, secret rejection & NativeFormSync owner-scoped extraction', async () => {
  const route = parseHomeLaunchWant('', {
    personaWidgetDest: 'meetings',
    meetingId: 'mtg-42',
    profile: 'hub-a',
    manager: 'mgr-a'
  });
  assert.ok(route);
  assert.equal(route.dest, 'meetings');
  assert.equal(route.meetingId, 'mtg-42');
  assert.equal(route.profile, 'hub-a');
  assert.equal(route.manager, 'mgr-a');
  assert.equal(JSON.parse(encodeHomeShortcutRoute(route)).meetingId, 'mtg-42');

  // Sensitive credential in meetingId or invalid scope stripped cleanly
  const badRoute = parseHomeLaunchWant('', {
    personaWidgetDest: 'meetings',
    meetingId: '{"password":"secretValue123"}'
  });
  assert.equal(badRoute, undefined, 'meeting identifiers require a profile before any fallback');
  const badScopeRoute = parseHomeLaunchWant('', {
    personaWidgetDest: 'meetings',
    meetingId: 'mtg-42',
    profile: 'token=secretValue123',
    manager: 'mgr-a'
  });
  assert.equal(badScopeRoute.meetingId, '');
  assert.equal(badScopeRoute.profile, '');
  assert.equal(badScopeRoute.manager, '');

  // NativeFormSync extracts Swarm and ONLY same-scope meetings
  const now = Date.now();
  const swarmRow = {
    kind: 'session', id: 's-1', machine: 'mac-a', session: 's-1', title: 'Swarm Alpha', state: 'working',
    data: () => ({ swarm: { present: true, swarm_id: 'sw-1', title: 'Swarm Alpha', active: true, working_count: 2, waiting_count: 0, worker_count: 3, done_threads: 1, total_threads: 4 } })
  };
  const meetingObj = {
    id: 'm-scope', title: 'Team Demo', provider: 'Zoom', startMs: now + 300_000, endMs: now + 1_800_000,
    allDay: false, autoJoinEnabled: false, isPrivate: false
  };
  const makeModel = (scope) => ({
    profile: { id: 'hub-a', manager: 'mgr-a' },
    demo: false,
    directoryReady: true,
    directorySessions: [swarmRow],
    sessions: [swarmRow],
    todos: [],
    machines: [],
    messages: [],
    unresolvedWrites: [],
    todayTokens: 0,
    widgetMeetings: [meetingObj],
    widgetMeetingsScope: scope
  });

  const matched = buildWidgetCardsSnapshotFromModel(makeModel('hub-a\u0000mgr-a\u00000'));
  assert.equal(matched.swarmActiveCount, 1);
  assert.equal(matched.swarmTitle, 'Swarm Alpha');
  assert.equal(matched.nextMeetingId, 'm-scope');
  assert.equal(matched.nextMeetingTitle, 'Team Demo');

  const mismatched = buildWidgetCardsSnapshotFromModel(makeModel('hub-b\u0000mgr-b\u00000'));
  assert.equal(mismatched.nextMeetingPhase, 'none', 'cross-scope meetings must never leak into active hub snapshot');

  // Malformed endMs in adapter keeps duplicate-ID privacy restriction while losing selection eligibility
  const malformedModel = makeModel('hub-a\u0000mgr-a\u00000');
  malformedModel.widgetMeetings = [
    { id: 'm-bad', title: 'Malformed Live', provider: 'Zoom', startMs: now - 1000, endMs: Number.NaN, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-good', title: 'Valid Future', provider: 'Feishu', startMs: now + 600_000, endMs: now + 1_800_000, allDay: false, autoJoinEnabled: false, isPrivate: false },
    { id: 'm-good', title: 'Private Duplicate', provider: 'Feishu', startMs: now + 600_000, endMs: 'invalid', allDay: false, autoJoinEnabled: false, isPrivate: true }
  ];
  const malformedSnap = buildWidgetCardsSnapshotFromModel(malformedModel);
  assert.equal(malformedSnap.nextMeetingId, 'm-good');
  assert.equal(malformedSnap.nextMeetingRedacted, true, 'malformed private duplicate must still restrict matching public meeting');
  assert.equal(malformedSnap.nextMeetingTitle, '');
  assert.equal(malformedSnap.nextMeetingProvider, '');

  // syncWidgetSnapshot pushes Wave 73 PersonaWidgetCard binding
  formMock.store.clear();
  formMock.updated.length = 0;
  formMock.store.set(WIDGET_STORE_FORM_IDS_KEY, JSON.stringify(['f1']));
  formMock.store.set(WIDGET_STORE_FORM_DIMS_KEY, JSON.stringify({ f1: '4*4' }));
  formMock.store.set(WIDGET_STORE_FORM_NAMES_KEY, JSON.stringify({ f1: 'PersonaWidgetCard' }));
  await syncWidgetSnapshot({}, defaultWidgetSnapshot(), matched);
  assert.equal(formMock.updated.length, 1);
  assert.equal(formMock.updated[0].b.data.swarmTitle, 'Swarm Alpha');
  assert.equal(formMock.updated[0].b.data.nextMeetingId, 'm-scope');
});

test('Wave 73: form_config.json 2*2 AgentsPulse, 4-locale i18n parity & UI governance control-count guardrails', () => {
  const formCfg = readJson('resources/base/profile/form_config.json');
  const agentsForm = formCfg.forms.find((f) => f.name === 'AgentsPulseWidget');
  assert.ok(agentsForm);
  assert.deepEqual(agentsForm.supportDimensions, ['2*2', '2*4']);

  const requiredKeys = [
    'widget_swarm_label',
    'widget_meeting_live',
    'widget_meeting_join',
    'widget_meeting_redacted',
    'widget_meeting_auto_join'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = readJson(`resources/${locale}/element/penkit_widgets_shortcuts.json`);
    const map = new Map(json.string.map((e) => [e.name, e.value]));
    for (const k of requiredKeys) {
      assert.ok(map.get(k)?.trim(), `${locale} missing key ${k}`);
    }
  }

  // Exact control-count baselines (no new Button / onClick AST nodes) on comment-stripped source
  const limits = {
    'ets/widget/pages/PersonaWidgetCard.ets': { buttons: 1, clicks: 5 },
    'ets/widget/pages/TodosInteractiveWidget.ets': { buttons: 2, clicks: 5 },
    'ets/widget/pages/AgentsPulseWidget.ets': { buttons: 1, clicks: 4 }
  };
  for (const [rel, exact] of Object.entries(limits)) {
    const src = readText(rel);
    const codeOnly = src.replace(/\/\/[^\n]*/g, '').replace(/\/\*[\s\S]*?\*\//g, '');
    const btnCount = (codeOnly.match(/Button\(/g) || []).length;
    const clickCount = (codeOnly.match(/\.onClick\(/g) || []).length;
    assert.equal(btnCount, exact.buttons, `${rel}: Button count ${btnCount} !== ${exact.buttons}`);
    assert.equal(clickCount, exact.clicks, `${rel}: onClick count ${clickCount} !== ${exact.clicks}`);
    assert.doesNotMatch(codeOnly, /minFontScale|maxFontScale/, `${rel}: ArkUI Form cards must not use minFontScale/maxFontScale`);
  }
  assert.match(readText('ets/widget/pages/PersonaWidgetCard.ets'), /this\.openRoute\('hero'\)/);
  assert.match(readText('ets/widget/pages/TodosInteractiveWidget.ets'), /this\.openAllTodos\(true\)/);
  assert.match(readText('ets/widget/pages/TodosInteractiveWidget.ets'), /if \(this\.nextMeetingId\.length > 0\)/);
  assert.match(readText('ets/widget/pages/AgentsPulseWidget.ets'), /if \(this\.swarmActiveCount > 0\)\s*\{\s*this\.openAgents\(\);/);

  // ClientModel.updateWidgetMeetings enforces required sourceScope & monotonic epoch (A->B and A->B->A)
  const clientSrc = readText('ets/models/ClientModel.ets');
  assert.match(clientSrc, /if \(sourceScope !== currentScope \|\| sourceEpoch !== this\.widgetMeetingsEpoch\) return;/);
  const connectionSrc = readText('ets/models/ClientConnectionController.ets');
  const demo = clientSrc.match(/  useDemo\(\): void \{[\s\S]*?\n  \}/)[0];
  assert.equal((demo.match(/this\.resetWidgetMeetings\(\)/g) || []).length, 1);
  assert.equal((connectionSrc.match(/this\.host\.resetWidgetMeetings\(\)/g) || []).length, 3);
  const overviewSrc = readText('ets/models/OverviewModel.ets');
  assert.match(overviewSrc, /client\.updateWidgetMeetings\(projectedMeetings, requestWidgetScope, requestWidgetEpoch\)/);
});

test('Wave 73: runtime async meeting race, dispatchXiaoYiRoute owner-scoping & AgentsPulse 4-case routing', async () => {
  const { stripTypeScriptTypes } = await import('node:module');

  // 1. Runtime execution of real ClientModel widget-meeting owner/epoch methods
  const clientSrc = readText('ets/models/ClientModel.ets');
  const mStart = clientSrc.indexOf('  widgetMeetings: Object[] = [];');
  const mEnd = clientSrc.indexOf('  private generation: number = 0;', mStart);
  assert.ok(mStart > 0 && mEnd > mStart);
  let syncCalls = 0;
  const Harness = new Function('scheduleWidgetSnapshotSync', stripTypeScriptTypes(
    `class Harness {\n  detached = false;\n  demo = false;\n  profile = { id: 'hub-a', manager: 'mgr-1' };\n  context = {};\n${clientSrc.slice(mStart, mEnd)}\n}`,
    { mode: 'strip' }
  ) + '\nreturn Harness;')(() => { syncCalls++; });
  const h = new Harness();
  const sA1 = h.currentWidgetOwnerScope();
  const eA1 = h.currentWidgetMeetingEpoch();
  const mA = [{ id: 'm-a', title: 'Secret A' }];

  // A -> B switch: late A must not populate or schedule sync
  h.profile = { id: 'hub-b', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  h.updateWidgetMeetings(mA, sA1, eA1);
  assert.equal(h.widgetMeetings.length, 0);
  assert.equal(syncCalls, 0);

  // M1 -> M2 manager switch within same hub
  h.profile = { id: 'hub-a', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  const sM1 = h.currentWidgetOwnerScope();
  const eM1 = h.currentWidgetMeetingEpoch();
  h.profile = { id: 'hub-a', manager: 'mgr-2' };
  h.updateWidgetMeetings(mA, sM1, eM1);
  assert.equal(h.widgetMeetings.length, 0);
  assert.equal(syncCalls, 0);

  // A -> B -> A: stale A epoch must be rejected even though scope tuple matches again
  h.profile = { id: 'hub-a', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  const sA2 = h.currentWidgetOwnerScope();
  const eA2 = h.currentWidgetMeetingEpoch();
  h.profile = { id: 'hub-b', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  h.profile = { id: 'hub-a', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  h.updateWidgetMeetings(mA, sA2, eA2);
  assert.equal(h.widgetMeetings.length, 0);
  assert.equal(syncCalls, 0);

  // Real -> demo transition rejects stale real request
  h.demo = false;
  h.resetWidgetMeetings();
  const sReal = h.currentWidgetOwnerScope();
  const eReal = h.currentWidgetMeetingEpoch();
  h.demo = true;
  h.resetWidgetMeetings();
  h.updateWidgetMeetings(mA, sReal, eReal);
  assert.equal(h.widgetMeetings.length, 0);
  assert.equal(syncCalls, 0);

  // Forget active profile (detached/empty profile) rejects late write
  h.demo = false;
  h.resetWidgetMeetings();
  const sForget = h.currentWidgetOwnerScope();
  const eForget = h.currentWidgetMeetingEpoch();
  h.profile = { id: '', manager: '' };
  h.resetWidgetMeetings();
  h.updateWidgetMeetings(mA, sForget, eForget);
  assert.equal(h.widgetMeetings.length, 0);
  assert.equal(syncCalls, 0);

  // Matching current scope + epoch succeeds
  h.profile = { id: 'hub-a', manager: 'mgr-1' };
  h.resetWidgetMeetings();
  h.updateWidgetMeetings(mA, h.currentWidgetOwnerScope(), h.currentWidgetMeetingEpoch());
  assert.equal(h.widgetMeetings.length, 1);
  assert.equal(syncCalls, 1);

  // 2. Runtime execution of dispatchXiaoYiRoute for dest === 'meetings'
  const rhSrc = readText('ets/pages/IndexRouteHelpers.ets');
  const dStart = rhSrc.indexOf('export function dispatchXiaoYiRoute(');
  const dEnd = rhSrc.indexOf('\nexport interface IndexContinuationHost', dStart);
  assert.ok(dStart > 0 && dEnd > dStart);
  const wireMock = {
    parse: (raw) => JSON.parse(raw),
    bool: (obj, key) => obj[key] === true,
    payload: (keys, values) => Object.fromEntries(keys.map((k, i) => [k, values[i]])),
    text: (obj, key) => (typeof obj[key] === 'string' ? obj[key] : '')
  };
  const dispatchFn = new Function(
    'Wire', 'deviceFeatures', 'formatSharedDraftText', 'tr',
    stripTypeScriptTypes(rhSrc.slice(dStart, dEnd).replace(/^export\s+/, ''), { mode: 'strip' }) + '\nreturn dispatchXiaoYiRoute;'
  )(wireMock, { canStartVoice: () => true, voiceCallsOffer: false }, () => '', (k) => k);

  const runDispatch = async (routeObj, currentProfile, switchOk) => {
    const spaces = [];
    const switchCalls = [];
    const host = {
      model: {
        ready: true,
        pendingXiaoYiRoute: encodeHomeShortcutRoute(routeObj),
        profile: currentProfile,
        scope: () => `${currentProfile.id}:${currentProfile.manager}`,
        openNotification: async target => switchCalls.push([target.profile, target.manager]),
        prepareShareHandoffTarget: async (p, m) => {
          switchCalls.push([p, m]);
          if (switchOk) host.model.profile = { id: p, manager: m || currentProfile.manager };
          return switchOk;
        }
      },
      navigationRestoredScope: `${currentProfile.id}:${currentProfile.manager}`,
      closeOverlays: () => {},
      openSpace: (s) => spaces.push(s),
      openTokenUsage: () => {},
      openFullSearch: () => {},
      newConversation: () => {},
      routeOverview: () => {},
      openLinkedResource: () => {},
      openSpeechSetup: () => {},
      openSettings: () => {},
      openPhoneSettingsPage: () => {},
      openInboxHistory: () => {},
      showToast: () => {},
      wide: () => false,
      openMain: async () => {}
    };
    dispatchFn(host);
    await new Promise((r) => setTimeout(r, 0));
    return { spaces, switchCalls };
  };

  const validRoute = parseHomeLaunchWant('', { personaWidgetDest: 'meetings', meetingId: 'mtg-42', profile: 'hub-a', manager: 'mgr-1' });
  const sameOwner = await runDispatch(validRoute, { id: 'hub-a', manager: 'mgr-1' }, false);
  assert.deepEqual(sameOwner.spaces, ['recordings']);
  assert.equal(sameOwner.switchCalls.length, 0);

  const invalidIdRoute = parseHomeLaunchWant('', { personaWidgetDest: 'meetings', meetingId: 'token=secret123', profile: 'hub-a', manager: 'mgr-1' });
  assert.equal(invalidIdRoute.meetingId, '');
  assert.equal(invalidIdRoute.profile, '');
  assert.equal(invalidIdRoute.manager, '');
  const encodedInvalid = JSON.parse(encodeHomeShortcutRoute(invalidIdRoute));
  assert.equal(encodedInvalid.profile, undefined);
  assert.equal(encodedInvalid.manager, undefined);
  const safeFallback = await runDispatch(invalidIdRoute, { id: 'hub-b', manager: 'mgr-2' }, true);
  assert.deepEqual(safeFallback.switchCalls, [], 'invalid meetingId must never trigger cross-owner switch');
  assert.deepEqual(safeFallback.spaces, ['recordings']);

  // Incomplete manager-only scoped route fails closed without opening recordings
  const managerOnly = await runDispatch({ dest: 'meetings', profile: '', manager: 'mgr-1', machine: '', session: '', todoId: '', meetingId: 'mtg-42', autoStart: false }, { id: 'hub-b', manager: 'mgr-2' }, true);
  assert.deepEqual(managerOnly.switchCalls, []);
  assert.deepEqual(managerOnly.spaces, [], 'manager-only route without profile must fail closed');

  const crossRejected = await runDispatch(validRoute, { id: 'hub-b', manager: 'mgr-2' }, false);
  assert.deepEqual(crossRejected.switchCalls, [['hub-a', 'mgr-1']]);
  assert.deepEqual(crossRejected.spaces, [], 'rejected cross-owner switch must not open recordings');

  const crossAccepted = await runDispatch(validRoute, { id: 'hub-b', manager: 'mgr-2' }, true);
  assert.deepEqual(crossAccepted.switchCalls, [['hub-a', 'mgr-1']]);
  assert.deepEqual(crossAccepted.spaces, ['recordings']);

  const defaultSession = parseHomeLaunchWant('', { personaWidgetDest: 'session', profile: 'hub-a', machine: 'm', session: 's' });
  const session = await runDispatch(defaultSession, { id: 'hub-a', manager: 'named' }, true);
  assert.deepEqual(session.switchCalls, [['hub-a', '']], 'the session handoff must not inherit the active manager');
  const defaultMeeting = parseHomeLaunchWant('', { personaWidgetDest: 'meetings', profile: 'hub-a', meetingId: 'mtg' });
  const wrongManager = await runDispatch(defaultMeeting, { id: 'hub-a', manager: 'named' }, true);
  assert.deepEqual(wrongManager.spaces, [], 'a successful handoff must still match the exact manager');
  const scopedAgents = parseHomeLaunchWant('', { personaWidgetDest: 'agents', profile: 'hub-a' });
  const otherManager = await runDispatch(scopedAgents, { id: 'hub-a', manager: 'named' }, true);
  assert.deepEqual(otherManager.spaces, []);
  const defaultManager = await runDispatch(scopedAgents, { id: 'hub-a', manager: '' }, true);
  assert.deepEqual(defaultManager.spaces, ['agents']);

  // 3. Runtime execution of AgentsPulseWidget openAgents/openTopAgent 4-case routing
  const apSrc = readText('ets/widget/pages/AgentsPulseWidget.ets');
  const aStart = apSrc.indexOf('  private openAgents(): void {');
  const aEnd = apSrc.indexOf('  @Builder ', aStart);
  assert.ok(aStart > 0 && aEnd > aStart);
  const posted = [];
  const postCardAction = (_self, action) => posted.push(action);
  const { widgetRouteParams } = await import('../entry/src/main/ets/core/CardRoutes.ts');
  const makeAp = (props) => new Function(
    'widgetRouteParams',
    'postCardAction',
    stripTypeScriptTypes(
      `class Ap {\n${apSrc.slice(aStart, aEnd)}\n}`,
      { mode: 'strip' }
    ) + '\nreturn Ap;'
  )(widgetRouteParams, postCardAction);
  const runAp = (props) => {
    posted.length = 0;
    const Ap = makeAp(props);
    const inst = Object.assign(new Ap(), props);
    inst.openTopAgent();
    const route = parseHomeLaunchWant('', posted[0]?.params);
    assert.equal(route?.profile, props.topAgentProfile);
    assert.equal(route?.manager, props.topAgentManager);
    return route.dest === 'session' ? { personaWidgetDest: route.dest, machine: route.machine,
      session: route.session, profile: route.profile, manager: route.manager } : { personaWidgetDest: route.dest };
  };
  assert.deepEqual(runAp({ swarmActiveCount: 0, swarmMachine: '', swarmSession: '', topAgentMachine: 'mac-t', topAgentSession: 'ses-t', topAgentProfile: 'hub-a', topAgentManager: 'mgr-1' }), { personaWidgetDest: 'session', machine: 'mac-t', session: 'ses-t', profile: 'hub-a', manager: 'mgr-1' });
  assert.deepEqual(runAp({ swarmActiveCount: 1, swarmMachine: 'mac-s', swarmSession: 'ses-s', topAgentMachine: 'mac-t', topAgentSession: 'ses-t', topAgentProfile: 'hub-a', topAgentManager: 'mgr-1' }), { personaWidgetDest: 'session', machine: 'mac-s', session: 'ses-s', profile: 'hub-a', manager: 'mgr-1' });
  assert.deepEqual(runAp({ swarmActiveCount: 1, swarmMachine: '', swarmSession: '', topAgentMachine: 'other-m', topAgentSession: 'other-s', topAgentProfile: 'hub-a', topAgentManager: 'mgr-1' }), { personaWidgetDest: 'agents' });
  assert.deepEqual(runAp({ swarmActiveCount: 2, swarmMachine: 'mac-s', swarmSession: 'ses-s', topAgentMachine: 'other-m', topAgentSession: 'other-s', topAgentProfile: 'hub-a', topAgentManager: 'mgr-1' }), { personaWidgetDest: 'agents' });
});
